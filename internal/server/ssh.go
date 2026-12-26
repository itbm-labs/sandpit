package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The SSH endpoint of a sandbox. The guest agent is the SSH server.
//
// getSandboxSSH (scope read) gives the SSH users and the public host key.
// connectSandboxSSH (scope run) opens one SSH connection: the handler asks
// the manager for a guest stream first, so that an error is a JSON answer
// (404, 409 for a sandbox that does not run, 503 for an old guest agent or
// for too many connections). Then it accepts the WebSocket and copies the
// bytes in both directions. Each binary message carries bytes of the SSH
// connection. A text message closes the WebSocket with the status 1003
// (unsupported data). The daemon does not read the SSH data: the SSH
// protocol encrypts it from end to end between the SSH client and the guest
// agent. The daemon never logs it.

// maxSSHMessage limits the size of one WebSocket message from the client.
// An SSH client sends packets of at most 256 KiB.
const maxSSHMessage = 1 << 20

// sshManager is the part of the sandbox manager that the SSH endpoints
// use. *sandbox.Manager implements it. A manager without it gives 501.
type sshManager interface {
	SSHEndpoint(ctx context.Context, key string) (sandbox.SSHEndpoint, error)
	DialSSH(ctx context.Context, key string) (net.Conn, error)
}

var _ sshManager = (*sandbox.Manager)(nil)

// sshManager returns the manager of the SSH endpoints, or writes an error.
func (s *server) sshManager(w http.ResponseWriter, r *http.Request) (sshManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	sm, ok := m.(sshManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
			"this daemon has no SSH endpoint"))
		return nil, false
	}
	return sm, true
}

// GetSandboxSSH implements api.ServerInterface.
func (s *server) GetSandboxSSH(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.sshManager(w, r)
	if !ok {
		return
	}
	ep, err := m.SSHEndpoint(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiSSHEndpoint(ep))
}

// apiSSHEndpoint converts an SSH endpoint of the manager.
func apiSSHEndpoint(ep sandbox.SSHEndpoint) api.SSHEndpoint {
	users := slices.Clone(ep.Users)
	if users == nil {
		users = []string{}
	}
	out := api.SSHEndpoint{
		Sandbox:            ep.Sandbox,
		User:               ep.User,
		Users:              users,
		HostKey:            ep.HostKey,
		HostKeyFingerprint: ep.Fingerprint,
		Running:            ep.Running,
	}
	if ep.Workdir != "" {
		w := ep.Workdir
		out.Workdir = &w
	}
	return out
}

// ConnectSandboxSSH implements api.ServerInterface.
func (s *server) ConnectSandboxSSH(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.sshManager(w, r)
	if !ok {
		return
	}
	if !isWebSocketUpgrade(r) {
		s.writeError(w, r, invalid("an SSH connection needs a WebSocket upgrade request").
			withHint("Connect with a WebSocket client, for example the Go SDK (client.DialSSH)."))
		return
	}
	// Open the guest stream first, so that an error is a JSON answer and
	// not a WebSocket close.
	guest, err := m.DialSSH(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// The Origin check is done for all requests (refuseBrowsers): a request
	// with an Origin header never comes here.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		guest.Close()
		s.log.Debug("SSH: WebSocket upgrade failed", "sandbox", id, "error", err)
		return
	}
	defer s.keepOpen(r, ws)()
	res := bridgeSSH(r.Context(), ws, guest)
	s.log.Debug("SSH bridge ended", "sandbox", id, "result", res)
}

// Results of bridgeSSH.
const (
	sshGuestClosed  = "guest-closed"  // the guest stream ended
	sshClientClosed = "client-closed" // the client closed the WebSocket, or broke a rule
	sshStopped      = "stopped"       // ctx ended, for example at daemon stop
)

// bridgeSSH copies the bytes of one SSH connection between the WebSocket
// and the guest stream until one side ends. It closes both. Each binary
// message from the client goes to the guest as it is, and each read from
// the guest goes to the client as one binary message. A text message, or a
// message larger than maxSSHMessage, closes the WebSocket.
//
// A client that reads slowly slows the guest down: a write to the
// WebSocket waits for the client, and the bridge reads the next bytes from
// the guest only after it. The flow control of the guest stream bounds what
// waits in the daemon.
//
// The result is for the debug log. It holds no SSH data.
func bridgeSSH(ctx context.Context, ws *websocket.Conn, guest net.Conn) string {
	// The reads and writes use their own context: a cancelled context
	// makes the WebSocket library drop the connection with no close frame.
	ioCtx, ioCancel := context.WithCancel(context.WithoutCancel(ctx))
	defer ioCancel()
	client := websocket.NetConn(ioCtx, ws, websocket.MessageBinary)
	// NetConn turns the read limit off. Set the limit for each message
	// again.
	ws.SetReadLimit(maxSSHMessage)

	toGuest := make(chan error, 1)
	go func() {
		_, err := io.Copy(guest, client)
		toGuest <- err
	}()
	fromGuest := make(chan error, 1)
	go func() {
		_, err := io.Copy(client, guest)
		fromGuest <- err
	}()

	var res string
	select {
	case <-fromGuest:
		res = sshGuestClosed
		fromGuest <- nil
		guest.Close()
		_ = ws.Close(websocket.StatusNormalClosure, "")
	case err := <-toGuest:
		// For a text message or a message that is too large, the
		// WebSocket library already closed the WebSocket with its
		// status.
		res = sshClientClosed
		toGuest <- err
		guest.Close()
		_ = ws.Close(websocket.StatusNormalClosure, "")
	case <-ctx.Done():
		res = sshStopped
		guest.Close()
		_ = ws.Close(websocket.StatusGoingAway, "the daemon stops")
	}
	ioCancel()
	_ = ws.CloseNow()
	guest.Close()
	if err := <-toGuest; err != nil && !quietCopyErr(err) {
		res += "; client: " + copyErrText(err)
	}
	<-fromGuest
	return res
}

// quietCopyErr tells if err is a normal end of the copy from the client.
func quietCopyErr(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, context.Canceled) {
		return true
	}
	st := websocket.CloseStatus(err)
	return st == websocket.StatusNormalClosure || st == websocket.StatusGoingAway
}

// copyErrText describes an error of the copy from the client. It never
// holds SSH data: a WebSocket close gives its status only.
func copyErrText(err error) string {
	if st := websocket.CloseStatus(err); st != -1 {
		return "close status " + st.String()
	}
	return err.Error()
}
