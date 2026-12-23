package bridge

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/desktop/internal/services"
)

// Frame types of the display stream (services.StreamDisplay). The first
// byte of each frame is the type, and the other bytes are the payload.
//
// The page sends DisplayFrameInput. The app sends DisplayFrameReady,
// DisplayFrameOutput and FrameError. Any other frame from the page closes
// the stream.
const (
	// DisplayFrameInput carries bytes of the RFB client in the page for
	// the VNC server of the sandbox (page to app).
	DisplayFrameInput byte = 0
	// DisplayFrameOutput carries bytes of the VNC server for the RFB
	// client in the page (app to page).
	DisplayFrameOutput byte = 1
	// DisplayFrameReady tells the page that the stream is connected to the
	// VNC server (app to page). It has no payload. The app sends it once,
	// before the first DisplayFrameOutput.
	DisplayFrameReady byte = 2
)

// Limits of the display stream.
const (
	// MaxDisplayInput is the largest payload of one DisplayFrameInput, in
	// bytes.
	MaxDisplayInput = 64 << 10
	// MaxDisplayOutputChunk is the largest payload of one
	// DisplayFrameOutput. The app cuts longer output into chunks.
	MaxDisplayOutputChunk = 64 << 10
	// MaxDisplayOpenFrame is the largest first frame, in bytes.
	MaxDisplayOpenFrame = 1 << 10
	// MaxDisplayStreams is the most display streams that the app keeps
	// open at the same time.
	MaxDisplayStreams = services.MaxDisplays
	// maxSessionID is the longest session ID in the first frame.
	maxSessionID = 128
)

// DisplayOpenRequest is the first frame of a display stream: a JSON
// object that names the display session. The session must come from
// DisplayService.Open in this app run.
type DisplayOpenRequest struct {
	SessionID string `json:"session_id"`
}

// ParseDisplayOpen reads the first frame of a display stream. The frame
// is a JSON object with the field session_id and no other field. It is at
// most MaxDisplayOpenFrame bytes.
func ParseDisplayOpen(b []byte) (DisplayOpenRequest, error) {
	if len(b) > MaxDisplayOpenFrame {
		return DisplayOpenRequest{}, errors.New("the first frame is too large")
	}
	var req DisplayOpenRequest
	if err := decodeStrict(b, &req); err != nil {
		return DisplayOpenRequest{}, errors.New("the first frame is not a valid JSON object")
	}
	if len(req.SessionID) > maxSessionID || !validExecID(req.SessionID) {
		return DisplayOpenRequest{}, errors.New("the session ID of the first frame is not valid")
	}
	return req, nil
}

// DecodeDisplayFrame reads a frame from the page. It accepts only a
// DisplayFrameInput with 1 to MaxDisplayInput bytes, and returns its
// payload. The payload shares memory with b.
func DecodeDisplayFrame(b []byte) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("the frame is empty")
	}
	if b[0] != DisplayFrameInput {
		return nil, fmt.Errorf("the frame type %d is not allowed", b[0])
	}
	p := b[1:]
	if len(p) == 0 {
		return nil, errors.New("the input frame has no data")
	}
	if len(p) > MaxDisplayInput {
		return nil, fmt.Errorf("the input frame is larger than %d bytes", MaxDisplayInput)
	}
	return p, nil
}

// DisplayHandler serves the display stream (services.StreamDisplay). It
// connects the RFB client of the page to the VNC server of a sandbox:
//
//  1. The page sends a DisplayOpenRequest as the first frame within the
//     open timeout. The session ID must come from DisplayService.Open in
//     this app run (services.Displays), and a stream can claim a session
//     only once.
//  2. The handler sends DisplayFrameReady.
//  3. The bytes of DisplayFrameInput frames go to the VNC server. The
//     bytes of the VNC server go to the page in DisplayFrameOutput frames
//     of at most MaxDisplayOutputChunk bytes.
//  4. When the VNC server ends the connection, the handler closes the
//     stream. On an error, it sends FrameError first.
//
// When the page closes the stream, or DisplayService.Close ends the
// session, the handler closes the connection to the VNC server. At most
// MaxDisplayStreams streams are open at the same time. The handler never
// logs or keeps the bytes of the connection: they hold the screen and the
// keys of the user.
//
// It is safe for concurrent use.
type DisplayHandler struct {
	displays *services.Displays
	log      *slog.Logger
	// OpenTimeout is how long a stream waits for its first frame. Change
	// it only before the first stream. Zero: DefaultOpenTimeout.
	OpenTimeout time.Duration

	slots chan struct{}
}

// NewDisplayHandler returns the handler of the display stream. log can be
// nil.
func NewDisplayHandler(displays *services.Displays, log *slog.Logger) *DisplayHandler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &DisplayHandler{displays: displays, log: log, slots: make(chan struct{}, MaxDisplayStreams)}
}

// Open returns the number of open streams.
func (h *DisplayHandler) Open() int { return len(h.slots) }

// Serve serves one connection of the display stream. It returns when the
// stream ends, and closes conn.
func (h *DisplayHandler) Serve(conn Conn) {
	defer conn.Close()
	select {
	case h.slots <- struct{}{}:
	default:
		h.fail(conn, fmt.Sprintf("The app has %d open display streams. Close a display first.", MaxDisplayStreams))
		return
	}
	defer func() { <-h.slots }()

	d := h.OpenTimeout
	if d <= 0 {
		d = DefaultOpenTimeout
	}
	t := time.AfterFunc(d, func() { _ = conn.Close() })
	first, err := conn.Receive()
	t.Stop()
	if err != nil {
		return
	}
	req, err := ParseDisplayOpen(first)
	if err != nil {
		h.log.Warn("The app refused a display stream: the first frame is not valid.", "error", err.Error())
		h.fail(conn, err.Error())
		return
	}
	dc, ok := h.displays.Claim(req.SessionID)
	if !ok {
		h.fail(conn, "The display session is not known. Connect to the display again.")
		return
	}
	defer h.displays.Remove(dc.ID)
	if err := conn.Send([]byte{DisplayFrameReady}); err != nil {
		return
	}

	outc := make(chan error, 1)
	inc := make(chan error, 1)
	go func() { outc <- copyOutput(conn, dc.Conn) }()
	go func() { inc <- copyInput(conn, dc.Conn) }()
	var outErr, inErr error
	outDone, inDone := false, false
	select {
	case outErr = <-outc:
		outDone = true
	case inErr = <-inc:
		inDone = true
	}
	// Read the state of the session before the close of the connection:
	// DisplayService.Close removes the session first.
	removed := !h.displays.Has(dc.ID)
	_ = dc.Conn.Close()
	switch {
	case removed || conn.Context().Err() != nil:
		// DisplayService.Close ended the session, or the page closed the
		// stream.
	case inDone && inErr != nil && !errors.Is(inErr, errPageClosed) && !errors.Is(inErr, io.EOF):
		h.log.Warn("The app closed a display stream: the page sent a bad frame.", "error", inErr.Error())
		h.fail(conn, inErr.Error())
	case outDone && outErr != nil && !errors.Is(outErr, io.EOF) && !errors.Is(outErr, errPageClosed):
		h.fail(conn, "The display connection failed: "+services.AsError(outErr).Message)
	}
	// The close of the stream ends the input copy, and the close of the
	// connection ends the output copy.
	_ = conn.Close()
	if !outDone {
		<-outc
	}
	if !inDone {
		<-inc
	}
}

// copyOutput copies the bytes of the VNC server to the page until the
// connection ends. It returns io.EOF when the VNC server or the daemon
// ended the connection normally, and errPageClosed when the page closed
// the stream. Send blocks while the page is slow, and so the copy stops
// reading from the daemon: this is the back pressure of the stream.
func copyOutput(conn Conn, guest net.Conn) error {
	buf := make([]byte, MaxDisplayOutputChunk)
	for {
		n, err := guest.Read(buf)
		if n > 0 {
			if serr := conn.Send(encodeFrame(DisplayFrameOutput, buf[:n])); serr != nil {
				return errPageClosed
			}
		}
		if err != nil {
			return err
		}
	}
}

// copyInput copies the frames of the page to the VNC server until the
// page closes the stream, sends a bad frame, or the connection ends.
func copyInput(conn Conn, guest net.Conn) error {
	for {
		b, err := conn.Receive()
		if err != nil {
			return errPageClosed
		}
		p, err := DecodeDisplayFrame(b)
		if err != nil {
			return err
		}
		if _, err := guest.Write(p); err != nil {
			return io.EOF
		}
	}
}

// fail sends a FrameError with a cleaned message. Serve then closes the
// stream.
func (h *DisplayHandler) fail(conn Conn, msg string) {
	_ = conn.Send(encodeFrame(FrameError, []byte(security.CleanText(msg, maxErrorText))))
}
