//go:build linux

package agent

import (
	"archive/tar"
	"bytes"
	"encoding/json"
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
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// testWriter sends the log of the agent to the test log.
type testWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *testWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *testWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

type testGuest struct {
	t      *testing.T
	root   string
	client *guestproto.Client
	agent  *agent
	log    *testWriter
	done   chan int
	opts   options
	once   sync.Once
}

const testAgentUID = 30033

// agentUserForTest returns the name, UID and GID of the agent user in the
// tests. With no root, a process can only run with the user and group of
// the test, and the group can differ from the UID (as on CI runners).
func agentUserForTest() (name string, uid, gid int) {
	if os.Geteuid() == 0 {
		return "agent", testAgentUID, testAgentUID
	}
	return "agent", os.Getuid(), os.Getgid()
}

// execUser is the user of most test execs. As root, the execs run as root,
// because the agent user cannot open the test folders. With no root, a
// process can only run as the user of the test, which is also the agent
// user, so the execs use the default user.
func execUser() string {
	if os.Geteuid() == 0 {
		return "root"
	}
	return ""
}

func startGuest(t *testing.T, cfg guestproto.Config, mod func(*options)) *testGuest {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	s := sysRoot(root)
	writeTestFile(t, s.path("/etc/passwd"), "root:x:0:0:root:/root:/bin/sh\n", 0o644)
	writeTestFile(t, s.path("/etc/group"), "root:x:0:\ndocker:x:998:\n", 0o644)
	if cfg.AgentUser == "" {
		cfg.AgentUser, cfg.AgentUID, cfg.AgentGID = agentUserForTest()
	}
	if cfg.Workdir == "" {
		cfg.Workdir = "/tmp"
	}
	data, _ := json.Marshal(cfg)
	cfgPath := filepath.Join(root, "config.json")
	writeTestFile(t, cfgPath, string(data), 0o600)
	sockDir, err := os.MkdirTemp("", "sp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })

	g := &testGuest{t: t, root: root, log: &testWriter{}, done: make(chan int, 1)}
	started := make(chan *agent, 1)
	g.opts = options{
		configPath: cfgPath,
		listenPath: filepath.Join(sockDir, "run", "agent.sock"),
		root:       s,
		procRoot:   "/proc",
		dockerSock: filepath.Join(sockDir, "docker.sock"),
		dockerLog:  filepath.Join(root, "var/log/sandpit-dockerd.log"),
		stderr:     g.log,
		imageEnv:   []string{"PATH=/usr/local/bin:/usr/bin:/bin", "IMAGE_VAR=image"},
		started:    func(a *agent) { started <- a },
	}
	if mod != nil {
		mod(&g.opts)
	}
	go func() { g.done <- run(g.opts) }()
	select {
	case g.agent = <-started:
	case code := <-g.done:
		t.Fatalf("the agent exited with code %d:\n%s", code, g.log.String())
	case <-time.After(10 * time.Second):
		t.Fatal("the agent did not start")
	}
	conn, err := net.Dial("unix", g.opts.listenPath)
	if err != nil {
		t.Fatal(err)
	}
	c, hello, err := guestproto.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	if hello.Version != guestproto.Version || hello.Agent == "" {
		t.Fatalf("bad hello %+v", hello)
	}
	g.client = c
	t.Cleanup(func() {
		g.stop()
		if t.Failed() {
			t.Logf("agent log:\n%s", g.log.String())
		}
	})
	return g
}

func (g *testGuest) stop() { g.once.Do(g.doStop) }

func (g *testGuest) doStop() {
	select {
	case <-g.agent.quit:
	default:
		_, _ = g.client.Call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 3000})
	}
	select {
	case code := <-g.done:
		if code != 0 {
			g.t.Errorf("exit code %d", code)
		}
	case <-time.After(15 * time.Second):
		g.t.Error("the agent did not stop")
	}
	g.client.Close()
}

func (g *testGuest) call(req guestproto.Request) guestproto.Response {
	g.t.Helper()
	resp, err := g.client.Call(req)
	if err != nil {
		g.t.Fatalf("%s: %v", req.Op, err)
	}
	return resp
}

type frame struct {
	typ  byte
	data []byte
}

// attachment is an open attach stream with a frame reader.
type attachment struct {
	t      *testing.T
	st     net.Conn
	frames chan frame
	out    bytes.Buffer
	stderr bytes.Buffer
	exit   *int
}

func (g *testGuest) attach(id string) *attachment {
	g.t.Helper()
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpExecAttach, ExecID: id})
	if err != nil {
		g.t.Fatalf("attach %s: %v", id, err)
	}
	a := &attachment{t: g.t, st: st, frames: make(chan frame, 1024)}
	go func() {
		defer close(a.frames)
		for {
			typ, data, err := guestproto.ReadTyped(st)
			if err != nil {
				return
			}
			a.frames <- frame{typ, data}
		}
	}()
	g.t.Cleanup(func() { st.Close() })
	return a
}

func (a *attachment) send(typ byte, data []byte) {
	a.t.Helper()
	if err := guestproto.WriteTyped(a.st, typ, data); err != nil {
		a.t.Fatal(err)
	}
}

func (a *attachment) sendJSON(typ byte, v any) {
	b, _ := json.Marshal(v)
	a.send(typ, b)
}

// waitFor reads frames until the output has want, or the exit frame comes.
func (a *attachment) waitFor(want string) {
	a.t.Helper()
	deadline := time.After(10 * time.Second)
	for !strings.Contains(a.out.String(), want) {
		select {
		case f, ok := <-a.frames:
			if !ok {
				a.t.Fatalf("stream closed before %q; output %q", want, a.out.String())
			}
			a.add(f)
			if a.exit != nil && !strings.Contains(a.out.String(), want) {
				a.t.Fatalf("exit %d before %q; output %q", *a.exit, want, a.out.String())
			}
		case <-deadline:
			a.t.Fatalf("no %q in %q", want, a.out.String())
		}
	}
}

func (a *attachment) add(f frame) {
	switch f.typ {
	case guestproto.FrameStdout:
		a.out.Write(f.data)
	case guestproto.FrameStderr:
		a.stderr.Write(f.data)
	case guestproto.FrameExit:
		var e guestproto.Exit
		if err := json.Unmarshal(f.data, &e); err != nil {
			a.t.Fatalf("bad exit frame %q", f.data)
		}
		a.exit = &e.ExitCode
	}
}

// wait reads frames until the exit frame and the end of the stream.
func (a *attachment) wait() int {
	a.t.Helper()
	deadline := time.After(15 * time.Second)
	for {
		select {
		case f, ok := <-a.frames:
			if !ok {
				if a.exit == nil {
					a.t.Fatalf("stream closed with no exit frame; output %q", a.out.String())
				}
				return *a.exit
			}
			if a.exit != nil {
				a.t.Fatalf("frame %d after the exit frame", f.typ)
			}
			a.add(f)
		case <-deadline:
			a.t.Fatalf("no exit; output %q", a.out.String())
		}
	}
}

// waitAgentSession waits until the boot starts the agent session. The
// agent answers requests before its last boot steps, and the boot starts
// the agent session in the last step. An attach before that step gets "no
// exec agent". The daemon does not see this, because it always sends a
// start request for the agent session before it attaches.
func (g *testGuest) waitAgentSession() guestproto.Response {
	g.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st := g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
		if st.PID > 0 {
			return st
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("the boot did not start the agent session: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (g *testGuest) start(req guestproto.Request) guestproto.Response {
	g.t.Helper()
	req.Op = guestproto.OpExecStart
	resp := g.call(req)
	if resp.PID <= 0 {
		g.t.Fatalf("no PID in %+v", resp)
	}
	return resp
}

func TestExecOutputAndExitCode(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "e1", Argv: []string{"/bin/sh", "-c", "echo hi; echo oops >&2; exit 3"}, User: execUser()})
	a := g.attach("e1")
	if code := a.wait(); code != 3 {
		t.Fatalf("exit code %d", code)
	}
	if a.out.String() != "hi\n" || a.stderr.String() != "oops\n" {
		t.Fatalf("stdout %q stderr %q", a.out.String(), a.stderr.String())
	}
	st := g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: "e1"})
	if st.Running || st.ExitCode == nil || *st.ExitCode != 3 {
		t.Fatalf("bad status %+v", st)
	}
	// A later attach gets the buffer and the exit at once.
	b := g.attach("e1")
	if code := b.wait(); code != 3 || b.out.String() != "hi\n" || b.stderr.String() != "oops\n" {
		t.Fatalf("second attach: %d %q %q", code, b.out.String(), b.stderr.String())
	}
	// The ID can be used again after the exit.
	g.start(guestproto.Request{ExecID: "e1", Argv: []string{"true"}, User: execUser()})
	if code := g.attach("e1").wait(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
}

func TestExecErrors(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	for _, req := range []guestproto.Request{
		{ExecID: "", Argv: []string{"true"}},
		{ExecID: "../x", Argv: []string{"true"}},
		{ExecID: strings.Repeat("a", 65), Argv: []string{"true"}},
		{ExecID: "e", Argv: nil},
		{ExecID: "e", Argv: []string{"no-such-command-xyz"}},
		{ExecID: "e", Argv: []string{"true"}, Cwd: "/no/such/folder"},
		{ExecID: "e", Argv: []string{"true"}, User: "nobody-here"},
		{ExecID: "e", Argv: []string{"true"}, Env: map[string]string{"A=B": "x"}},
	} {
		req.Op = guestproto.OpExecStart
		if _, err := g.client.Call(req); err == nil {
			t.Errorf("%+v: no error", req)
		}
	}
	g.start(guestproto.Request{ExecID: "long", Argv: []string{"sleep", "30"}, User: execUser()})
	if _, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "long", Argv: []string{"true"}}); err == nil {
		t.Error("a second start of a running ID worked")
	}
	if _, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: "nope"}); err == nil {
		t.Error("status of an unknown exec worked")
	}
	if _, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpExecAttach, ExecID: "nope"}); err == nil {
		t.Error("attach to an unknown exec worked")
	}
	if _, err := g.client.Call(guestproto.Request{Op: "bogus"}); err == nil {
		t.Error("an unknown operation worked")
	}
	if _, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecSignal, ExecID: "long", Signal: "SIGNOPE"}); err == nil {
		t.Error("an unknown signal worked")
	}
	g.call(guestproto.Request{Op: guestproto.OpExecSignal, ExecID: "long", Signal: "KILL"})
	if code := g.attach("long").wait(); code != 137 {
		t.Fatalf("exit code %d", code)
	}
}

// A relative command starts in the working folder of the exec, as in a
// shell: ./gradlew, bin/rails, and a relative folder of PATH.
func TestExecRelativeCommand(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "run.sh"), "#!/bin/sh\necho run:$(pwd)\n", 0o755)
	writeTestFile(t, filepath.Join(dir, "bin", "rails"), "#!/bin/sh\necho rails:$1\n", 0o755)
	writeTestFile(t, filepath.Join(dir, "tools", "tool"), "#!/bin/sh\necho tool\n", 0o755)
	for _, tt := range []struct {
		id   string
		argv []string
		env  map[string]string
		want string
	}{
		{"dot", []string{"./run.sh"}, nil, "run:" + dir + "\n"},
		{"sub", []string{"bin/rails", "s"}, nil, "rails:s\n"},
		{"path", []string{"tool"}, map[string]string{"PATH": "/usr/bin:/bin:tools"}, "tool\n"},
	} {
		g.start(guestproto.Request{ExecID: tt.id, Argv: tt.argv, Env: tt.env, Cwd: dir, User: execUser()})
		a := g.attach(tt.id)
		if code := a.wait(); code != 0 || a.out.String() != tt.want {
			t.Errorf("%v: exit %d, output %q, want %q", tt.argv, code, a.out.String(), tt.want)
		}
	}
	// A relative command that is not in the working folder is not found.
	empty := t.TempDir()
	for _, name := range []string{"./run.sh", "bin/rails"} {
		_, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "none", Argv: []string{name}, Cwd: empty, User: execUser()})
		if err == nil || !strings.HasPrefix(err.Error(), `exec "`) || !strings.Contains(err.Error(), "no such file or directory") {
			t.Errorf("%s: got %v, want a not-found error", name, err)
		}
	}
}

func TestLookPathInDir(t *testing.T) {
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "x"), "", 0o755)
	writeTestFile(t, filepath.Join(dir, "sub", "y"), "", 0o755)
	writeTestFile(t, filepath.Join(dir, "noexec"), "", 0o644)
	for _, tt := range []struct {
		file, pathEnv, want string
		ok                  bool
	}{
		{"./x", "", dir + "/./x", true},
		{"sub/y", "", dir + "/sub/y", true},
		{"y", "/nope:sub", dir + "/sub/y", true},
		{"x", ":/nope", dir + "/x", true},
		{"x", "/nope", "", false},
		{"./noexec", "", "", false},
		{"./sub", "", "", false},
		{"sh", "/bin", "/bin/sh", true},
		{dir + "/x", "", dir + "/x", true},
	} {
		got, err := lookPath(tt.file, tt.pathEnv, dir)
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("lookPath(%q, %q) = %q, %v; want %q, ok %v", tt.file, tt.pathEnv, got, err, tt.want, tt.ok)
		}
	}
	if got, err := lookPath("./x", "", dir+"/"); err != nil || got != dir+"/./x" {
		t.Errorf("a folder with a slash at the end: %q, %v", got, err)
	}
}

func TestExecStdin(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "cat", Argv: []string{"cat"}, Stdin: true, User: execUser()})
	a := g.attach("cat")
	a.send(guestproto.FrameStdin, []byte("abc"))
	a.waitFor("abc")
	a.send(guestproto.FrameStdin, []byte("def\n"))
	a.send(guestproto.FrameCloseStdin, nil)
	if code := a.wait(); code != 0 || a.out.String() != "abcdef\n" {
		t.Fatalf("exit %d output %q", code, a.out.String())
	}
	// With no Stdin, the command reads /dev/null.
	g.start(guestproto.Request{ExecID: "cat2", Argv: []string{"cat"}, User: execUser()})
	if code := g.attach("cat2").wait(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
}

// goroutinesIn counts the goroutines that run fn.
func goroutinesIn(fn string) int {
	buf := make([]byte, 4<<20)
	n := runtime.Stack(buf, true)
	return strings.Count(string(buf[:n]), fn)
}

// waitExitFor reads frames until the exit frame, for at most d.
func (a *attachment) waitExitFor(d time.Duration) (int, bool) {
	deadline := time.After(d)
	for {
		select {
		case f, ok := <-a.frames:
			if !ok {
				return 0, false
			}
			a.add(f)
			if a.exit != nil {
				return *a.exit, true
			}
		case <-deadline:
			return 0, false
		}
	}
}

// A command that does not read its input does not block the attach
// frames: a signal frame after more input than a pipe holds acts at once,
// and a detach ends the attach.
func TestExecInputDoesNotBlockFrames(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "x", Argv: []string{"sleep", "30"}, Stdin: true, User: execUser()})
	a := g.attach("x")
	for range 16 {
		a.send(guestproto.FrameStdin, make([]byte, 32<<10)) // 512 KiB
	}
	a.send(guestproto.FrameCloseStdin, nil)
	a.sendJSON(guestproto.FrameSignal, guestproto.Signal{Signal: "SIGTERM"})
	if code, ok := a.waitExitFor(5 * time.Second); !ok || code != 143 {
		t.Fatalf("the signal frame after the input did not act: exit %d, %v", code, ok)
	}

	// A detach ends the attach, also while the pipe is full.
	g.start(guestproto.Request{ExecID: "y", Argv: []string{"sleep", "30"}, Stdin: true, User: execUser()})
	b := g.attach("y")
	for range 16 {
		b.send(guestproto.FrameStdin, make([]byte, 32<<10))
	}
	waitGoroutines(t, "(*session).writeInput", 1)
	b.st.Close() // detach
	waitGoroutines(t, "(*session).readInput", 0)
	if st := g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: "y"}); !st.Running {
		t.Fatal("the exec stopped at the detach")
	}

	// More input than the queue holds: the client waits, as with a full
	// pipe, until the command reads or exits. Another client can still
	// send a signal.
	c := g.attach("y")
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		chunk := make([]byte, 64<<10)
		for range (4 * maxStdinPending) / len(chunk) {
			if guestproto.WriteTyped(c.st, guestproto.FrameStdin, chunk) != nil {
				return
			}
		}
	}()
	waitGoroutines(t, "(*stdinQueue).push", 1)
	d := g.attach("y")
	d.sendJSON(guestproto.FrameSignal, guestproto.Signal{Signal: "SIGKILL"})
	if code, ok := d.waitExitFor(5 * time.Second); !ok || code != 137 {
		t.Fatalf("exit %d, %v", code, ok)
	}
	if code, ok := c.waitExitFor(5 * time.Second); !ok || code != 137 {
		t.Fatalf("the waiting client: exit %d, %v", code, ok)
	}
	// The guest reads no more after the exit frame. As the daemon does,
	// close the stream, which ends a write that waits.
	c.st.Close()
	<-sent
	waitGoroutines(t, "(*session).readInput", 0)
	waitGoroutines(t, "(*session).writeInput", 0)
}

// waitGoroutines waits until n goroutines run fn.
func waitGoroutines(t *testing.T, fn string, n int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for goroutinesIn(fn) != n {
		if time.Now().After(deadline) {
			t.Fatalf("%d goroutines run %s, want %d", goroutinesIn(fn), fn, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Input that is larger than the queue reaches a slow command in full, and
// the end of the input comes after it.
func TestExecLargeInputToSlowReader(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "wc", Argv: []string{"/bin/sh", "-c", "sleep 0.5; wc -c"}, Stdin: true, User: execUser()})
	a := g.attach("wc")
	total := 3*maxStdinPending + 12345
	go func() {
		data := bytes.Repeat([]byte("x"), total)
		for len(data) > 0 {
			n := min(len(data), 60<<10)
			if guestproto.WriteTyped(a.st, guestproto.FrameStdin, data[:n]) != nil {
				return
			}
			data = data[n:]
		}
		_ = guestproto.WriteTyped(a.st, guestproto.FrameCloseStdin, nil)
	}()
	if code := a.wait(); code != 0 || strings.TrimSpace(a.out.String()) != strconv.Itoa(total) {
		t.Fatalf("exit %d, output %q, want %d", code, a.out.String(), total)
	}
}

func TestExecTTY(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{
		ExecID: "tty", TTY: true, Stdin: true, Rows: 30, Cols: 100, User: execUser(),
		Argv: []string{"/bin/sh", "-c", `stty size; echo "term=$TERM"; read x; stty size; echo "got:$x"; read y; echo "end:$y"`},
	})
	a := g.attach("tty")
	a.waitFor("30 100")
	a.waitFor("term=xterm-256color")
	a.sendJSON(guestproto.FrameResize, guestproto.Resize{Cols: 120, Rows: 40})
	a.send(guestproto.FrameStdin, []byte("hello\n"))
	a.waitFor("40 120")
	a.waitFor("got:hello")
	// Close stdin sends EOT: read gets EOF and the shell ends the line.
	a.send(guestproto.FrameCloseStdin, nil)
	a.waitFor("end:")
	if code := a.wait(); code != 0 {
		t.Fatalf("exit code %d, output %q", code, a.out.String())
	}
	if a.stderr.Len() != 0 {
		t.Fatalf("a TTY exec has stderr frames: %q", a.stderr.String())
	}
}

func TestExecResizeAndSignalCalls(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{
		ExecID: "t2", TTY: true, Stdin: true, User: execUser(),
		Argv: []string{"/bin/sh", "-c", `trap 'stty size; exit 9' USR1; echo ready; while :; do sleep 0.05; done`},
	})
	a := g.attach("t2")
	a.waitFor("ready")
	g.call(guestproto.Request{Op: guestproto.OpExecResize, ExecID: "t2", Rows: 50, Cols: 132})
	if _, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecResize, ExecID: "t2", Rows: -1, Cols: 0}); err == nil {
		t.Error("a bad size worked")
	}
	g.call(guestproto.Request{Op: guestproto.OpExecSignal, ExecID: "t2", Signal: "SIGUSR1"})
	a.waitFor("50 132")
	if code := a.wait(); code != 9 {
		t.Fatalf("exit code %d", code)
	}
}

func TestExecSignalFrame(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "s", Argv: []string{"sleep", "60"}, User: execUser()})
	a := g.attach("s")
	// A second client at the same time gets the same exit.
	b := g.attach("s")
	a.sendJSON(guestproto.FrameSignal, guestproto.Signal{Signal: "SIGTERM"})
	if code := a.wait(); code != 143 {
		t.Fatalf("exit code %d", code)
	}
	if code := b.wait(); code != 143 {
		t.Fatalf("second client: exit code %d", code)
	}
}

// The end of a terminal ends each program of its shell, also a job in the
// background and a stopped job. A program that nohup started goes on until
// a SIGKILL.
func TestExecHangUpEndsTheSession(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	alive := func(pid int) bool {
		procs, err := listProcs("/proc")
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(procs, func(p procInfo) bool { return p.pid == pid })
	}
	for _, tt := range []struct {
		signal string
		code   int
		nohup  bool // the program of nohup is alive after the signal
	}{{"SIGHUP", 129, true}, {"SIGKILL", 137, false}} {
		id := "hup-" + tt.signal
		g.start(guestproto.Request{
			ExecID: id, TTY: true, Stdin: true, User: execUser(),
			Argv: []string{"/bin/sh", "-c", `set -m
sleep 300 & a=$!
sleep 300 & b=$!; kill -STOP $b
nohup sleep 300 >/dev/null 2>&1 & c=$!
sleep 0.2; echo "jobs $a $b $c end"; wait`},
		})
		a := g.attach(id)
		a.waitFor("end")
		var jobs [3]int
		text := a.out.String()
		if _, err := fmt.Sscanf(text[strings.Index(text, "jobs "):], "jobs %d %d %d", &jobs[0], &jobs[1], &jobs[2]); err != nil {
			t.Fatalf("output %q: %v", text, err)
		}
		t.Cleanup(func() { _ = syscall.Kill(jobs[2], syscall.SIGKILL) })
		for _, pid := range jobs {
			if !alive(pid) {
				t.Fatalf("the job %d does not run; output %q", pid, text)
			}
		}
		a.sendJSON(guestproto.FrameSignal, guestproto.Signal{Signal: tt.signal})
		if code := a.wait(); code != tt.code {
			t.Errorf("%s: exit code %d", tt.signal, code)
		}
		deadline := time.Now().Add(5 * time.Second)
		for alive(jobs[0]) || alive(jobs[1]) || (!tt.nohup && alive(jobs[2])) {
			if time.Now().After(deadline) {
				t.Fatalf("%s: a job still runs: %v, %v, %v", tt.signal, alive(jobs[0]), alive(jobs[1]), alive(jobs[2]))
			}
			time.Sleep(10 * time.Millisecond)
		}
		if tt.nohup && !alive(jobs[2]) {
			t.Errorf("%s ended the program of nohup", tt.signal)
		}
	}
}

func TestExecManyAttachesShareOutput(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "m", Argv: []string{"cat"}, Stdin: true, User: execUser()})
	a, b := g.attach("m"), g.attach("m")
	b.send(guestproto.FrameStdin, []byte("from-b\n"))
	a.waitFor("from-b")
	b.waitFor("from-b")
	a.send(guestproto.FrameCloseStdin, nil)
	if a.wait() != 0 || b.wait() != 0 {
		t.Fatal("bad exit")
	}
}

func TestExecDetachKeepsRunning(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "d", Argv: []string{"cat"}, Stdin: true, User: execUser()})
	a := g.attach("d")
	a.send(guestproto.FrameStdin, []byte("one\n"))
	a.waitFor("one")
	a.st.Close() // detach
	waittest.Gone(t, "agent.(*execManager).attach")
	if st := g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: "d"}); !st.Running {
		t.Fatal("the exec stopped at detach")
	}
	b := g.attach("d")
	b.waitFor("one") // from the ring buffer
	b.send(guestproto.FrameStdin, []byte("two\n"))
	b.waitFor("two")
	b.send(guestproto.FrameCloseStdin, nil)
	if code := b.wait(); code != 0 || b.out.String() != "one\ntwo\n" {
		t.Fatalf("exit %d output %q", code, b.out.String())
	}
}

func TestExecUserAndEnv(t *testing.T) {
	cfg := guestproto.Config{
		Env:      map[string]string{"SANDPIT": "1", "SSL_CERT_FILE": "/config.pem"},
		GitName:  "Ann Example",
		GitEmail: "ann@example.com",
	}
	g := startGuest(t, cfg, func(o *options) {
		writeTestFile(t, o.root.path(guestproto.CACertPath), string(testCAPEM(t, "Sandpit test CA")), 0o644)
	})
	name, uid, gid := agentUserForTest()
	g.start(guestproto.Request{ExecID: "env", Argv: []string{"/bin/sh", "-c", "id -u; pwd; env"}, Env: map[string]string{"REQ": "r"}})
	a := g.attach("env")
	if code := a.wait(); code != 0 {
		t.Fatalf("exit %d: %q %q", code, a.out.String(), a.stderr.String())
	}
	out := a.out.String()
	for _, want := range []string{
		fmt.Sprintf("%d\n", uid),
		"USER=" + name + "\n",
		"HOME=/home/" + name + "\n",
		"SANDPIT=1\n",
		"REQ=r\n",
		"IMAGE_VAR=image\n",
		"LANG=C.UTF-8\n",
		"SSL_CERT_FILE=/config.pem\n",
		"CURL_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt\n",
		"NODE_EXTRA_CA_CERTS=/.sandpit/ca.pem\n",
		"\n/tmp\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in the output:\n%s", want, out)
		}
	}
	// The boot steps ran in the test root.
	passwd := readTestFile(t, filepath.Join(g.root, "etc/passwd"))
	if !strings.Contains(passwd, fmt.Sprintf("%s:x:%d:%d:", name, uid, gid)) {
		t.Errorf("bad passwd:\n%s", passwd)
	}
	gitcfg := readTestFile(t, filepath.Join(g.root, "home", name, ".gitconfig"))
	if !strings.Contains(gitcfg, `name = "Ann Example"`) {
		t.Errorf("bad .gitconfig %q", gitcfg)
	}
	// Root runs as root. With no root, the test can only run processes as
	// its own user.
	if os.Geteuid() != 0 {
		return
	}
	g.start(guestproto.Request{ExecID: "root", Argv: []string{"id", "-u"}, User: "0", Cwd: "/"})
	if b := g.attach("root"); b.wait() != 0 || b.out.String() != "0\n" {
		t.Fatalf("root exec: %q", b.out.String())
	}
}

func TestAgentSession(t *testing.T) {
	// The agent user must be able to write the marker file.
	mdir, err := os.MkdirTemp("", "spm")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(mdir) })
	if err := os.Chmod(mdir, 0o777); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(mdir, "runs")
	cfg := guestproto.Config{
		AgentAutostart: true,
		AgentCommand:   []string{"/bin/sh", "-c", "echo run >> " + marker + "; echo agent-up; read x; exit 7"},
	}
	g := startGuest(t, cfg, nil)
	g.waitAgentSession()
	a := g.attach(guestproto.AgentExecID)
	a.waitFor("agent-up")
	st := g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
	if !st.Running || st.PID <= 0 {
		t.Fatalf("bad status %+v", st)
	}
	// A start of the running agent returns the session.
	again := g.call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: guestproto.AgentExecID})
	if again.PID != st.PID {
		t.Fatalf("start returned PID %d, want %d", again.PID, st.PID)
	}
	// A start of a new session does not get the one that runs.
	fresh := guestproto.Request{Op: guestproto.OpExecStart, ExecID: guestproto.AgentExecID, New: true, Argv: []string{"/bin/sh", "-c", "echo other; read x"}}
	if resp, err := g.client.Call(fresh); err == nil || resp.Error != guestproto.ErrAgentRunning {
		t.Fatalf("a new start of the running agent: %+v, %v", resp, err)
	}
	a.send(guestproto.FrameStdin, []byte("\n"))
	if code := a.wait(); code != 7 {
		t.Fatalf("exit code %d", code)
	}
	st = g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
	if st.Running || st.ExitCode == nil || *st.ExitCode != 7 {
		t.Fatalf("bad status after the exit %+v", st)
	}
	// A new start runs the agent again.
	g.start(guestproto.Request{ExecID: guestproto.AgentExecID})
	b := g.attach(guestproto.AgentExecID)
	b.waitFor("agent-up")
	if runs := readTestFile(t, marker); runs != "run\nrun\n" {
		t.Fatalf("runs %q", runs)
	}
	b.send(guestproto.FrameStdin, []byte("\n"))
	b.wait()
	// A start with a command is for this session only.
	g.start(fresh)
	c := g.attach(guestproto.AgentExecID)
	c.waitFor("other")
	c.send(guestproto.FrameStdin, []byte("\n"))
	c.wait()
	g.start(guestproto.Request{ExecID: guestproto.AgentExecID})
	g.attach(guestproto.AgentExecID).waitFor("agent-up")
}

// TestTerminalOfSessions checks which terminal variables a session gets: the
// agent session has the terminal of the start until a request gives another
// one, and a command has only the terminal of its request.
func TestTerminalOfSessions(t *testing.T) {
	show := []string{"/bin/sh", "-c", `echo "[$COLORTERM][$TERM_PROGRAM]"`}
	g := startGuest(t, guestproto.Config{
		AgentAutostart: true,
		AgentCommand:   show,
		Env:            map[string]string{"TERM_PROGRAM": "mine"},
		Terminal:       map[string]string{"COLORTERM": "boot", "TERM_PROGRAM": "boot"},
	}, nil)
	g.waitAgentSession()
	want := func(id, out string) {
		t.Helper()
		a := g.attach(id)
		if a.wait(); strings.TrimSpace(a.out.String()) != out {
			t.Errorf("%s: output %q, want %q", id, a.out.String(), out)
		}
	}
	want(guestproto.AgentExecID, "[boot][mine]")
	g.start(guestproto.Request{ExecID: guestproto.AgentExecID})
	want(guestproto.AgentExecID, "[boot][mine]")
	g.start(guestproto.Request{ExecID: guestproto.AgentExecID, Terminal: map[string]string{"COLORTERM": "client"}})
	want(guestproto.AgentExecID, "[client][mine]")

	g.start(guestproto.Request{ExecID: "tty", Argv: show, TTY: true, User: execUser(), Terminal: map[string]string{"COLORTERM": "client"}})
	want("tty", "[client][mine]")
	// A command of a client that says nothing, for example an SSH session.
	g.start(guestproto.Request{ExecID: "none", Argv: show, TTY: true, User: execUser()})
	want("none", "[][mine]")
	g.start(guestproto.Request{ExecID: "pipe", Argv: show, User: execUser(), Terminal: map[string]string{"COLORTERM": "client"}})
	want("pipe", "[][mine]")
}

func TestShutdownStopsExecs(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "term", Argv: []string{"sleep", "60"}, User: execUser()})
	// This one ignores SIGTERM and gets SIGKILL.
	g.start(guestproto.Request{ExecID: "stubborn", User: execUser(),
		Argv: []string{"/bin/sh", "-c", "trap '' TERM; echo ok; while :; do sleep 0.05; done"}})
	s := g.attach("stubborn")
	s.waitFor("ok")
	a := g.attach("term")
	begin := time.Now()
	resp := g.call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 500})
	if !resp.OK {
		t.Fatalf("bad response %+v", resp)
	}
	if code := a.wait(); code != 143 {
		t.Fatalf("exit code %d", code)
	}
	if code := s.wait(); code != 137 {
		t.Fatalf("stubborn exit code %d", code)
	}
	if d := time.Since(begin); d > 5*time.Second {
		t.Fatalf("shutdown took %v", d)
	}
	select {
	case code := <-g.done:
		if code != 0 {
			t.Fatalf("exit code %d", code)
		}
		g.done <- code
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return")
	}
}

// An interactive shell ignores SIGTERM. A shutdown must not wait for it
// until the timeout: a session with a terminal also gets SIGHUP. Its
// stopped job continues, so that it can stop.
func TestShutdownStopsInteractiveShell(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "shell", Argv: []string{"/bin/sh", "-i"}, TTY: true, User: execUser()})
	s := g.attach("shell")
	s.send(guestproto.FrameStdin, []byte("echo rea\"dy\"\n"))
	s.waitFor("ready")
	// A stopped process that leads a session with a terminal.
	g.start(guestproto.Request{ExecID: "stopped", TTY: true, User: execUser(),
		Argv: []string{"/bin/sh", "-c", "trap 'exit 7' TERM; echo ok; while :; do sleep 0.05; done"}})
	p := g.attach("stopped")
	p.waitFor("ok")
	g.call(guestproto.Request{Op: guestproto.OpExecSignal, ExecID: "stopped", Signal: "SIGSTOP"})
	begin := time.Now()
	g.call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 8000})
	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("the shutdown took %v; an interactive shell must end at once", took)
	}
	if code := s.wait(); code != 129 {
		t.Errorf("exit code of the shell %d, want 129 (SIGHUP)", code)
	}
	p.wait()
}

// runAsPID1 runs the test name again as PID 1 of a new PID namespace, as
// sandpit-init runs in the guest, so that the test can turn on the work of
// PID 1 without a risk for the processes of the host.
func runAsPID1(t *testing.T, name string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("a PID namespace needs root")
	}
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("no unshare")
	}
	cmd := exec.Command(unshare, "--pid", "--fork", "--mount-proc", "--uts", "--",
		os.Args[0], "-test.run=^"+name+"$", "-test.count=1", "-test.v")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the test as PID 1: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- PASS: "+name) {
		t.Fatalf("the test as PID 1 did not pass:\n%s", out)
	}
}

// As PID 1, a shutdown gives SIGTERM and the timeout to all processes, not
// only to the exec leaders: a background process of an exec that exited, a
// process that called setsid, and a member of an exec group that outlives
// its leader.
func TestShutdownStopsAllProcessesAsPID1(t *testing.T) {
	if os.Getpid() != 1 {
		runAsPID1(t, "TestShutdownStopsAllProcessesAsPID1")
		return
	}
	g := startGuest(t, guestproto.Config{Hostname: "pid1-test"}, func(o *options) { o.pid1 = true })
	d := t.TempDir()
	// slow is a process that needs half a second to stop after SIGTERM,
	// like a database that saves its data.
	slow := func(name string) string {
		m := filepath.Join(d, name)
		return fmt.Sprintf("trap 'sleep 0.5; echo done > %s; exit 0' TERM; touch %s.up; while :; do sleep 0.05; done", m, m)
	}
	waitFile := func(p string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(p); err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no %s", p)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	// The exec exits at once and leaves a background process.
	g.start(guestproto.Request{ExecID: "bg", User: execUser(),
		Argv: []string{"/bin/sh", "-c", `/bin/sh -c "$1" >/dev/null 2>&1 &`, "sh", slow("orphan")}})
	if code := g.attach("bg").wait(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	// A running exec with a child that called setsid.
	g.start(guestproto.Request{ExecID: "setsid", User: execUser(),
		Argv: []string{"/bin/sh", "-c", `setsid /bin/sh -c "$1" >/dev/null 2>&1 & exec sleep 60`, "sh", slow("setsid")}})
	// A leader that stops at once, and a member of its group that is slow.
	g.start(guestproto.Request{ExecID: "group", User: execUser(),
		Argv: []string{"/bin/sh", "-c", `/bin/sh -c "$1" & wait`, "sh", slow("member")}})
	for _, n := range []string{"orphan", "setsid", "member"} {
		waitFile(filepath.Join(d, n+".up"))
	}
	begin := time.Now()
	g.call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 5000})
	if took := time.Since(begin); took > 4*time.Second {
		t.Errorf("the shutdown took %v; it must end when the processes are gone", took)
	}
	for _, n := range []string{"orphan", "setsid", "member"} {
		if b, err := os.ReadFile(filepath.Join(d, n)); err != nil || string(b) != "done\n" {
			t.Errorf("the %s process did not stop after SIGTERM: %q, %v", n, b, err)
		}
	}
}

// An interactive shell on a terminal of its own, as in tmux, is not the
// leader of an exec. It ignores SIGTERM and gets SIGHUP. A daemon with no
// terminal gets no SIGHUP.
func TestShutdownHangsUpTerminalsAsPID1(t *testing.T) {
	if os.Getpid() != 1 {
		runAsPID1(t, "TestShutdownHangsUpTerminalsAsPID1")
		return
	}
	g := startGuest(t, guestproto.Config{Hostname: "pid1-test"}, func(o *options) { o.pid1 = true })
	d := t.TempDir()
	master, slave, err := openPTY()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	// The guest process of the test starts the shell, as tmux does.
	fd := slave.Fd()
	if _, err := g.agent.reaper.forkExec("/bin/sh", []string{"sh", "-i"}, &syscall.ProcAttr{
		Dir: "/", Env: []string{"PATH=/usr/bin:/bin", "PS1=ready"}, Files: []uintptr{fd, fd, fd},
		Sys: &syscall.SysProcAttr{Setsid: true, Setctty: true},
	}, nil); err != nil {
		t.Fatal(err)
	}
	slave.Close()
	var out []byte
	for buf := make([]byte, 256); !bytes.Contains(out, []byte("ready")); {
		n, err := master.Read(buf)
		if err != nil {
			t.Fatalf("no prompt: %q, %v", out, err)
		}
		out = append(out, buf[:n]...)
	}
	hup := filepath.Join(d, "hup")
	g.start(guestproto.Request{ExecID: "daemon", User: execUser(), Argv: []string{"/bin/sh", "-c",
		`setsid /bin/sh -c 'trap "touch '"$1"'" HUP; trap "exit 0" TERM; touch "$0.up"; while :; do sleep 0.05; done' "$1" >/dev/null 2>&1 &`, "sh", hup}})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(hup + ".up"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the daemon process did not start")
		}
	}
	begin := time.Now()
	g.call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 8000})
	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("the shutdown took %v; the shell must end on SIGHUP", took)
	}
	if _, err := os.Stat(hup); err == nil {
		t.Error("a process with no terminal got SIGHUP")
	}
}

// The guest keeps the stop timeout of the daemon, which allows up to 24
// hours, and does not cut it.
func TestShutdownKeepsLongTimeout(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: int((30 * time.Minute).Milliseconds())})
	if !strings.Contains(g.log.String(), "(timeout 30m0s)") {
		t.Fatalf("the shutdown did not use the timeout of 30 minutes:\n%s", g.log.String())
	}
}

// A signal that ends a Go program, from another process, does not stop
// sandpit-init: "sudo kill -HUP 1" must not kill the sandbox.
func TestStraySignalsKeepTheAgent(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGABRT} {
		if err := syscall.Kill(os.Getpid(), sig); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(g.log.String(), "sandpit-init keeps running") {
		if time.Now().After(deadline) {
			t.Fatal("no log line for the ignored signals")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if h := g.call(guestproto.Request{Op: guestproto.OpHealth}); !h.OK {
		t.Fatalf("bad health %+v", h)
	}
	select {
	case code := <-g.done:
		t.Fatalf("the agent exited with code %d", code)
	default:
	}
}

func TestFilesRoundTrip(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	dir := t.TempDir()
	dst := filepath.Join(dir, "dst")
	if err := os.Mkdir(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpFilesPut, Path: dst})
	if err != nil {
		t.Fatal(err)
	}
	data := makeTar(t, []tarEntry{
		{name: "proj/", typ: tar.TypeDir, mode: 0o755},
		{name: "proj/main.go", typ: tar.TypeReg, body: "package main\n"},
		{name: "proj/l", typ: tar.TypeSymlink, linkname: "main.go"},
	})
	if _, err := st.Write(data); err != nil {
		t.Fatal(err)
	}
	st.Close() // the write side
	var resp guestproto.Response
	if err := guestproto.ReadJSON(st, &resp); err != nil || !resp.OK {
		t.Fatalf("put: %+v %v", resp, err)
	}
	if got := readTestFile(t, filepath.Join(dst, "proj/main.go")); got != "package main\n" {
		t.Fatalf("got %q", got)
	}
	if os.Geteuid() == 0 {
		fi, _ := os.Lstat(filepath.Join(dst, "proj/main.go"))
		if uid := fi.Sys().(*syscall.Stat_t).Uid; int(uid) != testAgentUID {
			t.Fatalf("owner %d, want the agent", uid)
		}
	}

	// A bad stream gets a second response with the error.
	st, _, err = g.client.Stream(guestproto.Request{Op: guestproto.OpFilesPut, Path: dst})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.Write(makeTar(t, []tarEntry{{name: "../escape", typ: tar.TypeReg, body: "x"}}))
	st.Close()
	resp = guestproto.Response{}
	if err := guestproto.ReadJSON(st, &resp); err != nil || resp.OK || !strings.Contains(resp.Error, "..") {
		t.Fatalf("bad put: %+v %v", resp, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "escape")); err == nil {
		t.Fatal("the file escaped")
	}

	// Get the folder back.
	st, _, err = g.client.Stream(guestproto.Request{Op: guestproto.OpFilesGet, Path: filepath.Join(dst, "proj")})
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(st)
	if err != nil {
		t.Fatal(err)
	}
	m := readTar(t, out)
	if h := m["proj/main.go"]; h == nil || h.PAXRecords["body"] != "package main\n" {
		t.Fatalf("bad get %v", m)
	}
	if h := m["proj/l"]; h == nil || h.Typeflag != tar.TypeSymlink {
		t.Fatal("no link")
	}
	// Follow the link at the top.
	st, _, err = g.client.Stream(guestproto.Request{Op: guestproto.OpFilesGet, Path: filepath.Join(dst, "proj/l"), FollowLinks: true})
	if err != nil {
		t.Fatal(err)
	}
	out, _ = io.ReadAll(st)
	if h := readTar(t, out)["l"]; h == nil || h.Typeflag != tar.TypeReg || h.PAXRecords["body"] != "package main\n" {
		t.Fatalf("bad follow: %+v", h)
	}
	for _, req := range []guestproto.Request{
		{Op: guestproto.OpFilesGet, Path: filepath.Join(dst, "none")},
		{Op: guestproto.OpFilesGet, Path: "relative"},
		{Op: guestproto.OpFilesGet, Path: "/"},
		{Op: guestproto.OpFilesPut, Path: filepath.Join(dst, "proj/main.go")},
	} {
		if _, _, err := g.client.Stream(req); err == nil {
			t.Errorf("%+v: no error", req)
		}
	}
}

// putStream sends data on a files.put stream, as the daemon does, and
// returns the answer of the guest. It fails when a write blocks: the guest
// must read the whole stream before it answers.
func putStream(t *testing.T, g *testGuest, dst string, data []byte) guestproto.Response {
	t.Helper()
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpFilesPut, Path: dst})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	written := make(chan error, 1)
	go func() {
		for len(data) > 0 {
			n := min(len(data), 64<<10)
			if _, err := st.Write(data[:n]); err != nil {
				written <- err
				return
			}
			data = data[n:]
		}
		written <- st.Close() // the write side
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatalf("write the tar stream: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the write of the tar stream blocked: the guest stopped to read")
	}
	var resp guestproto.Response
	if err := guestproto.ReadJSON(st, &resp); err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	return resp
}

// The guest reads a files.put stream to its end, also after the end marker
// of the tar stream, before it answers.
func TestFilesPutReadsTheWholeStream(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	dst := t.TempDir()
	big := strings.Repeat("x", 3<<20)
	// A large record size pads the stream with zero bytes, more than the
	// window of the stream.
	data := append(makeTar(t, []tarEntry{{name: "big", typ: tar.TypeReg, body: big}}), make([]byte, 2<<20)...)
	if resp := putStream(t, g, dst, data); !resp.OK {
		t.Fatalf("put: %+v", resp)
	}
	if got := readTestFile(t, filepath.Join(dst, "big")); got != big {
		t.Fatalf("got %d bytes", len(got))
	}
	// A second tar stream after the first is ignored, as tar does, and the
	// log says so.
	data = append(makeTar(t, []tarEntry{{name: "a.txt", typ: tar.TypeReg, body: "a"}}),
		makeTar(t, []tarEntry{{name: "b.txt", typ: tar.TypeReg, body: big}})...)
	if resp := putStream(t, g, dst, data); !resp.OK {
		t.Fatalf("put: %+v", resp)
	}
	if got := readTestFile(t, filepath.Join(dst, "a.txt")); got != "a" {
		t.Fatalf("got %q", got)
	}
	if _, err := os.Stat(filepath.Join(dst, "b.txt")); err == nil {
		t.Error("the second tar stream was extracted")
	}
	if !strings.Contains(g.log.String(), "after the end of the tar stream") {
		t.Errorf("no log line for the ignored data:\n%s", g.log.String())
	}
}

func TestProcessLookupCall(t *testing.T) {
	if _, err := os.Stat("/proc/net/tcp"); err != nil {
		t.Skip("no /proc/net/tcp")
	}
	g := startGuest(t, guestproto.Config{}, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	resp := g.call(guestproto.Request{Op: guestproto.OpProcessLookup, SrcPort: uint16(c.LocalAddr().(*net.TCPAddr).Port)})
	if resp.PID != os.Getpid() || resp.Command == "" || resp.User == "" {
		t.Fatalf("bad lookup %+v", resp)
	}
	if _, err := g.client.Call(guestproto.Request{Op: guestproto.OpProcessLookup, SrcPort: 1}); err == nil {
		t.Fatal("found a process for port 1")
	}
}

func TestHealthAndConfigErrors(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	h := g.call(guestproto.Request{Op: guestproto.OpHealth})
	if h.Version != guestproto.Version || h.Agent == "" {
		t.Fatalf("bad health %+v", h)
	}
	// A missing config file is an error at start.
	if code := run(options{configPath: filepath.Join(t.TempDir(), "none.json"), listenPath: filepath.Join(t.TempDir(), "s"), stderr: io.Discard}); code != 1 {
		t.Fatalf("exit code %d", code)
	}
	if code := main([]string{"--bogus"}); code != 2 {
		t.Fatalf("exit code %d for a bad flag", code)
	}
}
