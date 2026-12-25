package sshagent

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/agent"
)

// helperEnv makes the test binary serve an agent at a socket path. The peer
// test runs it as another user.
const helperEnv = "SANDPIT_SSHAGENT_TEST_LISTEN"

func TestMain(m *testing.M) {
	if p := os.Getenv(helperEnv); p != "" {
		helperListen(p)
		return
	}
	os.Exit(m.Run())
}

// helperListen serves an empty keyring at p until stdin closes.
func helperListen(p string) {
	ln, err := net.Listen("unix", p)
	if err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				agent.ServeAgent(agent.NewKeyring(), c) //nolint:errcheck // The connection ends with an error.
			}()
		}
	}()
	fmt.Println("ready")
	io.Copy(io.Discard, os.Stdin) //nolint:errcheck // The helper stops when stdin closes.
	ln.Close()
}

func testEnv(t *testing.T) env {
	t.Helper()
	return env{uid: os.Getuid(), home: sockTempDir(t), runtimeDir: sockTempDir(t)}
}

// staleSocket makes a socket file with no listener.
func staleSocket(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
}

func wantSocketError(t *testing.T, err error, reason string) {
	t.Helper()
	var se *SocketError
	if !errors.As(err, &se) || !strings.Contains(se.Reason, reason) {
		t.Fatalf("got %v, want a socket error that %s", err, reason)
	}
}

func TestDiscoverOrder(t *testing.T) {
	needSocketAgent(t)
	e := testEnv(t)
	ctx := context.Background()
	kr := agent.NewKeyring()

	_, err := e.discover(ctx, "")
	var de *DiscoverError
	if !errors.As(err, &de) || de.Configured || len(de.Tried) != 6 {
		t.Fatalf("no sockets: %v", err)
	}
	if !strings.Contains(err.Error(), "found no SSH agent socket") {
		t.Fatalf("message %q", err)
	}

	steps := []struct {
		path   string
		source string
	}{
		{filepath.Join(e.home, ".bitwarden-ssh-agent.sock"), SourceBitwarden},
		{filepath.Join(e.home, ".1password", "agent.sock"), Source1Password},
		{filepath.Join(e.runtimeDir, "gnupg", "S.gpg-agent.ssh"), SourceGPGAgent},
		{filepath.Join(e.runtimeDir, "keyring", "ssh"), SourceGnomeKeyring},
		{filepath.Join(e.runtimeDir, "gcr", "ssh"), SourceGCR},
		{filepath.Join(e.runtimeDir, "ssh-agent.socket"), SourceSystemd},
	}
	for _, st := range steps {
		if err := os.MkdirAll(filepath.Dir(st.path), 0o700); err != nil {
			t.Fatal(err)
		}
		serveAgentAt(t, st.path, kr)
		s, err := e.discover(ctx, "")
		if err != nil {
			t.Fatalf("%s: %v", st.source, err)
		}
		if s.Path != st.path || s.Source != st.source {
			t.Fatalf("got %+v, want %s at %s", s, st.source, st.path)
		}
	}
}

func TestDiscoverSkipsStaleSocket(t *testing.T) {
	needSocketAgent(t)
	e := testEnv(t)
	staleSocket(t, filepath.Join(e.runtimeDir, "gcr", "ssh"))
	p := listenAgent(t, filepath.Join(e.home, ".1password"), agent.NewKeyring())
	s, err := e.discover(context.Background(), "")
	if err != nil || s.Path != p {
		t.Fatalf("got %+v, %v", s, err)
	}
	// With only the stale socket, the error tells about it.
	e.home = ""
	_, err = e.discover(context.Background(), "")
	if err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Fatalf("got %v", err)
	}
}

func TestDiscoverConfigured(t *testing.T) {
	e := testEnv(t)
	ctx := context.Background()
	// An agent in the list does not change the result for a configured path.
	e.first = []Candidate{{Path: serveAgent(t, agent.NewKeyring()), Source: SourceOpenSSH}}
	p := serveAgent(t, agent.NewKeyring())

	s, err := e.discover(ctx, p)
	if err != nil || s.Path != p || s.Source != SourceSettings {
		t.Fatalf("configured: %+v, %v", s, err)
	}
	// A path in the home folder can only name a socket, not a pipe.
	inHome := listenAgent(t, filepath.Join(e.home, "custom"), agent.NewKeyring())
	s, err = e.discover(ctx, "~/custom/agent.sock")
	if runtime.GOOS == "windows" {
		wantSocketError(t, err, "cannot be checked")
	} else if err != nil || s.Path != inHome {
		t.Fatalf("home path: %+v, %v", s, err)
	}

	_, err = e.discover(ctx, filepath.Join(e.home, "missing.sock"))
	var de *DiscoverError
	if !errors.As(err, &de) || !de.Configured || len(de.Tried) != 1 || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
	if !strings.Contains(err.Error(), "does not exist") || !strings.Contains(err.Error(), "ssh_agent.socket") {
		t.Fatalf("message %q", err)
	}
	if _, err := e.discover(ctx, "relative/agent.sock"); err == nil || !strings.Contains(err.Error(), "not an absolute path") {
		t.Fatalf("relative: %v", err)
	}
	e.home = ""
	if _, err := e.discover(ctx, "~/custom/agent.sock"); err == nil {
		t.Fatal("home path with no home passed")
	}
}

func TestDiscoverIgnoresSSHAuthSock(t *testing.T) {
	p := serveAgent(t, agent.NewKeyring())
	t.Setenv("SSH_AUTH_SOCK", p)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir()) // the home folder on Windows
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	// On macOS, Discover can find the launchd agent of the session. On
	// Windows, it can find the OpenSSH agent.
	if s, err := Discover(""); err == nil && (s.Source != SourceLaunchd && s.Source != SourceOpenSSH || s.Path == p) {
		t.Fatalf("Discover used SSH_AUTH_SOCK: %+v", s)
	}
	e := env{uid: os.Getuid()}
	if s, err := e.discover(context.Background(), ""); err == nil {
		t.Fatalf("got %+v", s)
	}
}

func TestDiscoverLaunchd(t *testing.T) {
	needSocketAgent(t)
	e := testEnv(t)
	p := listenAgent(t, filepath.Join(sockTempDir(t), "launchd"), agent.NewKeyring())
	e.launchd = func(context.Context) (string, error) { return p, nil }
	s, err := e.discover(context.Background(), "")
	if err != nil || s.Path != p || s.Source != SourceLaunchd {
		t.Fatalf("got %+v, %v", s, err)
	}
	// A socket of the list comes first.
	p2 := listenAgent(t, filepath.Join(e.home, ".1password"), agent.NewKeyring())
	if s, err := e.discover(context.Background(), ""); err != nil || s.Path != p2 {
		t.Fatalf("got %+v, %v", s, err)
	}
	e.home = ""
	e.launchd = func(context.Context) (string, error) { return "", errors.New("no launchctl") }
	_, err = e.discover(context.Background(), "")
	var de *DiscoverError
	if !errors.As(err, &de) || de.Tried[len(de.Tried)-1].Socket.Source != SourceLaunchd {
		t.Fatalf("got %v", err)
	}
	e.launchd = func(context.Context) (string, error) { return "", nil }
	if _, err := e.discover(context.Background(), ""); err == nil {
		t.Fatal("empty launchd value passed")
	}
}

func TestCheckSocket(t *testing.T) {
	needSocketAgent(t)
	ctx := context.Background()
	uid := os.Getuid()
	dir := sockTempDir(t)

	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := dial(ctx, file, uid)
	wantSocketError(t, err, "is not a socket")

	good := listenAgent(t, filepath.Join(dir, "good"), agent.NewKeyring())
	c, err := dial(ctx, good, uid)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()

	// A symbolic link to a good socket passes.
	link := filepath.Join(dir, "link.sock")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if c, err := dial(ctx, link, uid); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
	}

	for _, mode := range []os.FileMode{0o770, 0o707, 0o777 | os.ModeSticky} {
		d := filepath.Join(dir, fmt.Sprintf("mode-%o", mode.Perm()))
		p := listenAgent(t, d, agent.NewKeyring())
		if err := os.Chmod(d, mode); err != nil {
			t.Fatal(err)
		}
		_, err := dial(ctx, p, uid)
		wantSocketError(t, err, "other users can change")
		// A link from a safe folder does not hide the folder of the socket.
		l := filepath.Join(dir, fmt.Sprintf("link-%o", mode.Perm()))
		if err := os.Symlink(p, l); err != nil {
			t.Fatal(err)
		}
		_, err = dial(ctx, l, uid)
		wantSocketError(t, err, "other users can change")
	}

	_, err = dial(ctx, filepath.Join(dir, "missing"), uid)
	wantSocketError(t, err, "does not exist")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%v is not ErrNotExist", err)
	}
}

// testUser returns the uid and gid of the user sandtest. It skips the test
// when it does not run as root or the user does not exist.
func testUser(t *testing.T) (int, int) {
	t.Helper()
	if os.Getuid() != 0 {
		t.Skip("needs root to change the owner of a file")
	}
	u, err := user.Lookup("sandtest")
	if err != nil {
		t.Skip("needs the user sandtest")
	}
	var uid, gid int
	fmt.Sscan(u.Uid, &uid) //nolint:errcheck // A bad value gives 0, and the checks below fail.
	fmt.Sscan(u.Gid, &gid) //nolint:errcheck // A bad value gives 0, and the checks below fail.
	if uid == 0 {
		t.Skip("sandtest has uid 0")
	}
	return uid, gid
}

func TestSocketOfAnotherUser(t *testing.T) {
	uid, gid := testUser(t)
	ctx := context.Background()
	dir := sockTempDir(t)

	p := listenAgent(t, filepath.Join(dir, "a"), agent.NewKeyring())
	if err := os.Chown(p, uid, gid); err != nil {
		t.Fatal(err)
	}
	_, err := dial(ctx, p, os.Getuid())
	wantSocketError(t, err, fmt.Sprintf("belongs to another user (uid %d)", uid))
	e := env{uid: os.Getuid()}
	if _, err := e.discover(ctx, p); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
		t.Fatalf("discover: %v", err)
	}

	// The folder of the socket belongs to another user.
	d := filepath.Join(dir, "b")
	p = listenAgent(t, d, agent.NewKeyring())
	if err := os.Chown(d, uid, gid); err != nil {
		t.Fatal(err)
	}
	_, err = dial(ctx, p, os.Getuid())
	wantSocketError(t, err, fmt.Sprintf("of another user (uid %d)", uid))
}

func TestPeerOfAnotherUser(t *testing.T) {
	uid, gid := testUser(t)
	// The helper runs the test binary as sandtest, so the binary must be in
	// a folder that sandtest can read.
	tmp, err := os.MkdirTemp("", "sshagent-peer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	if err := os.Chmod(tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(tmp, "sshagent.test")
	copyFile(t, os.Args[0], bin)

	sockDir := filepath.Join(tmp, "s")
	if err := os.Mkdir(sockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(sockDir, uid, gid); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(sockDir, "agent.sock")

	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), helperEnv+"="+p)
	runAs(t, cmd, uid, gid)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stdin.Close()
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }() //nolint:errcheck // The helper exit code does not matter.
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("helper: %q, %v", line, err)
	}

	ctx := context.Background()
	// The socket of sandtest passes for a daemon of sandtest.
	c, err := dial(ctx, p, uid)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()

	// The socket and its folder seem to belong to the daemon user, but the
	// agent process runs as sandtest: the peer check refuses it.
	fake := uid + 1
	for _, f := range []string{sockDir, p} {
		if err := os.Chown(f, fake, fake); err != nil {
			t.Fatal(err)
		}
	}
	_, err = dial(ctx, p, fake)
	wantSocketError(t, err, fmt.Sprintf("is served by a process of another user (uid %d)", uid))
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestProbe(t *testing.T) {
	work := newEd25519(t, 1, "work\x1b[2J")
	e := testEnv(t)
	p := serveAgent(t, newKeyring(t, work))
	e.first = []Candidate{{Path: p, Source: SourceOpenSSH}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	info := e.probe(ctx, "")
	want := Key{Fingerprint: work.fp(), Type: "ssh-ed25519", Comment: "work [2J"}
	if !info.Available || info.Source != SourceOpenSSH || info.Error != "" || len(info.Keys) != 1 || info.Keys[0] != want {
		t.Fatalf("info %+v", info)
	}

	info = e.probe(ctx, filepath.Join(e.home, "missing"))
	if info.Available || info.Error == "" || info.Socket != "" {
		t.Fatalf("missing: %+v", info)
	}
	// The public Probe uses the same code with the host values.
	if info := Probe(ctx, p); !info.Available || info.Source != SourceSettings {
		t.Fatalf("Probe: %+v", info)
	}
}

func TestProbeCancel(t *testing.T) {
	e := testEnv(t)
	// An agent that reads the requests but never answers.
	ln, p := listenEndpoint(t)
	var mu sync.Mutex
	var held []net.Conn
	asked := make(chan struct{}, 8)
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, c)
			mu.Unlock()
			go func() {
				if _, err := c.Read(make([]byte, 1)); err == nil {
					asked <- struct{}{}
				}
			}()
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan Info, 1)
	go func() { done <- e.probe(ctx, p) }()
	// Wait for the list request. Do not count the connections: the check of
	// Discover closes its connection at once, and the listener of a named
	// pipe on Windows does not always give such a connection.
	select {
	case <-asked:
	case info := <-done:
		t.Fatalf("Probe ends before the list request: %+v", info)
	case <-time.After(10 * time.Second):
		t.Fatal("no list request from Probe")
	}
	cancel()
	select {
	case info := <-done:
		if info.Available || info.Error == "" {
			t.Fatalf("info %+v", info)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Probe did not stop when ctx was cancelled")
	}
}

func TestCandidates(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Setenv("USERPROFILE", "/home/u") // the home folder on Windows
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	var got []string
	for _, c := range Candidates() {
		got = append(got, c.Source+"="+filepath.ToSlash(c.Path))
	}
	want := []string{
		"systemd=/run/user/1000/ssh-agent.socket",
		"gcr=/run/user/1000/gcr/ssh",
		"gnome-keyring=/run/user/1000/keyring/ssh",
		"gpg-agent=/run/user/1000/gnupg/S.gpg-agent.ssh",
		"1password=/home/u/.1password/agent.sock",
		"bitwarden=/home/u/.bitwarden-ssh-agent.sock",
	}
	if runtime.GOOS == "windows" {
		want = append([]string{"openssh=" + filepath.ToSlash(OpenSSHPipe)}, want...)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(got, "\n"))
	}
}
