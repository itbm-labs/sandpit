package clienttest

import (
	"context"
	"fmt"
	"image/color"
	"net"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"time"
	"weak"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/display/displaytest"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The display of a sandbox. The fake has no guest agent: a display handler
// of the test serves each connection.
//
//   - A create request with display stores the size in the sandbox. A size
//     out of the limits of the daemon gives 400.
//   - GET /v1/sandboxes/{id}/display: an unknown sandbox gives 404. A
//     running sandbox with a display has the state ready, each other
//     sandbox the state off. viewers counts the open connections.
//   - GET /v1/sandboxes/{id}/display/connect: a request with no WebSocket
//     upgrade gives 400, an unknown sandbox 404, a sandbox with no display
//     409 with the reason display_off, and a sandbox that does not run
//     409, as in the daemon. With SetFailDisplay, the answer is that error
//     (the HTTP status comes from the code). A sandbox with 4 open viewers
//     gives 429. Otherwise the fake accepts the WebSocket and runs the
//     display handler (SetDisplayHandler) with the name of the sandbox and
//     a net.Conn that carries the binary messages. The default handler is
//     a displaytest.Server with the screen size of the sandbox and the
//     colour DisplayColour. The fake closes the connection when the
//     handler returns. DisplayDials records the name of the sandbox of each
//     connection that the fake accepted. The fake sends display.connected
//     and display.disconnected events, as the daemon does.

// DisplayColour is the screen colour of the default display handler.
var DisplayColour = color.RGBA{R: 0x20, G: 0x60, B: 0xa0, A: 0xff}

// displayData is the display data of one fake daemon. Use it only with
// s.mu held.
type displayData struct {
	handler func(sandbox string, c net.Conn)
	fail    *api.Error
	dials   []string
	// open counts the open connections by sandbox ID.
	open map[string]int
}

// displayTable holds the display data of each fake daemon, as sshTable
// does. Lock order: s.mu, then displayTable.mu.
var displayTable = struct {
	mu   sync.Mutex
	data map[weak.Pointer[Server]]*displayData
}{data: map[weak.Pointer[Server]]*displayData{}}

// displayOf returns the display data of s. The caller holds s.mu.
func (s *Server) displayOf() *displayData {
	key := weak.Make(s)
	displayTable.mu.Lock()
	defer displayTable.mu.Unlock()
	d, ok := displayTable.data[key]
	if !ok {
		d = &displayData{open: map[string]int{}}
		displayTable.data[key] = d
		runtime.AddCleanup(s, func(k weak.Pointer[Server]) {
			displayTable.mu.Lock()
			delete(displayTable.data, k)
			displayTable.mu.Unlock()
		}, key)
	}
	return d
}

// SetDisplayHandler sets the function that serves the display
// connections that start after the call. It gets the name of the sandbox
// and the connection. The fake closes the connection when the function
// returns. nil sets the default again. Do not call it under Lock.
func (s *Server) SetDisplayHandler(h func(sandbox string, c net.Conn)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.displayOf().handler = h
}

// SetFailDisplay makes the display connections that start after the call
// fail with e, for a running sandbox with a display. The HTTP status comes
// from the code, as in the daemon: for example unavailable gives 503, as
// for a VNC server that is not ready. nil turns it off. Do not call it
// under Lock.
func (s *Server) SetFailDisplay(e *api.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e != nil {
		c := *e
		e = &c
	}
	s.displayOf().fail = e
}

// DisplayDials returns the sandbox names of the display connections that
// the fake accepted, in order. Do not call it under Lock.
func (s *Server) DisplayDials() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.displayOf().dials)
}

// createDisplayOptions stores the display of a create request in sb. The
// caller holds s.mu.
func (s *Server) createDisplayOptions(req *api.SandboxCreate, sb *api.Sandbox) *api.Error {
	d := req.Display
	if d == nil {
		return nil
	}
	size := display.Size{Width: d.Width, Height: d.Height}
	if err := size.Validate(); err != nil {
		hint := fmt.Sprintf("Give a size from %dx%d to %dx%d, for example %s.",
			display.MinWidth, display.MinHeight, display.MaxWidth, display.MaxHeight, display.Default())
		return &api.Error{Code: "invalid_argument", Message: "the display size is not valid: " + err.Error(), Hint: &hint}
	}
	sb.Display = &api.DisplaySize{Width: d.Width, Height: d.Height}
	return nil
}

// GetSandboxDisplay implements api.ServerInterface.
func (s *Server) GetSandboxDisplay(w http.ResponseWriter, _ *http.Request, id api.SandboxID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	out := api.SandboxDisplay{Sandbox: sb.Name, State: api.SandboxDisplayStateOff}
	if d := sb.Display; d != nil {
		out.Enabled = true
		out.Width, out.Height = ptr(d.Width), ptr(d.Height)
		if sb.State == api.SandboxStateRunning {
			out.State = api.SandboxDisplayStateReady
			out.Server = ptr("Xvnc")
			out.Viewers = s.displayOf().open[sb.Id]
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ConnectSandboxDisplay implements api.ServerInterface.
func (s *Server) ConnectSandboxDisplay(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	if !wsUpgrade(r) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "a display connection needs a WebSocket upgrade request",
			"Connect with a WebSocket client, for example the Go SDK (client.DialDisplay), or run: sandpit display "+id)
		return
	}
	s.mu.Lock()
	sb := s.find(id)
	if sb == nil {
		s.mu.Unlock()
		notFound(w, "sandbox", id)
		return
	}
	d := s.displayOf()
	name, sbID := sb.Name, sb.Id
	switch {
	case sb.Display == nil:
		s.mu.Unlock()
		hint := "The display is fixed at create. Make a new sandbox with a display: sandpit run --display"
		reason := "display_off"
		writeAPIError(w, &api.Error{Code: "conflict", Message: fmt.Sprintf("sandbox %s has no display", name), Hint: &hint, Reason: &reason})
		return
	case sb.State != api.SandboxStateRunning:
		s.mu.Unlock()
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s is not running", name), "sandpit start "+name)
		return
	case d.fail != nil:
		e := *d.fail
		s.mu.Unlock()
		writeAPIError(w, &e)
		return
	case d.open[sbID] >= display.MaxViewers:
		s.mu.Unlock()
		writeError(w, http.StatusTooManyRequests, "too_many_requests",
			fmt.Sprintf("sandbox %s has %d open display viewers, the limit", name, display.MaxViewers),
			"Close a viewer of the sandbox, and try again.")
		return
	}
	d.open[sbID]++
	d.dials = append(d.dials, name)
	h := d.handler
	if h == nil {
		srv := &displaytest.Server{Width: sb.Display.Width, Height: sb.Display.Height, Colour: DisplayColour}
		h = func(_ string, c net.Conn) { _ = srv.Serve(c) }
	}
	viewer := s.nextID("viewer-")
	client := "local"
	s.publish("display.connected", name, map[string]any{"sandbox": sbID, "viewer": viewer, "client": client, "viewers": d.open[sbID]})
	s.mu.Unlock()

	started := time.Now()
	var in, out int64
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if d.open[sbID]--; d.open[sbID] <= 0 {
			delete(d.open, sbID)
		}
		s.publish("display.disconnected", name, map[string]any{
			"sandbox": sbID, "viewer": viewer, "client": client, "viewers": d.open[sbID],
			"bytes_in": in, "bytes_out": out, "duration_ms": time.Since(started).Milliseconds(),
		})
	}()
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	nc := websocket.NetConn(context.WithoutCancel(r.Context()), ws, websocket.MessageBinary)
	// NetConn turns the read limit off. Set the limit of the daemon
	// again.
	ws.SetReadLimit(maxSSHMessage)
	c := &countConn{Conn: nc}
	h(name, c)
	_ = c.Close()
	in, out = c.in.Load(), c.out.Load()
}
