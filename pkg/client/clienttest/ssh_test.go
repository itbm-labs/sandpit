package clienttest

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
	"slices"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// newSSHClient starts a fake daemon with the running sandbox "box" and the
// stopped sandbox "off", and returns a client for it.
func newSSHClient(t *testing.T) (*client.Client, *Server) {
	t.Helper()
	c, srv := newStubClient(t)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workdir: ptr("/workspace/web")})
	srv.AddSandbox(api.Sandbox{Name: "off", Agent: "claude", State: api.SandboxStateStopped})
	return c, srv
}

// sshEvents returns the data of the ssh.session events of the fake.
func sshEvents(srv *Server) []map[string]any {
	srv.Lock()
	defer srv.Unlock()
	var out []map[string]any
	for _, ev := range srv.events {
		if ev.Type == "ssh.session" {
			out = append(out, ev.Data)
		}
	}
	return out
}

// waitFor polls cond until it is true.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSandboxSSH(t *testing.T) {
	c, srv := newSSHClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	ep, err := c.SandboxSSH(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if ep.Sandbox != "box" || ep.User != "agent" || !slices.Equal(ep.Users, []string{"agent", "root"}) || !ep.Running {
		t.Errorf("endpoint %+v", ep)
	}
	if ep.Workdir == nil || *ep.Workdir != "/workspace/web" {
		t.Errorf("workdir %v", ep.Workdir)
	}
	pub, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(ep.HostKey))
	if err != nil || len(rest) != 0 {
		t.Fatalf("host key %q: %v", ep.HostKey, err)
	}
	want := srv.SSHHostKey().PublicKey()
	if !bytes.Equal(pub.Marshal(), want.Marshal()) || ep.HostKeyFingerprint != ssh.FingerprintSHA256(want) {
		t.Errorf("the host key is not SSHHostKey: %q %q", ep.HostKey, ep.HostKeyFingerprint)
	}

	// The default key is the same for each fake daemon.
	if other := New(t).SSHHostKey().PublicKey(); !bytes.Equal(other.Marshal(), want.Marshal()) {
		t.Error("another fake daemon has another default host key")
	}

	// SetSSHHostKey changes the key, and nil sets the default again.
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	srv.SetSSHHostKey(k)
	ep, err = c.SandboxSSH(ctx, "box")
	if err != nil || ep.HostKeyFingerprint != ssh.FingerprintSHA256(k.PublicKey()) {
		t.Errorf("after SetSSHHostKey: %+v, %v", ep, err)
	}
	srv.SetSSHHostKey(nil)
	if ep, err = c.SandboxSSH(ctx, "box"); err != nil || ep.HostKeyFingerprint != ssh.FingerprintSHA256(want) {
		t.Errorf("after SetSSHHostKey(nil): %+v, %v", ep, err)
	}

	// A stopped sandbox has an endpoint too.
	if ep, err = c.SandboxSSH(ctx, "off"); err != nil || ep.Running || ep.Workdir != nil {
		t.Errorf("stopped sandbox: %+v, %v", ep, err)
	}
	if _, err := c.SandboxSSH(ctx, "nope"); !client.IsNotFound(err) {
		t.Errorf("unknown sandbox: %v", err)
	}
}

func TestDialSSHEcho(t *testing.T) {
	c, srv := newSSHClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := c.DialSSH(ctx, "box")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q, %v", buf, err)
	}
	conn.Close()
	if d := srv.SSHDials(); !slices.Equal(d, []string{"box"}) {
		t.Errorf("dials %q", d)
	}
	waitFor(t, "the closed event", func() bool { return len(sshEvents(srv)) == 2 })
	evs := sshEvents(srv)
	box := srv.find("box")
	opened, closed := evs[0], evs[1]
	if opened["state"] != "opened" || opened["sandbox"] != box.Id || opened["session"] == "" {
		t.Errorf("opened event %v", opened)
	}
	if closed["state"] != "closed" || closed["session"] != opened["session"] || closed["bytes_in"] != int64(4) || closed["bytes_out"] != int64(4) {
		t.Errorf("closed event %v", closed)
	}
}

func TestDialSSHHandler(t *testing.T) {
	// An SSH handler serves real SSH with the host key of the fake.
	c, srv := newSSHClient(t)
	hostKey := srv.SSHHostKey()
	got := make(chan string, 1)
	srv.SetSSHHandler(func(sandbox string, conn net.Conn) {
		got <- sandbox
		cfg := &ssh.ServerConfig{NoClientAuth: true}
		cfg.AddHostKey(hostKey)
		sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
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
					fmt.Fprintf(ch, "%s ran %s in %s", sc.User(), p.Cmd, sandbox)
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					return
				}
			}()
		}
	})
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
	defer sc.Close()
	sess, err := sc.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := sess.Output("id"); err != nil || string(out) != "agent ran id in box" {
		t.Errorf("exec %q, %v", out, err)
	}
	if s := <-got; s != "box" {
		t.Errorf("the handler got the sandbox %q", s)
	}
}

func TestDialSSHErrors(t *testing.T) {
	c, srv := newSSHClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, err := c.DialSSH(ctx, "nope"); !client.IsNotFound(err) {
		t.Errorf("unknown sandbox: %v", err)
	}
	var e *client.Error
	if _, err := c.DialSSH(ctx, "off"); !client.IsConflict(err) || !errors.As(err, &e) || e.Hint != "sandpit start off" {
		t.Errorf("stopped sandbox: %v", err)
	}

	// SetFailSSH makes the connections fail with the error.
	srv.SetFailSSH(&api.Error{Code: client.CodeUnavailable, Message: "the guest agent of sandbox box has no SSH server", Hint: ptr("Stop and start the sandbox to update its guest agent.")})
	if _, err := c.DialSSH(ctx, "box"); !errors.As(err, &e) || e.Status != http.StatusServiceUnavailable || e.Code != client.CodeUnavailable || e.Hint == "" {
		t.Errorf("SetFailSSH: %v", err)
	}
	srv.SetFailSSH(nil)

	// At most 32 connections are open to one sandbox.
	srv.SetSSHHandler(func(_ string, c net.Conn) { _, _ = io.Copy(io.Discard, c) })
	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for range maxSSHConns {
		conn, err := c.DialSSH(ctx, "box")
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, conn)
	}
	if _, err := c.DialSSH(ctx, "box"); !errors.As(err, &e) || e.Code != client.CodeUnavailable || e.Hint == "" {
		t.Errorf("over the limit: %v", err)
	}
	conns[0].Close()
	waitFor(t, "a free slot", func() bool {
		conn, err := c.DialSSH(ctx, "box")
		if err != nil {
			return false
		}
		conns[0] = conn
		return true
	})
	if n := len(srv.SSHDials()); n != maxSSHConns+1 {
		t.Errorf("%d dials recorded, want %d", n, maxSSHConns+1)
	}
}

func TestDialSSHWebSocketRules(t *testing.T) {
	_, srv := newSSHClient(t)
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", srv.Socket)
		},
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// A request with no upgrade gives 400.
	req, err := http.NewRequestWithContext(ctx, "GET", "http://sandpit/v1/sandboxes/box/ssh/connect", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("no upgrade: status %d", resp.StatusCode)
	}

	// A text message closes the WebSocket with 1003.
	ws, _, err := websocket.Dial(ctx, "ws://sandpit/v1/sandboxes/box/ssh/connect", &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	if err := ws.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws.Read(ctx); websocket.CloseStatus(err) != websocket.StatusUnsupportedData {
		t.Errorf("text message: %v, want the close status 1003", err)
	}
}
