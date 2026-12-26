package server

import (
	"context"
	"net"
	"net/http"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The display of a sandbox. The guest agent runs the VNC server.
//
// getSandboxDisplay (scope read) gives the screen size, the state of the
// VNC server and the number of open viewers. connectSandboxDisplay (scope
// run) opens one viewer connection: the handler asks the manager for a
// guest stream first, so that an error is a JSON answer (404, 409 for a
// sandbox with no display or that does not run, 429 for too many viewers,
// 403 for an organisation policy that does not allow the display, 503 for
// a VNC server that is not ready). Then it accepts the WebSocket and copies
// the bytes in both directions with bridgeSSH, the bridge of the SSH
// endpoint. Each binary message carries bytes of the RFB connection. A text
// message, or a message larger than maxSSHMessage (1 MiB), closes the
// WebSocket. A VNC viewer sends small messages: input events, update
// requests and cut text. The daemon does not read the RFB data and never
// logs it.

// displayManager is the part of the sandbox manager that the display
// endpoints use. *sandbox.Manager implements it. A manager without it
// gives 501.
type displayManager interface {
	DisplayStatus(ctx context.Context, key string) (sandbox.DisplayStatus, error)
	DialDisplay(ctx context.Context, key, client string) (net.Conn, error)
}

var _ displayManager = (*sandbox.Manager)(nil)

// displayManager returns the manager of the display endpoints, or writes
// an error.
func (s *server) displayManager(w http.ResponseWriter, r *http.Request) (displayManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	dm, ok := m.(displayManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
			"this daemon has no display endpoint"))
		return nil, false
	}
	return dm, true
}

// GetSandboxDisplay implements api.ServerInterface.
func (s *server) GetSandboxDisplay(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.displayManager(w, r)
	if !ok {
		return
	}
	st, err := m.DisplayStatus(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiSandboxDisplay(st))
}

// apiSandboxDisplay converts the display of the manager.
func apiSandboxDisplay(st sandbox.DisplayStatus) api.SandboxDisplay {
	out := api.SandboxDisplay{
		Sandbox: st.Sandbox,
		Enabled: st.Enabled(),
		State:   api.SandboxDisplayState(st.State),
		Viewers: max(st.Viewers, 0),
		Server:  ptrIf(st.Server),
		Error:   ptrIf(st.Error),
	}
	if !out.State.Valid() {
		out.State = api.SandboxDisplayStateFailed
	}
	if st.Enabled() {
		out.Width, out.Height = ptr(st.Size.Width), ptr(st.Size.Height)
	}
	if st.Restarts > 0 {
		out.Restarts = ptr(st.Restarts)
	}
	return out
}

// displayClient names the API client of r for the display events: the
// token name, the certificate subject or the transport. None of them is a
// secret.
func displayClient(r *http.Request) string {
	p := callerOf(r)
	switch {
	case p.token && p.tokenName != "":
		return "token " + p.tokenName
	case p.certSubject != "":
		return "certificate " + p.certSubject
	}
	return p.transport
}

// ConnectSandboxDisplay implements api.ServerInterface.
func (s *server) ConnectSandboxDisplay(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.displayManager(w, r)
	if !ok {
		return
	}
	if !isWebSocketUpgrade(r) {
		s.writeError(w, r, invalid("a display connection needs a WebSocket upgrade request").
			withHint("Connect with a WebSocket client, for example the Go SDK (client.DialDisplay), or run: sandpit display "+id))
		return
	}
	// Open the guest stream first, so that an error is a JSON answer and
	// not a WebSocket close.
	guest, err := m.DialDisplay(r.Context(), id, displayClient(r))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// The Origin check is done for all requests (refuseBrowsers): a request
	// with an Origin header never comes here.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		guest.Close()
		s.log.Debug("display: WebSocket upgrade failed", "sandbox", id, "error", err)
		return
	}
	defer s.keepOpen(r, ws)()
	res := bridgeSSH(r.Context(), ws, guest)
	s.log.Debug("display bridge ended", "sandbox", id, "result", res)
}
