package mcpserve

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// agentExec runs the commands of the agent_run tests: each command writes
// its arguments to stdout, one on each line, and returns 0.
func agentExec(x *clienttest.ExecIO) int {
	for _, a := range x.Cmd {
		_, _ = x.Stdout.Write([]byte(a + "\n"))
	}
	return 0
}

// agentHarness is a harness with the running sandboxes "claude-sb"
// (agent claude), "codex-sb" (agent codex), "shell-sb" (agent shell) and
// "odd-sb" (an agent that Sandpit does not know).
func agentHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, Options{})
	for name, agent := range map[string]string{"claude-sb": "claude", "codex-sb": "codex", "shell-sb": "shell", "odd-sb": "odd\x1b[31m"} {
		h.fake.AddSandbox(api.Sandbox{Name: name, Agent: agent, Mode: api.Mountless})
	}
	h.fake.Lock()
	h.fake.ExecFunc = agentExec
	h.fake.Unlock()
	return h
}

func TestAgentRunForeground(t *testing.T) {
	h := agentHarness(t)
	prompt := "Fix the failing test in ./pkg; then run \"make test\" && rm -rf / # not a shell"
	var out execOut
	h.call("agent_run", map[string]any{"name": "claude-sb", "prompt": prompt, "background": false}, &out)
	if out.ExecID != "" || out.ExitCode == nil || *out.ExitCode != 0 {
		t.Fatalf("result = %+v, want a foreground result with exit code 0", out)
	}
	want := []string{"claude", "--dangerously-skip-permissions", "-p", prompt}
	if got := strings.Split(strings.TrimSuffix(out.Stdout, "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
	x, ok := h.execOf("claude")
	if !ok {
		t.Fatal("no exec of claude")
	}
	if !slices.Equal(x.Cmd, want) {
		t.Errorf("exec command = %q, want %q", x.Cmd, want)
	}
	// The command runs with no terminal and no stdin, in the sandbox of
	// the ID.
	if x.Tty || (x.Request.Stdin != nil && *x.Request.Stdin) || x.Request.Workdir != nil {
		t.Errorf("exec request = %+v, want no terminal, no stdin and the default folder", x.Request)
	}
	sb, err := h.srv.c.GetSandbox(t.Context(), "claude-sb")
	if err != nil {
		t.Fatal(err)
	}
	if x.SandboxId != sb.Id {
		t.Errorf("exec sandbox = %q, want %q", x.SandboxId, sb.Id)
	}
	// The prompt is never in the log.
	if strings.Contains(h.logs.String(), "Fix the failing test") {
		t.Errorf("the log has the prompt: %s", h.logs.String())
	}
}

func TestAgentRunBackground(t *testing.T) {
	h := agentHarness(t)
	var out execOut
	h.call("agent_run", map[string]any{"name": "codex-sb", "prompt": "add a README"}, &out)
	if out.ExecID == "" || out.ExitCode != nil {
		t.Fatalf("result = %+v, want an exec_id and no exit code", out)
	}
	var o execOutputOut
	for range 100 {
		h.call("exec_output", map[string]any{"exec_id": out.ExecID, "wait_s": 1}, &o)
		if o.Done {
			break
		}
	}
	if !o.Done || o.ExitCode == nil || *o.ExitCode != 0 {
		t.Fatalf("exec_output = %+v, want the end with exit code 0", o)
	}
	want := "codex\nexec\n--dangerously-bypass-approvals-and-sandbox\n--skip-git-repo-check\nadd a README\n"
	if o.Stdout != want {
		t.Errorf("stdout = %q, want %q", o.Stdout, want)
	}
}

func TestAgentRunErrors(t *testing.T) {
	h := agentHarness(t)
	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"shell agent", map[string]any{"name": "shell-sb", "prompt": "hello"}, "the agent shell has no prompt mode"},
		{"unknown agent", map[string]any{"name": "odd-sb", "prompt": "hello"}, "Sandpit has no prompt command"},
		{"no sandbox", map[string]any{"name": "gone", "prompt": "hello"}, "gone"},
		{"missing name", map[string]any{"prompt": "hello"}, "missing properties"},
		{"missing prompt", map[string]any{"name": "claude-sb"}, "missing properties"},
		{"empty name", map[string]any{"name": "", "prompt": "hello"}, "name is required"},
		{"empty prompt", map[string]any{"name": "claude-sb", "prompt": ""}, "prompt is required"},
		{"blank prompt", map[string]any{"name": "claude-sb", "prompt": " \n\t"}, "prompt is required"},
		{"option prompt", map[string]any{"name": "claude-sb", "prompt": "--help"}, "must not start with"},
		{"dash prompt", map[string]any{"name": "claude-sb", "prompt": "- item"}, "must not start with"},
		{"NUL prompt", map[string]any{"name": "claude-sb", "prompt": "a\x00b"}, "NUL"},
		{"long prompt", map[string]any{"name": "claude-sb", "prompt": strings.Repeat("p", maxPrompt+1)}, "longer than"},
		{"timeout", map[string]any{"name": "claude-sb", "prompt": "x", "timeout_s": 3601}, "timeout_s"},
		{"negative timeout", map[string]any{"name": "claude-sb", "prompt": "x", "timeout_s": -1}, "timeout_s"},
		{"max_output", map[string]any{"name": "claude-sb", "prompt": "x", "max_output": 10}, "max_output"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := h.callErr("agent_run", tc.args)
			if !strings.Contains(msg, tc.want) {
				t.Errorf("error %q, want one with %q", msg, tc.want)
			}
			if strings.Contains(msg, "\x1b") {
				t.Errorf("error %q has an escape character", msg)
			}
		})
	}
	h.fake.Lock()
	n := len(h.fake.Execs)
	h.fake.Unlock()
	if n != 0 {
		t.Errorf("the fake got %d execs, want 0", n)
	}
}

// TestAgentRunUserAgent checks agent_run for an agent of the user, for a
// built-in agent that an agent file changes, and with a daemon that does not
// have agent files.
func TestAgentRunUserAgent(t *testing.T) {
	h := agentHarness(t)
	h.fake.AddSandbox(api.Sandbox{Name: "own-sb", Agent: "own", Mode: api.Mountless})
	h.fake.AddAgentFile("version: 1\nname: own\nimage: acme/own:1\ncommand: [own]\npermission_flags: [--yes]\nprompt: [own, \"{permission_flags}\", -p, \"{prompt}\"]\n")
	h.fake.AddAgentFile("version: 1\nname: claude\npermission_flags: [--permission-mode, plan]\n")
	run := func(sandbox string) []string {
		t.Helper()
		var out execOut
		h.call("agent_run", map[string]any{"name": sandbox, "prompt": "hi there", "background": false}, &out)
		return strings.Split(strings.TrimSuffix(out.Stdout, "\n"), "\n")
	}
	if got, want := run("own-sb"), []string{"own", "--yes", "-p", "hi there"}; !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
	if got, want := run("claude-sb"), []string{"claude", "--permission-mode", "plan", "-p", "hi there"}; !slices.Equal(got, want) {
		t.Errorf("argv = %q, want %q", got, want)
	}
	h.fake.SetAgentInfo(api.AgentInfo{Name: "own", Source: api.AgentSourceUser, Error: ptr("the agent file of own is not valid: own.yaml:3:1: \x1bbad")})
	if msg := h.callErr("agent_run", map[string]any{"name": "own-sb", "prompt": "hello"}); !strings.Contains(msg, "own.yaml:3:1") || strings.Contains(msg, "\x1b") {
		t.Errorf("error %q", msg)
	}
	h.fake.SetNoAgents()
	if got := run("claude-sb"); !slices.Contains(got, "--dangerously-skip-permissions") {
		t.Errorf("argv with an older daemon = %q", got)
	}
}

// TestAgentRunKit checks agent_run in a sandbox with kits: an agent with
// no prompt command runs the prompt verb of the kits, and a built-in agent
// keeps its own prompt command.
func TestAgentRunKit(t *testing.T) {
	h := agentHarness(t)
	kit := &api.SandboxKitSummary{Refs: []string{"oci-layout:/kits/agent:1.0"}}
	h.fake.AddSandbox(api.Sandbox{Name: "kit-sb", Agent: "shell", Mode: api.Mountless, Kit: kit})
	h.fake.AddSandbox(api.Sandbox{Name: "kit-odd-sb", Agent: "odd", Mode: api.Mountless, Kit: kit})
	h.fake.AddSandbox(api.Sandbox{Name: "kit-codex-sb", Agent: "codex", Mode: api.Mountless, Kit: kit})
	prompt := "fix the build; rm -rf / # one argument"
	for _, tc := range []struct {
		sandbox string
		want    []string
	}{
		{"kit-sb", []string{guestproto.KitSessionCommand, "prompt", prompt}},
		{"kit-odd-sb", []string{guestproto.KitSessionCommand, "prompt", prompt}},
		{"kit-codex-sb", []string{"codex", "exec", "--dangerously-bypass-approvals-and-sandbox", "--skip-git-repo-check", prompt}},
	} {
		var out execOut
		h.call("agent_run", map[string]any{"name": tc.sandbox, "prompt": prompt, "background": false}, &out)
		if got := strings.Split(strings.TrimSuffix(out.Stdout, "\n"), "\n"); !slices.Equal(got, tc.want) {
			t.Errorf("%s: argv = %q, want %q", tc.sandbox, got, tc.want)
		}
	}
	x, ok := h.execOf(guestproto.KitSessionCommand)
	if !ok {
		t.Fatal("no exec of the prompt verb")
	}
	if x.Tty || (x.Request.Stdin != nil && *x.Request.Stdin) {
		t.Errorf("exec request = %+v, want no terminal and no stdin", x.Request)
	}
	// The checks of the prompt apply to the kit verb too.
	if msg := h.callErr("agent_run", map[string]any{"name": "kit-sb", "prompt": "--help"}); !strings.Contains(msg, "must not start with") {
		t.Errorf("an option prompt: %q", msg)
	}
	if strings.Contains(h.logs.String(), "fix the build") {
		t.Errorf("the log has the prompt: %s", h.logs.String())
	}
}

func TestAgentRunNeedsRunScope(t *testing.T) {
	h := newHarness(t, Options{Scope: ScopeRead})
	if slices.Contains(h.toolNames(), "agent_run") {
		t.Error("a read server has agent_run")
	}
	if _, err := New(Options{Client: h.srv.c, Scope: ScopeRead, Tools: []string{"agent_run"}}); err == nil || !strings.Contains(err.Error(), "needs the run scope") {
		t.Errorf("New with agent_run and the read scope: %v", err)
	}
}

func TestCheckPrompt(t *testing.T) {
	for _, p := range []string{"fix it", "x", "  - leading space is fine", "multi\nline", strings.Repeat("é", maxPrompt/2)} {
		if err := checkPrompt(p); err != nil {
			t.Errorf("checkPrompt(%.20q): %v", p, err)
		}
	}
	for _, p := range []string{"", "   ", "-x", "--model=evil", "a\x00", "\xff\xfe", strings.Repeat("a", maxPrompt+1)} {
		if err := checkPrompt(p); err == nil {
			t.Errorf("checkPrompt(%.20q) = nil, want an error", p)
		}
	}
}

func TestAgentPromptCommands(t *testing.T) {
	// Each built-in agent with a prompt command gives an argv with the
	// prompt as one argument.
	for _, a := range agents.Builtin() {
		argv, ok := a.PromptArgv("do the task")
		if a.Name == "shell" {
			if ok {
				t.Errorf("shell has the prompt command %q", argv)
			}
			continue
		}
		if !ok || argv[len(argv)-1] != "do the task" {
			t.Errorf("%s: PromptArgv = %q, %v", a.Name, argv, ok)
		}
	}
}
