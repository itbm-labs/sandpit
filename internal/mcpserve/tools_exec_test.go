package mcpserve

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// testExec runs the commands of the exec tests in the fake:
//
//   - "big N": writes "HEAD", N bytes of "m" and "TAIL" to stdout.
//   - "ansi": writes text with terminal escapes and control characters.
//   - "stubborn": ignores SIGTERM, and returns 137 at SIGKILL.
//   - "deaf": ignores all signals until the client goes away.
//   - "bg": writes "first", then "second" at SIGUSR1. At another signal,
//     writes the signal to stderr and returns 143.
//   - "block": waits for a signal or for the end of the client. At a
//     signal, it returns 137.
//
// Other commands run DefaultExec.
func testExec(x *clienttest.ExecIO) int {
	if len(x.Cmd) == 0 {
		return clienttest.DefaultExec(x)
	}
	switch x.Cmd[0] {
	case "big":
		var n int
		fmt.Sscan(x.Cmd[1], &n)
		fmt.Fprint(x.Stdout, "HEAD")
		chunk := []byte(strings.Repeat("m", 8192))
		for n > 0 {
			k := min(n, len(chunk))
			_, _ = x.Stdout.Write(chunk[:k])
			n -= k
		}
		fmt.Fprint(x.Stdout, "TAIL")
		return 0
	case "ansi":
		fmt.Fprint(x.Stdout, "\x1b[31mred\x1b[0m\r\nline\x07\x1b]0;title\x07 end\u202e")
		return 0
	case "stubborn":
		for {
			select {
			case sig := <-x.Signals:
				if sig == "SIGKILL" {
					return 137
				}
			case <-x.Ctx.Done():
				return 0
			}
		}
	case "deaf":
		<-x.Ctx.Done()
		return 0
	case "bg":
		fmt.Fprint(x.Stdout, "first\n")
		for {
			select {
			case sig := <-x.Signals:
				if sig == "SIGUSR1" {
					fmt.Fprint(x.Stdout, "second\n")
					continue
				}
				fmt.Fprintf(x.Stderr, "got %s\n", sig)
				return 143
			case <-x.Ctx.Done():
				return 0
			}
		}
	case "block":
		select {
		case <-x.Signals:
			return 137
		case <-x.Ctx.Done():
			return 0
		}
	}
	return clienttest.DefaultExec(x)
}

// execHarness is a harness with a running sandbox "sb" and testExec.
func execHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, Options{})
	h.addRunning("sb")
	h.fake.Lock()
	h.fake.ExecFunc = testExec
	h.fake.Unlock()
	return h
}

// execOf returns the fake exec whose command starts with cmd.
func (h *harness) execOf(cmd string) (clienttest.Exec, bool) {
	h.fake.Lock()
	var id string
	for k, x := range h.fake.Execs {
		if len(x.Cmd) > 0 && x.Cmd[0] == cmd {
			id = k
		}
	}
	h.fake.Unlock()
	if id == "" {
		return clienttest.Exec{}, false
	}
	return h.fake.Exec(id)
}

// waitSignals waits until the fake exec of cmd got all signals of want.
func (h *harness) waitSignals(cmd string, want ...string) []string {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		x, _ := h.execOf(cmd)
		ok := true
		for _, w := range want {
			ok = ok && slices.Contains(x.Signals, w)
		}
		if ok {
			return x.Signals
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("%s got the signals %v, want %v", cmd, x.Signals, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestExecForeground(t *testing.T) {
	h := execHarness(t)
	var out execOut
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"echo", "hello", "world"}}, &out)
	if out.ExitCode == nil || *out.ExitCode != 0 || out.Stdout != "hello world\n" || out.Stderr != "" || out.ExecID != "" {
		t.Errorf("echo: %+v", out)
	}
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"stderr", "oops"}}, &out)
	if out.ExitCode == nil || *out.ExitCode != 1 || out.Stderr != "oops\n" {
		t.Errorf("stderr: %+v", out)
	}
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"exit", "7"}}, &out)
	if out.ExitCode == nil || *out.ExitCode != 7 {
		t.Errorf("exit: %+v", out)
	}
}

func TestExecRequest(t *testing.T) {
	h := execHarness(t)
	var out execOut
	h.call("sandbox_exec", map[string]any{
		"name":    "sb",
		"argv":    []string{"cat"},
		"stdin":   "from stdin\n",
		"workdir": "/work",
		"env":     map[string]string{"A": "1"},
		"user":    "root",
	}, &out)
	if out.Stdout != "from stdin\n" || out.ExitCode == nil || *out.ExitCode != 0 {
		t.Errorf("cat: %+v", out)
	}
	x, ok := h.execOf("cat")
	if !ok {
		t.Fatal("no exec of cat")
	}
	r := x.Request
	if deref(r.Workdir) != "/work" || deref(r.User) != "root" || r.Env == nil || (*r.Env)["A"] != "1" || !deref(r.Stdin) {
		b, _ := json.Marshal(r)
		t.Errorf("exec request = %s", b)
	}
	if !x.StdinClosed {
		t.Error("the server did not close stdin")
	}
	if deref(r.Detach) || deref(r.Tty) {
		t.Errorf("the exec request has detach or tty")
	}
}

func TestExecCleansOutput(t *testing.T) {
	h := execHarness(t)
	var out execOut
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"ansi"}}, &out)
	if want := "red\nline\uFFFD end\uFFFD"; out.Stdout != want {
		t.Errorf("stdout = %q, want %q", out.Stdout, want)
	}
}

func TestExecTruncates(t *testing.T) {
	h := execHarness(t)
	var out execOut
	const n = 100000
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"big", fmt.Sprint(n)}, "max_output": 4096}, &out)
	total := int64(n + 8)
	if !out.TruncatedStdout || out.OmittedStdout != total-4096 {
		t.Errorf("truncated %v, omitted %d, want true and %d", out.TruncatedStdout, out.OmittedStdout, total-4096)
	}
	marker := fmt.Sprintf("\n[sandpit: %d bytes of output are not shown]\n", total-4096)
	head, tail, ok := strings.Cut(out.Stdout, marker)
	if !ok {
		t.Fatalf("stdout has no marker: %.100q", out.Stdout)
	}
	if len(head) != 2048 || !strings.HasPrefix(head, "HEAD") || len(tail) != 2048 || !strings.HasSuffix(tail, "TAIL") {
		t.Errorf("head %d bytes (%.8q), tail %d bytes (%.8q)", len(head), head, len(tail), tail[max(0, len(tail)-8):])
	}
	if out.TruncatedStderr || out.OmittedStderr != 0 {
		t.Errorf("stderr is truncated: %+v", out)
	}
}

func TestExecTimeout(t *testing.T) {
	h := execHarness(t)
	var out execOut
	start := time.Now()
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"stubborn"}, "timeout_s": 1}, &out)
	if !out.TimedOut || out.ExitCode == nil || *out.ExitCode != 137 {
		t.Errorf("result = %+v", out)
	}
	if d := time.Since(start); d < time.Second {
		t.Errorf("the call took %v, less than the limit", d)
	}
	if got := h.waitSignals("stubborn", "SIGTERM", "SIGKILL"); got[0] != "SIGTERM" {
		t.Errorf("signals = %v, want SIGTERM first", got)
	}
}

func TestExecTimeoutDetaches(t *testing.T) {
	h := execHarness(t)
	var out execOut
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"deaf"}, "timeout_s": 1}, &out)
	if !out.TimedOut || out.ExitCode != nil || !strings.Contains(out.Error, "did not stop after SIGKILL") {
		t.Errorf("result = %+v", out)
	}
}

func TestExecCancelStops(t *testing.T) {
	h := execHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The client cancels the call when the command runs.
	go func() {
		for ctx.Err() == nil {
			h.srv.mu.Lock()
			n := len(h.srv.live)
			h.srv.mu.Unlock()
			if n == 1 {
				cancel()
			}
			time.Sleep(time.Millisecond)
		}
	}()
	_, err := h.cs.CallTool(ctx, &mcp.CallToolParams{Name: "sandbox_exec", Arguments: map[string]any{"name": "sb", "argv": []string{"stubborn"}}})
	if err == nil {
		t.Fatal("the call did not fail at the end of its context")
	}
	// The server stops the command of a cancelled call.
	h.waitSignals("stubborn", "SIGTERM", "SIGKILL")
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.srv.mu.Lock()
		n := len(h.srv.live)
		h.srv.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d commands still run", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestExecBackground(t *testing.T) {
	h := execHarness(t)
	var out execOut
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"bg"}, "background": true}, &out)
	if out.ExecID == "" || out.ExitCode != nil {
		t.Fatalf("result = %+v", out)
	}
	id := out.ExecID

	var o execOutputOut
	h.call("exec_output", map[string]any{"exec_id": id, "wait_s": 10}, &o)
	if o.Done || o.Stdout != "first\n" || o.StdoutOffset != 6 || o.StderrOffset != 0 {
		t.Errorf("first output = %+v", o)
	}
	var k execKillOut
	h.call("exec_kill", map[string]any{"exec_id": id, "signal": "usr1"}, &k)
	if k.Signal != "SIGUSR1" || k.Done {
		t.Errorf("kill = %+v", k)
	}
	h.call("exec_output", map[string]any{"exec_id": id, "stdout_offset": 6, "wait_s": 10}, &o)
	if o.Stdout != "second\n" || o.StdoutOffset != 13 {
		t.Errorf("second output = %+v", o)
	}
	// No new output: the call returns after wait_s with nothing.
	h.call("exec_output", map[string]any{"exec_id": id, "stdout_offset": 13, "wait_s": 1}, &o)
	if o.Stdout != "" || o.Done || o.StdoutOffset != 13 {
		t.Errorf("idle output = %+v", o)
	}
	h.call("exec_kill", map[string]any{"exec_id": id}, &k)
	if k.Signal != "SIGTERM" {
		t.Errorf("kill = %+v", k)
	}
	stdoutOff, stderrOff := int64(13), int64(0)
	var stderr string
	for deadline := time.Now().Add(10 * time.Second); !o.Done; {
		h.call("exec_output", map[string]any{"exec_id": id, "stdout_offset": stdoutOff, "stderr_offset": stderrOff, "wait_s": 5}, &o)
		stderr += o.Stderr
		stdoutOff, stderrOff = o.StdoutOffset, o.StderrOffset
		if time.Now().After(deadline) {
			t.Fatal("the command did not end")
		}
	}
	if o.ExitCode == nil || *o.ExitCode != 143 || stderr != "got SIGTERM\n" {
		t.Errorf("end = %+v, stderr %q", o, stderr)
	}
	// A signal to a command that ended is not sent.
	h.call("exec_kill", map[string]any{"exec_id": id, "signal": "KILL"}, &k)
	if !k.Done {
		t.Errorf("kill after the end = %+v", k)
	}
	if x, _ := h.execOf("bg"); slices.Contains(x.Signals, "SIGKILL") {
		t.Errorf("the server sent SIGKILL after the end: %v", x.Signals)
	}
	// The whole output again from offset 0.
	h.call("exec_output", map[string]any{"exec_id": id}, &o)
	if o.Stdout != "first\nsecond\n" || o.Stderr != "got SIGTERM\n" {
		t.Errorf("full output = %+v", o)
	}
}

func TestExecBackgroundLimit(t *testing.T) {
	h := execHarness(t)
	var ids []string
	for range maxBackground {
		var out execOut
		h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"block"}, "background": true}, &out)
		ids = append(ids, out.ExecID)
	}
	msg := h.callErr("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"block"}, "background": true})
	if !strings.Contains(msg, "16 background commands run") {
		t.Errorf("error = %q", msg)
	}
	// A foreground command does not count.
	var out execOut
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"echo", "fg"}}, &out)
	if out.Stdout != "fg\n" {
		t.Errorf("foreground = %+v", out)
	}
	// End one: the next background command replaces it.
	var k execKillOut
	h.call("exec_kill", map[string]any{"exec_id": ids[0], "signal": "KILL"}, &k)
	var o execOutputOut
	for deadline := time.Now().Add(10 * time.Second); !o.Done; {
		h.call("exec_output", map[string]any{"exec_id": ids[0], "wait_s": 5}, &o)
		if time.Now().After(deadline) {
			t.Fatal("the command did not end")
		}
	}
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"block"}, "background": true}, &out)
	if out.ExecID == "" {
		t.Fatalf("result = %+v", out)
	}
	if msg := h.callErr("exec_output", map[string]any{"exec_id": ids[0]}); !strings.Contains(msg, "no background command") {
		t.Errorf("error = %q", msg)
	}
}

// TestTrackChecksBackgroundLimit checks that track refuses a background
// command when another call took the last place after roomForBackground,
// and that a foreground command does not count.
func TestTrackChecksBackgroundLimit(t *testing.T) {
	fake := clienttest.New(t)
	s, err := New(Options{Client: newClient(t, fake), Scope: ScopeRun})
	if err != nil {
		t.Fatal(err)
	}
	newRun := func(id string, background bool) *execRun {
		return &execRun{id: id, background: background, doneCh: make(chan struct{}), stopCh: make(chan struct{}), changed: make(chan struct{})}
	}
	for i := range maxBackground - 1 {
		if err := s.track(newRun(fmt.Sprintf("x%d", i), true)); err != nil {
			t.Fatal(err)
		}
	}
	// Two calls both find the last place free.
	if err := s.roomForBackground(); err != nil {
		t.Fatal(err)
	}
	if err := s.roomForBackground(); err != nil {
		t.Fatal(err)
	}
	if err := s.track(newRun("first", true)); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := s.track(newRun("second", true)); err == nil || !strings.Contains(err.Error(), "background commands run") {
		t.Errorf("second: %v, want the limit error", err)
	}
	if err := s.track(newRun("fg", false)); err != nil {
		t.Errorf("foreground: %v", err)
	}
	if n := len(s.execs); n != maxBackground {
		t.Errorf("%d background commands, want %d", n, maxBackground)
	}
}

func TestExecBackgroundSweep(t *testing.T) {
	h := execHarness(t)
	h.srv.keepDone = time.Millisecond
	var out execOut
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"echo", "x"}, "background": true}, &out)
	deadline := time.Now().Add(10 * time.Second)
	for {
		res := h.callRaw("exec_output", map[string]any{"exec_id": out.ExecID})
		if res.IsError {
			if !strings.Contains(resultText(res), "no background command") {
				t.Errorf("error = %q", resultText(res))
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the server kept the command")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestCloseKillsCommands(t *testing.T) {
	h := execHarness(t)
	var out execOut
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"block"}, "background": true}, &out)
	if err := h.srv.Close(); err != nil {
		t.Fatal(err)
	}
	h.waitSignals("block", "SIGKILL")
	r, err := h.srv.background(out.ExecID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-r.doneCh:
	case <-time.After(10 * time.Second):
		t.Fatal("the command did not end after Close")
	}
}

func TestExecErrors(t *testing.T) {
	h := execHarness(t)
	h.fake.AddSandbox(stoppedSandbox("off"))
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"sandbox_exec", map[string]any{"name": "sb", "argv": []string{}}, "argv is required"},
		{"sandbox_exec", map[string]any{"name": "sb", "argv": []string{""}}, "argv is required"},
		{"sandbox_exec", map[string]any{"name": "", "argv": []string{"ls"}}, "name is required"},
		{"sandbox_exec", map[string]any{"name": "sb", "argv": []string{"ls"}, "workdir": "rel"}, "workdir must be"},
		{"sandbox_exec", map[string]any{"name": "sb", "argv": []string{"ls"}, "timeout_s": 3601}, "timeout_s must be"},
		{"sandbox_exec", map[string]any{"name": "sb", "argv": []string{"ls"}, "max_output": 10}, "max_output must be"},
		{"sandbox_exec", map[string]any{"name": "off", "argv": []string{"ls"}}, "not running"},
		{"sandbox_exec", map[string]any{"name": "gone", "argv": []string{"ls"}}, "not found"},
		{"exec_output", map[string]any{"exec_id": ""}, "exec_id is required"},
		{"exec_output", map[string]any{"exec_id": "nope"}, "no background command"},
		{"exec_kill", map[string]any{"exec_id": "nope"}, "no background command"},
	} {
		msg := h.callErr(tc.tool, tc.args)
		if !strings.Contains(msg, tc.want) {
			t.Errorf("%s %v: error %q, want %q", tc.tool, tc.args, msg, tc.want)
		}
	}
	var out execOut
	h.call("sandbox_exec", map[string]any{"name": "sb", "argv": []string{"block"}, "background": true}, &out)
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"exec_kill", map[string]any{"exec_id": out.ExecID, "signal": "STOP"}, "signal must be"},
		{"exec_output", map[string]any{"exec_id": out.ExecID, "wait_s": 61}, "wait_s must be"},
		// A value whose duration in nanoseconds does not fit in an int64.
		{"exec_output", map[string]any{"exec_id": out.ExecID, "wait_s": 9223372037}, "wait_s must be"},
		{"exec_output", map[string]any{"exec_id": out.ExecID, "max_bytes": 1}, "max_bytes must be"},
		{"exec_output", map[string]any{"exec_id": out.ExecID, "stdout_offset": -1}, "negative"},
	} {
		msg := h.callErr(tc.tool, tc.args)
		if !strings.Contains(msg, tc.want) {
			t.Errorf("%s %v: error %q, want %q", tc.tool, tc.args, msg, tc.want)
		}
	}
}

func TestExecSpecLimits(t *testing.T) {
	base := execIn{Name: "sb", Argv: []string{"ls"}}
	spec, err := execSpecOf(base)
	if err != nil || spec.timeout != defaultTimeout || spec.maxOutput != defaultMaxOutput {
		t.Errorf("defaults: %+v, %v", spec, err)
	}
	for name, in := range map[string]execIn{
		"stdin":      {Name: "sb", Argv: []string{"cat"}, Stdin: strings.Repeat("x", maxStdin+1)},
		"argv items": {Name: "sb", Argv: make([]string, maxArgv+1)},
		"argv bytes": {Name: "sb", Argv: []string{"x", strings.Repeat("y", maxArgvBytes)}},
		"env":        {Name: "sb", Argv: []string{"ls"}, Env: bigEnv(maxEnv + 1)},
	} {
		if name == "argv items" {
			in.Argv[0] = "ls"
		}
		if _, err := execSpecOf(in); err == nil {
			t.Errorf("%s: execSpecOf accepted a value over the limit", name)
		}
	}
}

func bigEnv(n int) map[string]string {
	m := map[string]string{}
	for i := range n {
		m[fmt.Sprintf("V%d", i)] = "x"
	}
	return m
}

func TestReadStream(t *testing.T) {
	// A cut in a UTF-8 character stays for the next read while the
	// command runs.
	rg := newRing(1024, 1024)
	_, _ = rg.Write([]byte("ab\xe2\x82"))
	text, next, skipped := readStream(rg, 0, 100, false)
	if text != "ab" || next != 2 || skipped != 0 {
		t.Errorf("running: %q %d %d", text, next, skipped)
	}
	_, _ = rg.Write([]byte("\xac!"))
	text, next, _ = readStream(rg, next, 100, false)
	if text != "€!" || next != 6 {
		t.Errorf("after the rest: %q %d", text, next)
	}
	// At the end, an incomplete character shows as U+FFFD.
	rg = newRing(1024, 1024)
	_, _ = rg.Write([]byte("ab\xe2\x82"))
	text, next, _ = readStream(rg, 0, 100, true)
	if text != "ab\uFFFD\uFFFD" || next != 4 {
		t.Errorf("done: %q %d", text, next)
	}
	// A read that holds only the incomplete character makes progress.
	rg = newRing(4, 4)
	_, _ = rg.Write([]byte("abc\xe2\x82\xacdefghijklmnop"))
	off := int64(0)
	for range 10 {
		text, n, _ := readStream(rg, off, 100, false)
		if n <= off && n < rg.Total() {
			t.Fatalf("no progress at %d: %q", off, text)
		}
		if n == rg.Total() {
			break
		}
		off = n
	}
}
