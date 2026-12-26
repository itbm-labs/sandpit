package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Limits of the attach bridge.
const (
	// maxSignalName is the longest signal name in a signal frame.
	maxSignalName = 32
)

// isWebSocketUpgrade tells if r asks for a WebSocket.
func isWebSocketUpgrade(r *http.Request) bool {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), "upgrade") {
				return true
			}
		}
	}
	return false
}

func (s *server) AttachExec(w http.ResponseWriter, r *http.Request, id string) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	if !isWebSocketUpgrade(r) {
		s.writeError(w, r, invalid("attach needs a WebSocket upgrade request").
			withHint("Connect with a WebSocket client, for example the Go SDK (client.Attach)."))
		return
	}
	// Find the session first, so that an error is a JSON answer and not a
	// WebSocket close.
	if _, err := m.GetExec(r.Context(), id); err != nil {
		s.writeError(w, r, err)
		return
	}
	guest, err := m.Attach(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// The Origin check is done for all requests (refuseBrowsers): a request
	// with an Origin header never comes here.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		guest.Close()
		s.log.Debug("attach: WebSocket upgrade failed", "exec", id, "error", err)
		return
	}
	ws.SetReadLimit(guestproto.MaxFrame)
	defer s.keepOpen(r, ws)()
	res := bridgeAttach(r.Context(), ws, guest, s.log.With("exec", id))
	s.log.Debug("attach ended", "exec", id, "result", res)
}

// Results of bridgeAttach.
const (
	attachExited   = "exited"   // the command exited, and the client got the exit frame
	attachDetached = "detached" // the client went away; the session keeps running
	attachLost     = "lost"     // the guest stream ended with no exit frame
	attachStopped  = "stopped"  // ctx ended, for example at daemon stop
)

// bridgeAttach copies frames between the attach WebSocket and the guest
// attach stream until one side ends. It closes both. Each WebSocket binary
// message is one frame: the type byte, then the payload. The guest stream
// carries the same frames as guestproto typed frames.
//
// Client to guest: stdin, resize, close-stdin and signal frames. The bridge
// checks the JSON of resize and signal frames, and drops other types.
// Guest to client: stdout, stderr and exit frames. After the exit frame, the
// bridge closes the WebSocket normally. When the client goes away, the
// bridge closes the guest stream, which is a detach for the guest.
//
// A client that reads slowly, for example a pager, slows the output down:
// a write to the WebSocket waits for the client with no time limit, and the
// bridge reads the next frame from the guest only after it. The flow
// control of the guest stream bounds what waits in the daemon. A command
// with no terminal then waits for the client, as with a pipe. A client of
// a terminal misses old output. The guest agent disconnects an extra
// client, or a client of a detached command, that is too slow, and then
// the bridge closes the WebSocket with no exit frame.
func bridgeAttach(ctx context.Context, ws *websocket.Conn, guest net.Conn, log *slog.Logger) string {
	// The reads and writes use their own context: a cancelled context
	// makes the WebSocket library drop the connection with no close frame.
	ioCtx, ioCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer ioCancel()

	type outResult struct {
		exited bool
		err    error
	}
	outDone := make(chan outResult, 1)
	go func() {
		exited, err := guestToClient(ioCtx, ws, guest)
		outDone <- outResult{exited: exited, err: err}
	}()
	inDone := make(chan error, 1)
	go func() {
		inDone <- clientToGuest(ioCtx, ws, guest)
	}()

	var res string
	select {
	case o := <-outDone:
		guest.Close()
		if o.exited {
			res = attachExited
			_ = ws.Close(websocket.StatusNormalClosure, "")
		} else {
			res = attachLost
			if o.err != nil && !errors.Is(o.err, io.EOF) && !errors.Is(o.err, net.ErrClosed) {
				log.Debug("attach: guest stream error", "error", o.err)
			}
			_ = ws.Close(websocket.StatusInternalError, "the command session stream ended")
		}
	case err := <-inDone:
		res = attachDetached
		if err != nil && websocket.CloseStatus(err) == -1 && !errors.Is(err, io.EOF) {
			log.Debug("attach: client stream error", "error", err)
		}
		guest.Close()
		_ = ws.Close(websocket.StatusNormalClosure, "")
	case <-ctx.Done():
		res = attachStopped
		guest.Close()
		_ = ws.Close(websocket.StatusGoingAway, "the daemon stops")
	}
	ioCancel()
	_ = ws.CloseNow()
	guest.Close()
	<-outDone
	<-inDone
	return res
}

// guestToClient copies output frames from the guest to the client. It
// returns exited true after it sent the exit frame.
func guestToClient(ctx context.Context, ws *websocket.Conn, guest net.Conn) (exited bool, err error) {
	for {
		typ, data, err := guestproto.ReadTyped(guest)
		if err != nil {
			return false, err
		}
		switch typ {
		case guestproto.FrameStdout, guestproto.FrameStderr:
			if len(data) == 0 {
				continue
			}
			if err := wsWrite(ctx, ws, typ, data); err != nil {
				return false, err
			}
		case guestproto.FrameExit:
			b, err := parseExit(data)
			if err != nil {
				return false, err
			}
			if err := wsWrite(ctx, ws, guestproto.FrameExit, b); err != nil {
				return false, err
			}
			return true, nil
		default:
			// Other frame types do not go from the guest to the client.
		}
	}
}

// parseExit checks the exit frame of the guest, which is untrusted, and
// returns the payload for the client.
func parseExit(data []byte) ([]byte, error) {
	var ex struct {
		ExitCode *int `json:"exit_code"`
	}
	if err := json.Unmarshal(data, &ex); err != nil || ex.ExitCode == nil {
		return nil, errors.New("bad exit frame from the guest")
	}
	return json.Marshal(guestproto.Exit{ExitCode: *ex.ExitCode})
}

// wsWrite writes one frame to the client. It waits as long as the client
// does not read: it ends only when the frame is written, when the client
// goes away, or when ctx ends.
func wsWrite(ctx context.Context, ws *websocket.Conn, typ byte, data []byte) error {
	msg := make([]byte, 1+len(data))
	msg[0] = typ
	copy(msg[1:], data)
	return ws.Write(ctx, websocket.MessageBinary, msg)
}

// clientToGuest copies input frames from the client to the guest until the
// client goes away.
func clientToGuest(ctx context.Context, ws *websocket.Conn, guest net.Conn) error {
	for {
		mt, msg, err := ws.Read(ctx)
		if err != nil {
			return err
		}
		if mt != websocket.MessageBinary || len(msg) == 0 {
			continue
		}
		typ, payload, ok := checkClientFrame(msg[0], msg[1:])
		if !ok {
			continue
		}
		if t, ok := guest.(typedConn); ok && typ == guestproto.FrameStdin {
			t.Typed(payload)
		}
		if err := guestproto.WriteTyped(guest, typ, payload); err != nil {
			return err
		}
		if r, ok := guest.(terminalConn); ok && typ == guestproto.FrameResize {
			var rz guestproto.Resize
			if json.Unmarshal(payload, &rz) == nil {
				r.Resized(rz.Cols, rz.Rows)
			}
		}
	}
}

// typedConn is a connection of the sandbox manager that wants to know when
// the user types, for the notifications about the agent.
type typedConn interface {
	Typed(p []byte)
}

// terminalConn is a connection of the sandbox manager that wants to know the
// size of the terminal of the client, for the log of the agent session.
type terminalConn interface {
	Resized(cols, rows int)
}

// checkClientFrame checks a frame from the client and returns the frame for
// the guest. ok is false for a frame to drop.
func checkClientFrame(typ byte, payload []byte) (byte, []byte, bool) {
	switch typ {
	case guestproto.FrameStdin:
		if len(payload) == 0 {
			return 0, nil, false
		}
		return typ, payload, true
	case guestproto.FrameCloseStdin:
		return typ, nil, true
	case guestproto.FrameResize:
		var rz struct {
			Cols *int `json:"cols"`
			Rows *int `json:"rows"`
		}
		if json.Unmarshal(payload, &rz) != nil || rz.Cols == nil || rz.Rows == nil ||
			*rz.Cols <= 0 || *rz.Rows <= 0 || *rz.Cols >= maxTermSize || *rz.Rows >= maxTermSize {
			return 0, nil, false
		}
		b, _ := json.Marshal(guestproto.Resize{Cols: *rz.Cols, Rows: *rz.Rows})
		return typ, b, true
	case guestproto.FrameSignal:
		var sg guestproto.Signal
		if json.Unmarshal(payload, &sg) != nil {
			return 0, nil, false
		}
		sg.Signal = strings.ToUpper(strings.TrimSpace(sg.Signal))
		if !validSignalName(sg.Signal) {
			return 0, nil, false
		}
		b, _ := json.Marshal(guestproto.Signal{Signal: sg.Signal})
		return typ, b, true
	}
	// Stdout, stderr and exit frames do not go from the client to the
	// guest. Unknown types are for later versions.
	return 0, nil, false
}

// validSignalName tells if s looks like a signal name ("SIGINT", "INT",
// "SIGRTMIN+1") or number ("9").
func validSignalName(s string) bool {
	if s == "" || len(s) > maxSignalName {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '+' && c != '-' {
			return false
		}
	}
	return true
}
