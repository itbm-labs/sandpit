package bridge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Frame types of the attach stream. The first byte of each frame is the
// type, and the other bytes are the payload. The types are the frame types
// of the attach WebSocket of the daemon, plus FrameError.
//
// The page sends FrameStdin, FrameResize and FrameSignal. The app sends
// FrameStdout, FrameStderr, FrameExit and FrameError. Any other frame from
// the page closes the stream.
const (
	// FrameStdin carries input bytes for the command (page to app).
	FrameStdin = client.FrameStdin
	// FrameStdout carries output bytes (app to page).
	FrameStdout = client.FrameStdout
	// FrameStderr carries error output bytes (app to page). A TTY
	// session sends all output as FrameStdout.
	FrameStderr = client.FrameStderr
	// FrameResize carries {"cols": N, "rows": N} (page to app).
	FrameResize = client.FrameResize
	// FrameExit carries {"exit_code": N} when the command ends (app to
	// page). The app then closes the stream.
	FrameExit = client.FrameExit
	// FrameSignal carries {"signal": "SIGINT"} (page to app).
	FrameSignal = client.FrameSignal
	// FrameError carries a UTF-8 error text (app to page). The app then
	// closes the stream. The text is cleaned, but it can contain text of
	// the daemon: show it only as escaped text.
	FrameError byte = 9
)

// Limits of the attach stream.
const (
	// MaxStdin is the largest input payload of one FrameStdin, in bytes.
	MaxStdin = 64 << 10
	// MaxOutputChunk is the largest payload of one FrameStdout or
	// FrameStderr. The app cuts longer output into chunks.
	MaxOutputChunk = 64 << 10
	// MaxOpenFrame is the largest first frame, in bytes.
	MaxOpenFrame = 4 << 10
	// maxControlFrame is the largest payload of a resize or signal frame.
	maxControlFrame = 256
	// MaxTerminalSize is the largest number of columns or rows.
	MaxTerminalSize = services.MaxTerminalSize
	// maxExecID is the longest exec ID in the first frame.
	maxExecID = 256
	// maxErrorText is the longest text of a FrameError, in bytes.
	maxErrorText = 2000
)

// Signals are the signals that the page can send to a command.
var Signals = []string{"SIGINT", "SIGTERM", "SIGHUP"}

// OpenRequest is the first frame of an attach stream: a JSON object that
// names the terminal session. The session must come from
// TerminalService.Open in this app run. Cols and Rows are the size of the
// terminal, from 1 to MaxTerminalSize; both 0 keeps the current size.
type OpenRequest struct {
	ExecID string `json:"exec_id"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
}

// ClientFrame is a decoded frame from the page.
type ClientFrame struct {
	// Type is FrameStdin, FrameResize or FrameSignal.
	Type byte
	// Data is the input of a FrameStdin.
	Data []byte
	// Cols and Rows are the size of a FrameResize.
	Cols, Rows int
	// Signal is the signal of a FrameSignal.
	Signal string
}

// decodeStrict decodes one JSON object into v. It refuses unknown fields
// and data after the object.
func decodeStrict(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("data after the JSON object")
	}
	return nil
}

// validExecID tells if id has the form of an exec ID of the daemon: 1 to
// 256 bytes of letters, digits, '.', '_', ':' and '-'.
func validExecID(id string) bool {
	if id == "" || len(id) > maxExecID {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == ':' || c == '-') {
			return false
		}
	}
	return true
}

// validSize tells if cols and rows are a terminal size.
func validSize(cols, rows int) bool {
	return cols >= 1 && cols <= MaxTerminalSize && rows >= 1 && rows <= MaxTerminalSize
}

// ParseOpen reads the first frame of an attach stream. The frame is a
// JSON object with the fields exec_id, cols and rows, and no other field.
// It is at most MaxOpenFrame bytes.
func ParseOpen(b []byte) (OpenRequest, error) {
	if len(b) > MaxOpenFrame {
		return OpenRequest{}, errors.New("the first frame is too large")
	}
	var req OpenRequest
	if err := decodeStrict(b, &req); err != nil {
		return OpenRequest{}, errors.New("the first frame is not a valid JSON object")
	}
	if !validExecID(req.ExecID) {
		return OpenRequest{}, errors.New("the exec ID of the first frame is not valid")
	}
	if !(req.Cols == 0 && req.Rows == 0) && !validSize(req.Cols, req.Rows) {
		return OpenRequest{}, fmt.Errorf("the terminal size must be from 1 to %d columns and rows", MaxTerminalSize)
	}
	return req, nil
}

// DecodeClientFrame reads a frame from the page. It accepts only these
// frames:
//
//   - FrameStdin with at most MaxStdin bytes of input;
//   - FrameResize with {"cols": N, "rows": N}, each from 1 to
//     MaxTerminalSize;
//   - FrameSignal with {"signal": S}, where S is SIGINT, SIGTERM or
//     SIGHUP.
//
// Data of a FrameStdin shares memory with b.
func DecodeClientFrame(b []byte) (ClientFrame, error) {
	if len(b) == 0 {
		return ClientFrame{}, errors.New("the frame is empty")
	}
	f := ClientFrame{Type: b[0]}
	payload := b[1:]
	switch f.Type {
	case FrameStdin:
		if len(payload) > MaxStdin {
			return ClientFrame{}, fmt.Errorf("the input frame is larger than %d bytes", MaxStdin)
		}
		f.Data = payload
	case FrameResize:
		var v struct {
			Cols *int `json:"cols"`
			Rows *int `json:"rows"`
		}
		if len(payload) > maxControlFrame || decodeStrict(payload, &v) != nil || v.Cols == nil || v.Rows == nil {
			return ClientFrame{}, errors.New("the resize frame is not valid")
		}
		if !validSize(*v.Cols, *v.Rows) {
			return ClientFrame{}, fmt.Errorf("the terminal size must be from 1 to %d columns and rows", MaxTerminalSize)
		}
		f.Cols, f.Rows = *v.Cols, *v.Rows
	case FrameSignal:
		var v struct {
			Signal string `json:"signal"`
		}
		if len(payload) > maxControlFrame || decodeStrict(payload, &v) != nil {
			return ClientFrame{}, errors.New("the signal frame is not valid")
		}
		if !slices.Contains(Signals, v.Signal) {
			return ClientFrame{}, errors.New("the signal must be SIGINT, SIGTERM or SIGHUP")
		}
		f.Signal = v.Signal
	default:
		return ClientFrame{}, fmt.Errorf("the frame type %d is not allowed", f.Type)
	}
	return f, nil
}

// encodeFrame returns a new frame with the type and a copy of payload.
func encodeFrame(typ byte, payload []byte) []byte {
	b := make([]byte, 1+len(payload))
	b[0] = typ
	copy(b[1:], payload)
	return b
}

// exitFrame returns the FrameExit of an exit code.
func exitFrame(code int) []byte {
	b, _ := json.Marshal(struct {
		ExitCode int `json:"exit_code"`
	}{code})
	return encodeFrame(FrameExit, b)
}

// errorFrame returns the FrameError of a message. The message is cleaned
// and cut to maxErrorText bytes.
func errorFrame(msg string) []byte {
	return encodeFrame(FrameError, []byte(security.CleanText(msg, maxErrorText)))
}
