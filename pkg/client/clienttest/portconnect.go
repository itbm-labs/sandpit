package clienttest

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/wsstream"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// PortStream is a connection to a port of a sandbox, for example a
// *net.TCPConn.
type PortStream interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// ConnectSandboxPort implements api.ServerInterface. The fake has no guest
// agent: PortDial of the test connects to a server of the test. An error of
// PortDial gives 409 with the reason port_closed, as a port with no server
// does. With NoPortConnect, the fake is a daemon that does not know the call.
func (s *Server) ConnectSandboxPort(w http.ResponseWriter, r *http.Request, id api.SandboxID, port int) {
	s.mu.Lock()
	sb, old, dial := s.find(id), s.NoPortConnect, s.PortDial
	name, running := "", false
	if sb != nil {
		name, running = sb.Name, sb.State == api.SandboxStateRunning
	}
	s.mu.Unlock()
	switch {
	case old:
		writeError(w, http.StatusNotFound, "not_found", "no API endpoint "+r.Method+" "+r.URL.Path, "")
		return
	case sb == nil:
		notFound(w, "sandbox", id)
		return
	case !running:
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s is not running", name), "sandpit start "+name)
		return
	case !wsUpgrade(r):
		writeError(w, http.StatusBadRequest, "invalid_argument", "a connection to a port needs a WebSocket upgrade request", "")
		return
	}
	var c PortStream
	err := fmt.Errorf("no PortDial")
	if dial != nil {
		c, err = dial(name, port)
	}
	if err != nil {
		reason, hint := "port_closed", "Start the server in the sandbox."
		writeAPIError(w, &api.Error{Code: "conflict", Reason: &reason, Hint: &hint,
			Message: fmt.Sprintf("no server listens on port %d in sandbox %s", port, name)})
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		_ = c.Close()
		return
	}
	wsstream.Bridge(context.WithoutCancel(r.Context()), ws, c)
}
