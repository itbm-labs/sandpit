package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// The fake ssh program of the tests is the test binary itself. When the
// variable fakeSSHEnv is set, TestMain runs fakeSSH instead of the tests.
// The client starts the program with the arguments of ssh, so the tests
// check the real argument list. fakeSSHEnv selects what the fake does:
//
//   - proxy: connect to the socket of fakeSSHSocketEnv and copy the bytes in
//     both directions, as sandpit system dial-stdio does. It wants the path
//     remoteSocket in --socket;
//   - hostkey, denied, notfound, nodaemon: write the error of ssh, or of
//     dial-stdio, to stderr and exit with its code;
//   - noisy: write much stderr with terminal escapes, then exit 255;
//   - hang: do not read stdin and do not exit;
//   - wrapper: start a child in the mode hang, write its process ID to
//     the file of fakeSSHChildEnv, and wait for the child, as a wrapper
//     script that runs ssh.
//
// fakeSSHLogEnv names a file that gets the arguments of each run as a JSON
// line. fakeSSHLiveEnv names a file that gets the number of fake ssh programs
// that run at the start of each run (recordFakeSSHLive).
const (
	fakeSSHEnv      = "SANDPIT_CLIENT_TEST_FAKE_SSH"
	fakeSSHLogEnv   = "SANDPIT_CLIENT_TEST_FAKE_SSH_LOG"
	fakeSSHChildEnv = "SANDPIT_CLIENT_TEST_FAKE_SSH_CHILD"
	fakeSSHLiveEnv  = "SANDPIT_CLIENT_TEST_FAKE_SSH_LIVE"

	// fakeSSHSocketEnv has the real socket of the fake daemon. The path in
	// an ssh:// host is a path on the server, so it is a Unix path also
	// when the test runs on Windows.
	fakeSSHSocketEnv = "SANDPIT_CLIENT_TEST_FAKE_SSH_SOCKET"
	remoteSocket     = "/run/sandpit/sandpitd.sock"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeSSHEnv); mode != "" {
		os.Exit(fakeSSH(mode, os.Args[1:]))
	}
	os.Exit(m.Run())
}

// fakeSSH is the fake ssh program. It returns the exit code.
func fakeSSH(mode string, args []string) int {
	if p := os.Getenv(fakeSSHLogEnv); p != "" {
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			b, _ := json.Marshal(args)
			_, _ = f.Write(append(b, '\n'))
			f.Close()
		}
	}
	if p := os.Getenv(fakeSSHLiveEnv); p != "" {
		if err := recordFakeSSHLive(p); err != nil {
			fmt.Fprintln(os.Stderr, "fake ssh:", err)
			return 2
		}
	}
	socket, ok := fakeSSHSocket(args)
	if !ok {
		fmt.Fprintln(os.Stderr, "fake ssh: unexpected arguments")
		return 2
	}
	switch mode {
	case "hostkey":
		fmt.Fprint(os.Stderr, "Host key verification failed.\r\n")
		return 255
	case "denied":
		fmt.Fprint(os.Stderr, "me@server: Permission denied (publickey).\r\n")
		return 255
	case "notfound":
		fmt.Fprint(os.Stderr, "bash: line 1: sandpit: command not found\n")
		return 127
	case "nodaemon":
		fmt.Fprint(os.Stderr, "cannot connect to the Sandpit daemon on this server; start it with: sandpit daemon start\n")
		return 1
	case "noisy":
		w := bufio.NewWriter(os.Stderr)
		for i := 0; i < 8000; i++ {
			fmt.Fprint(w, "\x1b[31mnoise\x1b[0m line\n")
		}
		fmt.Fprint(w, "\x1b]0;title\x07Permission denied (publickey).\r\n")
		w.Flush()
		return 255
	case "hang":
		time.Sleep(time.Minute)
		return 0
	case "wrapper":
		exe, err := os.Executable()
		if err != nil {
			return 2
		}
		child := exec.Command(exe, args...)
		child.Env = append(os.Environ(), fakeSSHEnv+"=hang", fakeSSHLogEnv+"=")
		if err := child.Start(); err != nil {
			return 2
		}
		pid := []byte(strconv.Itoa(child.Process.Pid))
		if err := os.WriteFile(os.Getenv(fakeSSHChildEnv), pid, 0o600); err != nil {
			return 2
		}
		_ = child.Wait()
		return 0
	case "proxy":
		if socket != remoteSocket {
			fmt.Fprintln(os.Stderr, "fake ssh: unexpected socket")
			return 2
		}
		conn, err := net.Dial("unix", os.Getenv(fakeSSHSocketEnv))
		if err != nil {
			fmt.Fprintln(os.Stderr, "cannot connect to the Sandpit daemon on this server; start it with: sandpit daemon start")
			return 1
		}
		go func() {
			_, _ = io.Copy(conn, os.Stdin)
			_ = conn.(*net.UnixConn).CloseWrite()
		}()
		_, _ = io.Copy(os.Stdout, conn)
		return 0
	}
	fmt.Fprintln(os.Stderr, "fake ssh: unknown mode")
	return 2
}

// recordFakeSSHLive adds a line "pid N" for this process to the file name,
// and then a line "live N" with the number of the processes in the file that
// still run. The client frees the place of an ssh process only after it
// waits for the process, so a process that ended does not count. Of two
// processes that start at the same time, one or both count the other.
func recordFakeSSHLive(name string) error {
	f, err := os.OpenFile(name, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := fmt.Fprintf(f, "pid %d\n", os.Getpid()); err != nil {
		return err
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	live := 0
	for _, line := range strings.Split(string(data), "\n") {
		var pid int
		if n, _ := fmt.Sscanf(line, "pid %d", &pid); n != 1 {
			continue
		}
		if p, err := os.FindProcess(pid); err == nil {
			if p.Signal(syscall.Signal(0)) == nil {
				live++
			}
			_ = p.Release()
		}
	}
	_, err = fmt.Fprintf(f, "live %d\n", live)
	return err
}

// fakeSSHMaxLive returns the largest number of fake ssh programs that ran at
// the same time, from the file of recordFakeSSHLive.
func fakeSSHMaxLive(t *testing.T, name string) int {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	most := 0
	for _, line := range strings.Split(string(data), "\n") {
		var live int
		if n, _ := fmt.Sscanf(line, "live %d", &live); n == 1 {
			most = max(most, live)
		}
	}
	return most
}

// fakeSSHSocket checks the arguments: -o BatchMode=yes [-p PORT] --
// [user@]host sandpit system dial-stdio [--socket PATH]. It returns PATH.
func fakeSSHSocket(args []string) (string, bool) {
	if len(args) < 2 || args[0] != "-o" || args[1] != "BatchMode=yes" {
		return "", false
	}
	args = args[2:]
	if len(args) >= 2 && args[0] == "-p" {
		args = args[2:]
	}
	if len(args) < 5 || args[0] != "--" || args[1] == "" || strings.HasPrefix(args[1], "-") ||
		!slices.Equal(args[2:5], []string{"sandpit", "system", "dial-stdio"}) {
		return "", false
	}
	switch rest := args[5:]; {
	case len(rest) == 0:
		return "", true
	case len(rest) == 2 && rest[0] == "--socket":
		return rest[1], true
	}
	return "", false
}

// useFakeSSH makes the test binary the ssh program in mode. It returns the
// path of the program and the log of its arguments.
func useFakeSSH(t *testing.T, mode string) (exe, log string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	log = filepath.Join(t.TempDir(), "ssh.log")
	t.Setenv(fakeSSHEnv, mode)
	t.Setenv(fakeSSHLogEnv, log)
	return exe, log
}

// useFakeSSHProxy makes the test binary the ssh program that connects
// remoteSocket to the socket of srv.
func useFakeSSHProxy(t *testing.T, srv *clienttest.Server) (exe, log string) {
	t.Helper()
	t.Setenv(fakeSSHSocketEnv, srv.Socket)
	return useFakeSSH(t, "proxy")
}

// fakeSSHRuns returns the argument lists of the runs of the fake ssh.
func fakeSSHRuns(t *testing.T, log string) [][]string {
	t.Helper()
	data, err := os.ReadFile(log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, args)
	}
	return out
}

// The SSH transport runs ssh with the fixed argument list and no shell, and
// carries the API calls, the event stream and the attach WebSocket, each
// with the token.
func TestSSHTransport(t *testing.T) {
	srv := clienttest.New(t)
	exe, log := useFakeSSHProxy(t, srv)
	host := "ssh://me@server:2222" + remoteSocket
	c, err := New(host, WithSSHCommand(exe), WithToken(testToken))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Remote() || c.Socket() != "" || c.Host() != host || c.BaseURL() != "http://sandpitd" {
		t.Errorf("remote %v, socket %q, host %q, base %q", c.Remote(), c.Socket(), c.Host(), c.BaseURL())
	}
	checkTokenOnAllKinds(t, c, srv, testToken)

	runs := fakeSSHRuns(t, log)
	if len(runs) == 0 || len(runs) > maxSSHConns {
		t.Fatalf("%d ssh runs, want 1 to %d", len(runs), maxSSHConns)
	}
	want := []string{"-o", "BatchMode=yes", "-p", "2222", "--", "me@server", "sandpit", "system", "dial-stdio", "--socket", remoteSocket}
	for _, args := range runs {
		if !slices.Equal(args, want) {
			t.Errorf("ssh arguments %q, want %q", args, want)
		}
	}
	c.CloseIdleConnections()

	// With no user, port or socket, the arguments have none of them.
	exe, log = useFakeSSH(t, "nodaemon")
	c, err = New("ssh://server", WithSSHCommand(exe))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = c.Health(context.Background())
	runs = fakeSSHRuns(t, log)
	if len(runs) != 1 || !slices.Equal(runs[0], []string{"-o", "BatchMode=yes", "--", "server", "sandpit", "system", "dial-stdio"}) {
		t.Errorf("ssh arguments %q", runs)
	}
}

// When ssh cannot connect, or dial-stdio fails on the server, the error is
// an *UnreachableError with an *SSHError, its exit code, the last line of
// its stderr and a hint.
func TestSSHErrors(t *testing.T) {
	tests := []struct {
		mode, text, hint string
		code             int
	}{
		{"hostkey", "ssh exited with code 255: Host key verification failed.", "host key", 255},
		{"denied", "ssh exited with code 255: me@server: Permission denied (publickey).", "ssh-add", 255},
		{"notfound", "ssh exited with code 127: bash: line 1: sandpit: command not found", "Install Sandpit on the server", 127},
		{"nodaemon", "ssh exited with code 1: cannot connect to the Sandpit daemon on this server; start it with: sandpit daemon start", "", 1},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			exe, _ := useFakeSSH(t, tt.mode)
			c, err := New("ssh://me@server", WithSSHCommand(exe), WithToken(testToken))
			if err != nil {
				t.Fatal(err)
			}
			for _, call := range []func() error{
				func() error { _, err := c.Health(context.Background()); return err },
				// A POST with an Idempotency-Key is not sent again.
				func() error { _, err := c.StartSandbox(context.Background(), "box"); return err },
			} {
				err := call()
				var u *UnreachableError
				var se *SSHError
				if !errors.As(err, &u) || !errors.Is(err, ErrUnreachable) || !errors.As(err, &se) {
					t.Fatalf("error %v, want an UnreachableError with an SSHError", err)
				}
				if u.Socket != "ssh://me@server" || se.ExitCode != tt.code {
					t.Errorf("socket %q, exit code %d", u.Socket, se.ExitCode)
				}
				if !strings.Contains(err.Error(), tt.text) || !strings.Contains(err.Error(), "cannot connect to the Sandpit daemon at ssh://me@server") {
					t.Errorf("error text %q", err.Error())
				}
				if strings.Contains(err.Error(), testToken) {
					t.Error("the error has the token")
				}
				if !strings.Contains(se.Hint(), tt.hint) || (tt.hint == "") != (se.Hint() == "") {
					t.Errorf("hint %q, want %q", se.Hint(), tt.hint)
				}
			}
		})
	}
}

// The client keeps only the end of the stderr of ssh, and cleans the
// terminal escapes out of it.
func TestSSHStderrIsCleaned(t *testing.T) {
	exe, _ := useFakeSSH(t, "noisy")
	c, err := New("ssh://server", WithSSHCommand(exe))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Health(context.Background())
	var se *SSHError
	if !errors.As(err, &se) {
		t.Fatalf("error %v", err)
	}
	if len(se.Stderr) > sshStderrTail || strings.ContainsAny(se.Stderr, "\x1b\x07\r") {
		t.Errorf("stderr of %d bytes, escapes: %v", len(se.Stderr), strings.ContainsAny(se.Stderr, "\x1b\x07\r"))
	}
	if !strings.HasSuffix(se.Error(), "Permission denied (publickey).") || strings.Contains(se.Error(), "\n") {
		t.Errorf("error text %q", se.Error())
	}
	if se.Hint() == "" {
		t.Error("no hint")
	}
}

// A missing ssh program gives an UnreachableError. New refuses a path with
// a control character.
func TestSSHCommand(t *testing.T) {
	c, err := New("ssh://server", WithSSHCommand(filepath.Join(t.TempDir(), "no-ssh")))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Health(context.Background())
	var u *UnreachableError
	if !errors.As(err, &u) || !strings.Contains(err.Error(), "cannot start the ssh program") {
		t.Errorf("error %v", err)
	}
	if _, err := New("ssh://server", WithSSHCommand("ssh\n-oProxyCommand=x")); err == nil {
		t.Error("a path with a control character is accepted")
	}
}

// At most maxSSHConns ssh processes run at a time. A request that needs one
// more connection waits until a connection closes.
func TestSSHConnectionLimit(t *testing.T) {
	srv := clienttest.New(t)
	exe, log := useFakeSSHProxy(t, srv)
	c, err := New("ssh://server"+remoteSocket, WithSSHCommand(exe))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var streams []*EventStream
	for i := 0; i < maxSSHConns; i++ {
		s, err := c.Events(ctx, EventFilter{NoReconnect: true})
		if err != nil {
			t.Fatalf("stream %d: %v", i, err)
		}
		streams = append(streams, s)
	}
	if n := len(fakeSSHRuns(t, log)); n != maxSSHConns {
		t.Fatalf("%d ssh runs, want %d", n, maxSSHConns)
	}
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	_, err = c.Health(short)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a fifth connection: %v, want a timeout", err)
	}
	streams[0].Close()
	if _, err := c.Health(ctx); err != nil {
		t.Fatalf("after a close: %v", err)
	}
	for _, s := range streams[1:] {
		s.Close()
	}
	if n := len(fakeSSHRuns(t, log)); n != maxSSHConns+1 {
		t.Errorf("%d ssh runs, want %d", n, maxSSHConns+1)
	}
	c.CloseIdleConnections()
}

// A WebSocket keeps its ssh process after the HTTP transport hands over
// the connection, and the process still counts: with 4 attach sessions
// open, a request waits until a session ends.
//
// The test counts the ssh processes that run at the same time. The total
// number of runs is not constant: the HTTP transport goes on with the dial
// of a request that timed out, so that dial and the dial of the next request
// can each start ssh when a session ends.
func TestSSHProcessLimitWithWebSockets(t *testing.T) {
	srv := clienttest.New(t)
	exe, log := useFakeSSHProxy(t, srv)
	live := filepath.Join(t.TempDir(), "live")
	t.Setenv(fakeSSHLiveEnv, live)
	srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	c, err := New("ssh://server"+remoteSocket, WithSSHCommand(exe))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	cmd := []string{"cat"}
	var sessions []*Session
	for len(sessions) < maxSSHConns {
		x, err := c.CreateExec(ctx, "box", api.ExecCreate{Cmd: &cmd})
		if err != nil {
			t.Fatal(err)
		}
		s, err := c.Attach(ctx, x.Id, AttachOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sessions = append(sessions, s)
	}
	runs := len(fakeSSHRuns(t, log))
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	_, err = c.Health(short)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a request with 4 sessions open: %v, want a timeout", err)
	}
	if n := len(fakeSSHRuns(t, log)); n != runs {
		t.Errorf("%d ssh runs with 4 sessions open, want %d", n, runs)
	}
	sessions[0].Close()
	long, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := c.Health(long); err != nil {
		t.Fatalf("after a session ended: %v", err)
	}
	for _, s := range sessions[1:] {
		s.Close()
	}
	c.CloseIdleConnections()
	// One run for the exec requests, one for each session, and one for each
	// of the two health requests.
	if n := len(fakeSSHRuns(t, log)); n > maxSSHConns+3 {
		t.Errorf("%d ssh runs", n)
	}
	// Windows cannot tell with a signal if a process runs.
	if n := fakeSSHMaxLive(t, live); n != maxSSHConns && runtime.GOOS != "windows" {
		t.Errorf("%d ssh processes at the same time, want %d", n, maxSSHConns)
	}
}

// Close ends ssh: first with the end of its input, and after 2 seconds by
// force.
func TestSSHCloseStopsSSH(t *testing.T) {
	exe, _ := useFakeSSH(t, "hang")
	done := make(chan struct{})
	conn, err := startSSH(exe, []string{"-o", "BatchMode=yes", "--", "server", "sandpit", "system", "dial-stdio"}, "ssh://server", func() { close(done) })
	if err != nil {
		t.Fatal(err)
	}
	if conn.RemoteAddr().String() != "ssh://server" || conn.RemoteAddr().Network() != "ssh" {
		t.Errorf("remote address %v", conn.RemoteAddr())
	}
	// The pipes of os.Pipe have no deadlines on Windows. SetDeadline must
	// tell this, and not do nothing.
	err = conn.SetDeadline(time.Now().Add(time.Hour))
	if runtime.GOOS == "windows" {
		if !errors.Is(err, os.ErrNoDeadline) {
			t.Errorf("deadline: %v, want os.ErrNoDeadline", err)
		}
	} else if err != nil {
		t.Errorf("deadline: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	// This ssh runs until the end by force.
	select {
	case <-done:
		t.Error("Close waits for ssh")
	default:
	}
	select {
	case <-done:
	case <-time.After(sshExitWait + 5*time.Second):
		t.Fatal("ssh still runs after Close")
	}
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Error("read after Close")
	}
}

// When a wrapper program runs ssh as a child and does not exit, Close
// stops the wrapper and its child: the whole process group of the wrapper.
func TestSSHCloseStopsWrapperChild(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the test reads /proc")
	}
	exe, _ := useFakeSSH(t, "wrapper")
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	t.Setenv(fakeSSHChildEnv, pidFile)
	done := make(chan struct{})
	conn, err := startSSH(exe, []string{"-o", "BatchMode=yes", "--", "server", "sandpit", "system", "dial-stdio"}, "ssh://server", func() { close(done) })
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	for deadline := time.Now().Add(10 * time.Second); pid == 0; {
		if b, err := os.ReadFile(pidFile); err == nil && len(b) > 0 {
			pid, _ = strconv.Atoi(string(b))
		} else if time.Now().After(deadline) {
			conn.Close()
			t.Fatal("the wrapper started no child")
		} else {
			time.Sleep(10 * time.Millisecond)
		}
	}
	conn.Close()
	select {
	case <-done:
	case <-time.After(sshExitWait + 5*time.Second):
		t.Fatal("the wrapper still runs after Close")
	}
	// The killed child is gone, or a zombie when no init process reaps it.
	for deadline := time.Now().Add(5 * time.Second); ; {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			break
		}
		if i := strings.LastIndexByte(string(stat), ')'); i > 0 && strings.HasPrefix(string(stat[i+1:]), " Z") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child %d of the wrapper still runs after Close", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestTailBuffer(t *testing.T) {
	tb := &tailBuffer{max: 8}
	for _, s := range []string{"abc", "defg", "hijkl"} {
		_, _ = tb.Write([]byte(s))
	}
	if got := tb.String(); got != "efghijkl" {
		t.Errorf("tail %q", got)
	}
	_, _ = tb.Write([]byte("0123456789"))
	if got := tb.String(); got != "23456789" {
		t.Errorf("tail %q", got)
	}
}

// SSHCommandArgs gives the arguments of ssh for a command on the server,
// and refuses words that a shell can change.
func TestSSHCommandArgs(t *testing.T) {
	args, err := SSHCommandArgs("ssh://me@server:2200/run/x.sock", "sandpit", "token", "create", "laptop-prod", "--scope", "run", "--format", "json")
	want := []string{"-o", "BatchMode=yes", "-p", "2200", "--", "me@server", "sandpit", "token", "create", "laptop-prod", "--scope", "run", "--format", "json"}
	if err != nil || !slices.Equal(args, want) {
		t.Errorf("args %q, %v", args, err)
	}
	for _, remote := range [][]string{nil, {"-x"}, {"sandpit", "a b"}, {"sandpit", "$(id)"}, {"sandpit", ""}, {"sandpit", "a;b"}} {
		if _, err := SSHCommandArgs("ssh://server", remote...); err == nil {
			t.Errorf("remote %q is accepted", remote)
		}
	}
	if _, err := SSHCommandArgs("tcp://server:1", "sandpit"); err == nil {
		t.Error("a tcp:// host is accepted")
	}
}

// WithSSHConnections permits more connections at the same time, for a client
// that forwards ports.
func TestWithSSHConnections(t *testing.T) {
	srv := clienttest.New(t)
	exe, log := useFakeSSHProxy(t, srv)
	c, err := New("ssh://server"+remoteSocket, WithSSHCommand(exe), WithSSHConnections(maxSSHConns+2))
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxSSHConns + 2 {
		s, err := c.Events(t.Context(), EventFilter{NoReconnect: true})
		if err != nil {
			t.Fatalf("stream %d: %v", i, err)
		}
		defer s.Close()
	}
	if n := len(fakeSSHRuns(t, log)); n != maxSSHConns+2 {
		t.Errorf("%d ssh runs, want %d", n, maxSSHConns+2)
	}
}
