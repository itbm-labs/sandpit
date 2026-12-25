//go:build linux

package agent

import (
	"bufio"
	"cmp"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// testHostKey makes a host key: the PEM block for the request, and the
// public key for the client.
func testHostKey(t *testing.T) ([]byte, ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block), sshPub
}

// testSSHUsers are the SSH users of the tests, as the daemon sends them:
// the agent user, then root.
var testSSHUsers = []string{"agent", "root"}

// sshConnect opens an OpSSHServe stream and logs in as user. banner, when
// it is not nil, gets the banner of the server.
func sshConnect(g *testGuest, users []string, user string, banner *string) (*ssh.Client, error) {
	key, pub := testHostKey(g.t)
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpSSHServe, SSH: &guestproto.SSHServe{HostKey: key, Users: users}})
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{User: user, HostKeyCallback: ssh.FixedHostKey(pub)}
	if banner != nil {
		cfg.BannerCallback = func(msg string) error {
			*banner = msg
			return nil
		}
	}
	cc, chans, reqs, err := ssh.NewClientConn(st, "sandbox", cfg)
	if err != nil {
		st.Close()
		return nil, err
	}
	c := ssh.NewClient(cc, chans, reqs)
	g.t.Cleanup(func() { c.Close() })
	return c, nil
}

// sshDial logs in as user, with the users of the daemon.
func sshDial(t *testing.T, g *testGuest, user string) *ssh.Client {
	t.Helper()
	c, err := sshConnect(g, testSSHUsers, user, nil)
	if err != nil {
		t.Fatalf("log in as %s: %v", user, err)
	}
	return c
}

// sshRun runs cmd in a new session with stdin, and returns the output, the
// error output and the error of the session.
func sshRun(t *testing.T, c *ssh.Client, cmd, stdin string) (string, string, error) {
	t.Helper()
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out, errOut testWriter
	s.Stdout, s.Stderr = &out, &errOut
	if stdin != "" {
		s.Stdin = strings.NewReader(stdin)
	}
	done := make(chan error, 1)
	go func() { done <- s.Run(cmd) }()
	select {
	case err = <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("the command %q did not end; output %q", cmd, out.String())
	}
	return out.String(), errOut.String(), err
}

// exitStatus returns the exit status of the error of a session, or -1.
func exitStatus(err error) int {
	var ee *ssh.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.ExitStatus()
	default:
		return -1
	}
}

// sshUserFolder makes a folder that the agent user owns, in a folder of
// root with mode 0755. It returns both.
func sshUserFolder(t *testing.T) (base, dir string) {
	t.Helper()
	_, uid, gid := agentUserForTest()
	base, err := os.MkdirTemp("", "sshd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	dir = filepath.Join(base, "user")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, uid, gid); err != nil {
		t.Fatal(err)
	}
	return base, dir
}

// A command runs as the agent user with the environment of the exec
// sessions. Its output, error output, input and exit status go through the
// channel. Sessions run one after the other and at the same time on one
// connection.
func TestSSHExec(t *testing.T) {
	g := startGuest(t, guestproto.Config{Env: map[string]string{"GUEST_VAR": "guest"}}, nil)
	c := sshDial(t, g, "agent")
	_, uid, _ := agentUserForTest()

	out, errOut, err := sshRun(t, c, `echo "out $(id -u) $GUEST_VAR $SSH_CONNECTION|$SSH_CLIENT|$SSH_TTY|$(pwd)"; echo err >&2; exit 7`, "")
	if exitStatus(err) != 7 {
		t.Fatalf("exit: %v", err)
	}
	if want := fmt.Sprintf("out %d guest 127.0.0.1 0 127.0.0.1 22|127.0.0.1 0 22||/tmp\n", uid); out != want || errOut != "err\n" {
		t.Fatalf("output %q and %q, want %q and %q", out, errOut, want, "err\n")
	}

	out, _, err = sshRun(t, c, "cat; echo done", "line 1\nline 2\n")
	if err != nil || out != "line 1\nline 2\ndone\n" {
		t.Fatalf("stdin: %q, %v", out, err)
	}

	results := make(chan string, 4)
	for i := range 4 {
		go func() {
			s, err := c.NewSession()
			if err != nil {
				results <- err.Error()
				return
			}
			defer s.Close()
			out, err := s.Output(fmt.Sprintf("sleep 0.2; echo %d", i))
			results <- fmt.Sprintf("%q %v", out, err)
		}()
	}
	for range 4 {
		select {
		case r := <-results:
			if !regexp.MustCompile(`^"\d\\n" <nil>$`).MatchString(r) {
				t.Errorf("parallel session: %s", r)
			}
		case <-time.After(30 * time.Second):
			t.Fatal("a parallel session did not end")
		}
	}
	for i := range 3 {
		if out, _, err := sshRun(t, c, "echo again", ""); err != nil || out != "again\n" {
			t.Fatalf("session %d: %q, %v", i, out, err)
		}
	}
	// The log has the connection, not the commands or their output.
	if !strings.Contains(g.log.String(), "ssh: connection 1 opened for the user agent") {
		t.Errorf("no log line for the connection:\n%s", g.log.String())
	}
	if strings.Contains(g.log.String(), "GUEST_VAR") || strings.Contains(g.log.String(), "line 1") {
		t.Errorf("the log has a command or its data:\n%s", g.log.String())
	}
}

// The last output of a command waits in its pipe for a slow SSH client when
// the command exits, and a background process keeps the pipe open. The
// client gets the output before the end of the channel.
func TestSSHExecSlowClientGetsAllOutput(t *testing.T) {
	const drain = 50 * time.Millisecond
	g := startGuest(t, guestproto.Config{}, func(o *options) { o.drainTimeout = drain })
	c := sshDial(t, g, cmp.Or(execUser(), "agent"))
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out countWriter
	slow, fast := io.Pipe()
	s.Stdout = fast
	var errOut testWriter
	s.Stderr = &errOut
	cmd, record := fillPipeCommand(t)
	if err := s.Start(cmd); err != nil {
		t.Fatal(err)
	}
	want := filledBytes(t, record)
	time.Sleep(10 * drain) // the command exits, and nobody reads
	read := make(chan struct{})
	go func() {
		defer close(read)
		_, _ = io.Copy(&out, slow)
	}()
	if err := s.Wait(); err != nil {
		t.Fatal(err)
	}
	_ = fast.Close()
	<-read
	if out.n != want {
		t.Fatalf("got %d bytes, want %d; error output %q", out.n, want, errOut.String())
	}
}

// The users of the request can log in. Another name gets a banner with
// the valid names, and the server closes the connection.
func TestSSHUsers(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	_, uid, _ := agentUserForTest()
	c := sshDial(t, g, "agent")
	if out, _, err := sshRun(t, c, "id -u", ""); err != nil || out != strconv.Itoa(uid)+"\n" {
		t.Fatalf("agent: %q, %v", out, err)
	}
	if os.Geteuid() == 0 {
		c := sshDial(t, g, "root")
		if out, _, err := sshRun(t, c, "id -u", ""); err != nil || out != "0\n" {
			t.Fatalf("root: %q, %v", out, err)
		}
	}

	var banner string
	if _, err := sshConnect(g, testSSHUsers, "mallory", &banner); err == nil {
		t.Fatal("the user mallory logged in")
	}
	if banner != "This sandbox has no SSH user with that name. Log in as one of these users: agent, root.\r\n" {
		t.Errorf("banner %q", banner)
	}
	// A user of the guest that is not in the request cannot log in.
	if _, err := sshConnect(g, []string{"agent"}, "root", &banner); err == nil {
		t.Fatal("root logged in, but the request has only the user agent")
	}
	if strings.Contains(g.log.String(), "mallory") {
		t.Errorf("the log has the user name of the client:\n%s", g.log.String())
	}
	// The session of the agent user still works.
	if out, _, err := sshRun(t, c, "echo ok", ""); err != nil || out != "ok\n" {
		t.Fatalf("after the failed logins: %q, %v", out, err)
	}
}

// With an sbx@1 kit, the image user takes the place of the agent user. The
// daemon still sends the name of the agent user as the default SSH user.
// That SSH user runs as the image user, also for SFTP. root stays root.
func TestSSHKitImageUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the image user needs root")
	}
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{ImageUser: true, User: "sbxuser"}}
	g := startGuest(t, cfg, func(o *options) { sbxTestRoot(t, o) })
	c := sshDial(t, g, "agent")
	if out, _, err := sshRun(t, c, "id -u; id -G", ""); err != nil || out != "1234\n1234 3000\n" {
		t.Fatalf("ssh as agent with an sbx@1 kit: %q, %v", out, err)
	}
	rc := sshDial(t, g, "root")
	if out, _, err := sshRun(t, rc, "id -u", ""); err != nil || out != "0\n" {
		t.Fatalf("ssh as root with an sbx@1 kit: %q, %v", out, err)
	}

	base, err := os.MkdirTemp("", "sshd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "user")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 1234, 1234); err != nil {
		t.Fatal(err)
	}
	sc, err := sftp.NewClient(c)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Close()
	f, err := sc.Create(filepath.Join(dir, "kit.txt"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, err := os.Stat(filepath.Join(dir, "kit.txt")); err != nil || fi.Sys().(*syscall.Stat_t).Uid != 1234 {
		t.Errorf("the SFTP file of the image user: %v", err)
	}
}

// A PTY session gets the terminal name, the size, the terminal modes and
// the changes of the size. The login shell has a program name with "-".
func TestSSHPTYAndShell(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	c := sshDial(t, g, "agent")

	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RequestPty("xterm-test", 33, 101, ssh.TerminalModes{ssh.ECHO: 0, ssh.TTY_OP_OSPEED: 38400}); err != nil {
		t.Fatal(err)
	}
	stdin, err := s.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out := &testWriter{}
	s.Stdout = out
	// The size and the input are different messages of the client. On a busy
	// host, the input can come to the terminal first, so the command waits
	// for the new size.
	if err := s.Start(`stty size; echo "T=$TERM"; echo "Y=$SSH_TTY"; tty; read x
		n=0; while [ "$(stty size)" = "33 101" ] && [ $n -lt 300 ]; do sleep 0.1; n=$((n+1)); done
		stty size; echo "got:$x"`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first size", func() bool { return strings.Contains(out.String(), "33 101") })
	if err := s.WindowChange(44, 120); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	if err := waitSession(t, s); err != nil {
		t.Fatalf("pty session: %v; output %q", err, out.String())
	}
	o := out.String()
	for _, want := range []string{"T=xterm-test", "Y=/dev/pts/", "44 120", "got:hello"} {
		if !strings.Contains(o, want) {
			t.Errorf("no %q in the output %q", want, o)
		}
	}
	// ECHO is off, so the terminal does not echo the input.
	if n := strings.Count(o, "hello"); n != 1 {
		t.Errorf("the output has %q %d times: %q", "hello", n, o)
	}

	// A shell request starts a login shell.
	s2, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	out2 := &testWriter{}
	s2.Stdout = out2
	s2.Stdin = strings.NewReader("echo \"zero=$0\"\nexit 3\n")
	if err := s2.Shell(); err != nil {
		t.Fatal(err)
	}
	if err := waitSession(t, s2); exitStatus(err) != 3 || !strings.Contains(out2.String(), "zero=-sh\n") {
		t.Fatalf("shell: %v, output %q", err, out2.String())
	}
}

// waitSession waits for the end of a session.
func waitSession(t *testing.T, s *ssh.Session) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the session did not end")
		return nil
	}
}

// Only the variables of the allow list get into the process.
func TestSSHEnv(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	c := sshDial(t, g, "agent")
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for name, value := range map[string]string{"LANG": "en_GB.UTF-8", "LC_TIME": "C", "TZ": "UTC", "COLORTERM": "truecolor"} {
		if err := s.Setenv(name, value); err != nil {
			t.Errorf("Setenv %s: %v", name, err)
		}
	}
	for _, name := range []string{"FOO", "LD_PRELOAD", "PATH", "BASH_ENV", "SSH_CONNECTION"} {
		if err := s.Setenv(name, "x"); err == nil {
			t.Errorf("Setenv %s worked", name)
		}
	}
	out, err := s.Output(`echo "$LANG|$LC_TIME|$TZ|$COLORTERM|$FOO|$LD_PRELOAD|$BASH_ENV|$SSH_CONNECTION"`)
	if err != nil || string(out) != "en_GB.UTF-8|C|UTC|truecolor||||127.0.0.1 0 127.0.0.1 22\n" {
		t.Fatalf("env: %q, %v", out, err)
	}
}

// A signal request goes to the process. The exit-signal request gives a
// signal of RFC 4254.
func TestSSHSignals(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	c := sshDial(t, g, "agent")

	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	out := &testWriter{}
	s.Stdout = out
	if err := s.Start("echo ready; exec sleep 60"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the command", func() bool { return strings.Contains(out.String(), "ready") })
	if err := s.Signal(ssh.SIGTERM); err != nil {
		t.Fatal(err)
	}
	var ee *ssh.ExitError
	if err := waitSession(t, s); !errors.As(err, &ee) || ee.Signal() != "TERM" {
		t.Fatalf("after SIGTERM: %v", err)
	}

	_, _, err = sshRun(t, c, "kill -KILL $$", "")
	if !errors.As(err, &ee) || ee.Signal() != "KILL" {
		t.Fatalf("kill -KILL: %v", err)
	}
}

// When the client closes a PTY session, the process gets a hang-up.
func TestSSHHangUp(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	c := sshDial(t, g, "agent")
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequestPty("xterm", 24, 80, nil); err != nil {
		t.Fatal(err)
	}
	out := &testWriter{}
	s.Stdout = out
	if err := s.Start(`echo "pid=$$"; exec sleep 60`); err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`pid=(\d+)`)
	waitFor(t, "the PID", func() bool { return re.MatchString(out.String()) })
	pid, _ := strconv.Atoi(re.FindStringSubmatch(out.String())[1])
	s.Close()
	waitFor(t, "the end of the process", func() bool { return syscall.Kill(pid, 0) != nil })
}

// The sftp subsystem works with the permissions of the SSH user.
func TestSSHSFTP(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	_, uid, gid := agentUserForTest()
	base, dir := sshUserFolder(t)
	c := sshDial(t, g, "agent")
	sc, err := sftp.NewClient(c)
	if err != nil {
		t.Fatalf("sftp client: %v\nagent log:\n%s", err, g.log.String())
	}
	defer sc.Close()
	f, err := sc.Create(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("hello sftp")); err != nil {
		t.Fatal(err)
	}
	f.Close()
	r, err := sc.Open(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	r.Close()
	if err != nil || string(data) != "hello sftp" {
		t.Fatalf("read back: %q, %v", data, err)
	}
	fi, err := os.Stat(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != uid || int(st.Gid) != gid {
		t.Errorf("owner %d:%d, want %d:%d", st.Uid, st.Gid, uid, gid)
	}
	if list, err := sc.ReadDir(dir); err != nil || len(list) != 1 || list[0].Name() != "a.txt" {
		t.Errorf("ReadDir: %v, %v", list, err)
	}
	if os.Geteuid() != 0 {
		return
	}
	// The agent user cannot write in a folder of root. Root can.
	if _, err := sc.Create(filepath.Join(base, "x.txt")); !isSFTPPermissionDenied(err) {
		t.Errorf("create in a folder of root as the agent user: %v", err)
	}
	rc := sshDial(t, g, "root")
	rsc, err := sftp.NewClient(rc)
	if err != nil {
		t.Fatal(err)
	}
	defer rsc.Close()
	f, err = rsc.Create(filepath.Join(base, "x.txt"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if fi, err := os.Stat(filepath.Join(base, "x.txt")); err != nil || fi.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Errorf("the file of root: %v", err)
	}
}

// A direct-tcpip channel connects to a loopback address of the guest. The
// end of the data in one direction closes only that direction. All other
// addresses are refused.
func TestSSHDirectTCPIP(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	c := sshDial(t, g, "agent")

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				data, _ := io.ReadAll(conn)
				_, _ = conn.Write(append([]byte("echo:"), data...))
			}()
		}
	}()
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	for _, host := range []string{"127.0.0.1", "localhost", "LOCALHOST"} {
		conn, err := c.Dial("tcp", net.JoinHostPort(host, port))
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		if _, err := conn.Write([]byte("ping " + host)); err != nil {
			t.Fatal(err)
		}
		if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(conn)
		conn.Close()
		if err != nil || string(data) != "echo:ping "+host {
			t.Fatalf("%s: %q, %v", host, data, err)
		}
	}

	// Nothing listens on the port: the connection fails.
	free, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := strconv.Itoa(free.Addr().(*net.TCPAddr).Port)
	free.Close()
	var oe *ssh.OpenChannelError
	if _, err := c.Dial("tcp", "127.0.0.1:"+freePort); !errors.As(err, &oe) || oe.Reason != ssh.ConnectionFailed ||
		!strings.Contains(oe.Message, "nothing listens on 127.0.0.1:"+freePort) {
		t.Errorf("closed port: %v", err)
	}

	for _, addr := range []string{
		"10.255.255.1:80", "example.com:80", "0.0.0.0:" + port, "[fe80::1%lo]:80", "localhost.:" + port, "[::ffff:10.0.0.1]:80",
	} {
		if _, err := c.Dial("tcp", addr); !errors.As(err, &oe) || oe.Reason != ssh.Prohibited {
			t.Errorf("%s: %v, want the reason Prohibited", addr, err)
		}
	}
	if _, err := c.Dial("unix", "/run/some.sock"); !errors.As(err, &oe) || oe.Reason != ssh.Prohibited {
		t.Errorf("direct-streamlocal: %v, want the reason Prohibited", err)
	}
	if strings.Contains(g.log.String(), "example.com") {
		t.Errorf("the log has the host of the client:\n%s", g.log.String())
	}
}

// When the client closes a forward channel before the guest server sent
// all its data, the guest connection ends.
func TestSSHDirectTCPIPAbort(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	c := sshDial(t, g, "agent")
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	readErr := make(chan error, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			readErr <- err
			return
		}
		defer conn.Close()
		// The server waits for more data. It never sends.
		buf := make([]byte, 16)
		for {
			if _, err := conn.Read(buf); err != nil {
				readErr <- err
				return
			}
		}
	}()
	conn, err := c.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	select {
	case <-readErr:
	case <-time.After(10 * time.Second):
		t.Fatal("the guest connection did not end after the close of the channel")
	}
}

// The server refuses remote forwards, agent forwarding, X11, other
// subsystems and unknown channel types. A keepalive gets a failure answer.
// After no-more-sessions, the server refuses new sessions.
func TestSSHRefusedRequests(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	c := sshDial(t, g, "agent")

	if ok, _, err := c.SendRequest("tcpip-forward", true, ssh.Marshal(struct {
		Addr string
		Port uint32
	}{"127.0.0.1", 0})); ok || err != nil {
		t.Errorf("tcpip-forward: %v, %v", ok, err)
	}
	if _, err := c.Listen("tcp", "127.0.0.1:0"); err == nil {
		t.Error("Listen worked")
	}
	if ok, _, err := c.SendRequest("keepalive@openssh.com", true, nil); ok || err != nil {
		t.Errorf("keepalive: %v, %v", ok, err)
	}
	var oe *ssh.OpenChannelError
	for typ, reason := range map[string]ssh.RejectionReason{
		"x11": ssh.Prohibited, "auth-agent@openssh.com": ssh.Prohibited,
		"forwarded-tcpip": ssh.Prohibited, "unknown-type": ssh.UnknownChannelType,
	} {
		if _, _, err := c.OpenChannel(typ, nil); !errors.As(err, &oe) || oe.Reason != reason {
			t.Errorf("channel %s: %v, want the reason %v", typ, err, reason)
		}
	}

	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	x11 := ssh.Marshal(struct {
		Single        bool
		Proto, Cookie string
		Screen        uint32
	}{false, "MIT-MAGIC-COOKIE-1", "00", 0})
	for typ, payload := range map[string][]byte{
		"x11-req": x11, "auth-agent-req@openssh.com": nil, "break": ssh.Marshal(struct{ N uint32 }{100}),
		"exec": ssh.Marshal(struct{ S string }{""}), "shell": []byte("x"),
		"window-change": ssh.Marshal(windowChangeMsg{80, 24, 0, 0}),
	} {
		if ok, err := s.SendRequest(typ, true, payload); ok || err != nil {
			t.Errorf("request %s: %v, %v", typ, ok, err)
		}
	}
	if err := s.RequestSubsystem("other"); err == nil {
		t.Error("the subsystem other started")
	}
	// The session can still start its command once.
	if out, err := s.Output("echo still"); err != nil || string(out) != "still\n" {
		t.Errorf("after the refused requests: %q, %v", out, err)
	}

	if ok, _, err := c.SendRequest("no-more-sessions@openssh.com", true, nil); !ok || err != nil {
		t.Fatalf("no-more-sessions: %v, %v", ok, err)
	}
	if _, err := c.NewSession(); !errors.As(err, &oe) || oe.Reason != ssh.Prohibited {
		t.Errorf("session after no-more-sessions: %v", err)
	}
	// Forwards still work.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	conn, err := c.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("forward after no-more-sessions: %v", err)
	}
	conn.Close()
}

// The server keeps the limits of open connections and open channels.
func TestSSHLimits(t *testing.T) {
	savedConns, savedChannels := maxSSHConns, maxSSHChannels
	maxSSHConns, maxSSHChannels = 2, 2
	t.Cleanup(func() { maxSSHConns, maxSSHChannels = savedConns, savedChannels })
	g := startGuest(t, guestproto.Config{}, nil)

	c1 := sshDial(t, g, "agent")
	c2 := sshDial(t, g, "agent")
	_, err := sshConnect(g, testSSHUsers, "agent", nil)
	if err == nil || err.Error() != "the guest agent has 2 open SSH connections, which is the limit" {
		t.Fatalf("third connection: %v", err)
	}
	c1.Close()
	waitFor(t, "a free connection", func() bool {
		c, err := sshConnect(g, testSSHUsers, "agent", nil)
		if err == nil {
			c.Close()
		}
		return err == nil
	})

	s1, err := c2.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	s2, err := c2.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	var oe *ssh.OpenChannelError
	if _, err := c2.NewSession(); !errors.As(err, &oe) || oe.Reason != ssh.ResourceShortage {
		t.Fatalf("third channel: %v", err)
	}
	s1.Close()
	waitFor(t, "a free channel", func() bool {
		s, err := c2.NewSession()
		if err == nil {
			s.Close()
		}
		return err == nil
	})
}

// A client that does not log in in time loses the connection, and the
// connection no longer counts for the limit.
func TestSSHHandshakeTimeout(t *testing.T) {
	savedConns, savedTimeout := maxSSHConns, sshHandshakeTimeout
	maxSSHConns, sshHandshakeTimeout = 1, 300*time.Millisecond
	t.Cleanup(func() { maxSSHConns, sshHandshakeTimeout = savedConns, savedTimeout })
	g := startGuest(t, guestproto.Config{}, nil)
	key, _ := testHostKey(t)
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpSSHServe, SSH: &guestproto.SSHServe{HostKey: key, Users: testSSHUsers}})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// The client reads the version of the server, and sends nothing.
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, st)
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not end the connection")
	}
	waitFor(t, "a free connection", func() bool {
		c, err := sshConnect(g, testSSHUsers, "agent", nil)
		if err == nil {
			c.Close()
		}
		return err == nil
	})
	if !strings.Contains(g.log.String(), "ssh: connection 1 ended before a login") {
		t.Errorf("no log line for the timeout:\n%s", g.log.String())
	}
}

// A request with no SSH part, a key that is not a key, or bad users fails.
// The host key is never in the answer or in the log.
func TestSSHBadRequests(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	secret := "TEST-HOST-KEY-VALUE"
	notAKey := pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: []byte(secret)})
	good, _ := testHostKey(t)
	for _, c := range []struct {
		ssh  *guestproto.SSHServe
		want string
	}{
		{nil, "ssh server: no request"},
		{&guestproto.SSHServe{HostKey: notAKey, Users: []string{"agent"}}, "ssh server: the SSH server cannot use the host key"},
		{&guestproto.SSHServe{HostKey: good, Users: []string{"Agent User"}}, "ssh server: user 0 is not a valid user name"},
		{&guestproto.SSHServe{HostKey: good}, "ssh server: 0 users; give 1 to 4 users"},
	} {
		resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpSSHServe, SSH: c.ssh})
		if err == nil || resp.OK || resp.Error != c.want {
			t.Errorf("got %+v and %v, want the error %q", resp, err, c.want)
		}
	}
	// A good request after the bad ones works, and the log has no key.
	c := sshDial(t, g, "agent")
	if out, _, err := sshRun(t, c, "echo ok", ""); err != nil || out != "ok\n" {
		t.Fatalf("after the bad requests: %q, %v", out, err)
	}
	for _, s := range []string{secret, base64.StdEncoding.EncodeToString([]byte(secret)), "PRIVATE KEY"} {
		if strings.Contains(g.log.String(), s) {
			t.Errorf("the log has %q:\n%s", s, g.log.String())
		}
	}
}

// When the guest agent stops, the SSH connections close.
func TestSSHAgentStop(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	c := sshDial(t, g, "agent")
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start("sleep 60"); err != nil {
		t.Fatal(err)
	}
	g.stop()
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the SSH connection did not close")
	}
}

// gvisorSSH checks the SSH server in gVisor (TestGVisor): the users, a
// PTY, SFTP with the change to the user and no_new_privs on its threads,
// and a forward to a guest server. The agent user has UID 1000 and the
// home folder /home/agent.
func gvisorSSH(t *testing.T, g *testGuest) {
	c := sshDial(t, g, "agent")
	if out, _, err := sshRun(t, c, "id -u; id -g; echo $HOME", ""); err != nil || out != "1000\n1000\n/home/agent\n" {
		t.Fatalf("ssh as agent: %q, %v", out, err)
	}
	rc := sshDial(t, g, "root")
	if out, _, err := sshRun(t, rc, "id -u", ""); err != nil || out != "0\n" {
		t.Fatalf("ssh as root: %q, %v", out, err)
	}

	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RequestPty("xterm", 33, 101, ssh.TerminalModes{ssh.ECHO: 0}); err != nil {
		t.Fatal(err)
	}
	stdin, _ := s.StdinPipe()
	out := &testWriter{}
	s.Stdout = out
	if err := s.Start(`stty size; read x; stty size; echo "got:$x"; tty`); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the PTY size", func() bool { return strings.Contains(out.String(), "33 101") })
	_ = s.WindowChange(44, 120)
	_, _ = stdin.Write([]byte("hi\n"))
	if err := waitSession(t, s); err != nil || !strings.Contains(out.String(), "44 120") ||
		!strings.Contains(out.String(), "got:hi") || !strings.Contains(out.String(), "/dev/pts/") {
		t.Fatalf("pty: %v, output %q", err, out.String())
	}

	sc, err := sftp.NewClient(c)
	if err != nil {
		t.Fatalf("sftp: %v", err)
	}
	if wd, err := sc.Getwd(); err != nil || wd != "/home/agent" {
		t.Errorf("sftp Getwd = %q, %v", wd, err)
	}
	f, err := sc.Create("sftp.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte("sftp data"))
	f.Close()
	if _, err := sc.Create("/etc/sftp.txt"); !isSFTPPermissionDenied(err) {
		t.Errorf("sftp create in /etc as the agent user: %v", err)
	}
	checkSFTPNoNewPrivs(t, sc)
	sc.Close()
	if out, _, err := sshRun(t, rc, "ls -ln /home/agent/sftp.txt; cat /home/agent/sftp.txt", ""); err != nil ||
		!regexp.MustCompile(`\s1000\s+1000\s`).MatchString(out) || !strings.HasSuffix(out, "sftp data") {
		t.Fatalf("the file of sftp: %q, %v", out, err)
	}

	g.start(guestproto.Request{ExecID: "sshnc", Argv: []string{"/bin/sh", "-c", "echo hello-from-guest | nc -l -p 5556"}})
	var line string
	for deadline := time.Now().Add(10 * time.Second); ; {
		conn, err := c.Dial("tcp", "localhost:5556")
		if err == nil {
			line, err = bufio.NewReader(conn).ReadString('\n')
			conn.Close()
			if err == nil {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("forward to the guest server: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if line != "hello-from-guest\n" {
		t.Fatalf("forward: %q", line)
	}
	var oe *ssh.OpenChannelError
	if _, err := c.Dial("tcp", "10.0.0.1:80"); !errors.As(err, &oe) || oe.Reason != ssh.Prohibited {
		t.Fatalf("forward to 10.0.0.1: %v", err)
	}
}
