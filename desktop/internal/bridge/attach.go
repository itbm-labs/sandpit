package bridge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// MaxStreams is the most attach streams that the app keeps open at the
// same time.
const MaxStreams = 16

// DefaultOpenTimeout is how long an attach stream waits for its first
// frame.
const DefaultOpenTimeout = 10 * time.Second

// Conn is one connection of the attach stream. The Wails type
// *application.StreamConn has these methods:
//
//   - Receive blocks until the page sends a frame, and fails when the
//     connection closes.
//   - Send queues a frame for the page. It blocks while the buffer of the
//     window is full, so a slow page slows down the output of the command.
//     The connection owns the frame after the call.
//   - Close closes the connection. The page sees the end of the stream.
//   - Context ends when the connection closes.
type Conn interface {
	Receive() ([]byte, error)
	Send(data []byte) error
	Close() error
	Context() context.Context
}

// AttachHandler serves the attach stream (services.StreamAttach). It
// connects a terminal of the page to a command session in a sandbox:
//
//  1. The page sends an OpenRequest as the first frame within the open
//     timeout. The exec ID must come from TerminalService.Open in this app
//     run (services.Execs).
//  2. The handler attaches to the session with the Go SDK.
//  3. Frames from the page go to the session (DecodeClientFrame). Output
//     goes to the page in chunks of at most MaxOutputChunk bytes.
//  4. When the command ends, the handler sends FrameExit and closes the
//     stream. On an error, it sends FrameError and closes the stream.
//
// When the page closes the stream, or TerminalService.Close forgets the
// session, the handler detaches. The command keeps running in the
// sandbox. At most MaxStreams streams are open at the same time.
//
// It is safe for concurrent use.
type AttachHandler struct {
	client *client.Client
	execs  *services.Execs
	log    *slog.Logger
	// OpenTimeout is how long a stream waits for its first frame. Change
	// it only before the first stream. Zero: DefaultOpenTimeout.
	OpenTimeout time.Duration

	slots chan struct{}
	mu    sync.Mutex
	conns map[string]map[Conn]struct{}
}

// NewAttachHandler returns the handler of the attach stream. It closes the
// streams of a session when execs removes the session. log can be nil.
func NewAttachHandler(c *client.Client, execs *services.Execs, log *slog.Logger) *AttachHandler {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	h := &AttachHandler{
		client: c,
		execs:  execs,
		log:    log,
		slots:  make(chan struct{}, MaxStreams),
		conns:  map[string]map[Conn]struct{}{},
	}
	execs.OnClose(h.closeExec)
	return h
}

// Open returns the number of open streams.
func (h *AttachHandler) Open() int { return len(h.slots) }

// Errors of the input loop.
var (
	// errPageClosed tells that the page closed the stream.
	errPageClosed = errors.New("the page closed the stream")
	// errSessionEnded tells that the session did not take a frame,
	// because the attach ended.
	errSessionEnded = errors.New("the terminal session ended")
)

// sessionEndWait is how long Serve waits for the end of the session after
// the session refused a frame.
const sessionEndWait = 2 * time.Second

// Serve serves one connection of the attach stream. It returns when the
// stream ends, and closes conn.
func (h *AttachHandler) Serve(conn Conn) {
	defer conn.Close()
	select {
	case h.slots <- struct{}{}:
	default:
		h.fail(conn, fmt.Sprintf("The app has %d open terminal streams. Close a terminal first.", MaxStreams))
		return
	}
	defer func() { <-h.slots }()

	first, err := h.receiveFirst(conn)
	if err != nil {
		return
	}
	req, err := ParseOpen(first)
	if err != nil {
		h.log.Warn("The app refused an attach stream: the first frame is not valid.", "error", err.Error())
		h.fail(conn, err.Error())
		return
	}
	h.track(req.ExecID, conn)
	defer h.untrack(req.ExecID, conn)
	// Look up the session after track, so that a Close of the session
	// from now on also closes this stream.
	x, ok := h.execs.Lookup(req.ExecID)
	if !ok {
		h.fail(conn, "The terminal session is not known. Open the terminal again.")
		return
	}

	ctx, cancel := context.WithCancel(conn.Context())
	defer cancel()
	opts := client.AttachOptions{
		Stdout: &frameWriter{conn: conn, typ: FrameStdout},
		Stderr: &frameWriter{conn: conn, typ: FrameStderr},
		Cols:   req.Cols,
		Rows:   req.Rows,
	}
	s, err := h.client.Attach(ctx, x.ID, opts)
	if err != nil {
		h.fail(conn, services.AsError(err).Message)
		return
	}
	defer s.Close()

	in := make(chan error, 1)
	go func() { in <- input(conn, s) }()
	select {
	case <-s.Done():
	case err := <-in:
		switch {
		case errors.Is(err, errPageClosed):
			return
		case errors.Is(err, errSessionEnded):
			// The exit frame can still be on its way: wait a moment
			// for the end of the session.
			t := time.NewTimer(sessionEndWait)
			defer t.Stop()
			select {
			case <-s.Done():
			case <-t.C:
				return
			}
		default:
			h.log.Warn("The app closed an attach stream: the page sent a bad frame.", "error", err.Error())
			h.fail(conn, err.Error())
			return
		}
	}
	code, err := s.Wait()
	switch {
	case err == nil:
		_ = conn.Send(exitFrame(code))
	case errors.Is(err, client.ErrDetached), ctx.Err() != nil:
		// The page or the app ended the attach.
	default:
		h.fail(conn, services.AsError(err).Message)
	}
}

// receiveFirst waits for the first frame. It closes conn when the frame
// does not come within the open timeout.
func (h *AttachHandler) receiveFirst(conn Conn) ([]byte, error) {
	d := h.OpenTimeout
	if d <= 0 {
		d = DefaultOpenTimeout
	}
	t := time.AfterFunc(d, func() { _ = conn.Close() })
	defer t.Stop()
	return conn.Receive()
}

// input copies the frames of the page to the session until the page
// closes the stream, sends a bad frame, or the session ends.
func input(conn Conn, s *client.Session) error {
	for {
		b, err := conn.Receive()
		if err != nil {
			return errPageClosed
		}
		f, err := DecodeClientFrame(b)
		if err != nil {
			return err
		}
		switch f.Type {
		case FrameStdin:
			if len(f.Data) > 0 {
				_, err = s.Write(f.Data)
			}
		case FrameResize:
			err = s.Resize(f.Cols, f.Rows)
		case FrameSignal:
			err = s.Signal(f.Signal)
		}
		if err != nil {
			return errSessionEnded
		}
	}
}

// fail sends a FrameError. Serve then closes the stream.
func (h *AttachHandler) fail(conn Conn, msg string) {
	_ = conn.Send(errorFrame(msg))
}

// track records an open stream of a session.
func (h *AttachHandler) track(id string, conn Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.conns[id]
	if m == nil {
		m = map[Conn]struct{}{}
		h.conns[id] = m
	}
	m[conn] = struct{}{}
}

// untrack forgets a stream.
func (h *AttachHandler) untrack(id string, conn Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if m := h.conns[id]; m != nil {
		delete(m, conn)
		if len(m) == 0 {
			delete(h.conns, id)
		}
	}
}

// closeExec closes the streams of a session that TerminalService.Close
// forgot.
func (h *AttachHandler) closeExec(id string) {
	h.mu.Lock()
	var conns []Conn
	for c := range h.conns[id] {
		conns = append(conns, c)
	}
	h.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

// frameWriter sends output to the page as frames of one type, in chunks
// of at most MaxOutputChunk bytes. Send blocks while the page is slow,
// and so the attach stops reading from the daemon: this is the back
// pressure of the stream.
type frameWriter struct {
	conn Conn
	typ  byte
}

func (w *frameWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		c := min(len(p), MaxOutputChunk)
		if err := w.conn.Send(encodeFrame(w.typ, p[:c])); err != nil {
			return n, err
		}
		n += c
		p = p[c:]
	}
	return n, nil
}
