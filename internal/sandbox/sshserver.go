package sandbox

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The SSH endpoint of a sandbox.
//
// The guest agent is the SSH server (guestproto.OpSSHServe). It listens on
// no socket in the guest or on the host. An API client, for example
// client.DialSSH of the Go SDK, asks the daemon for a connection (DialSSH).
// The daemon then opens one guest stream on the forward session of the runtime
// (runtime.DialGuestSSH), and gives the stream to the client. The stream
// carries the bytes of one SSH connection in both directions. The daemon
// does not read them: the SSH protocol encrypts them from end to end
// between the SSH client and the guest agent.
//
// Each sandbox has its own host key: an ed25519 key in the file
// sshHostKeyFile of the data folder of the sandbox, with the mode 0600.
// The daemon makes the key at the first use, and keeps it while the
// sandbox exists, so that the SSH clients can pin it. A remove deletes it
// with the data folder. The key goes to the guest agent in each OpSSHServe
// request. It never goes in a log, an event or an error. SSHEndpoint gives
// the public key and its fingerprint.
//
// The SSH server accepts the users of the request: the agent user and
// root. The API access check is the authentication: only a client that
// can call the API reaches the SSH server, so the SSH server needs no keys
// or passwords.
//
// A running sandbox has at most MaxSSHServerConns open connections. Each
// connection gets an ssh.session event when it opens and when it closes
// (events.SSHSessionEvent, with the byte counts and no content), and a
// debug line in the daemon log. The end of the runtime (a stop, a guest
// exit, a remove, Manager.Close) closes the connections.

const (
	// MaxSSHServerConns is the largest number of open SSH connections to
	// one running sandbox.
	MaxSSHServerConns = 32
	// sshHostKeyFile is the name of the file of the private host key in
	// the data folder of a sandbox.
	sshHostKeyFile = "ssh_host_ed25519_key"
	// sshErrText limits the length of an error text in an ssh.session
	// event.
	sshErrText = 256
	// sshOldGuestHint is the hint for a guest agent with no SSH server.
	sshOldGuestHint = "Stop and start the sandbox to update its guest agent."
)

// SSHEndpoint is the SSH server of a sandbox, as an SSH client needs it.
// It holds no private data.
type SSHEndpoint struct {
	// Sandbox is the name of the sandbox.
	Sandbox string `json:"sandbox"`
	// User is the default SSH user: the user that runs the agent.
	User string `json:"user"`
	// Users are the user names that the SSH server accepts. Users[0] is
	// User.
	Users []string `json:"users"`
	// Workdir is the guest folder where the agent starts.
	Workdir string `json:"workdir,omitempty"`
	// HostKey is the public host key in the authorized_keys form, for
	// example "ssh-ed25519 AAAA...".
	HostKey string `json:"host_key"`
	// Fingerprint is the SHA-256 fingerprint of the host key, as
	// "SHA256:...".
	Fingerprint string `json:"host_key_fingerprint"`
	// Running is true when the sandbox runs, so that DialSSH can connect.
	Running bool `json:"running"`
}

// SSHEndpoint returns the SSH endpoint of a sandbox. It makes the host key
// of the sandbox when it has none. A sandbox that does not run has an
// endpoint too, so that a client can pin the host key before it starts the
// sandbox.
func (m *Manager) SSHEndpoint(ctx context.Context, key string) (SSHEndpoint, error) {
	ep, xerr := m.impl.sshEndpoint(ctx, key)
	if xerr != nil {
		return SSHEndpoint{}, xerr
	}
	return ep, nil
}

// DialSSH opens an SSH connection to the guest agent of a running sandbox.
// The connection carries the raw bytes of one SSH connection. The caller
// closes it. The end of ctx stops the dial; it does not close a connection
// that DialSSH returned.
//
// A sandbox that does not run gives CodeConflict. A guest agent with no
// SSH server, and a sandbox with MaxSSHServerConns open connections, give
// CodeUnavailable.
func (m *Manager) DialSSH(ctx context.Context, key string) (net.Conn, error) {
	c, xerr := m.impl.dialSSH(ctx, key)
	if xerr != nil {
		return nil, xerr
	}
	return c, nil
}

// sshEndpoint implements Manager.SSHEndpoint.
func (m *manager) sshEndpoint(ctx context.Context, key string) (SSHEndpoint, *Error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return SSHEndpoint{}, xerr
	}
	if sb, _ := m.snapshot(e); sb.State == StateRemoving {
		return SSHEndpoint{}, newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	}
	hk, xerr := m.sshHostKey(ctx, e)
	if xerr != nil {
		return SSHEndpoint{}, xerr
	}
	sb, _ := m.snapshot(e)
	pub, err := ssh.NewPublicKey(hk.Public())
	if err != nil {
		return SSHEndpoint{}, newError(CodeInternal, "", "cannot read the SSH host key of sandbox %s", sb.Name)
	}
	user, _, _, _ := m.agentIdentity(sb)
	users := sshUsers(user)
	return SSHEndpoint{
		Sandbox:     sb.Name,
		User:        users[0],
		Users:       users,
		Workdir:     sb.WorkFolder(),
		HostKey:     string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(pub))),
		Fingerprint: ssh.FingerprintSHA256(pub),
		Running:     sb.State == StateRunning,
	}, nil
}

// sshUsers returns the SSH users for the agent user: the agent user, then
// root.
func sshUsers(agent string) []string {
	if agent == "" || agent == "root" {
		return []string{"root"}
	}
	return []string{agent, "root"}
}

// dialSSH implements Manager.DialSSH.
func (m *manager) dialSSH(ctx context.Context, key string) (net.Conn, *Error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	rt, xerr := m.readyRuntime(ctx, e)
	if xerr != nil {
		return nil, xerr
	}
	hk, xerr := m.sshHostKey(ctx, e)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	pemKey, err := marshalHostKey(hk)
	if err != nil {
		return nil, newError(CodeInternal, "", "cannot encode the SSH host key of sandbox %s", sb.Name)
	}
	user, _, _, _ := m.agentIdentity(sb)
	req := guestproto.SSHServe{HostKey: pemKey, Users: sshUsers(user)}
	if err := req.Validate(); err != nil {
		// Validate never quotes the key.
		return nil, newError(CodeInternal, "", "cannot make the SSH request of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}

	srv, err := rt.sshServer()
	if err != nil {
		return nil, errNotRunning(sb.Name)
	}
	if !srv.acquire() {
		return nil, newError(CodeUnavailable, "Close an SSH connection to the sandbox, and try again.",
			"sandbox %s has %d open SSH connections, the limit", sb.Name, MaxSSHServerConns)
	}
	st, err := rt.DialGuestSSH(ctx, req)
	if err != nil {
		srv.release()
		var xerr *Error
		switch {
		case errors.Is(err, errNoSSHServer):
			return nil, newError(CodeUnavailable, sshOldGuestHint, "the guest agent of sandbox %s has no SSH server", sb.Name)
		case errors.As(err, &xerr):
			if xerr.Code == CodeConflict && xerr.Hint == oldGuestHint {
				// The guest agent cannot forward ports, so it is too
				// old for an SSH server too.
				return nil, newError(CodeUnavailable, sshOldGuestHint, "the guest agent of sandbox %s has no SSH server", sb.Name)
			}
			return nil, xerr
		case errors.Is(err, backend.ErrNotRunning):
			return nil, errNotRunning(sb.Name)
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return nil, asError(err, CodeUnavailable)
		}
		return nil, newError(CodeUnavailable, "Check the sandbox: sandpit inspect "+sb.Name,
			"cannot open an SSH connection to sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	return &useConn{Conn: m.openSSHConn(rt, srv, sb, st), done: m.use(e)}, nil
}

// openSSHConn wraps the guest stream st of a new SSH connection, sends the
// opened event, and closes the connection at the end of the runtime.
func (m *manager) openSSHConn(rt *runtime, srv *sshServerRun, sb *Sandbox, st net.Conn) *sshConn {
	c := &sshConn{
		Conn:    st,
		rt:      rt,
		srv:     srv,
		m:       m,
		id:      sb.ID,
		name:    sb.Name,
		session: randHex(6),
		started: time.Now(),
	}
	m.log.Debug("SSH connection opened", "sandbox", sb.Name, "session", c.session)
	m.publishSSHSession(c, events.SSHSessionEvent{State: events.SSHSessionOpened})
	// When the runtime already ended, the function runs at once in its
	// own goroutine, and finish can run before the assignment. So stop is
	// set under mu.
	stop := context.AfterFunc(rt.ctx, func() { _ = c.Close() })
	c.mu.Lock()
	c.stop = stop
	c.mu.Unlock()
	return c
}

// publishSSHSession sends an ssh.session event for the connection c. ev
// has no sandbox and no session: they come from c.
func (m *manager) publishSSHSession(c *sshConn, ev events.SSHSessionEvent) {
	if m.bus == nil {
		return
	}
	ev.Sandbox, ev.Session = c.id, c.session
	m.bus.Publish(events.Event{Type: events.TypeSSHSession, Sandbox: c.name, Data: ev})
}

// sshServerRun counts the open SSH connections of a running sandbox.
type sshServerRun struct {
	open atomic.Int32
}

// acquire takes a connection slot. It returns false when all
// MaxSSHServerConns slots are in use.
func (s *sshServerRun) acquire() bool {
	for {
		n := s.open.Load()
		if n >= MaxSSHServerConns {
			return false
		}
		if s.open.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// release gives back a connection slot.
func (s *sshServerRun) release() { s.open.Add(-1) }

// sshServers holds the sshServerRun of each runtime that had an SSH
// connection. The runtime type has no field for it, so it is in this
// table. The end of the runtime removes its entry.
var sshServers = struct {
	mu sync.Mutex
	m  map[*runtime]*sshServerRun
}{m: map[*runtime]*sshServerRun{}}

// sshServer returns the sshServerRun of the runtime, and makes it at the
// first call. It returns backend.ErrNotRunning when the sessions of the
// runtime stopped.
func (rt *runtime) sshServer() (*sshServerRun, error) {
	sshServers.mu.Lock()
	defer sshServers.mu.Unlock()
	if rt.ctx.Err() != nil {
		return nil, backend.ErrNotRunning
	}
	s := sshServers.m[rt]
	if s == nil {
		s = &sshServerRun{}
		sshServers.m[rt] = s
		// When the context ends before this call returns, the function
		// waits for the lock, so the entry never stays.
		context.AfterFunc(rt.ctx, func() {
			sshServers.mu.Lock()
			delete(sshServers.m, rt)
			sshServers.mu.Unlock()
		})
	}
	return s, nil
}

// sshConn is an open SSH connection: a guest stream that counts its bytes.
// Close releases its slot and sends the closed event once.
type sshConn struct {
	net.Conn
	rt      *runtime
	srv     *sshServerRun
	m       *manager
	id      string
	name    string
	session string
	started time.Time

	// in counts the bytes to the guest, out the bytes from the guest.
	in, out atomic.Int64

	// mu guards stop, closing and err. stop removes the close at the end
	// of the runtime. err is the first error of a read or a write before
	// the close.
	mu      sync.Mutex
	stop    func() bool
	closing bool
	err     error
	once    sync.Once
}

// Read reads bytes of the guest. It counts them.
func (c *sshConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.out.Add(int64(n))
	c.noteErr(err)
	return n, err
}

// Write writes bytes to the guest. It counts them.
func (c *sshConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.in.Add(int64(n))
	c.noteErr(err)
	return n, err
}

// noteErr keeps the first error of a read or a write, other than the end
// of the stream, before the close.
func (c *sshConn) noteErr(err error) {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrDeadlineExceeded) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closing && c.err == nil {
		c.err = err
	}
}

// Close closes the guest stream. The first call releases the slot of the
// connection, writes the debug line and sends the closed event.
func (c *sshConn) Close() error {
	c.mu.Lock()
	c.closing = true
	c.mu.Unlock()
	err := c.Conn.Close()
	c.once.Do(c.finish)
	return err
}

// finish ends the connection: it releases the slot, and reports the byte
// counts, the length and the error.
func (c *sshConn) finish() {
	c.mu.Lock()
	stop, err := c.stop, c.err
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	c.srv.release()
	msg := ""
	switch {
	case c.rt.ctx.Err() != nil || c.rt.stopping.Load():
		// The end of the runtime closes the sessions before the close
		// of the connection, so a read or a write can fail first. In a
		// stop, the guest can also close the connection before the end
		// of the runtime.
		msg = "the sandbox stopped"
	case err != nil:
		// The errors of the stream come from the daemon, not from the
		// guest. They hold no SSH data.
		msg = cleanText(err.Error(), sshErrText)
	}
	in, out := c.in.Load(), c.out.Load()
	d := time.Since(c.started)
	c.m.log.Debug("SSH connection closed", "sandbox", c.name, "session", c.session,
		"bytes_in", in, "bytes_out", out, "duration", d.Round(time.Millisecond).String(), "err", msg)
	c.m.publishSSHSession(c, events.SSHSessionEvent{
		State:      events.SSHSessionClosed,
		BytesIn:    in,
		BytesOut:   out,
		DurationMS: max(d.Milliseconds(), 0),
		Error:      msg,
	})
}

// sshKeyMu serialises the reads and writes of the host key files, so that
// two calls for a new sandbox do not make two keys.
var sshKeyMu sync.Mutex

// sshHostKey returns the private host key of the sandbox of e. It makes the
// key when the sandbox has none. The errors never hold the key.
//
// To make a key, it holds the review lock of e. A remove holds that lock
// from before the state removing until the folders of the sandbox are gone
// (doRemove), so a key file never appears in a folder that a remove
// deletes, and a remove never finds a new file in the folder. A key that
// exists needs no lock, so that a long apply of a review does not stop the
// SSH connections.
func (m *manager) sshHostKey(ctx context.Context, e *entry) (ed25519.PrivateKey, *Error) {
	m.mu.Lock()
	id, name := e.sb.ID, e.sb.Name
	m.mu.Unlock()
	dir := m.paths.SandboxDataDir(id)
	hk, err := readHostKey(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := lockReview(ctx, e); err != nil {
			return nil, asError(err, CodeUnavailable)
		}
		defer unlockReview(e)
		m.mu.Lock()
		gone, state := e.gone, e.sb.State
		m.mu.Unlock()
		switch {
		case gone:
			return nil, errNotFound(name)
		case state == StateRemoving:
			return nil, newError(CodeConflict, "", "sandbox %s is being removed", name)
		}
		hk, err = loadOrMakeHostKey(dir)
	}
	if err != nil {
		return nil, newError(CodeInternal, "Try again. If the error stays, remove the sandbox and make it again.",
			"cannot read the SSH host key of sandbox %s: %s", name, cleanText(hostKeyErrText(err), maxErrText))
	}
	return hk, nil
}

// hostKeyErrText returns the text of an error of loadOrMakeHostKey with no
// host path.
func hostKeyErrText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Op + ": " + pe.Err.Error()
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Op + ": " + le.Err.Error()
	}
	return err.Error()
}

// loadOrMakeHostKey reads the host key file in the folder dir, or makes a
// new key and writes it when the file does not exist. The file must be a
// regular file of at most guestproto.MaxSSHHostKey bytes with one
// unencrypted ed25519 key. A new file gets the mode 0600, and appears
// only when it is complete.
func loadOrMakeHostKey(dir string) (ed25519.PrivateKey, error) {
	sshKeyMu.Lock()
	defer sshKeyMu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	data, err := readHostKeyFile(root)
	switch {
	case err == nil:
		return parseHostKey(data)
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	data, err = marshalHostKey(priv)
	if err != nil {
		return nil, err
	}
	if err := writeHostKeyFile(root, data); err != nil {
		return nil, err
	}
	return priv, nil
}

// readHostKey reads the host key file in the folder dir, with the rules of
// loadOrMakeHostKey. It makes no folder and no file: when the folder or
// the file does not exist, the error matches fs.ErrNotExist. A new file
// appears with a rename, so the read needs no lock.
func readHostKey(dir string) (ed25519.PrivateKey, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	data, err := readHostKeyFile(root)
	if err != nil {
		return nil, err
	}
	return parseHostKey(data)
}

// readHostKeyFile reads the host key file of root. A file that is not a
// regular file, or that is too large, gives an error.
func readHostKeyFile(root *os.Root) ([]byte, error) {
	fi, err := root.Lstat(sshHostKeyFile)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", sshHostKeyFile)
	}
	f, err := root.Open(sshHostKeyFile)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", sshHostKeyFile)
	}
	data, err := io.ReadAll(io.LimitReader(f, guestproto.MaxSSHHostKey+1))
	if err != nil {
		return nil, err
	}
	if len(data) > guestproto.MaxSSHHostKey {
		return nil, fmt.Errorf("%s is larger than %d bytes", sshHostKeyFile, guestproto.MaxSSHHostKey)
	}
	return data, nil
}

// writeHostKeyFile writes data to a new temporary file of root with the
// mode 0600, and renames it to the host key file.
func writeHostKeyFile(root *os.Root, data []byte) error {
	tmp := "." + sshHostKeyFile + ".tmp-" + randHex(4)
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = root.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmp, sshHostKeyFile); err != nil {
		return err
	}
	ok = true
	return nil
}

// errHostKey is the error for a host key file that does not hold one
// unencrypted ed25519 key. It never quotes the file.
var errHostKey = errors.New("the host key file does not hold an ed25519 private key")

// parseHostKey parses the content of a host key file.
func parseHostKey(data []byte) (ed25519.PrivateKey, error) {
	if b, _ := pem.Decode(data); b == nil || b.Type != "OPENSSH PRIVATE KEY" {
		return nil, errHostKey
	}
	raw, err := ssh.ParseRawPrivateKey(data)
	if err != nil {
		return nil, errHostKey
	}
	var k ed25519.PrivateKey
	switch v := raw.(type) {
	case ed25519.PrivateKey:
		k = v
	case *ed25519.PrivateKey:
		k = *v
	default:
		return nil, errHostKey
	}
	if len(k) != ed25519.PrivateKeySize {
		return nil, errHostKey
	}
	return k, nil
}

// marshalHostKey encodes a host key as an unencrypted OpenSSH PEM block,
// the form of guestproto.SSHServe.HostKey.
func marshalHostKey(k ed25519.PrivateKey) ([]byte, error) {
	b, err := ssh.MarshalPrivateKey(k, "")
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(b), nil
}
