package agent

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm/sandpit/internal/guestproto"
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

func agentUserForTest() (string, int) {
	if os.Geteuid() == 0 {
		return "agent", testAgentUID
	}
	return "agent", os.Getuid()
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
		cfg.AgentUser, cfg.AgentUID = agentUserForTest()
		cfg.AgentGID = cfg.AgentUID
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
	g.start(guestproto.Request{ExecID: "e1", Argv: []string{"/bin/sh", "-c", "echo hi; echo oops >&2; exit 3"}, User: "root"})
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
	g.start(guestproto.Request{ExecID: "e1", Argv: []string{"true"}, User: "root"})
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
	g.start(guestproto.Request{ExecID: "long", Argv: []string{"sleep", "30"}, User: "root"})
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

func TestExecStdin(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "cat", Argv: []string{"cat"}, Stdin: true, User: "root"})
	a := g.attach("cat")
	a.send(guestproto.FrameStdin, []byte("abc"))
	a.waitFor("abc")
	a.send(guestproto.FrameStdin, []byte("def\n"))
	a.send(guestproto.FrameCloseStdin, nil)
	if code := a.wait(); code != 0 || a.out.String() != "abcdef\n" {
		t.Fatalf("exit %d output %q", code, a.out.String())
	}
	// With no Stdin, the command reads /dev/null.
	g.start(guestproto.Request{ExecID: "cat2", Argv: []string{"cat"}, User: "root"})
	if code := g.attach("cat2").wait(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
}

func TestExecTTY(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{
		ExecID: "tty", TTY: true, Stdin: true, Rows: 30, Cols: 100, User: "root",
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
		ExecID: "t2", TTY: true, Stdin: true, User: "root",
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
	g.start(guestproto.Request{ExecID: "s", Argv: []string{"sleep", "60"}, User: "root"})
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

func TestExecManyAttachesShareOutput(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "m", Argv: []string{"cat"}, Stdin: true, User: "root"})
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
	g.start(guestproto.Request{ExecID: "d", Argv: []string{"cat"}, Stdin: true, User: "root"})
	a := g.attach("d")
	a.send(guestproto.FrameStdin, []byte("one\n"))
	a.waitFor("one")
	a.st.Close() // detach
	time.Sleep(100 * time.Millisecond)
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
	name, uid := agentUserForTest()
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
	if !strings.Contains(passwd, fmt.Sprintf("%s:x:%d:%d:", name, uid, uid)) {
		t.Errorf("bad passwd:\n%s", passwd)
	}
	gitcfg := readTestFile(t, filepath.Join(g.root, "home", name, ".gitconfig"))
	if !strings.Contains(gitcfg, `name = "Ann Example"`) {
		t.Errorf("bad .gitconfig %q", gitcfg)
	}
	// Root runs as root.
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
}

func TestShutdownStopsExecs(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "term", Argv: []string{"sleep", "60"}, User: "root"})
	// This one ignores SIGTERM and gets SIGKILL.
	g.start(guestproto.Request{ExecID: "stubborn", User: "root",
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
