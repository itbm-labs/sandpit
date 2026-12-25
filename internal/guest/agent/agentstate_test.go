//go:build linux

package agent

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// startStateGuest starts a guest that follows its agent session, which runs
// the shell script.
func startStateGuest(t *testing.T, script string) (*testGuest, sysRoot) {
	t.Helper()
	return startStateAgent(t, func(sysRoot) []string { return []string{"/bin/sh", "-c", script} })
}

// startStateAgent is startStateGuest for the agent command that argv
// returns.
func startStateAgent(t *testing.T, argv func(sysRoot) []string) (*testGuest, sysRoot) {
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
	cfg := guestproto.Config{AgentState: true, AgentAutostart: true, AgentCommand: argv(s)}
	g := startGuest(t, cfg, func(o *options) { o.root = s })
	g.waitAgentSession()
	return g, s
}

// stateStream makes an OpAgentState call, as the daemon does.
func stateStream(t *testing.T, g *testGuest) net.Conn {
	t.Helper()
	st, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpAgentState})
	if err != nil || !resp.OK {
		t.Fatalf("agent state: %+v, %v", resp, err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// waitState reads frames until the state is want.
func waitState(t *testing.T, st net.Conn, want agentstate.State) guestproto.AgentState {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(20 * time.Second))
	defer st.SetReadDeadline(time.Time{})
	var seen []agentstate.State
	for {
		f, err := guestproto.ReadAgentState(st)
		if err != nil {
			t.Fatalf("no state %s after %v: %v", want, seen, err)
		}
		if f.State == want {
			return f
		}
		seen = append(seen, f.State)
	}
}

// tellState runs the command as a hook of the agent session does.
func tellState(s sysRoot, stdin string, args ...string) (code int, stderr string) {
	var errOut bytes.Buffer
	code = runStateCmd(stateCmdOptions{
		socket: s.path(guestproto.AgentStateSocket), stdin: strings.NewReader(stdin), stdout: io.Discard,
		stderr: &errOut, session: true, wait: 5 * time.Second,
	}, args)
	return code, errOut.String()
}

func TestAgentStateHooks(t *testing.T) {
	g, s := startStateGuest(t, "echo up; read x; exit 3")
	st := stateStream(t, g)
	waitState(t, st, agentstate.Starting)
	marker := s.path(guestproto.AgentStateWaiting)

	hook := func(event, payload string) {
		t.Helper()
		if code, msg := tellState(s, payload, "hook", event); code != 0 || msg != "" {
			t.Fatalf("hook %s: code %d, %q", event, code, msg)
		}
	}
	hook("UserPromptSubmit", `{"prompt":"a secret task"}`)
	f := waitState(t, st, agentstate.Working)
	if f.Source != agentstate.SourceHook || f.Guess || f.Message != "" {
		t.Fatalf("working: %+v", f)
	}
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatalf("the waiting file exists while the agent works: %v", err)
	}
	hook("PermissionRequest", `{"tool_name":"Bash","tool_input":{"command":"rm -rf secret"}}`)
	f = waitState(t, st, agentstate.WaitingPermission)
	if !strings.Contains(f.Message, "Bash") || strings.Contains(f.Message, "secret") {
		t.Fatalf("the message %q must have the tool and not its input", f.Message)
	}
	if _, err := os.Lstat(marker); err != nil {
		t.Fatalf("no waiting file: %v", err)
	}
	hook("PostToolUse", `{"tool_name":"Bash","tool_input":{"command":"rm -rf secret"}}`)
	waitState(t, st, agentstate.Working)
	hook("Stop", `{"last_assistant_message":"All tests pass.\nMore text."}`)
	f = waitState(t, st, agentstate.Finished)
	if f.Message != "All tests pass." {
		t.Fatalf("message %q", f.Message)
	}

	// A second call gets the state now. The end of the program with an
	// error is a failure.
	st2 := stateStream(t, g)
	if f2 := waitState(t, st2, agentstate.Finished); f2.Seq != f.Seq {
		t.Fatalf("the second call has the number %d, want %d", f2.Seq, f.Seq)
	}
	a := g.attach(guestproto.AgentExecID)
	a.send(guestproto.FrameStdin, []byte("\n"))
	if code := a.wait(); code != 3 {
		t.Fatalf("exit code %d", code)
	}
	f = waitState(t, st, agentstate.Failed)
	if f.Source != agentstate.SourceProcess {
		t.Fatalf("failed: %+v", f)
	}

	// The numbers go on in the next run of the session.
	g.start(guestproto.Request{ExecID: guestproto.AgentExecID})
	if n := waitState(t, st, agentstate.Starting); n.Seq <= f.Seq {
		t.Fatalf("the new run has the number %d after %d", n.Seq, f.Seq)
	}
}

// TestAgentStatePending: a hook of the user can still allow a tool call, or
// not let the agent stop.
func TestAgentStatePending(t *testing.T) {
	g, s := startStateGuest(t, "read x")
	st := stateStream(t, g)
	tellState(s, `{}`, "hook", "UserPromptSubmit")
	tellState(s, `{"tool_name":"Bash","tool_input":{"command":"ls"}}`, "hook", "PermissionRequest")
	first := waitState(t, st, agentstate.WaitingPermission)
	if !first.Guess {
		t.Fatalf("the wait is sure at once: %+v", first)
	}
	if f := waitState(t, st, agentstate.WaitingPermission); f.Guess || f.Seq != first.Seq {
		t.Fatalf("the wait is %+v, want the same wait that is sure", f)
	}
	// The hooks of the tool calls report only while the file for a wait
	// exists. A key is not surely an answer, so the end of the tool call
	// must still come.
	a := g.attach(guestproto.AgentExecID)
	a.send(guestproto.FrameStdin, []byte("1"))
	if f := waitState(t, st, agentstate.Working); !f.Guess {
		t.Fatalf("the agent works for sure after a key: %+v", f)
	}
	if _, err := os.Lstat(s.path(guestproto.AgentStateWaiting)); err != nil {
		t.Fatalf("no waiting file after a key: %v", err)
	}
	tellState(s, `{"tool_name":"Bash","tool_input":{"command":"ls"}}`, "hook", "PostToolUse")
	if f := waitState(t, st, agentstate.Working); f.Guess {
		t.Fatalf("the end of the tool call: %+v", f)
	}
	if _, err := os.Lstat(s.path(guestproto.AgentStateWaiting)); !os.IsNotExist(err) {
		t.Fatalf("the waiting file exists while the agent works: %v", err)
	}
	start := time.Now()
	tellState(s, `{"last_assistant_message":"Done."}`, "hook", "Stop")
	if f := waitState(t, st, agentstate.Finished); f.Message != "Done." || time.Since(start) < 2*time.Second {
		t.Fatalf("finished after %v: %+v", time.Since(start), f)
	}
}

// TestAgentStateOnePrompt: "claude -p" finishes when its program ends, and
// not when it tells the end of a turn.
func TestAgentStateOnePrompt(t *testing.T) {
	g, s := startStateAgent(t, func(s sysRoot) []string {
		writeTestFile(t, s.path("/usr/bin/claude"), "#!/bin/sh\nread x\n", 0o755)
		return []string{s.path("/usr/bin/claude"), "-p", "task"}
	})
	st := stateStream(t, g)
	tellState(s, `{"source":"startup"}`, "hook", "SessionStart")
	tellState(s, `{"last_assistant_message":"Done."}`, "hook", "Stop")
	time.Sleep(3 * time.Second)
	if now, _, _ := g.agent.state.Load().status(); now.State != agentstate.Working {
		t.Fatalf("the state is %+v while the program runs", now)
	}
	a := g.attach(guestproto.AgentExecID)
	a.send(guestproto.FrameStdin, []byte("\n"))
	if code := a.wait(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	if f := waitState(t, st, agentstate.Finished); f.Message != "Done." || f.Source != agentstate.SourceProcess {
		t.Fatalf("finished: %+v", f)
	}
}

func TestAgentStateTerminal(t *testing.T) {
	g, _ := startStateGuest(t, `read x; printf 'before\033]777;notify;Agent;Agent needs your permission to use Bash\007after'; read y; exit 0`)
	st := stateStream(t, g)
	a := g.attach(guestproto.AgentExecID)
	a.send(guestproto.FrameStdin, []byte("go\n"))
	f := waitState(t, st, agentstate.WaitingPermission)
	if f.Source != agentstate.SourceTerminal {
		t.Fatalf("source %q", f.Source)
	}
	a.waitFor("after")
	a.send(guestproto.FrameStdin, []byte("\n"))
	if code := a.wait(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
	waitState(t, st, agentstate.Finished)
}

func TestAgentStateCommand(t *testing.T) {
	g, s := startStateGuest(t, "read x")
	st := stateStream(t, g)
	if code, msg := tellState(s, "", "waiting-input", "Which\x1b[31m colour?\nsecond"); code != 0 {
		t.Fatalf("code %d, %q", code, msg)
	}
	if f := waitState(t, st, agentstate.WaitingInput); f.Message != "Which [31m colour?" {
		t.Fatalf("message %q", f.Message)
	}
	for _, args := range [][]string{nil, {"sleeping"}, {"starting"}, {"working", "a", "b"}} {
		if code, msg := tellState(s, "", args...); code != 2 || !strings.HasPrefix(msg, "Usage:") {
			t.Errorf("%q: code %d, %q", args, code, msg)
		}
	}
	// A hook never disturbs the agent program.
	for _, args := range [][]string{{"hook", "Unknown"}, {"hook", "Stop"}} {
		if code, msg := tellState(s, "not JSON", args...); code != 0 || msg != "" {
			t.Errorf("%q: code %d, %q", args, code, msg)
		}
	}

	// A command outside of the agent session changes nothing.
	var errOut bytes.Buffer
	o := stateCmdOptions{socket: s.path(guestproto.AgentStateSocket), stdin: strings.NewReader(""), stdout: io.Discard, stderr: &errOut, wait: 5 * time.Second}
	if code := runStateCmd(o, []string{"failed"}); code != 1 || !strings.Contains(errOut.String(), "in the agent session") {
		t.Errorf("code %d, %q", code, errOut.String())
	}
	o.socket = filepath.Join(t.TempDir(), "none.sock")
	errOut.Reset()
	if code := runStateCmd(o, []string{"failed"}); code != 1 || !strings.Contains(errOut.String(), "Cannot connect") {
		t.Errorf("no socket: code %d, %q", code, errOut.String())
	}
	if code := runStateCmd(o, []string{"hook", "Stop"}); code != 0 {
		t.Errorf("a hook with no socket: code %d", code)
	}
}

// openReader never ends, as the input of a hook that the agent program
// leaves open.
type openReader struct{}

func (openReader) Read([]byte) (int, error) { select {} }

// letterReader gives the letter a without an end.
type letterReader struct{}

func (letterReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	return len(p), nil
}

func TestHookPayloadLimits(t *testing.T) {
	start := time.Now()
	if b := readHookPayload(openReader{}, 50*time.Millisecond); b != nil {
		t.Errorf("got %d bytes", len(b))
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the read took %v", d)
	}
	// The agent program writes the JSON and leaves the input open.
	open := io.MultiReader(strings.NewReader(`{"tool_name":"Bash"}`), openReader{})
	if b := readHookPayload(open, 30*time.Second); string(b) != `{"tool_name":"Bash"}` {
		t.Errorf("got %q from an open input", b)
	}
	big := io.MultiReader(strings.NewReader(`{"a":"`), io.LimitReader(letterReader{}, agentstate.MaxHookPayload), strings.NewReader(`"}`))
	if b := readHookPayload(big, 30*time.Second); b != nil {
		t.Errorf("got %d bytes of a payload that is too large", len(b))
	}
}

func TestAgentStateSocketRefuses(t *testing.T) {
	g, s := startStateGuest(t, "read x")
	st := stateStream(t, g)
	first := waitState(t, st, agentstate.Starting)
	for name, line := range map[string]string{
		"no JSON":       "hello\n",
		"unknown event": `{"event":"boom","session":true}` + "\n",
		"bad key":       `{"event":"stop","key":"../..","session":true}` + "\n",
		"too long":      `{"event":"stop","session":true,"message":"` + strings.Repeat("a", 2*agentstate.MaxReport) + `"}` + "\n",
	} {
		c, err := net.Dial("unix", s.path(guestproto.AgentStateSocket))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(c, line)
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		b, _ := io.ReadAll(c)
		c.Close()
		if string(b) != stateAnswerBad+"\n" {
			t.Errorf("%s: answer %q", name, b)
		}
	}
	w := g.agent.state.Load()
	if now, _, _ := w.status(); now.Seq != first.Seq && now.Source == agentstate.SourceHook {
		t.Errorf("a refused report changed the state to %+v", now)
	}
	if n := strings.Count(g.log.String(), "refused a report"); n == 0 || n > 4 {
		t.Errorf("%d log lines", n)
	}
}

// Many connections that send nothing must not stop the reports for ever,
// and each client of the socket gets an end.
func TestAgentStateSocketFlood(t *testing.T) {
	_, s := startStateGuest(t, "read x")
	conns := make([]net.Conn, 0, 3*stateMaxConns)
	for range 3 * stateMaxConns {
		c, err := net.Dial("unix", s.path(guestproto.AgentStateSocket))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		conns = append(conns, c)
	}
	// The connections over the limit close at once.
	closed := 0
	for _, c := range conns {
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		if _, err := c.Read(make([]byte, 1)); err == io.EOF {
			closed++
		}
	}
	if closed < stateMaxConns {
		t.Errorf("only %d connections closed", closed)
	}
	for _, c := range conns {
		c.Close()
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if code, _ := tellState(s, "", "working"); code == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the socket takes no report after the flood")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestAgentStateOff(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	st, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpAgentState})
	if st != nil {
		st.Close()
	}
	if err == nil && resp.OK || !strings.Contains(resp.Error, "off") {
		t.Fatalf("answer %+v, %v", resp, err)
	}
}

// fakeProgram is a /proc folder with processes of a test.
type fakeProgram struct {
	t    *testing.T
	root string
}

func (p fakeProgram) add(pid, ppid int, start uint64, argv ...string) {
	p.t.Helper()
	dir := filepath.Join(p.root, strconv.Itoa(pid))
	stat := fmt.Sprintf("%d (a) b) S %d %d %d 34816 %d 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0", pid, ppid, pid, pid, pid, start)
	status := fmt.Sprintf("Name:\tx\nPPid:\t%d\n", ppid)
	writeTestFile(p.t, filepath.Join(dir, "stat"), stat, 0o644)
	writeTestFile(p.t, filepath.Join(dir, "status"), status, 0o644)
	writeTestFile(p.t, filepath.Join(dir, "cmdline"), strings.Join(argv, "\x00")+"\x00", 0o644)
}

func TestAgentStateReporter(t *testing.T) {
	p := fakeProgram{t, t.TempDir()}
	const cmd = guestproto.AgentStateCommand
	p.add(1, 0, 1, "sandpit-init")
	p.add(10, 1, 100, "bash", "-l") // the agent session
	p.add(20, 10, 200, "node", "/usr/bin/claude")
	p.add(21, 20, 210, "/bin/sh", "-c", "if [ -x "+cmd+" ]; then "+cmd+" hook Stop; fi; exit 0")
	p.add(22, 21, 220, cmd, "hook", "Stop")
	// "claude" runs "codex exec" as a tool.
	p.add(30, 20, 300, "/bin/bash", "-c", "codex exec test")
	p.add(31, 30, 310, "codex", "exec", "test")
	p.add(32, 31, 320, "sh", "-c", cmd+" hook Stop")
	p.add(33, 32, 330, cmd, "hook", "Stop")
	// Another session of the sandbox.
	p.add(40, 1, 400, "claude")
	p.add(41, 40, 410, cmd, "hook", "PermissionRequest")
	// The next agent in the same shell.
	p.add(50, 10, 500, "codex")
	p.add(51, 50, 510, cmd, "hook", "Stop")

	w := &stateWatch{log: newLogger(io.Discard), procRoot: p.root, command: cmd, dir: t.TempDir(), changed: make(chan struct{})}
	s := &sessionWatch{w: w, kick: make(chan struct{}, 1), done: make(chan struct{}), tr: agentstate.NewTracker(time.Now()), pid: 10}
	w.cur = s
	report := func(ev agentstate.Event, pid int, session bool) bool {
		return w.report(stateLine{Report: agentstate.Report{Event: ev}, Session: session}, pid)
	}
	if !report(agentstate.EventPrompt, 22, false) || w.st.State != agentstate.Working {
		t.Fatalf("the agent of the session is not heard: %+v", w.st)
	}
	if s.owner != (procID{20, 200}) {
		t.Fatalf("owner %+v", s.owner)
	}
	if report(agentstate.EventStop, 33, true) || w.st.State != agentstate.Working {
		t.Fatalf("an agent in the agent changed the state: %+v", w.st)
	}
	if report(agentstate.EventPermission, 41, false) || w.st.State != agentstate.Working {
		t.Fatalf("another session changed the state: %+v", w.st)
	}
	if !report(agentstate.EventStop, 22, false) || w.st.State != agentstate.Finished {
		t.Fatalf("the end is not heard: %+v", w.st)
	}
	if !report(agentstate.EventPrompt, 51, false) || w.st.State != agentstate.Working {
		t.Fatalf("the next agent is not heard: %+v", w.st)
	}
	// A report from a process that ended counts with the session flag only.
	if report(agentstate.EventStop, 99, false) || !report(agentstate.EventStop, 99, true) {
		t.Fatal("a report with no process")
	}
	// A report with a time in the future must not block the next ones.
	if !w.report(stateLine{Report: agentstate.Report{Event: agentstate.EventPrompt, At: 1 << 62}, Session: true}, 22) {
		t.Fatal("report refused")
	}
	if !w.report(stateLine{Report: agentstate.Report{Event: agentstate.EventStop, At: monotonic()}, Session: true}, 22) || w.st.State != agentstate.Finished {
		t.Fatalf("a time in the future blocks the reports: %+v", w.st)
	}
}

func TestIsPromptShell(t *testing.T) {
	for line, want := range map[string]bool{
		"bash":               true,
		"-bash":              true,
		"/bin/bash -l":       true,
		"zsh -i -l":          true,
		"bash --norc":        true,
		"bash -c ls":         false,
		"bash -lc ls":        false,
		"sh run.sh":          false,
		"fish --command ls":  false,
		"node /usr/bin/x":    false,
		"claude --dangerous": false,
	} {
		if got := isPromptShell(strings.Fields(line)); got != want {
			t.Errorf("%q: %v", line, got)
		}
	}
	if isPromptShell([]string{""}) {
		t.Error("an empty command line is a shell")
	}
}

func TestShellState(t *testing.T) {
	p := fakeProgram{t, t.TempDir()}
	p.add(10, 1, 1, "bash", "-l")
	if shell, busy := shellState(p.root, 10); !shell || busy {
		t.Errorf("a shell at its prompt: %v, %v", shell, busy)
	}
	writeTestFile(t, filepath.Join(p.root, "10/stat"), "10 (bash) S 1 10 10 34816 55 0", 0o644)
	if shell, busy := shellState(p.root, 10); !shell || !busy {
		t.Errorf("a shell with a command: %v, %v", shell, busy)
	}
	p.add(11, 1, 1, "claude")
	if shell, busy := shellState(p.root, 11); shell || busy {
		t.Errorf("an agent program: %v, %v", shell, busy)
	}
	if shell, _ := shellState(p.root, 12); shell {
		t.Error("no process")
	}
}
