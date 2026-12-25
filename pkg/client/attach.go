package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"

	"github.com/coder/websocket"
)

// Frame types of the attach WebSocket. Each binary message is one frame:
// the first byte is the type, and the other bytes are the payload.
const (
	FrameStdin      byte = 0 // client to daemon: raw bytes
	FrameStdout     byte = 1 // daemon to client: raw bytes
	FrameStderr     byte = 2 // daemon to client: raw bytes
	FrameResize     byte = 3 // client to daemon: {"cols": 80, "rows": 24}
	FrameExit       byte = 4 // daemon to client: {"exit_code": 0}
	FrameCloseStdin byte = 5 // client to daemon: empty
	FrameSignal     byte = 6 // client to daemon: {"signal": "SIGINT"}
)

// DefaultDetachKeys is Ctrl-P Ctrl-Q, as in Docker.
var DefaultDetachKeys = []byte{0x10, 0x11}

// ErrDetached is returned by Session.Wait when the user typed the detach
// keys. The command session keeps running in the sandbox.
var ErrDetached = errors.New("detached from the session")

// ErrNoExitCode is returned by Session.Wait when the connection closed
// before the exit frame came.
var ErrNoExitCode = errors.New("the attach connection closed before the command exited")

// maxFrame is the largest frame that the client reads. A new attach gets
// the output buffer of the session (256 KiB) first.
const maxFrame = 16 << 20

// AttachOptions configure Attach.
type AttachOptions struct {
	// Stdin is sent as stdin frames. Nil sends no input.
	//
	// The session reads Stdin in its own goroutine until Stdin returns EOF
	// or an error. An io.Reader has no way to stop a Read, so one Read can
	// still wait after the attach ends: the bytes that it then reads are
	// dropped. Do not give one reader that stays open, such as os.Stdin, to
	// more than one attach. To use one reader for several attaches, leave
	// Stdin nil and copy from the reader to Session.Write in a goroutine of
	// your own, or give each attach its own reader and close it when Done
	// is closed.
	Stdin io.Reader
	// Stdout and Stderr receive the output. Nil discards it. For a TTY
	// session, all output is stdout.
	Stdout io.Writer
	Stderr io.Writer
	// DetachKeys is a key sequence in Stdin that ends the attach and leaves
	// the session running. Nil turns detach off. Use DefaultDetachKeys for
	// Ctrl-P Ctrl-Q.
	DetachKeys []byte
	// CloseStdin sends a close-stdin frame when Stdin reaches EOF.
	CloseStdin bool
	// Cols and Rows, when both are set, are sent as a resize frame first.
	Cols, Rows int
}

// Session is an attached command session.
type Session struct {
	conn   *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc

	writeMu sync.Mutex
	done    chan struct{}
	once    sync.Once
	code    int
	err     error
}

// Attach connects to a command session with the attach WebSocket and starts
// to copy stdin and output. Use Wait to get the exit code. Cancel ctx or
// call Close to end the attach; the session keeps running in the sandbox.
func (c *Client) Attach(ctx context.Context, execID string, opts AttachOptions) (*Session, error) {
	u := c.wsURL("/v1/execs/" + url.PathEscape(execID) + "/attach")
	hdr := http.Header{}
	if c.userAgent != "" {
		hdr.Set("User-Agent", c.userAgent)
	}
	conn, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.hc, HTTPHeader: hdr})
	if err != nil {
		if resp != nil && resp.StatusCode != http.StatusSwitchingProtocols {
			return nil, readError(resp)
		}
		return nil, c.transportErr(err)
	}
	conn.SetReadLimit(maxFrame)
	sctx, cancel := context.WithCancel(ctx)
	s := &Session{conn: conn, ctx: sctx, cancel: cancel, done: make(chan struct{})}
	if opts.Cols > 0 && opts.Rows > 0 {
		// An error means that the connection closed already, for example
		// because the daemon stops. The read loop tells it: Wait returns
		// ErrNoExitCode.
		_ = s.Resize(opts.Cols, opts.Rows)
	}
	go s.readLoop(opts.Stdout, opts.Stderr)
	if opts.Stdin != nil {
		go s.stdinLoop(opts.Stdin, opts.DetachKeys, opts.CloseStdin)
	}
	go func() {
		<-sctx.Done()
		s.finish(-1, ctx.Err())
	}()
	return s, nil
}

func (s *Session) send(typ byte, payload []byte) error {
	msg := make([]byte, 1+len(payload))
	msg[0] = typ
	copy(msg[1:], payload)
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(s.ctx, websocket.MessageBinary, msg)
}

// Resize sends the terminal size.
func (s *Session) Resize(cols, rows int) error {
	b, _ := json.Marshal(struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}{cols, rows})
	return s.send(FrameResize, b)
}

// Signal sends a signal, for example "SIGINT", to the command.
func (s *Session) Signal(name string) error {
	b, _ := json.Marshal(struct {
		Signal string `json:"signal"`
	}{name})
	return s.send(FrameSignal, b)
}

// Write sends stdin bytes.
func (s *Session) Write(p []byte) (int, error) {
	if err := s.send(FrameStdin, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// CloseStdin closes stdin of the command.
func (s *Session) CloseStdin() error { return s.send(FrameCloseStdin, nil) }

// Done is closed when the attach ends.
func (s *Session) Done() <-chan struct{} { return s.done }

// Wait waits until the attach ends. It returns the exit code of the
// command, ErrDetached after a detach, or another error.
func (s *Session) Wait() (int, error) {
	<-s.done
	return s.code, s.err
}

// Close ends the attach. The session keeps running in the sandbox.
func (s *Session) Close() error {
	s.finish(-1, ErrDetached)
	return nil
}

func (s *Session) finish(code int, err error) {
	s.once.Do(func() {
		s.code, s.err = code, err
		if errors.Is(err, ErrDetached) || err == nil {
			_ = s.conn.Close(websocket.StatusNormalClosure, "")
		} else {
			_ = s.conn.CloseNow()
		}
		s.cancel()
		close(s.done)
	})
}

func (s *Session) readLoop(stdout, stderr io.Writer) {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	for {
		typ, msg, err := s.conn.Read(s.ctx)
		if err != nil {
			if s.ctx.Err() != nil {
				s.finish(-1, s.ctx.Err())
				return
			}
			s.finish(-1, ErrNoExitCode)
			return
		}
		if typ != websocket.MessageBinary || len(msg) == 0 {
			continue
		}
		payload := msg[1:]
		switch msg[0] {
		case FrameStdout:
			if _, err := stdout.Write(payload); err != nil {
				s.finish(-1, fmt.Errorf("write output: %w", err))
				return
			}
		case FrameStderr:
			if _, err := stderr.Write(payload); err != nil {
				s.finish(-1, fmt.Errorf("write output: %w", err))
				return
			}
		case FrameExit:
			var ex struct {
				ExitCode *int `json:"exit_code"`
			}
			if err := json.Unmarshal(payload, &ex); err != nil || ex.ExitCode == nil {
				s.finish(-1, errors.New("bad exit frame from the daemon"))
				return
			}
			s.finish(*ex.ExitCode, nil)
			return
		default:
			// Unknown frame types are for later versions. Ignore them.
		}
	}
}

func (s *Session) stdinLoop(r io.Reader, keys []byte, closeOnEOF bool) {
	buf := make([]byte, 32<<10)
	d := detacher{keys: keys}
	for {
		n, err := r.Read(buf)
		if n > 0 {
			out, detach := d.feed(buf[:n])
			if len(out) > 0 {
				if werr := s.send(FrameStdin, out); werr != nil {
					return
				}
			}
			if detach {
				s.finish(-1, ErrDetached)
				return
			}
		}
		if err != nil {
			if rest := d.flush(); len(rest) > 0 {
				_ = s.send(FrameStdin, rest)
			}
			if closeOnEOF && errors.Is(err, io.EOF) {
				_ = s.CloseStdin()
			}
			return
		}
		select {
		case <-s.done:
			return
		default:
		}
	}
}

// detacher finds the detach key sequence in a byte stream. It holds back a
// partial match until the next bytes show if the sequence is complete.
type detacher struct {
	keys    []byte
	matched int
}

// feed returns the bytes to send, and true when the full sequence came. The
// sequence itself is never sent.
func (d *detacher) feed(p []byte) ([]byte, bool) {
	if len(d.keys) == 0 {
		return p, false
	}
	var out bytes.Buffer
	for _, b := range p {
		if b == d.keys[d.matched] {
			d.matched++
			if d.matched == len(d.keys) {
				return out.Bytes(), true
			}
			continue
		}
		if d.matched > 0 {
			out.Write(d.keys[:d.matched])
			d.matched = 0
			if b == d.keys[0] {
				d.matched = 1
				continue
			}
		}
		out.WriteByte(b)
	}
	return out.Bytes(), false
}

// flush returns the bytes of a partial match.
func (d *detacher) flush() []byte {
	if d.matched == 0 {
		return nil
	}
	b := append([]byte(nil), d.keys[:d.matched]...)
	d.matched = 0
	return b
}
