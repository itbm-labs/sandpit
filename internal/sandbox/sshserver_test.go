package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// sshGuestState is the SSH server of the fake guests of an sshSrvDriver.
type sshGuestState struct {
	// feature adds guestproto.FeatureSSHServer to the hello answers.
	feature atomic.Bool
	// fail, when it is not empty, is the error answer of each
	// OpSSHServe call.
	fail atomic.Pointer[string]
	// serve, when it is not nil, serves the stream of each OpSSHServe
	// call after the OK answer. Nil runs serveTestSSH.
	serve atomic.Pointer[func(req guestproto.SSHServe, st net.Conn)]

	mu   sync.Mutex
	reqs []guestproto.SSHServe
	// open counts the SSH streams that the guest serves.
	open atomic.Int32
}

func (s *sshGuestState) requests() []guestproto.SSHServe {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reqs)
}

// sshSrvDriver is a fakeDriver whose guests also answer OpSSHServe.
type sshSrvDriver struct {
	*fakeDriver
	ssh *sshGuestState
}

// DialGuest serves the guest of the box with the SSH server of d.
func (d *sshSrvDriver) DialGuest(_ context.Context, id string) (net.Conn, error) {
	d.guestDials.Add(1)
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.boxes[id]
	if b == nil || !b.running {
		return nil, backend.ErrNotRunning
	}
	c1, c2 := net.Pipe()
	b.conns = append(b.conns, c2)
	g := &sshSrvGuest{fakeGuest: b.guest, ssh: d.ssh}
	go func() {
		_ = guestproto.Serve(c2, g)
		c2.Close()
	}()
	return c1, nil
}

// sshSrvGuest is a fake guest with an SSH server.
type sshSrvGuest struct {
	*fakeGuest
	ssh *sshGuestState
}

func (g *sshSrvGuest) Serve(req guestproto.Request, st net.Conn) {
	switch req.Op {
	case guestproto.OpHello, guestproto.OpHealth:
		if !g.ssh.feature.Load() {
			g.fakeGuest.Serve(req, st)
			return
		}
		defer st.Close()
		g.mu.Lock()
		features := append(slices.Clone(g.features), guestproto.FeatureSSHServer)
		limited := slices.Clone(g.limited)
		g.mu.Unlock()
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version, Agent: "fake", Limited: limited, Features: features})
	case guestproto.OpSSHServe:
		defer st.Close()
		if req.SSH == nil || req.SSH.Validate() != nil {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "bad SSH request"})
			return
		}
		g.ssh.mu.Lock()
		g.ssh.reqs = append(g.ssh.reqs, *req.SSH)
		g.ssh.mu.Unlock()
		if !g.ssh.feature.Load() {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: fmt.Sprintf("unknown operation %q", req.Op)})
			return
		}
		if f := g.ssh.fail.Load(); f != nil {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: *f})
			return
		}
		if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
			return
		}
		g.ssh.open.Add(1)
		defer g.ssh.open.Add(-1)
		if f := g.ssh.serve.Load(); f != nil {
			(*f)(*req.SSH, st)
			return
		}
		serveTestSSH(*req.SSH, st)
	default:
		g.fakeGuest.Serve(req, st)
	}
}

// serveTestSSH serves one SSH connection on st, as the guest agent does: it
// uses the host key of the request, and accepts the users of the request
// with no keys. An exec request writes "USER ran CMD" and exits with 0.
func serveTestSSH(req guestproto.SSHServe, st net.Conn) {
	signer, err := ssh.ParsePrivateKey(req.HostKey)
	if err != nil {
		return
	}
	cfg := &ssh.ServerConfig{
		NoClientAuth: true,
		NoClientAuthCallback: func(cm ssh.ConnMetadata) (*ssh.Permissions, error) {
			if slices.Contains(req.Users, cm.User()) {
				return nil, nil
			}
			return nil, errors.New("unknown user")
		},
	}
	cfg.AddHostKey(signer)
	sc, chans, reqs, err := ssh.NewServerConn(st, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "no")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for r := range creqs {
				if r.Type != "exec" {
					_ = r.Reply(false, nil)
					continue
				}
				var p struct{ Cmd string }
				if ssh.Unmarshal(r.Payload, &p) != nil {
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

// withSSHDriver gives the manager an sshSrvDriver over the fake driver of the
// environment. The SSH server feature is on.
func withSSHDriver(st *sshGuestState) envOpt {
	return func(te *testEnv, o *Options) {
		st.feature.Store(true)
		o.Drivers = map[string]backend.Driver{"gvisor": &sshSrvDriver{fakeDriver: te.drv, ssh: st}}
	}
}

// withLogger sets the logger of the manager.
func withLogger(l *slog.Logger) envOpt {
	return func(_ *testEnv, o *Options) { o.Logger = l }
}

// sshExec runs cmd as user over conn and returns the output. hostKey is the
// public key that the client accepts.
func sshExec(t *testing.T, conn net.Conn, user string, hostKey ssh.PublicKey, cmd string) (string, error) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	cfg := &ssh.ClientConfig{User: user, HostKeyCallback: ssh.FixedHostKey(hostKey), Timeout: 10 * time.Second}
	cc, chans, reqs, err := ssh.NewClientConn(conn, "sandbox", cfg)
	if err != nil {
		return "", err
	}
	c := ssh.NewClient(cc, chans, reqs)
	defer c.Close()
	sess, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()
	out, err := sess.Output(cmd)
	return string(out), err
}

func TestSSHHostKeyFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "box")
	k1, err := loadOrMakeHostKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, sshHostKeyFile)
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if goruntime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", fi.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n")) {
		t.Errorf("the file is not an OpenSSH key: %.40q", data)
	}
	if err := (&guestproto.SSHServe{HostKey: data, Users: []string{"agent"}}).Validate(); err != nil {
		t.Errorf("the guest protocol refuses the key: %v", err)
	}
	k2, err := loadOrMakeHostKey(dir)
	if err != nil || !k1.Equal(k2) {
		t.Fatalf("second read: equal %v, %v", k1.Equal(k2), err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("the folder has %d entries, want only the key", len(entries))
	}

	// Calls at the same time for a new folder make one key.
	dir2 := filepath.Join(t.TempDir(), "race")
	keys := make([][]byte, 8)
	var wg sync.WaitGroup
	for i := range keys {
		wg.Go(func() {
			k, err := loadOrMakeHostKey(dir2)
			if err != nil {
				t.Error(err)
				return
			}
			keys[i] = k
		})
	}
	wg.Wait()
	for i := range keys {
		if !bytes.Equal(keys[i], keys[0]) {
			t.Fatalf("call %d made another key", i)
		}
	}
}

func TestSSHHostKeyFileBad(t *testing.T) {
	const marker = "do-not-show-this-content"
	cases := map[string]func(t *testing.T, path string){
		"not a key": func(t *testing.T, path string) {
			writeTestFile(t, path, "-----BEGIN OPENSSH PRIVATE KEY-----\n"+marker+"\n-----END OPENSSH PRIVATE KEY-----\n")
		},
		"other block": func(t *testing.T, path string) {
			writeTestFile(t, path, "-----BEGIN RSA PRIVATE KEY-----\n"+marker+"\n-----END RSA PRIVATE KEY-----\n")
		},
		"too large": func(t *testing.T, path string) {
			writeTestFile(t, path, strings.Repeat(marker, guestproto.MaxSSHHostKey/len(marker)+2))
		},
		"folder": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"link": func(t *testing.T, path string) {
			other := filepath.Join(filepath.Dir(path), "other")
			k, err := loadOrMakeHostKey(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			pemKey, _ := marshalHostKey(k)
			writeTestFile(t, other, string(pemKey))
			if err := os.Symlink("other", path); err != nil {
				t.Skip("no symbolic links:", err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, sshHostKeyFile)
			setup(t, path)
			_, err := loadOrMakeHostKey(dir)
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), marker) {
				t.Errorf("the error quotes the file: %v", err)
			}
		})
	}
}

func writeTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSSHEndpoint(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true})
	ctx := context.Background()
	ep, err := te.m.SSHEndpoint(ctx, sb.Name)
	if err != nil {
		t.Fatal(err)
	}
	if ep.Sandbox != sb.Name || !ep.Running || ep.Workdir != sb.Workdir {
		t.Errorf("endpoint %+v", ep)
	}
	if len(ep.Users) == 0 || len(ep.Users) > guestproto.MaxSSHUsers || ep.Users[0] != ep.User || !slices.Contains(ep.Users, "root") {
		t.Errorf("users %q, default %q", ep.Users, ep.User)
	}
	pub, _, _, rest, err := ssh.ParseAuthorizedKey([]byte(ep.HostKey))
	if err != nil || len(rest) != 0 || pub.Type() != ssh.KeyAlgoED25519 {
		t.Fatalf("host key %q: %v", ep.HostKey, err)
	}
	if ssh.FingerprintSHA256(pub) != ep.Fingerprint || !strings.HasPrefix(ep.Fingerprint, "SHA256:") {
		t.Errorf("fingerprint %q", ep.Fingerprint)
	}
	keyFile := filepath.Join(te.paths.SandboxDataDir(sb.ID), sshHostKeyFile)
	if _, err := os.Stat(keyFile); err != nil {
		t.Fatalf("no host key file: %v", err)
	}

	// The key stays the same, also by ID and after a stop.
	te.mustOp(te.m.Stop(ctx, sb.ID, time.Second))
	ep2, err := te.m.SSHEndpoint(ctx, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ep2.HostKey != ep.HostKey || ep2.Running {
		t.Errorf("after the stop: %+v", ep2)
	}

	// The remove deletes the key.
	te.mustOp(te.m.Remove(ctx, sb.ID, true))
	if _, err := os.Stat(keyFile); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the host key file stays after the remove: %v", err)
	}
	_, err = te.m.SSHEndpoint(ctx, sb.Name)
	wantCode(t, err, CodeNotFound)
}

func TestSSHUsers(t *testing.T) {
	for in, want := range map[string][]string{
		"agent": {"agent", "root"},
		"root":  {"root"},
		"":      {"root"},
	} {
		if got := sshUsers(in); !slices.Equal(got, want) {
			t.Errorf("sshUsers(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDialSSH(t *testing.T) {
	st := &sshGuestState{}
	var logs syncBuf
	te := newTestEnv(t, withSSHDriver(st), withLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	evs, unsub := te.bus.Subscribe(events.Filter{Types: []string{events.TypeSSHSession}})
	defer unsub()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true})
	ctx := context.Background()
	ep, err := te.m.SSHEndpoint(ctx, sb.Name)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(ep.HostKey))
	if err != nil {
		t.Fatal(err)
	}

	conn, err := te.m.DialSSH(ctx, sb.Name)
	if err != nil {
		t.Fatal(err)
	}
	out, err := sshExec(t, conn, ep.User, pub, "uname -a")
	if err != nil {
		t.Fatalf("ssh: %v", err)
	}
	if out != ep.User+" ran uname -a" {
		t.Errorf("output %q", out)
	}
	conn.Close()
	conn.Close() // a second close changes nothing

	reqs := st.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d SSH requests, want 1", len(reqs))
	}
	if !slices.Equal(reqs[0].Users, ep.Users) {
		t.Errorf("users of the request %q, want %q", reqs[0].Users, ep.Users)
	}
	signer, err := ssh.ParsePrivateKey(reqs[0].HostKey)
	if err != nil || !bytes.Equal(signer.PublicKey().Marshal(), pub.Marshal()) {
		t.Errorf("the request has another host key: %v", err)
	}

	// The opened and the closed event, with no content.
	var got []events.Event
	timeout := time.After(10 * time.Second)
	for len(got) < 2 {
		select {
		case ev := <-evs:
			got = append(got, ev)
		case <-timeout:
			t.Fatalf("got %d ssh.session events, want 2", len(got))
		}
	}
	opened, okO := got[0].Data.(events.SSHSessionEvent)
	closed, okC := got[1].Data.(events.SSHSessionEvent)
	if !okO || !okC || got[0].Sandbox != sb.Name || opened.Sandbox != sb.ID || opened.State != events.SSHSessionOpened || opened.Session == "" {
		t.Fatalf("opened event %+v", got[0])
	}
	if closed.State != events.SSHSessionClosed || closed.Session != opened.Session || closed.BytesIn <= 0 || closed.BytesOut <= 0 || closed.Error != "" {
		t.Errorf("closed event %+v", closed)
	}
	js, _ := json.Marshal(got)
	keyBody := strings.Fields(ep.HostKey)[1]
	for _, bad := range []string{"PRIVATE KEY", string(reqs[0].HostKey), "uname", keyBody} {
		if strings.Contains(string(js), bad) {
			t.Errorf("the events have %q", bad)
		}
		if strings.Contains(logs.String(), bad) {
			t.Errorf("the log has %q", bad)
		}
	}
	if !strings.Contains(logs.String(), "SSH connection closed") {
		t.Errorf("no debug line for the closed connection:\n%s", logs.String())
	}

	// The root user works too, and another user does not.
	conn, err = te.m.DialSSH(ctx, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := sshExec(t, conn, "root", pub, "id"); err != nil || out != "root ran id" {
		t.Errorf("root: %q, %v", out, err)
	}
	conn.Close()
	conn, err = te.m.DialSSH(ctx, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sshExec(t, conn, "nobody", pub, "id"); err == nil {
		t.Error("the user nobody could log in")
	}
	conn.Close()

	// A client that pins another key refuses the server.
	other, err := loadOrMakeHostKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _ := ssh.NewPublicKey(other.Public())
	conn, err = te.m.DialSSH(ctx, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sshExec(t, conn, ep.User, otherPub, "id"); err == nil {
		t.Error("the client accepted another host key")
	}
	conn.Close()
}

// syncBuf is a bytes.Buffer for a logger of several goroutines.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestDialSSHErrors(t *testing.T) {
	st := &sshGuestState{}
	te := newTestEnv(t, withSSHDriver(st))
	ctx := context.Background()

	_, err := te.m.DialSSH(ctx, "nosuch")
	wantCode(t, err, CodeNotFound)

	stopped := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "stopped")})
	_, err = te.m.DialSSH(ctx, stopped.Name)
	if e := wantCode(t, err, CodeConflict); !strings.Contains(e.Message, "not running") {
		t.Errorf("stopped: %+v", e)
	}

	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true})

	// The guest agent refuses the connection: the text is cleaned.
	bad := "no SSH for you\x1b[2J"
	st.fail.Store(&bad)
	_, err = te.m.DialSSH(ctx, sb.Name)
	e := wantCode(t, err, CodeUnavailable)
	if strings.Contains(e.Message, "\x1b") || !strings.Contains(e.Message, "no SSH for you") {
		t.Errorf("refused: %+v", e)
	}
	st.fail.Store(nil)

	// A guest agent that lists the feature but does not know the call.
	unknown := fmt.Sprintf("unknown operation %q", guestproto.OpSSHServe)
	st.fail.Store(&unknown)
	_, err = te.m.DialSSH(ctx, sb.Name)
	if e := wantCode(t, err, CodeUnavailable); e.Hint != sshOldGuestHint {
		t.Errorf("unknown call: %+v", e)
	}
	st.fail.Store(nil)

	// No slot stays in use after the errors.
	for range MaxSSHServerConns {
		conn, err := te.m.DialSSH(ctx, sb.Name)
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
	}
}

func TestDialSSHOldGuest(t *testing.T) {
	st := &sshGuestState{}
	te := newTestEnv(t, withSSHDriver(st))
	st.feature.Store(false)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true})
	_, err := te.m.DialSSH(context.Background(), sb.Name)
	e := wantCode(t, err, CodeUnavailable)
	if e.Hint != sshOldGuestHint || !strings.Contains(e.Message, "no SSH server") {
		t.Errorf("old guest agent: %+v", e)
	}
	if n := len(st.requests()); n != 0 {
		t.Errorf("the daemon sent %d SSH requests to a guest agent with no SSH server", n)
	}
}

func TestDialSSHLimit(t *testing.T) {
	st := &sshGuestState{}
	hold := func(_ guestproto.SSHServe, c net.Conn) { _, _ = io.Copy(io.Discard, c) }
	st.serve.Store(&hold)
	te := newTestEnv(t, withSSHDriver(st))
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true})
	ctx := context.Background()
	var conns []net.Conn
	defer func() {
		for _, c := range conns {
			c.Close()
		}
	}()
	for range MaxSSHServerConns {
		c, err := te.m.DialSSH(ctx, sb.Name)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	_, err := te.m.DialSSH(ctx, sb.Name)
	if e := wantCode(t, err, CodeUnavailable); !strings.Contains(e.Message, "32 open SSH connections") || e.Hint == "" {
		t.Errorf("over the limit: %+v", e)
	}
	conns[0].Close()
	c, err := te.m.DialSSH(ctx, sb.Name)
	if err != nil {
		t.Fatalf("after a close: %v", err)
	}
	conns[0] = c
}

func TestDialSSHStop(t *testing.T) {
	st := &sshGuestState{}
	hold := func(_ guestproto.SSHServe, c net.Conn) { _, _ = io.Copy(c, c) }
	st.serve.Store(&hold)
	te := newTestEnv(t, withSSHDriver(st))
	evs, unsub := te.bus.Subscribe(events.Filter{Types: []string{events.TypeSSHSession}})
	defer unsub()
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web"), Start: true})
	ctx := context.Background()
	conn, err := te.m.DialSSH(ctx, sb.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q, %v", buf, err)
	}
	te.mi.mu.Lock()
	rt := te.mi.byID[sb.ID].rt
	te.mi.mu.Unlock()

	te.mustOp(te.m.Stop(ctx, sb.ID, time.Second))
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Read(buf); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read after the stop: %v", err)
	}
	var closed events.SSHSessionEvent
	timeout := time.After(10 * time.Second)
	for closed.State != events.SSHSessionClosed {
		select {
		case ev := <-evs:
			closed, _ = ev.Data.(events.SSHSessionEvent)
		case <-timeout:
			t.Fatal("no closed event")
		}
	}
	if closed.Error != "the sandbox stopped" || closed.BytesIn != 4 || closed.BytesOut != 4 {
		t.Errorf("closed event %+v", closed)
	}
	eventually(t, "the SSH table drops the runtime", func() bool {
		sshServers.mu.Lock()
		defer sshServers.mu.Unlock()
		_, ok := sshServers.m[rt]
		return !ok
	})
	eventually(t, "the guest ends the SSH stream", func() bool { return st.open.Load() == 0 })
	_, err = te.m.DialSSH(ctx, sb.Name)
	wantCode(t, err, CodeConflict)
}

func TestSSHConnEndedRuntime(t *testing.T) {
	// A stream that the guest gives after the end of the runtime closes at
	// once, with no data race on the close of the runtime end.
	te := newTestEnv(t)
	evs, unsub := te.bus.Subscribe(events.Filter{Types: []string{events.TypeSSHSession}})
	defer unsub()
	for range 20 {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		rt := &runtime{ctx: ctx}
		srv := &sshServerRun{}
		if !srv.acquire() {
			t.Fatal("no slot")
		}
		daemon, guest := net.Pipe()
		c := te.mi.openSSHConn(rt, srv, &Sandbox{ID: "0123456789ab", Name: "box"}, daemon)
		if _, err := guest.Read(make([]byte, 1)); err == nil {
			t.Fatal("the guest stream stays open")
		}
		var closed events.SSHSessionEvent
		timeout := time.After(10 * time.Second)
		for closed.State != events.SSHSessionClosed {
			select {
			case ev := <-evs:
				closed, _ = ev.Data.(events.SSHSessionEvent)
			case <-timeout:
				t.Fatal("no closed event")
			}
		}
		if closed.Error != "the sandbox stopped" {
			t.Errorf("closed event %+v", closed)
		}
		if n := srv.open.Load(); n != 0 {
			t.Errorf("%d slots stay in use", n)
		}
		_ = c.Close()
		if n := srv.open.Load(); n != 0 {
			t.Errorf("a second close released the slot again: %d", n)
		}
	}
}

func TestSSHConnGuestCloseInStop(t *testing.T) {
	// In a stop, the guest can close the stream after the shutdown call
	// and before the end of the runtime. The closed event still reports
	// the stop.
	te := newTestEnv(t)
	evs, unsub := te.bus.Subscribe(events.Filter{Types: []string{events.TypeSSHSession}})
	defer unsub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt := &runtime{ctx: ctx}
	srv := &sshServerRun{}
	if !srv.acquire() {
		t.Fatal("no slot")
	}
	daemon, guest := net.Pipe()
	c := te.mi.openSSHConn(rt, srv, &Sandbox{ID: "0123456789ab", Name: "box"}, daemon)
	rt.stopping.Store(true)
	_ = guest.Close()
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("read after the close of the guest: no error")
	}
	_ = c.Close()
	var closed events.SSHSessionEvent
	timeout := time.After(10 * time.Second)
	for closed.State != events.SSHSessionClosed {
		select {
		case ev := <-evs:
			closed, _ = ev.Data.(events.SSHSessionEvent)
		case <-timeout:
			t.Fatal("no closed event")
		}
	}
	if closed.Error != "the sandbox stopped" {
		t.Errorf("closed event %+v, want the error of a stop", closed)
	}
	if n := srv.open.Load(); n != 0 {
		t.Errorf("%d slots stay in use", n)
	}
}

func TestSSHHostKeyRemove(t *testing.T) {
	// A new key needs the review lock: a remove holds it while the
	// folders go. A key that exists needs no lock.
	te := newTestEnv(t)
	ctx := context.Background()
	entryOf := func(id string) *entry {
		te.mi.mu.Lock()
		defer te.mi.mu.Unlock()
		return te.mi.byID[id]
	}

	// A key that exists: SSHEndpoint does not wait for the lock, for
	// example while a review apply holds it.
	web := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "web")})
	ep, err := te.m.SSHEndpoint(ctx, web.Name)
	if err != nil {
		t.Fatal(err)
	}
	e := entryOf(web.ID)
	if err := lockReview(ctx, e); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	ep2, err := te.m.SSHEndpoint(cctx, web.Name)
	cancel()
	unlockReview(e)
	if err != nil || ep2.HostKey != ep.HostKey {
		t.Fatalf("with the review lock held: %+v, %v", ep2, err)
	}

	// No key yet: SSHEndpoint waits for the lock, and a context that ends
	// stops the wait.
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "new")})
	e = entryOf(sb.ID)
	if err := lockReview(ctx, e); err != nil {
		t.Fatal(err)
	}
	cctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
	_, err = te.m.SSHEndpoint(cctx, sb.Name)
	cancel()
	wantCode(t, err, CodeUnavailable)

	done := make(chan error, 1)
	go func() {
		_, err := te.m.SSHEndpoint(ctx, sb.Name)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("SSHEndpoint did not wait for the review lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	// The steps of doRemove under the lock.
	te.mi.setState(e, StateRemoving, "")
	dir := te.paths.SandboxDataDir(sb.ID)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	unlockReview(e)
	select {
	case err := <-done:
		wantCode(t, err, CodeConflict)
	case <-time.After(10 * time.Second):
		t.Fatal("SSHEndpoint did not return")
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the data folder of the removed sandbox came back: %v", err)
	}
}
