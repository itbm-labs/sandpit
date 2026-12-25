package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// inGuest returns the guest path of a workspace or a mount of the host.
func inGuest(t *testing.T, host string) string {
	t.Helper()
	p, err := guestPath(host)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunCreateBody(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("my-app")
	extra := h.workspace("shared")
	ref := h.workspace("ref")
	h.mustRun(0, "run", "claude", ws, extra, "--name", "box", "--mode", "direct",
		"--mount", ref+":/ref:ro", "--shadow", "node_modules", "--shadow", "dist",
		"--template", "registry.example.com/team/claude-code:1", "--backend", "gvisor",
		"--cpus", "2", "--memory", "4GiB", "--disk", "10g", "--env", "A=1", "-e", "B=x=y",
		"--worktree", "feature-x", "--detach", "--", "--model", "opus")
	var got map[string]any
	h.body("POST", "/v1/sandboxes", &got)
	want := map[string]any{
		"agent":     "claude",
		"name":      "box",
		"workspace": ws,
		"mode":      "direct",
		"template":  "registry.example.com/team/claude-code:1",
		"backend":   "gvisor",
		"worktree":  "feature-x",
		"shadows":   []any{"node_modules", "dist"},
		"env":       map[string]any{"A": "1", "B": "x=y"},
		"start":     true,
		// The arguments after -- are for this run: the agent gets them from
		// the request of the session.
		"start_agent": false,
		"mounts": []any{
			map[string]any{"source": extra, "destination": inGuest(t, extra)},
			map[string]any{"source": ref, "destination": "/ref", "read_only": true},
		},
		"resources": map[string]any{"cpus": float64(2), "memory_bytes": float64(4 << 30), "disk_bytes": float64(10 << 30)},
	}
	if !reflect.DeepEqual(got, want) {
		gb, _ := json.MarshalIndent(got, "", " ")
		t.Fatalf("create body:\n%s", gb)
	}
	var x api.ExecCreate
	h.body("POST", "/v1/sandboxes/box/exec", &x)
	if x.Agent == nil || !*x.Agent || x.AgentArgs == nil || !slices.Equal(*x.AgentArgs, []string{"--model", "opus"}) {
		t.Errorf("exec body = %+v", x)
	}
	if h.out() != "Sandbox box runs in the background. Attach to the agent with: sandpit attach box\n" {
		t.Errorf("stdout = %q", h.out())
	}
	// The Idempotency-Key header is on the create request.
	if k := h.srv.RequestsTo("POST", "/v1/sandboxes")[0].Header.Get("Idempotency-Key"); k == "" {
		t.Error("no Idempotency-Key")
	}
}

func TestRunDefaultsAndMountless(t *testing.T) {
	h := newHarness(t)
	h.wd = h.workspace("proj")
	h.mustRun(0, "run", "codex", "-d", "-q")
	var got api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &got)
	if got.Agent != "codex" || got.Workspace == nil || *got.Workspace != h.wd || got.Mode != nil || got.Mounts != nil || got.Resources != nil {
		t.Fatalf("body = %+v", got)
	}
	if h.out() != "codex-proj\n" {
		t.Errorf("-q output = %q", h.out())
	}
	h.mustRun(0, "run", "claude", "--mode", "mountless", "-d")
	got = api.SandboxCreate{}
	h.body("POST", "/v1/sandboxes", &got)
	if got.Workspace != nil || got.Mode == nil || *got.Mode != api.Mountless {
		t.Fatalf("mountless body = %+v", got)
	}
	if code := h.run("run", "claude", "--mode", "mountless", "/tmp"); code != 125 {
		t.Fatalf("mountless with a path: exit %d", code)
	}
	if code := h.run("run", "claude", "./nope"); code != 125 || !strings.Contains(h.errs(), "workspace") {
		t.Fatalf("missing workspace: exit %d, %s", code, h.errs())
	}
	if code := h.run("run", "claude", "--memory", "lots"); code != 125 {
		t.Fatalf("bad memory: exit %d", code)
	}
	if code := h.run("run", "claude", "--mount", "src:relative"); code != 125 {
		t.Fatalf("bad mount: exit %d", code)
	}
	if code := h.run("run", "claude", "--env", "NO VALUE"); code != 125 {
		t.Fatalf("bad env: exit %d", code)
	}
}

func TestRunReusesSandbox(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	h.srv.AddSandbox(api.Sandbox{Name: "claude-app", Agent: "claude", Workspace: &ws, State: api.SandboxStateStopped})
	h.mustRun(0, "run", "claude", ws, "-d", "--cpus", "4")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Fatalf("run made a new sandbox (%d creates)", n)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/start")); n != 1 {
		t.Fatalf("start requests = %d", n)
	}
	if !strings.Contains(h.errs(), "Warning: sandbox claude-app exists") {
		t.Errorf("no warning about the flags: %q", h.errs())
	}
	// With no agent, run uses the only sandbox of the folder.
	h.wd = ws
	h.mustRun(0, "run", "-d")
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Fatalf("run with no agent made a sandbox")
	}
	h.wd = h.workspace("empty")
	if code := h.run("run"); code != 125 || !strings.Contains(h.errs(), "sandpit run claude") {
		t.Fatalf("run with no agent and no sandbox: exit %d, %s", code, h.errs())
	}
}

func TestRunAttachExitCode(t *testing.T) {
	h := newHarness(t)
	h.setSecret("anthropic", nil)
	h.setSecret("openai", nil)
	ws := h.workspace("app")
	h.srv.Lock()
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		buf := make([]byte, 5)
		n, _ := x.Stdin.Read(buf)
		x.Stdout.Write([]byte("agent got " + string(buf[:n])))
		return 3
	}
	h.srv.Unlock()
	h.term.isTerm, h.term.cols, h.term.rows = true, 120, 40
	h.stdin = strings.NewReader("hello")
	h.mustRun(3, "run", "claude", ws)
	if h.out() != "agent got hello" {
		t.Errorf("stdout = %q", h.out())
	}
	var x api.ExecCreate
	h.body("POST", "/v1/sandboxes/claude-app/exec", &x)
	if x.Agent == nil || !*x.Agent || x.Tty == nil || !*x.Tty || x.Cols == nil || *x.Cols != 120 || *x.Rows != 40 {
		t.Fatalf("exec body = %+v", x)
	}
	if h.term.raw != 1 || h.term.restored != 1 {
		t.Fatalf("raw %d restored %d", h.term.raw, h.term.restored)
	}
	// A failed create gives exit 125 and the hint.
	hint := "sandpit template pull registry.example.com/team/codex:1"
	h.srv.Lock()
	h.srv.FailCreate = &api.Error{Code: "unavailable", Message: "cannot pull the template", Hint: &hint}
	h.srv.Unlock()
	h.mustRun(125, "run", "codex", ws)
	if !strings.Contains(h.errs(), "Error: cannot pull the template\nHint: "+hint) {
		t.Errorf("stderr = %q", h.errs())
	}
}

// TestCreateOldDaemon checks the error of an option of create that an older
// daemon does not know.
func TestCreateOldDaemon(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("app")
	for _, tc := range []struct {
		field, option string
		args          []string
	}{
		{"include", "--include", []string{"--mode", "clone", "--include", ".env"}},
		{"include_uncommitted", "--include-uncommitted", []string{"--mode", "clone", "--include-uncommitted"}},
		{"clone_origin", "--no-origin", []string{"--mode", "clone", "--no-origin"}},
		{"worktree_from", "--from", []string{"--worktree", "x", "--from", "main"}},
	} {
		h.srv.Lock()
		h.srv.UnknownFields = []string{tc.field}
		h.srv.Unlock()
		h.mustRun(125, append([]string{"create", "shell", ws}, tc.args...)...)
		for _, want := range []string{"the daemon is older than this CLI and cannot use " + tc.option + "\n", "Hint: Restart the daemon"} {
			if !strings.Contains(h.errs(), want) {
				t.Errorf("%q: stderr %q has no %q", tc.args, h.errs(), want)
			}
		}
	}
}

func TestAttachDetach(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.term.isTerm = true
	h.stdin = strings.NewReader("ls\x10\x11")
	h.mustRun(0, "attach", "box")
	if !strings.Contains(h.errs(), "Detached from box") {
		t.Errorf("stderr = %q", h.errs())
	}
	if h.term.raw != 1 || h.term.restored != 1 {
		t.Fatalf("raw %d restored %d", h.term.raw, h.term.restored)
	}
	if code := h.run("attach", "missing"); code != 125 {
		t.Fatalf("attach missing: exit %d", code)
	}
}

func TestCreateWarnings(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("warn-me")
	h.mustRun(0, "create", "claude", ws, "--no-start")
	var got api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &got)
	if got.Start == nil || *got.Start {
		t.Fatalf("start = %v", got.Start)
	}
	if !strings.Contains(h.errs(), "Warning: the workspace has a file with more than one hard link") {
		t.Errorf("stderr = %q", h.errs())
	}
	if code := h.run("create"); code != 125 {
		t.Fatalf("create with no agent: exit %d", code)
	}
}

func TestLsFormats(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "a-run", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "b-stopped", Agent: "codex", State: api.SandboxStateStopped})
	h.mustRun(0, "ls", "-q")
	if h.out() != "a-run\n" {
		t.Errorf("ls -q = %q", h.out())
	}
	h.mustRun(0, "list", "-a", "-q")
	if h.out() != "a-run\nb-stopped\n" {
		t.Errorf("ls -a -q = %q", h.out())
	}
	h.mustRun(0, "ls", "-a", "--format", "json")
	var list []api.Sandbox
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 2 {
		t.Fatalf("json: %v %q", err, h.out())
	}
	h.mustRun(0, "ls")
	if !strings.HasPrefix(h.out(), "NAME") || !strings.Contains(h.out(), "a-run") || strings.Contains(h.out(), "b-stopped") {
		t.Errorf("table = %q", h.out())
	}
	h.mustRun(0, "inspect", "a-run", "--format", "json")
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 1 || list[0].Name != "a-run" {
		t.Fatalf("inspect json: %v %q", err, h.out())
	}
	h.mustRun(0, "inspect", "a-run")
	if !strings.Contains(h.out(), "Agent:") {
		t.Errorf("inspect = %q", h.out())
	}
	h.mustRun(125, "inspect", "a-run", "nope")
	if !strings.Contains(h.errs(), "Error: nope:") {
		t.Errorf("stderr = %q", h.errs())
	}
	if code := h.run("ls", "--format", "yaml"); code != 125 {
		t.Fatalf("bad format: exit %d", code)
	}
}

func TestStopRmPrune(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "b", Agent: "claude", State: api.SandboxStateStopped})
	h.srv.AddSandbox(api.Sandbox{Name: "c", Agent: "claude", State: api.SandboxStateStopped})
	h.mustRun(0, "start", "b")
	if len(h.srv.RequestsTo("POST", "/v1/sandboxes/b/start")) != 1 || h.out() != "b\n" {
		t.Errorf("start: requests %v, output %q", h.srv.RequestsTo("POST", "/v1/sandboxes/b/start"), h.out())
	}
	h.mustRun(0, "stop", "b")
	h.mustRun(0, "stop", "a", "--timeout", "3")
	if q := h.srv.RequestsTo("POST", "/v1/sandboxes/a/stop")[0].Query; q != "timeout=3" {
		t.Errorf("stop query = %q", q)
	}
	h.mustRun(125, "rm", "nope")
	h.mustRun(0, "rm", "a")
	if h.out() != "a\n" {
		t.Errorf("rm output = %q", h.out())
	}
	// prune asks. With --no-input, or with no terminal, it stops and prints
	// the command.
	h.mustRun(125, "prune", "--no-input")
	if !strings.Contains(h.errs(), "Hint: Run: sandpit prune -f") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(125, "prune")
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "prune")
	if !strings.Contains(h.errs(), "cancelled") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.stdin = strings.NewReader("yes\n")
	h.mustRun(0, "prune")
	if h.out() != "b\nc\n" {
		t.Errorf("prune output = %q", h.out())
	}
	h.mustRun(0, "prune", "-f")
	if !strings.Contains(h.errs(), "No stopped sandboxes") {
		t.Errorf("stderr = %q", h.errs())
	}
}

// rm and prune ask before they remove checkpoints that the user made.
func TestRemoveCheckpointsQuestion(t *testing.T) {
	h := newHarness(t)
	for _, name := range []string{"a", "b", "c"} {
		h.srv.AddSandbox(api.Sandbox{Name: name, Agent: "claude", State: api.SandboxStateStopped})
	}
	h.srv.SetCheckpoints("a", api.Checkpoint{Name: ptr("one")}, api.Checkpoint{Name: ptr("two")}, api.Checkpoint{Name: ptr("auto"), Reason: api.CheckpointReasonRun})
	h.srv.SetCheckpoints("b", api.Checkpoint{Name: ptr("auto"), Reason: api.CheckpointReasonRun})
	h.mustRun(125, "rm", "a")
	if !strings.Contains(h.errs(), "Run: sandpit rm -f a") {
		t.Errorf("rm with no terminal: %q", h.errs())
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "rm", "a")
	if !strings.Contains(h.errs(), "Sandbox a has 2 checkpoints that you made. Remove it and lose them? [y/N]") {
		t.Errorf("rm: %q", h.errs())
	}
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "prune")
	if !strings.Contains(h.errs(), "Remove 3 stopped sandboxes and their disks (a, b, c), and lose 2 checkpoints that you made (a: 2)? [y/N]") {
		t.Errorf("prune: %q", h.errs())
	}
	// The daemon made the checkpoint of b.
	h.stdin = strings.NewReader("")
	h.mustRun(0, "rm", "b")
	h.mustRun(0, "prune", "-f")
	if h.out() != "a\nc\n" {
		t.Errorf("prune -f: %q", h.out())
	}
}

// A task makes new sandboxes, so reset stops it first.
func TestResetStopsTasks(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.SetTasks(
		api.Task{Id: "0123456789ab", Name: "fix", Active: true, Attempts: []api.TaskAttempt{{Number: 1, State: api.TaskStateQueued}}},
		api.Task{Id: "0123456789ac", Name: "old", Attempts: []api.TaskAttempt{{Number: 1, State: api.TaskStateFailed}}})
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	h.mustRun(1, "reset")
	if !strings.Contains(h.errs(), "Stop 1 task (fix). Remove all 1 sandboxes") || !h.srv.Tasks()[0].Active {
		t.Errorf("reset: %q, tasks %+v", h.errs(), h.srv.Tasks())
	}
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "reset")
	if tasks := h.srv.Tasks(); len(tasks) != 2 || tasks[0].Active || tasks[0].Attempts[0].State != api.TaskStateStopped {
		t.Errorf("tasks after the reset: %+v", tasks)
	}
	h.srv.Lock()
	defer h.srv.Unlock()
	stop, remove := -1, -1
	for i, r := range h.srv.Requests {
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.Path, "/stop"):
			stop = i
		case r.Method == "DELETE" && strings.Contains(r.Path, "/sandboxes/"):
			remove = i
		}
	}
	if stop < 0 || remove < stop {
		t.Errorf("the stop is request %d, and the remove is request %d", stop, remove)
	}
}

// TestUnavailableFeature checks the error for a feature that this version
// of Sandpit does not have: exit code 125 and the same message as the
// daemon, also when another error wraps it. The CLI sends no request.
func TestUnavailableFeature(t *testing.T) {
	const want = "Kit support is not available in this version of Sandpit."
	for _, err := range []error{unavailable("Kit support"), fmt.Errorf("kit add: %w", unavailable("Kit support"))} {
		if code, msg, hint := classify(err); code != exitSandpit || msg != want || hint != "" {
			t.Errorf("classify(%v) = %d, %q, %q; want 125 and %q", err, code, msg, hint, want)
		}
	}

	// A command that returns the error, as the command of such a feature
	// does.
	h := newHarness(t)
	a := newApp(h.deps())
	root := a.rootCmd()
	root.AddCommand(&cobra.Command{
		Use:                "future",
		DisableFlagParsing: true,
		RunE:               func(*cobra.Command, []string) error { return unavailable("The future command") },
	})
	root.SetArgs([]string{"future", "x", "--flag"})
	h.srv.Lock()
	before := len(h.srv.Requests)
	h.srv.Unlock()
	if code := a.report(root.Execute()); code != exitSandpit {
		t.Errorf("exit %d, want 125", code)
	}
	if got := h.errs(); got != "Error: The future command is not available in this version of Sandpit.\n" {
		t.Errorf("stderr %q", got)
	}
	h.srv.Lock()
	sent := slices.Clone(h.srv.Requests[before:])
	h.srv.Unlock()
	for _, r := range sent {
		t.Errorf("the CLI sent %s %s to the daemon", r.Method, r.Path)
	}
}

func TestUnreachableAndUsage(t *testing.T) {
	h := newHarness(t)
	h.env["SANDPIT_HOST"] = "unix://" + h.wd + "/none.sock"
	h.mustRun(125, "ls")
	if !strings.Contains(h.errs(), "Error: cannot connect to the Sandpit daemon") || !strings.Contains(h.errs(), "Hint: Start the daemon with: sandpit daemon start") {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "version")
	if !strings.Contains(h.out(), "Daemon: not reachable") {
		t.Errorf("version = %q", h.out())
	}
	h.mustRun(125, "nosuchcommand")
	h.mustRun(125, "policy", "nosuch")
	h.mustRun(125, "ls", "--nosuchflag")
	h.mustRun(125, "stop")
	h.mustRun(0, "policy")
	h.mustRun(0, "completion", "bash")
	if !strings.Contains(h.out(), "bash completion") {
		t.Errorf("completion output does not look right")
	}
}

func TestExec(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	h.mustRun(7, "exec", "box", "--", "exit", "7")
	h.mustRun(0, "exec", "box", "echo", "a", "-n")
	if h.out() != "a -n\n" {
		t.Errorf("stdout = %q", h.out())
	}
	h.stdin = strings.NewReader("piped")
	h.mustRun(0, "exec", "-i", "-e", "K=V", "-w", "/src", "-u", "1000", "box", "--", "cat")
	if h.out() != "piped" {
		t.Errorf("stdout = %q", h.out())
	}
	var x api.ExecCreate
	h.body("POST", "/v1/sandboxes/box/exec", &x)
	if *x.Stdin != true || (*x.Env)["K"] != "V" || *x.Workdir != "/src" || *x.User != "1000" || x.Tty != nil || (*x.Cmd)[0] != "cat" {
		t.Fatalf("exec body = %+v", x)
	}
	h.mustRun(1, "exec", "box", "stderr", "bad thing")
	if h.errs() != "bad thing\n" {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "exec", "-d", "box", "--", "sleep", "100")
	if !strings.Contains(h.out(), "abc000.") {
		t.Errorf("exec -d output = %q", h.out())
	}
	h.mustRun(125, "exec", "-it", "box", "--", "bash")
	h.mustRun(125, "exec", "nope", "--", "true")
	h.mustRun(125, "exec", "box")
	h.mustRun(125, "exec", "box", "--")
}

// Exec starts a sandbox that does not run. The notice goes to stderr, so
// that a script gets only the output of the command on stdout.
func TestExecStartsSandbox(t *testing.T) {
	for _, state := range []api.SandboxState{api.SandboxStateStopped, api.SandboxStateError} {
		h := newHarness(t)
		h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", State: state})

		h.mustRun(125, "exec", "--no-start", "box", "--", "echo", "a")
		if !strings.Contains(h.errs(), "sandbox box is not running") || h.out() != "" {
			t.Errorf("%s: exec --no-start: stdout %q, stderr %q", state, h.out(), h.errs())
		}
		if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/start")); n != 0 {
			t.Fatalf("%s: exec --no-start sent %d start requests", state, n)
		}

		h.mustRun(0, "exec", "box", "--", "echo", "a")
		if h.out() != "a\n" || !strings.Contains(h.errs(), "Starting sandbox box...") {
			t.Errorf("%s: exec: stdout %q, stderr %q", state, h.out(), h.errs())
		}
		h.mustRun(3, "exec", "box", "--", "exit", "3")
		if h.errs() != "" {
			t.Errorf("%s: exec in a running sandbox: stderr %q", state, h.errs())
		}
		if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/start")); n != 1 {
			t.Errorf("%s: %d start requests, want 1", state, n)
		}
	}
}

// The CLI tells why a sandbox stopped when no user stopped it.
func TestStopReason(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", State: api.SandboxStateStopped,
		StopReason: ptr("memory-limit"), Error: ptr("the sandbox needed more memory"),
		Resources: api.Resources{MemoryBytes: ptr(int64(256 << 20))}})
	h.srv.AddSandbox(api.Sandbox{Name: "new", Agent: "shell", State: api.SandboxStateStopped, StopReason: ptr("new-reason\x1b[2J")})
	h.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "shell", State: api.SandboxStateStopped})
	h.mustRun(0, "ls", "-a")
	for _, w := range []string{"stopped (memory limit)", "stopped (new reason", "stopped  "} {
		if !strings.Contains(h.out(), w) {
			t.Errorf("ls -a does not have %q:\n%s", w, h.out())
		}
	}
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("ls -a has a control character: %q", h.out())
	}
	h.mustRun(0, "inspect", "box")
	if !strings.Contains(h.out(), "stopped (memory limit)") || !strings.Contains(h.out(), "the sandbox needed more memory") {
		t.Errorf("inspect:\n%s", h.out())
	}
	h.mustRun(0, "exec", "box", "--", "echo", "a")
	if !strings.Contains(h.errs(), "Sandbox box stopped before, because it needed more than its memory limit of 256 MiB.") || h.out() != "a\n" {
		t.Errorf("exec: stdout %q, stderr %q", h.out(), h.errs())
	}
	h.mustRun(0, "exec", "plain", "--", "echo", "a")
	if strings.Contains(h.errs(), "stopped before") {
		t.Errorf("exec in a sandbox that a user stopped: stderr %q", h.errs())
	}
}

// A start tells that a restore of the workspace did not finish.
func TestHalfRestore(t *testing.T) {
	w := halfRestoreWarning + " To go back: sandpit checkpoint restore box cp-00000001"
	for _, args := range [][]string{{"start", "box"}, {"exec", "box", "--", "echo", "a"}} {
		h := newHarness(t)
		h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", State: api.SandboxStateStopped, Warnings: &[]string{"Other.", w}})
		h.mustRun(0, args...)
		if !strings.Contains(h.errs(), "Warning: "+w+"\n") || strings.Contains(h.errs(), "Other.") {
			t.Errorf("%q: stderr %q", args, h.errs())
		}
	}
}

// The CLI warns about a sandbox that started above its disk limit.
func TestStartAboveDiskLimit(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", State: api.SandboxStateStopped,
		StopReason: ptr("disk-limit"), Resources: api.Resources{DiskBytes: ptr(int64(1 << 30))},
		DiskUsageBytes: ptr(int64(2 << 30)), DiskStopBytes: ptr(int64(2<<30 + 64<<20))})
	want := "the disk of sandbox box uses more than its limit of 1 GiB. The daemon stops the sandbox when the disk uses more than 2112 MiB."
	h.mustRun(0, "start", "box")
	if !strings.Contains(h.errs(), want) || !strings.Contains(h.errs(), "sandpit cp box:PATH") {
		t.Errorf("start: stderr %q", h.errs())
	}
	h.mustRun(0, "stop", "box")
	h.mustRun(0, "exec", "box", "--", "echo", "a")
	if !strings.Contains(h.errs(), want) || h.out() != "a\n" {
		t.Errorf("exec: stdout %q, stderr %q", h.out(), h.errs())
	}
	h.mustRun(0, "inspect", "box")
	if !strings.Contains(h.out(), "2.0 GiB (above the limit; the daemon stops the sandbox above 2112 MiB)") {
		t.Errorf("inspect:\n%s", h.out())
	}
}

func TestExecSignal(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	done := make(chan int)
	go func() { done <- h.run("exec", "box", "--", "wait-signal") }()
	waitUntil(t, "exec waits for signals", func() bool { return h.signal(syscall.SIGINT) })
	if code := <-done; code != 130 {
		t.Fatalf("exit %d, stderr %s", code, h.errs())
	}
	if h.out() != "got SIGINT\n" {
		t.Errorf("stdout = %q", h.out())
	}
}

func TestCompletionOfNames(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	h.mustRun(0, "__complete", "stop", "")
	if !strings.Contains(h.out(), "box") {
		t.Errorf("completion = %q", h.out())
	}
}

// fakeDaemonEnv makes the test binary a fake sandpitd that waits for a
// signal (TestDaemonStopPIDFile).
const fakeDaemonEnv = "SANDPIT_CLI_TEST_FAKE_DAEMON"

// TestRunCloneMode checks the create body of --mode clone, the flags that
// clone mode refuses, and that run does not use a sandbox of another mode
// for the same workspace.
func TestRunCloneMode(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("repo")
	h.srv.AddSandbox(api.Sandbox{Name: "direct-box", Agent: "claude", Workspace: &ws, Mode: api.Direct, State: api.SandboxStateStopped})
	// No --name: run looks for a sandbox of the workspace and the agent,
	// and finds only one in another mode.
	h.mustRun(0, "run", "claude", ws, "--mode", "clone", "-d")
	var got api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &got)
	if got.Mode == nil || *got.Mode != api.Clone || got.Workspace == nil || *got.Workspace != ws || got.Worktree != nil || got.Shadows != nil {
		t.Fatalf("clone body = %+v", got)
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/direct-box/start")); n != 0 {
		t.Errorf("run --mode clone started the sandbox in direct mode")
	}
	// --name of a sandbox in another mode.
	if code := h.run("run", "claude", ws, "--mode", "clone", "--name", "direct-box", "-d"); code == 0 ||
		!strings.Contains(h.errs(), "sandbox direct-box exists in the mode direct, not clone") {
		t.Errorf("run --name of a sandbox in direct mode: exit %d, stderr %q", code, h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/direct-box/start")); n != 0 {
		t.Errorf("run --mode clone --name started the sandbox in direct mode")
	}
	for _, args := range [][]string{
		{"run", "claude", ws, "--mode", "clone", "--worktree", "feature-x"},
		{"create", "claude", ws, "--mode", "clone", "--shadow", "node_modules"},
		{"create", "claude", "--mode", "bogus"},
	} {
		if code := h.run(args...); code != 125 {
			t.Errorf("%v: exit %d, stderr %q", args, code, h.errs())
		}
	}
	if !strings.Contains(h.errs(), "use direct, mountless, clone or review") {
		t.Errorf("bad mode: stderr %q", h.errs())
	}
}

// TestCloneNotes checks the fetch hint after a create in clone mode, and
// the warning when git cannot find git-remote-sandpit.
func TestCloneNotes(t *testing.T) {
	h := newHarness(t)
	sb := &api.Sandbox{Name: "cl", Clone: &api.CloneInfo{Source: "/src/repo", Remote: "sandpit-cl", Path: "/src/repo"}}
	a := newApp(h.deps())
	found := false
	a.probes.lookPath = func(name string) (string, error) {
		if name == GitRemoteHelper && found {
			return "/usr/bin/" + name, nil
		}
		return "", os.ErrNotExist
	}
	a.cloneNotes(sb)
	if e := h.errs(); !strings.Contains(e, "git-remote-sandpit is not on your PATH") || !strings.Contains(e, "git -C /src/repo fetch sandpit-cl") {
		t.Errorf("stderr = %q", e)
	}
	h.stderr.mu.Lock()
	h.stderr.buf.Reset()
	h.stderr.mu.Unlock()
	found = true
	a.cloneNotes(sb)
	if e := h.errs(); strings.Contains(e, "Warning") || !strings.Contains(e, "fetch sandpit-cl") {
		t.Errorf("stderr with the helper = %q", e)
	}
}

// TestInspectClone checks the clone rows of inspect.
func TestInspectClone(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("repo")
	h.srv.AddSandbox(api.Sandbox{Name: "cl", Agent: "claude", Workspace: &ws, Mode: api.Clone, State: api.SandboxStateStopped,
		Clone: &api.CloneInfo{Source: ws, Remote: "sandpit-cl", Path: ws}})
	h.mustRun(0, "inspect", "cl")
	for _, want := range []string{
		"Clone:", ws + ", not made yet",
		"Clone source:", "Git remote:", "sandpit-cl (fetch with: git -C " + ws + " fetch sandpit-cl)",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("inspect has no %q:\n%s", want, h.out())
		}
	}
}

// inspect tells which shadows are files.
func TestInspectShadows(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "sh", Agent: "claude", Mode: api.Direct, State: api.SandboxStateStopped,
		Shadows: &[]string{"/work/node_modules", "/work/.env"}, ShadowFiles: &[]string{"/work/.env"}})
	h.mustRun(0, "inspect", "sh")
	for _, want := range []string{"/work/node_modules\n", "/work/.env (file)\n"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("inspect has no %q:\n%s", want, h.out())
		}
	}
}

// TestDoctorGit checks the doctor checks of git and git-remote-sandpit:
// they warn, and never fail.
func TestDoctorGit(t *testing.T) {
	h := newHarness(t)
	host := newFakeHost(t)
	p := host.probes(t)
	h.probes = p
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"warn  git              git is not in PATH",
		"Hint: Install Git",
		"warn  git helper       git-remote-sandpit is not in PATH",
		"Hint: Install Sandpit from a release package or with make install, or add the link: ln -s $(command -v sandpit)",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}

	host.mu.Lock()
	host.stats["/usr/bin/git"] = true
	host.stats["/usr/bin/"+GitRemoteHelper] = true
	host.run = func(name string, args ...string) (string, error) {
		if name == "/usr/bin/git" {
			return "git version 2.47.3\n", nil
		}
		return "", os.ErrNotExist
	}
	host.mu.Unlock()
	links := map[string]string{"/usr/bin/" + GitRemoteHelper: "/opt/sandpit/sandpit", "/usr/bin/sandpit": "/opt/sandpit/sandpit"}
	noLinks := p.evalSymlinks
	p.evalSymlinks = func(s string) (string, error) {
		if r, ok := links[s]; ok {
			return r, nil
		}
		return noLinks(s)
	}
	p.executable = func() (string, error) { return "/usr/bin/sandpit", nil }
	h.mustRun(0, "doctor")
	for _, want := range []string{
		"ok    git              /usr/bin/git (git version 2.47.3)",
		"ok    git helper       /usr/bin/git-remote-sandpit, a link to /usr/bin/sandpit",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("doctor output has no %q:\n%s", want, h.out())
		}
	}

	// A helper of another sandpit.
	links["/usr/bin/"+GitRemoteHelper] = "/old/sandpit"
	h.mustRun(0, "doctor")
	if !strings.Contains(h.out(), "warn  git helper       git-remote-sandpit at /usr/bin/git-remote-sandpit is not this sandpit (/usr/bin/sandpit)") ||
		!strings.Contains(h.out(), "Hint: Make it a link to this sandpit: ln -sf /usr/bin/sandpit /usr/bin/git-remote-sandpit") {
		t.Errorf("doctor output:\n%s", h.out())
	}
}

func TestMain(m *testing.M) {
	switch os.Getenv(fakeDaemonEnv) {
	case "stubborn":
		signal.Ignore(sigTerm)
		fmt.Println("ready")
		fallthrough
	case "1":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "proxy":
		os.Exit(proxyMain(os.Args[1:])) // see TestEditorNewSandboxSSH
	}
	os.Exit(m.Run())
}
