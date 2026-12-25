//go:build linux

package agent

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// startSSHGuest starts a guest with Config.SSHAgent set, and waits for the
// boot steps. The guest root has a short path, because the path of a Unix
// socket has at most 107 bytes. prep can change the guest root before the
// guest starts.
func startSSHGuest(t *testing.T, prep func(s sysRoot)) (*testGuest, sysRoot) {
	t.Helper()
	return startSSHGuestWith(t, guestproto.Config{SSHAgent: true}, prep)
}

// startSSHGuestWith is startSSHGuest with the config cfg.
func startSSHGuestWith(t *testing.T, cfg guestproto.Config, prep func(s sysRoot)) (*testGuest, sysRoot) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := sysRoot(dir)
	writeTestFile(t, s.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\n", 0o644)
	writeTestFile(t, s.path("/etc/group"), "root:x:0:\n", 0o644)
	if prep != nil {
		prep(s)
	}
	g := startGuest(t, cfg, func(o *options) { o.root = s })
	waitBoot(t, g)
	return g, s
}

// waitBoot waits until the boot steps of the guest end.
func waitBoot(t *testing.T, g *testGuest) {
	t.Helper()
	select {
	case <-g.agent.ready:
	case <-time.After(30 * time.Second):
		t.Fatal("the boot steps did not end")
	}
}

// waitFor waits until cond is true.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// dialSSH connects to the SSH agent socket of the guest, as a guest
// program does.
func dialSSH(t *testing.T, s sysRoot) *net.UnixConn {
	t.Helper()
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: s.path(guestproto.SSHAgentSocket), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// acceptStream makes an accept call, as the daemon does. The guest must
// answer at once.
func acceptStream(t *testing.T, g *testGuest) net.Conn {
	t.Helper()
	type result struct {
		st   net.Conn
		resp guestproto.Response
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		st, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpSSHAgentAccept})
		ch <- result{st, resp, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil || !r.resp.OK {
			t.Fatalf("accept: %+v, %v", r.resp, r.err)
		}
		t.Cleanup(func() { r.st.Close() })
		return r.st
	case <-time.After(5 * time.Second):
		t.Fatal("the accept call got no answer")
		return nil
	}
}

// readConnInfo reads the SSHAgentConn frame of an accept stream.
func readConnInfo(t *testing.T, st net.Conn) guestproto.SSHAgentConn {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer st.SetReadDeadline(time.Time{})
	var info guestproto.SSHAgentConn
	if err := guestproto.ReadJSON(st, &info); err != nil {
		t.Fatalf("read the SSHAgentConn frame: %v", err)
	}
	return info
}

// readExactly reads n bytes from c.
func readExactly(t *testing.T, c net.Conn, n int) string {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer c.SetReadDeadline(time.Time{})
	buf := make([]byte, n)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("read %d bytes: %v", n, err)
	}
	return string(buf)
}

// expectEOF checks that the next read of c gives EOF.
func expectEOF(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer c.SetReadDeadline(time.Time{})
	var b [1]byte
	if n, err := c.Read(b[:]); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("read gave %d bytes and %v, want EOF", n, err)
	}
}

// closedByPeer tells if the peer closes c in the time d. A read timeout
// means that the connection is still open.
func closedByPeer(c net.Conn, d time.Duration) bool {
	_ = c.SetReadDeadline(time.Now().Add(d))
	defer c.SetReadDeadline(time.Time{})
	var b [1]byte
	_, err := c.Read(b[:])
	return err != nil && !errors.Is(err, os.ErrDeadlineExceeded)
}

// wantSSHUser is the user name in the SSHAgentConn of the test process.
// As root, it is root. With no root, the test process has the UID of the
// agent user.
func wantSSHUser() string {
	if os.Geteuid() == 0 {
		return "root"
	}
	name, _, _ := agentUserForTest()
	return name
}

// The socket folder has mode 0700, the socket has mode 0600, and the agent
// user owns both. The hello answer lists the feature.
func TestSSHAgentSocket(t *testing.T) {
	g, s := startSSHGuest(t, nil)
	_, uid, gid := agentUserForTest()
	for _, c := range []struct {
		path string
		typ  fs.FileMode
		perm fs.FileMode
	}{
		{guestproto.SSHAgentSocketDir, fs.ModeDir, 0o700},
		{guestproto.SSHAgentSocket, fs.ModeSocket, 0o600},
	} {
		fi, err := os.Lstat(s.path(c.path))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Type() != c.typ || fi.Mode().Perm() != c.perm {
			t.Errorf("%s has the mode %v, want %v with %v", c.path, fi.Mode(), c.typ, c.perm)
		}
		st := fi.Sys().(*syscall.Stat_t)
		if int(st.Uid) != uid || int(st.Gid) != gid {
			t.Errorf("%s belongs to %d:%d, want %d:%d", c.path, st.Uid, st.Gid, uid, gid)
		}
	}
	if resp := g.call(guestproto.Request{Op: guestproto.OpHello}); !slices.Contains(resp.Features, guestproto.FeatureSSHAgent) {
		t.Errorf("hello lists the features %q, want %q in them", resp.Features, guestproto.FeatureSSHAgent)
	}
	if !strings.Contains(g.log.String(), "the SSH agent socket is at "+guestproto.SSHAgentSocket) {
		t.Errorf("the log does not tell the socket:\n%s", g.log.String())
	}
}

// A socket folder that exists, for example a tmpfs mount, gets mode 0700.
// A socket that an earlier boot left is replaced.
func TestSSHAgentSocketExists(t *testing.T) {
	g, s := startSSHGuest(t, func(s sysRoot) {
		dir := s.path(guestproto.SSHAgentSocketDir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: s.path(guestproto.SSHAgentSocket), Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		ln.SetUnlinkOnClose(false)
		ln.Close()
	})
	fi, err := os.Lstat(s.path(guestproto.SSHAgentSocketDir))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("the folder: %v, %v; want mode 0700", fi.Mode(), err)
	}
	st := acceptStream(t, g)
	dialSSH(t, s)
	if info := readConnInfo(t, st); info.PID != os.Getpid() {
		t.Fatalf("got %+v, want PID %d", info, os.Getpid())
	}
}

// A socket folder that is a symbolic link, or a socket path that is not a
// socket, stops the boot step. The accept calls then get a clear error.
func TestSSHAgentSocketRefused(t *testing.T) {
	cases := []struct {
		name  string
		prep  func(t *testing.T, s sysRoot)
		check func(t *testing.T, s sysRoot)
	}{
		{
			name: "folder link",
			prep: func(t *testing.T, s sysRoot) {
				if err := os.MkdirAll(s.path("/other"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(s.path("/other"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.MkdirAll(s.path("/run"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(s.path("/other"), s.path(guestproto.SSHAgentSocketDir)); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, s sysRoot) {
				fi, err := os.Stat(s.path("/other"))
				if err != nil || fi.Mode().Perm() != 0o755 {
					t.Errorf("the link target changed: %v, %v", fi.Mode(), err)
				}
				if ents, _ := os.ReadDir(s.path("/other")); len(ents) != 0 {
					t.Errorf("the link target has %d entries", len(ents))
				}
			},
		},
		{
			name: "socket file",
			prep: func(t *testing.T, s sysRoot) {
				writeTestFile(t, s.path(guestproto.SSHAgentSocket), "data", 0o644)
			},
			check: func(t *testing.T, s sysRoot) {
				if got := readTestFile(t, s.path(guestproto.SSHAgentSocket)); got != "data" {
					t.Errorf("the file has %q, want %q", got, "data")
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g, s := startSSHGuest(t, func(s sysRoot) { tc.prep(t, s) })
			resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpSSHAgentAccept})
			want := "the guest agent could not make the SSH agent socket " + guestproto.SSHAgentSocket
			if err == nil || resp.OK || resp.Error != want {
				t.Errorf("accept: %+v, %v; want the error %q", resp, err, want)
			}
			if !strings.Contains(g.log.String(), "make the SSH agent socket "+guestproto.SSHAgentSocket+": ") {
				t.Errorf("the log has no error:\n%s", g.log.String())
			}
			tc.check(t, s)
			if resp := g.call(guestproto.Request{Op: guestproto.OpHealth}); !resp.OK {
				t.Errorf("health: %+v", resp)
			}
		})
	}
}

// With no Config.SSHAgent, the guest makes no socket, and an accept call
// gets a clear error. The hello answer still lists the feature, because
// the guest agent supports it.
func TestSSHAgentOff(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	waitBoot(t, g)
	if g.agent.sys.exists(guestproto.SSHAgentSocketDir) {
		t.Errorf("%s exists", guestproto.SSHAgentSocketDir)
	}
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpSSHAgentAccept})
	want := "SSH agent forwarding is off in this sandbox"
	if err == nil || resp.OK || resp.Error != want {
		t.Errorf("accept: %+v, %v; want the error %q", resp, err, want)
	}
	if resp := g.call(guestproto.Request{Op: guestproto.OpHello}); !slices.Contains(resp.Features, guestproto.FeatureSSHAgent) {
		t.Errorf("hello lists the features %q, want %q in them", resp.Features, guestproto.FeatureSSHAgent)
	}
}

// An accept call over the guest protocol: the guest answers at once, then
// writes the SSHAgentConn of the guest program, then carries bytes in both
// directions. Each side can close its write side and still read.
func TestSSHAgentAccept(t *testing.T) {
	g, s := startSSHGuest(t, nil)
	for round := range 2 {
		st := acceptStream(t, g)
		c := dialSSH(t, s)
		info := readConnInfo(t, st)
		want := guestproto.SSHAgentConn{PID: os.Getpid(), Command: processCommand("/proc", os.Getpid()), User: wantSSHUser()}
		if info != want || info.Command == "" {
			t.Fatalf("round %d: got %+v, want %+v", round, info, want)
		}
		if _, err := c.Write([]byte("request")); err != nil {
			t.Fatal(err)
		}
		if got := readExactly(t, st, 7); got != "request" {
			t.Fatalf("the daemon read %q", got)
		}
		if _, err := st.Write([]byte("answer")); err != nil {
			t.Fatal(err)
		}
		if got := readExactly(t, c, 6); got != "answer" {
			t.Fatalf("the guest program read %q", got)
		}
		// The guest program closes its write side. The daemon reads EOF and
		// can still write.
		if err := c.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		expectEOF(t, st)
		if _, err := st.Write([]byte("late")); err != nil {
			t.Fatal(err)
		}
		if got := readExactly(t, c, 4); got != "late" {
			t.Fatalf("the guest program read %q", got)
		}
		// The daemon closes its write side. The guest program reads EOF.
		st.Close()
		expectEOF(t, c)
	}
}

// An accept call over net.Pipe. A call that the daemon ends before a guest
// program connects takes no connection. The relay ends when the guest
// program closes the connection.
func TestSSHAgentAcceptPipe(t *testing.T) {
	g, s := startSSHGuest(t, nil)
	run := func(st net.Conn) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer st.Close()
			g.agent.sshAgentAccept(guestproto.Request{Op: guestproto.OpSSHAgentAccept}, st)
		}()
		return done
	}
	wait := func(done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the accept call did not end")
		}
	}
	readOK := func(d net.Conn) {
		t.Helper()
		_ = d.SetReadDeadline(time.Now().Add(5 * time.Second))
		var resp guestproto.Response
		if err := guestproto.ReadJSON(d, &resp); err != nil || !resp.OK {
			t.Fatalf("accept: %+v, %v", resp, err)
		}
		_ = d.SetReadDeadline(time.Time{})
	}

	d, gs := net.Pipe()
	done := run(gs)
	readOK(d)
	d.Close()
	wait(done)

	c := dialSSH(t, s)
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	d, gs = net.Pipe()
	defer d.Close()
	done = run(gs)
	readOK(d)
	if info := readConnInfo(t, d); info.PID != os.Getpid() || info.User != wantSSHUser() {
		t.Fatalf("got %+v", info)
	}
	if got := readExactly(t, d, 1); got != "x" {
		t.Fatalf("the daemon read %q", got)
	}
	if _, err := d.Write([]byte("y")); err != nil {
		t.Fatal(err)
	}
	if got := readExactly(t, c, 1); got != "y" {
		t.Fatalf("the guest program read %q", got)
	}
	c.Close()
	expectEOF(t, d)
	wait(done)
}

// At most sshAgentQueue guest connections wait for an accept call. A
// connection over the limit is closed at once. The accept calls take the
// connections in the sequence that they came.
func TestSSHAgentQueueLimit(t *testing.T) {
	g, s := startSSHGuest(t, nil)
	l := g.agent.sshAgentListener()
	queued := func() int {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.waiting)
	}
	var conns []*net.UnixConn
	for i := range sshAgentQueue {
		c := dialSSH(t, s)
		if _, err := c.Write([]byte{byte('a' + i)}); err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
	}
	waitFor(t, "the queue is full", func() bool { return queued() == sshAgentQueue })
	for range 2 {
		if extra := dialSSH(t, s); !closedByPeer(extra, 10*time.Second) {
			t.Fatal("a connection over the limit stays open")
		}
	}
	for i, c := range conns {
		if closedByPeer(c, 50*time.Millisecond) {
			t.Fatalf("connection %d in the queue was closed", i)
		}
	}
	if n := strings.Count(g.log.String(), "connections wait for the daemon; closed a new connection"); n != 1 {
		t.Errorf("the log tells %d times about the closed connections, want 1:\n%s", n, g.log.String())
	}

	// A free place in the queue takes a new connection.
	st := acceptStream(t, g)
	readConnInfo(t, st)
	if got := readExactly(t, st, 1); got != "a" {
		t.Fatalf("the first accept call got the connection %q, want a", got)
	}
	last := dialSSH(t, s)
	if _, err := last.Write([]byte("z")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the new connection waits", func() bool { return queued() == sshAgentQueue })
	for i := 1; i <= sshAgentQueue; i++ {
		want := "z"
		if i < sshAgentQueue {
			want = string(rune('a' + i))
		}
		st := acceptStream(t, g)
		readConnInfo(t, st)
		if got := readExactly(t, st, 1); got != want {
			t.Fatalf("accept call %d got the connection %q, want %q", i+1, got, want)
		}
	}
	if n := queued(); n != 0 {
		t.Fatalf("%d connections wait, want 0", n)
	}
}

// A guest connection that waits longer than sshAgentMaxWait is closed. A
// later connection works. The wait is 1 second, so that an accept call on a
// slow test host takes the later connection before its wait ends.
func TestSSHAgentQueueWait(t *testing.T) {
	old := sshAgentMaxWait
	sshAgentMaxWait = time.Second
	t.Cleanup(func() { sshAgentMaxWait = old })
	g, s := startSSHGuest(t, nil)

	c := dialSSH(t, s)
	if !closedByPeer(c, 10*time.Second) {
		t.Fatal("the connection stays open after the wait")
	}
	waitFor(t, "the log line", func() bool {
		return strings.Contains(g.log.String(), "a connection waited 1s for the daemon; closed it")
	})
	st := acceptStream(t, g)
	c = dialSSH(t, s)
	if info := readConnInfo(t, st); info.PID != os.Getpid() {
		t.Fatalf("got %+v", info)
	}
	if _, err := c.Write([]byte("k")); err != nil {
		t.Fatal(err)
	}
	if got := readExactly(t, st, 1); got != "k" {
		t.Fatalf("the daemon read %q", got)
	}
}

// At shutdown the guest closes the connections in the queue and the
// socket.
func TestSSHAgentShutdown(t *testing.T) {
	g, s := startSSHGuest(t, nil)
	c := dialSSH(t, s)
	l := g.agent.sshAgentListener()
	waitFor(t, "the connection waits", func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return len(l.waiting) == 1
	})
	g.stop()
	if !closedByPeer(c, 10*time.Second) {
		t.Fatal("the connection stays open after the shutdown")
	}
	waitFor(t, "the listener stops", func() bool {
		return g.agent.sshAgentListener() == nil && !s.exists(guestproto.SSHAgentSocket)
	})
	// An accept call after the shutdown gets the shutdown error, not the
	// error of a boot step that failed.
	d, gs := net.Pipe()
	defer d.Close()
	go func() {
		defer gs.Close()
		g.agent.sshAgentAccept(guestproto.Request{Op: guestproto.OpSSHAgentAccept}, gs)
	}()
	_ = d.SetReadDeadline(time.Now().Add(5 * time.Second))
	var resp guestproto.Response
	if err := guestproto.ReadJSON(d, &resp); err != nil || resp.OK || resp.Error != "the guest is shutting down" {
		t.Errorf("accept after the shutdown: %+v, %v", resp, err)
	}
}

func TestSSHPeerInfo(t *testing.T) {
	proc := t.TempDir()
	writeTestFile(t, filepath.Join(proc, "42/cmdline"), "ssh\x00-T\x00git@github.com\x00", 0o644)
	writeTestFile(t, filepath.Join(proc, "43/cmdline"), "", 0o644)
	writeTestFile(t, filepath.Join(proc, "43/comm"), "kworker\n", 0o644)
	writeTestFile(t, filepath.Join(proc, "44/cmdline"), "git\x00\x1b]0;title\x07\x00"+strings.Repeat("a", 1000), 0o644)
	s := sysRoot(t.TempDir())
	long := strings.Repeat("é", 40)
	writeTestFile(t, s.path("/etc/passwd"),
		"root:x:0:0::/root:/bin/sh\nev\x1bil:x:1000:1000::/:/bin/sh\n"+long+":x:1001:1001::/:/bin/sh\n", 0o644)
	cases := []struct {
		pid  int32
		uid  uint32
		want guestproto.SSHAgentConn
	}{
		{42, 0, guestproto.SSHAgentConn{PID: 42, Command: "ssh -T git@github.com", User: "root"}},
		{43, 1000, guestproto.SSHAgentConn{PID: 43, Command: "[kworker]", User: "ev?il"}},
		{0, 1001, guestproto.SSHAgentConn{User: strings.Repeat("é", maxSSHUserLen/2)}},
		{-1, 5000, guestproto.SSHAgentConn{User: "5000"}},
		{45, 0, guestproto.SSHAgentConn{PID: 45, User: "root"}},
	}
	for _, c := range cases {
		if got := sshPeerInfo(proc, s, c.pid, c.uid); got != c.want {
			t.Errorf("sshPeerInfo(%d, %d) = %+v, want %+v", c.pid, c.uid, got, c.want)
		}
	}
	got := sshPeerInfo(proc, s, 44, 0)
	if !strings.HasPrefix(got.Command, "git ?]0;title? aaa") || len(got.Command) != maxCommandLen {
		t.Errorf("sshPeerInfo(44) has the command %q (%d bytes)", got.Command, len(got.Command))
	}
}

// checkGuestText checks a text field of an SSHAgentConn: valid UTF-8, no
// control characters, and at most limit bytes.
func checkGuestText(t *testing.T, field, s string, limit int) {
	t.Helper()
	if !utf8.ValidString(s) {
		t.Fatalf("the %s %q is not valid UTF-8", field, s)
	}
	if len(s) > limit {
		t.Fatalf("the %s has %d bytes, more than %d", field, len(s), limit)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			t.Fatalf("the %s %q has the control character %U", field, s, r)
		}
	}
}

// FuzzSSHPeerInfo reads fuzzed process files and a fuzzed passwd file of
// the guest, as the guest agent does for each connection to the SSH agent
// socket.
func FuzzSSHPeerInfo(f *testing.F) {
	f.Add([]byte("ssh\x00-T\x00git@github.com\x00"), []byte("ssh\n"), []byte("agent:x:1000:1000::/home/agent:/bin/sh\n"), uint32(1000))
	f.Add([]byte{}, []byte("\x1b[31m\n"), []byte("\xff\xfe:x:7:7::/:/bin/sh\n"), uint32(7))
	f.Add(bytes.Repeat([]byte("\u202e\x00\xc2"), 300), []byte{}, []byte(strings.Repeat("\u009b", 100)+":x:0:0::/:/bin/sh"), uint32(0))
	proc := f.TempDir()
	s := sysRoot(f.TempDir())
	if err := os.MkdirAll(filepath.Join(proc, "42"), 0o755); err != nil {
		f.Fatal(err)
	}
	if err := os.MkdirAll(s.path("/etc"), 0o755); err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, cmdline, comm, passwd []byte, uid uint32) {
		for p, data := range map[string][]byte{
			filepath.Join(proc, "42/cmdline"): cmdline,
			filepath.Join(proc, "42/comm"):    comm,
			s.path("/etc/passwd"):             passwd,
		} {
			if err := os.WriteFile(p, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		info := sshPeerInfo(proc, s, 42, uid)
		if info.PID != 42 {
			t.Fatalf("the PID is %d, want 42", info.PID)
		}
		checkGuestText(t, "command", info.Command, maxCommandLen)
		checkGuestText(t, "user", info.User, maxSSHUserLen)
		var buf bytes.Buffer
		if err := guestproto.WriteJSON(&buf, info); err != nil {
			t.Fatal(err)
		}
		var back guestproto.SSHAgentConn
		if err := guestproto.ReadJSON(&buf, &back); err != nil || back != info {
			t.Fatalf("the frame gives %+v, %v; want %+v", back, err, info)
		}
	})
}

// With KitConfig.SSHAgentInstallOnly, the socket serves the install hooks
// and closes at the end of kit.install: a guest program cannot connect any
// more, and an accept call stays open with no connection. Without it, the
// socket stays.
func TestSSHAgentKitInstallOnly(t *testing.T) {
	for _, installOnly := range []bool{true, false} {
		cfg := guestproto.Config{SSHAgent: true, Kit: &guestproto.KitConfig{
			SSHAgentInstallOnly: installOnly,
			Launch:              []string{"/bin/sh", "-c", "read x"},
		}}
		g, s := startSSHGuestWith(t, cfg, nil)
		if resp := g.call(guestproto.Request{Op: guestproto.OpHello}); !slices.Contains(resp.Features, guestproto.FeatureKitSSHAgent) {
			t.Fatalf("hello lists the features %q, want %q in them", resp.Features, guestproto.FeatureKitSSHAgent)
		}
		// Before the end of the install hooks, the socket works.
		st := acceptStream(t, g)
		dialSSH(t, s)
		readConnInfo(t, st)

		// An accept call that waits at the end of the install hooks ends.
		waiting := acceptStream(t, g)
		if resp := g.kitCall(guestproto.OpKitInstall); !resp.OK {
			t.Fatalf("kit.install = %+v", resp)
		}
		_, err := os.Lstat(s.path(guestproto.SSHAgentSocket))
		if !installOnly {
			if err != nil {
				t.Fatalf("the socket is gone without SSHAgentInstallOnly: %v", err)
			}
			dialSSH(t, s)
			readConnInfo(t, waiting)
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the socket is still there: %v", err)
		}
		if c, err := net.Dial("unix", s.path(guestproto.SSHAgentSocket)); err == nil {
			c.Close()
			t.Fatal("a guest program connected after the install hooks")
		}
		expectEOF(t, waiting)

		// A new accept call gets OK and no connection.
		st = acceptStream(t, g)
		_ = st.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		var ne net.Error
		if n, err := st.Read(make([]byte, 1)); n != 0 || !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("the accept call after the install hooks: %d bytes, %v", n, err)
		}
		if !strings.Contains(g.log.String(), "ssh-agent@1: the install hooks ended; closed the SSH agent socket") {
			t.Fatalf("the guest log has no line about the close:\n%s", g.log.String())
		}
	}
}
