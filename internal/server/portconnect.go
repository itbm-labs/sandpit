package server

import (
	"context"
	"net/http"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/wsstream"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Connections to a TCP port of a sandbox over the API (connectSandboxPort,
// scope run). The handler opens the guest stream first, so that an error is a
// JSON answer. Then it accepts the WebSocket and copies the bytes in both
// directions, with a half close in each one (see package wsstream). The
// daemon does not log the data.

// portManager is the part of the sandbox manager that connectSandboxPort
// uses. *sandbox.Manager implements it. A manager without it gives 501.
type portManager interface {
	CheckPortConnect(ctx context.Context, key string) error
	DialPort(ctx context.Context, key string, port uint16) (portfwd.GuestConn, error)
}

var _ portManager = (*sandbox.Manager)(nil)

// ConnectSandboxPort implements api.ServerInterface.
func (s *server) ConnectSandboxPort(w http.ResponseWriter, r *http.Request, id api.SandboxID, port int) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	pm, ok := m.(portManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
			"this daemon cannot connect to a port of a sandbox"))
		return
	}
	if port < 1 || port > 65535 {
		s.writeError(w, r, invalid("the port must be from 1 to 65535, not %d", port))
		return
	}
	if !isWebSocketUpgrade(r) {
		// A client uses such a request to check the sandbox before the
		// first connection.
		if err := pm.CheckPortConnect(r.Context(), id); err != nil {
			s.writeError(w, r, err)
			return
		}
		s.writeError(w, r, invalid("a connection to a port needs a WebSocket upgrade request").
			withHint("Connect with a WebSocket client, for example the Go SDK (client.DialPort), or run: sandpit port forward NAME PORT"))
		return
	}
	guest, err := pm.DialPort(r.Context(), id, uint16(port))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// The Origin check is done for all requests (refuseBrowsers): a request
	// with an Origin header never comes here.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		_ = guest.Close()
		s.log.Debug("port connection: WebSocket upgrade failed", "sandbox", id, "error", err)
		return
	}
	defer s.keepOpen(r, ws)()
	res := wsstream.Bridge(r.Context(), ws, guest)
	s.log.Debug("port connection ended", "sandbox", id, "port", port, "result", res)
}
