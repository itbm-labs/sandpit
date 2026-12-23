package clienttest

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The SSH endpoint of a sandbox. The fake has no guest agent: an SSH
// handler of the test serves each connection.
//
//   - GET /v1/sandboxes/{id}/ssh: an unknown sandbox gives 404. The answer
//     has the users "agent" and "root", the workdir of the sandbox, and
//     the public key of the host key of the fake (SSHHostKey). running is
//     true for a sandbox in the state running.
//   - GET /v1/sandboxes/{id}/ssh/connect: a request with no WebSocket
//     upgrade gives 400, an unknown sandbox 404, and a sandbox that does
//     not run 409, as in the daemon. With SetFailSSH, the answer is that
//     error (the HTTP status comes from the code). A sandbox with 32 open
//     SSH connections gives 503. Otherwise the fake accepts the WebSocket
//     and runs the SSH handler (SetSSHHandler) with the name of the
//     sandbox and a net.Conn that carries the binary messages. The
//     default handler sends each byte back. The fake closes the
//     connection when the handler returns. A text message closes the
//     WebSocket with the status 1003, as in the daemon. SSHDials records
//     the name of the sandbox of each connection that the fake accepted.
//     The fake sends an ssh.session event when a connection opens and
//     when it closes, with the byte counts, as the daemon does.

// maxSSHConns is the largest number of open SSH connections to one
// sandbox, as in the daemon.
const maxSSHConns = 32

// maxSSHMessage limits the size of one WebSocket message from the client,
// as in the daemon.
const maxSSHMessage = 1 << 20

// sshData is the SSH data of one fake daemon. Use it only with s.mu held.
type sshData struct {
	handler func(sandbox string, c net.Conn)
	hostKey ssh.Signer
	fail    *api.Error
	dials   []string
	// open counts the open connections by sandbox ID.
	open map[string]int
}

// sshTable holds the SSH data of each fake daemon. The Server type has no
// field for it, so the data is in this table. A cleanup removes the data
// of a Server that is not reachable. Lock order: s.mu, then sshTable.mu.
var sshTable = struct {
	mu   sync.Mutex
	data map[weak.Pointer[Server]]*sshData
}{data: map[weak.Pointer[Server]]*sshData{}}

// sshOf returns the SSH data of s. The caller holds s.mu.
func (s *Server) sshOf() *sshData {
	key := weak.Make(s)
	sshTable.mu.Lock()
	defer sshTable.mu.Unlock()
	d, ok := sshTable.data[key]
	if !ok {
		d = &sshData{open: map[string]int{}}
		sshTable.data[key] = d
		runtime.AddCleanup(s, func(k weak.Pointer[Server]) {
			sshTable.mu.Lock()
			delete(sshTable.data, k)
			sshTable.mu.Unlock()
		}, key)
	}
	return d
}

// defaultSSHHostKey is the host key of the fake when the test sets no
// other key. It is the same key in each run, made from a fixed seed. It is
// a test key: never use it for a real SSH server.
var defaultSSHHostKey = func() ssh.Signer {
	seed := sha256.Sum256([]byte("sandpit clienttest SSH host key"))
	k, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(seed[:]))
	if err != nil {
		panic("clienttest: SSH host key: " + err.Error())
	}
	return k
}()

// SSHHostKey returns the host key of the fake, so that an SSH handler can
// serve SSH with the key that GET /v1/sandboxes/{id}/ssh shows. Do not
// call it under Lock.
func (s *Server) SSHHostKey() ssh.Signer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sshHostKeyLocked()
}

// sshHostKeyLocked returns the host key of the fake. The caller holds
// s.mu.
func (s *Server) sshHostKeyLocked() ssh.Signer {
	if k := s.sshOf().hostKey; k != nil {
		return k
	}
	return defaultSSHHostKey
}

// SetSSHHostKey sets the host key of the fake. nil sets the default test
// key again. Do not call it under Lock.
func (s *Server) SetSSHHostKey(k ssh.Signer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sshOf().hostKey = k
}

// SetSSHHandler sets the function that serves the SSH connections that
// start after the call. It gets the name of the sandbox and the
// connection. The fake closes the connection when the function returns.
// nil sets the default again, which sends each byte back. Do not call it
// under Lock.
func (s *Server) SetSSHHandler(h func(sandbox string, c net.Conn)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sshOf().handler = h
}

// SetFailSSH makes the SSH connections that start after the call fail
// with e, for a sandbox that exists. The HTTP status comes from the code,
// as in the daemon: for example unavailable gives 503, as for an old guest
// agent. nil turns it off. Do not call it under Lock.
func (s *Server) SetFailSSH(e *api.Error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e != nil {
		c := *e
		e = &c
	}
	s.sshOf().fail = e
}

// SSHDials returns the sandbox names of the SSH connections that the fake
// accepted, in order. Do not call it under Lock.
func (s *Server) SSHDials() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sshOf().dials)
}

// echoSSH is the default SSH handler: it sends each byte back.
func echoSSH(_ string, c net.Conn) { _, _ = io.Copy(c, c) }

// GetSandboxSSH implements api.ServerInterface.
func (s *Server) GetSandboxSSH(w http.ResponseWriter, _ *http.Request, id api.SandboxID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	pub := s.sshHostKeyLocked().PublicKey()
	ep := api.SSHEndpoint{
		Sandbox:            sb.Name,
		User:               "agent",
		Users:              []string{"agent", "root"},
		HostKey:            string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(pub))),
		HostKeyFingerprint: ssh.FingerprintSHA256(pub),
		Running:            sb.State == api.SandboxStateRunning,
	}
	if sb.Workdir != nil && *sb.Workdir != "" {
		ep.Workdir = ptr(*sb.Workdir)
	}
	writeJSON(w, http.StatusOK, ep)
}

// wsUpgrade tells if r asks for a WebSocket.
func wsUpgrade(r *http.Request) bool {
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

// ConnectSandboxSSH implements api.ServerInterface.
func (s *Server) ConnectSandboxSSH(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	if !wsUpgrade(r) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "an SSH connection needs a WebSocket upgrade request",
			"Connect with a WebSocket client, for example the Go SDK (client.DialSSH).")
		return
	}
	s.mu.Lock()
	sb := s.find(id)
	if sb == nil {
		s.mu.Unlock()
		notFound(w, "sandbox", id)
		return
	}
	d := s.sshOf()
	name, sbID := sb.Name, sb.Id
	switch {
	case d.fail != nil:
		e := *d.fail
		s.mu.Unlock()
		writeAPIError(w, &e)
		return
	case sb.State != api.SandboxStateRunning:
		s.mu.Unlock()
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("sandbox %s is not running", name), "sandpit start "+name)
		return
	case d.open[sbID] >= maxSSHConns:
		s.mu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "unavailable",
			fmt.Sprintf("sandbox %s has %d open SSH connections, the limit", name, maxSSHConns),
			"Close an SSH connection to the sandbox, and try again.")
		return
	}
	d.open[sbID]++
	d.dials = append(d.dials, name)
	h := d.handler
	if h == nil {
		h = echoSSH
	}
	session := s.nextID("ssh-")
	s.publish("ssh.session", name, map[string]any{"sandbox": sbID, "session": session, "state": "opened"})
	s.mu.Unlock()

	started := time.Now()
	var in, out int64
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if d.open[sbID]--; d.open[sbID] <= 0 {
			delete(d.open, sbID)
		}
		s.publish("ssh.session", name, map[string]any{
			"sandbox": sbID, "session": session, "state": "closed",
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

// countConn counts the bytes of a connection: in are the bytes that the
// handler reads (to the sandbox), out the bytes that it writes.
type countConn struct {
	net.Conn
	in, out atomic.Int64
}

func (c *countConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.in.Add(int64(n))
	return n, err
}

func (c *countConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.out.Add(int64(n))
	return n, err
}
