package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// fakeSSHManager adds the SSH methods to the fake manager.
type fakeSSHManager struct {
	*fakeManager

	hostKey ssh.Signer

	smu   sync.Mutex
	dials []string
	// serve serves the guest side of each SSH connection. Nil echoes.
	serve func(c net.Conn)
	// ended gets one value when the guest side of a connection ends.
	ended chan struct{}
}

// withSSHManager gives the server a fake manager with the SSH methods. It
// has the running sandbox "box" and the stopped sandbox "off".
func (h *harness) withSSHManager() *fakeSSHManager {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		h.t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		h.t.Fatal(err)
	}
	m := &fakeSSHManager{fakeManager: newFakeManager(), hostKey: signer, ended: make(chan struct{}, 64)}
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning, Workdir: "/workspace/web"})
	m.add(&sandbox.Sandbox{ID: "ba9876543210", Name: "off", State: sandbox.StateStopped})
	h.mgr = m.fakeManager
	h.srv.mgr = m
	return m
}

func (m *fakeSSHManager) SSHEndpoint(_ context.Context, key string) (sandbox.SSHEndpoint, error) {
	if err := m.check("SSHEndpoint"); err != nil {
		return sandbox.SSHEndpoint{}, err
	}
	m.mu.Lock()
	sb := m.findLocked(key)
	m.mu.Unlock()
	if sb == nil {
		return sandbox.SSHEndpoint{}, notFoundErr("sandbox", key)
	}
	pub := m.hostKey.PublicKey()
	return sandbox.SSHEndpoint{
		Sandbox:     sb.Name,
		User:        "agent",
		Users:       []string{"agent", "root"},
		Workdir:     sb.Workdir,
		HostKey:     strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))),
		Fingerprint: ssh.FingerprintSHA256(pub),
		Running:     sb.State == sandbox.StateRunning,
	}, nil
}

func (m *fakeSSHManager) DialSSH(_ context.Context, key string) (net.Conn, error) {
	if err := m.check("DialSSH"); err != nil {
		return nil, err
	}
	m.mu.Lock()
	sb := m.findLocked(key)
	m.mu.Unlock()
	if sb == nil {
		return nil, notFoundErr("sandbox", key)
	}
	if sb.State != sandbox.StateRunning {
		return nil, &sandbox.Error{Code: sandbox.CodeConflict, Message: "sandbox " + sb.Name + " is not running", Hint: "sandpit start " + sb.Name}
	}
	m.smu.Lock()
	m.dials = append(m.dials, key)
	serve := m.serve
	m.smu.Unlock()
	if serve == nil {
		serve = func(c net.Conn) { _, _ = io.Copy(c, c) }
	}
	daemon, guest := net.Pipe()
	go func() {
		serve(guest)
		guest.Close()
		m.ended <- struct{}{}
	}()
	return daemon, nil
}

func (m *fakeSSHManager) setServe(f func(c net.Conn)) {
	m.smu.Lock()
	defer m.smu.Unlock()
	m.serve = f
}

func (m *fakeSSHManager) dialed() []string {
	m.smu.Lock()
	defer m.smu.Unlock()
	return append([]string(nil), m.dials...)
}

// waitEnded waits until the guest side of a connection ends.
func (m *fakeSSHManager) waitEnded(t *testing.T) {
	t.Helper()
	select {
	case <-m.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("the guest side of the SSH connection did not end")
	}
}

// upgradeHdr makes a request a WebSocket upgrade request, for the error
// answers that come before the upgrade.
var upgradeHdr = []string{
	"Connection", "Upgrade",
	"Upgrade", "websocket",
	"Sec-WebSocket-Version", "13",
	"Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==",
}

func dialSSHWS(t *testing.T, h *harness, key string, hdr http.Header) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(h.ts.URL, "http") + "/v1/sandboxes/" + key + "/ssh/connect"
	return websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: h.ts.Client(), HTTPHeader: hdr})
}

func TestSSHGetEndpoint(t *testing.T) {
	h := newHarness(t)
	m := h.withSSHManager()

	var ep api.SSHEndpoint
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box/ssh", nil, &ep)
	pub := m.hostKey.PublicKey()
	if ep.Sandbox != "box" || ep.User != "agent" || len(ep.Users) != 2 || ep.Users[1] != "root" || !ep.Running {
		t.Errorf("endpoint %+v", ep)
	}
	if ep.Workdir == nil || *ep.Workdir != "/workspace/web" {
		t.Errorf("workdir %v", ep.Workdir)
	}
	got, _, _, _, err := ssh.ParseAuthorizedKey([]byte(ep.HostKey))
	if err != nil || !bytes.Equal(got.Marshal(), pub.Marshal()) || ep.HostKeyFingerprint != ssh.FingerprintSHA256(pub) {
		t.Errorf("host key %q %q: %v", ep.HostKey, ep.HostKeyFingerprint, err)
	}

	// By ID, and for a stopped sandbox.
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/0123456789ab/ssh", nil, &ep)
	if ep.Sandbox != "box" {
		t.Errorf("by ID: %+v", ep)
	}
	var off api.SSHEndpoint
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/off/ssh", nil, &off)
	if off.Running || off.Workdir != nil || off.HostKey == "" {
		t.Errorf("stopped sandbox: %+v", off)
	}

	h.expectError(http.StatusNotFound, sandbox.CodeNotFound, "GET", "/v1/sandboxes/nope/ssh", nil)
	m.mu.Lock()
	m.errs["SSHEndpoint"] = &sandbox.Error{Code: sandbox.CodeInternal, Message: "cannot read the SSH host key of sandbox box"}
	m.mu.Unlock()
	h.expectError(http.StatusInternalServerError, sandbox.CodeInternal, "GET", "/v1/sandboxes/box/ssh", nil)
}

func TestSSHNoManager(t *testing.T) {
	// A manager without the SSH methods gives 501 for both calls.
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})
	h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "GET", "/v1/sandboxes/box/ssh", nil)
	h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "GET", "/v1/sandboxes/box/ssh/connect", nil, upgradeHdr...)
}

func TestSSHConnectErrors(t *testing.T) {
	h := newHarness(t)
	m := h.withSSHManager()

	// A plain GET is not an upgrade.
	e := h.expectError(http.StatusBadRequest, sandbox.CodeInvalid, "GET", "/v1/sandboxes/box/ssh/connect", nil)
	if e.Hint == nil || !strings.Contains(*e.Hint, "WebSocket") {
		t.Errorf("no upgrade: %+v", e)
	}
	// The manager errors are JSON answers before the upgrade.
	h.expectError(http.StatusNotFound, sandbox.CodeNotFound, "GET", "/v1/sandboxes/nope/ssh/connect", nil, upgradeHdr...)
	e = h.expectError(http.StatusConflict, sandbox.CodeConflict, "GET", "/v1/sandboxes/off/ssh/connect", nil, upgradeHdr...)
	if e.Hint == nil || *e.Hint != "sandpit start off" {
		t.Errorf("stopped: %+v", e)
	}
	m.mu.Lock()
	m.errs["DialSSH"] = &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "sandbox box has 32 open SSH connections, the limit", Hint: "Close an SSH connection to the sandbox, and try again."}
	m.mu.Unlock()
	h.expectError(http.StatusServiceUnavailable, sandbox.CodeUnavailable, "GET", "/v1/sandboxes/box/ssh/connect", nil, upgradeHdr...)

	// A browser is refused before the manager sees the request.
	_, resp, err := dialSSHWS(t, h, "box", http.Header{"Origin": {"https://evil.example"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Errorf("Origin: err %v, resp %v", err, resp)
	}
	if d := m.dialed(); len(d) != 0 {
		t.Errorf("the manager opened %d guest streams for refused requests", len(d))
	}
}

func TestSSHConnectEcho(t *testing.T) {
	h := newHarness(t)
	m := h.withSSHManager()
	ws, _, err := dialSSHWS(t, h, "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)

	const secret = "ssh-payload-marker"
	if _, err := conn.Write([]byte(secret)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len(secret))
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != secret {
		t.Fatalf("echo %q, %v", buf, err)
	}
	// One message of the largest size goes through. The answer comes in
	// several messages.
	big := bytes.Repeat([]byte("0123456789abcdef"), maxSSHMessage/16)
	go func() { _, _ = conn.Write(big) }()
	back := make([]byte, len(big))
	if _, err := io.ReadFull(conn, back); err != nil || !bytes.Equal(back, big) {
		t.Fatalf("large message: %v", err)
	}

	if err := ws.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Errorf("close: %v", err)
	}
	m.waitEnded(t)
	if d := m.dialed(); len(d) != 1 || d[0] != "box" {
		t.Errorf("dials %q", d)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(h.logs.String(), `"msg":"SSH bridge ended"`) {
		if time.Now().After(deadline) {
			t.Fatal("no debug line for the end of the bridge")
		}
		time.Sleep(10 * time.Millisecond)
	}
	logs := h.logs.String()
	if !strings.Contains(logs, sshClientClosed) {
		t.Errorf("the log does not say that the client closed:\n%s", logs)
	}
	if strings.Contains(logs, secret) {
		t.Error("the log has SSH data")
	}
}

func TestSSHConnectGuestCloses(t *testing.T) {
	h := newHarness(t)
	m := h.withSSHManager()
	m.setServe(func(c net.Conn) { _, _ = c.Write([]byte("bye")) })
	ws, _, err := dialSSHWS(t, h, "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	typ, data, err := ws.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(data) != "bye" {
		t.Fatalf("read %v %q %v", typ, data, err)
	}
	_, _, err = ws.Read(ctx)
	if st := websocket.CloseStatus(err); st != websocket.StatusNormalClosure {
		t.Errorf("close status %v (%v), want a normal close", st, err)
	}
	m.waitEnded(t)
}

func TestSSHConnectText(t *testing.T) {
	// A text message closes the WebSocket with 1003 and does not reach
	// the guest.
	h := newHarness(t)
	m := h.withSSHManager()
	got := make(chan []byte, 1)
	m.setServe(func(c net.Conn) {
		b, _ := io.ReadAll(c)
		got <- b
	})
	ws, _, err := dialSSHWS(t, h, "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	_, _, err = ws.Read(ctx)
	if st := websocket.CloseStatus(err); st != websocket.StatusUnsupportedData {
		t.Errorf("close status %v (%v), want 1003", st, err)
	}
	m.waitEnded(t)
	if b := <-got; len(b) != 0 {
		t.Errorf("the guest got %q", b)
	}
}

func TestSSHConnectTooLarge(t *testing.T) {
	h := newHarness(t)
	m := h.withSSHManager()
	m.setServe(func(c net.Conn) { _, _ = io.Copy(io.Discard, c) })
	ws, _, err := dialSSHWS(t, h, "box", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	go func() { _ = ws.Write(ctx, websocket.MessageBinary, make([]byte, maxSSHMessage+64<<10)) }()
	_, _, err = ws.Read(ctx)
	if st := websocket.CloseStatus(err); st != websocket.StatusMessageTooBig {
		t.Errorf("close status %v (%v), want 1009", st, err)
	}
	m.waitEnded(t)
}

func TestSSHBridgeStop(t *testing.T) {
	// The end of the context, for example at daemon stop, closes the
	// WebSocket with 1001 and closes the guest stream.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	daemon, guest := net.Pipe()
	guestDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(guest, guest)
		close(guestDone)
	}()
	res := make(chan string, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			res <- err.Error()
			return
		}
		res <- bridgeSSH(ctx, ws, daemon)
	}))
	defer ts.Close()
	dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer dcancel()
	ws, _, err := websocket.Dial(dctx, "ws"+strings.TrimPrefix(ts.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if err := ws.Write(dctx, websocket.MessageBinary, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := ws.Read(dctx); err != nil || string(data) != "hi" {
		t.Fatalf("echo %q, %v", data, err)
	}
	cancel()
	_, _, err = ws.Read(dctx)
	if st := websocket.CloseStatus(err); st != websocket.StatusGoingAway {
		t.Errorf("close status %v (%v), want 1001", st, err)
	}
	select {
	case r := <-res:
		if r != sshStopped {
			t.Errorf("result %q", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the bridge did not end")
	}
	select {
	case <-guestDone:
	case <-time.After(10 * time.Second):
		t.Fatal("the bridge did not close the guest stream")
	}
}

// serveExecSSH serves one SSH connection on c with the host key. It accepts
// all users with no keys. An exec request writes "USER ran CMD".
func serveExecSSH(hostKey ssh.Signer, c net.Conn) {
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(hostKey)
	sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for r := range creqs {
				var p struct{ Cmd string }
				if r.Type != "exec" || ssh.Unmarshal(r.Payload, &p) != nil {
					_ = r.Reply(false, nil)
					continue
				}
				_ = r.Reply(true, nil)
				fmt.Fprintf(ch, "%s ran %s", sc.User(), p.Cmd)
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
				return
			}
		}()
	}
}

func TestSSHSDK(t *testing.T) {
	h := newHarness(t)
	m := h.withSSHManager()
	m.setServe(func(c net.Conn) { serveExecSSH(m.hostKey, c) })
	c := serveLocal(t, h)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	ep, err := c.SandboxSSH(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(ep.HostKey))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := c.DialSSH(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cc, chans, reqs, err := ssh.NewClientConn(conn, "box", &ssh.ClientConfig{User: ep.User, HostKeyCallback: ssh.FixedHostKey(pub)})
	if err != nil {
		t.Fatalf("SSH handshake: %v", err)
	}
	sc := ssh.NewClient(cc, chans, reqs)
	sess, err := sc.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	out, err := sess.Output("pwd")
	if err != nil || string(out) != "agent ran pwd" {
		t.Errorf("exec %q, %v", out, err)
	}
	sc.Close()
	m.waitEnded(t)

	// The errors are typed SDK errors.
	if _, err := c.SandboxSSH(ctx, "nope"); !client.IsNotFound(err) {
		t.Errorf("unknown sandbox: %v", err)
	}
	if _, err := c.DialSSH(ctx, "nope"); !client.IsNotFound(err) {
		t.Errorf("dial unknown sandbox: %v", err)
	}
	if _, err := c.DialSSH(ctx, "off"); !client.IsConflict(err) {
		t.Errorf("dial stopped sandbox: %v", err)
	}
	m.mu.Lock()
	m.errs["DialSSH"] = &sandbox.Error{Code: sandbox.CodeUnavailable, Message: "the guest agent of sandbox box has no SSH server", Hint: "Stop and start the sandbox to update its guest agent."}
	m.mu.Unlock()
	var ce *client.Error
	if _, err := c.DialSSH(ctx, "box"); !errors.As(err, &ce) || ce.Code != client.CodeUnavailable || ce.Hint == "" {
		t.Errorf("old guest agent: %v", err)
	}
}
