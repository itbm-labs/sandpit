package cli

import (
	"io"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// runBox makes a harness with a running sandbox of claude in the current
// folder.
func runBox(t *testing.T, sb api.Sandbox) *harness {
	t.Helper()
	h := newHarness(t)
	h.wd = h.workspace("app")
	sb.Name, sb.Workspace = "claude-app", &h.wd
	if sb.Agent == "" {
		sb.Agent = "claude"
	}
	h.srv.AddSandbox(sb)
	return h
}

func (h *harness) lastExec() api.ExecCreate {
	h.t.Helper()
	var x api.ExecCreate
	h.body("POST", "/v1/sandboxes/claude-app/exec", &x)
	return x
}

func echoAgent(code int) func(*clienttest.ExecIO) int {
	return func(x *clienttest.ExecIO) int {
		in, _ := io.ReadAll(x.Stdin)
		_, _ = x.Stdout.Write([]byte(strings.Join(x.Cmd, " ") + "|" + string(in)))
		return code
	}
}

func TestRunHeadless(t *testing.T) {
	for _, tc := range []struct {
		name            string
		term, outFile   bool
		stdin           string
		args            []string
		want            string
		stdinOn, prompt bool
	}{
		{name: "pipe", stdin: "data", args: []string{"--", "-p", "hi"}, want: "claude -p hi|data", stdinOn: true},
		{name: "output to a file", term: true, outFile: true, args: []string{"--", "-p", "hi"}, want: "claude -p hi|"},
		{name: "prompt in a terminal", term: true, args: []string{"--prompt", "fix it"}, want: "claude -p fix it|", prompt: true},
		{name: "prompt and data", stdin: "data", args: []string{"--prompt", "fix it"}, want: "claude -p fix it|data", stdinOn: true, prompt: true},
		{name: "prompt from the input", stdin: "fix\nit\n", args: []string{"--prompt", "-", "--", "--model", "x"}, want: "claude -p fix\nit --model x|", prompt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := runBox(t, api.Sandbox{State: api.SandboxStateStopped})
			h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
				if x.Exec.Request.Stdin == nil {
					x.Stdin = strings.NewReader("")
				}
				return echoAgent(4)(x)
			}
			h.term.isTerm, h.term.outFile, h.stdin = tc.term, tc.outFile, strings.NewReader(tc.stdin)
			h.mustRun(4, append([]string{"run", "claude"}, tc.args...)...)
			if h.out() != tc.want {
				t.Errorf("output %q, want %q", h.out(), tc.want)
			}
			x := h.lastExec()
			if x.Tty != nil || (x.Stdin != nil) != tc.stdinOn || (x.Prompt != nil) != tc.prompt || (x.Headless != nil) == tc.prompt {
				t.Errorf("request %+v", x)
			}
			if h.term.raw != 0 {
				t.Error("a run with no terminal changes the terminal")
			}
			// The sandbox starts with no agent session.
			if q := h.srv.RequestsTo("POST", "/v1/sandboxes/claude-app/start")[0].Query; q != "start_agent=false" {
				t.Errorf("start query %q", q)
			}
			if strings.Contains(h.errs(), "sandpit stop") {
				t.Errorf("a script gets the line for a user: %s", h.errs())
			}
		})
	}
}

func TestRunPromptErrors(t *testing.T) {
	h := runBox(t, api.Sandbox{})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"run", "claude", "--prompt", " "}, "the prompt is empty"},
		{[]string{"run", "claude", "--prompt", ""}, "the prompt is empty"},
		{[]string{"run", "claude", "--prompt", strings.Repeat("x", maxPrompt+1)}, "longer than 64 KiB"},
		{[]string{"run", "claude", "--prompt", "a\xff"}, "not UTF-8"},
		{[]string{"run", "claude", "--prompt", "x", "-d"}, "--detach"},
		{[]string{"run", "shell", "--prompt", "x"}, "the agent shell cannot run a prompt"},
		{[]string{"run", "shell", "--continue"}, "the agent shell has no conversation"},
		{[]string{"run", "droid", "--continue", "--prompt", "x"}, "the agent droid cannot continue a conversation with --prompt"},
	} {
		if code := h.run(tc.args...); code != 125 || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%.60q: exit %d, %.300s", tc.args, code, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d creates", n)
	}
}

// The CLI refuses a mode that an agent file does not have before it makes a
// sandbox.
func TestRunModesUserAgent(t *testing.T) {
	h := newHarness(t)
	h.srv.AddAgentFile("version: 1\nname: plain\nimage: acme/a:1\ncommand: [plain]\n")
	h.srv.AddAgentFile("version: 1\nname: full\nimage: acme/a:1\ncommand: [full]\nprompt: [full, -p, '{prompt}']\nresume: [--continue]\n")
	h.srv.AddAgentFile("version: 1\nname: review\nextends: codex\n")
	h.srv.ExecFunc = func(*clienttest.ExecIO) int { return 0 }
	for _, tc := range []struct{ args, want string }{
		{"run plain --prompt x", "the agent plain cannot run a prompt: its agent file has no key prompt"},
		{"run plain --continue", "the agent plain cannot continue a conversation: its agent file has no key resume"},
		{"run full --continue --prompt x", "the agent full cannot continue a conversation with --prompt: use --continue with no --prompt"},
	} {
		if code := h.run(strings.Fields(tc.args)...); code != 125 || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%s: exit %d, %q", tc.args, code, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Errorf("%d creates", n)
	}
	h.mustRun(0, "run", "full", "--prompt", "x")
	h.mustRun(0, "run", "review", "--continue", "--prompt", "x")
}

func TestRunContinue(t *testing.T) {
	const newOne = "has no earlier conversation in sandbox claude-app, so it starts a new one"
	for _, tc := range []struct {
		name     string
		old      bool
		args     []string
		cmd      []string
		want, no string
	}{
		{"continue", true, []string{"--continue"}, []string{"claude", "--continue"}, "", "conversation"},
		{"continue with arguments", true, []string{"--continue", "--", "--model", "x"}, []string{"claude", "--continue", "--model", "x"}, "", "conversation"},
		{"nothing to continue", false, []string{"--continue"}, []string{"claude"}, newOne, "To continue"},
		{"plain with an old conversation", true, nil, []string{"claude"}, "To continue the last one, end the agent and run: sandpit run claude --continue\n", newOne},
		{"plain and new", false, nil, []string{"claude"}, "", "conversation"},
		{"arguments of the user", true, []string{"--", "--resume", "x"}, []string{"claude", "--resume", "x"}, "", "conversation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := runBox(t, api.Sandbox{State: api.SandboxStateStopped})
			h.srv.Conversation = tc.old
			h.term.isTerm = true
			var cmd []string
			h.srv.ExecFunc = func(x *clienttest.ExecIO) int { cmd = x.Cmd; return 0 }
			h.mustRun(0, append([]string{"run", "claude"}, tc.args...)...)
			if !slices.Equal(cmd, tc.cmd) {
				t.Errorf("command %q, want %q", cmd, tc.cmd)
			}
			if !strings.Contains(h.errs(), tc.want) || tc.no != "" && strings.Contains(h.errs(), tc.no) {
				t.Errorf("stderr %q", h.errs())
			}
			if !strings.Contains(h.errs(), "The agent ended. Sandbox claude-app still runs. Stop it with: sandpit stop claude-app\n") {
				t.Errorf("no line about the sandbox: %q", h.errs())
			}
		})
	}
	// The command names the sandbox when the folder does not give it. A
	// full-screen agent hides the first line, so it comes again at the end.
	h := runBox(t, api.Sandbox{})
	h.srv.Conversation, h.term.isTerm = true, true
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int { return 0 }
	for _, args := range [][]string{{"run", "claude", h.wd}, {"attach", "claude-app"}} {
		h.mustRun(0, args...)
		if !strings.Contains(h.errs(), "run: sandpit run claude --name claude-app --continue\n") {
			t.Errorf("%q: stderr %q", args, h.errs())
		}
		if !strings.HasSuffix(h.errs(), "\nThis session was a new conversation. To continue the last conversation, run: sandpit run claude --name claude-app --continue\n") {
			t.Errorf("%q: stderr %q", args, h.errs())
		}
	}
	// Claude Code does not open a conversation of --prompt in a terminal.
	h.srv.Conversation, h.srv.PromptConversation = false, true
	h.mustRun(0, "run", "claude", "--continue")
	if !strings.Contains(h.errs(), "The last conversation in sandbox claude-app is from --prompt, and the agent claude cannot open it in a terminal, so it starts a new one. To continue it, use --prompt TEXT --continue.") ||
		strings.Contains(h.errs(), "no earlier conversation") {
		t.Errorf("stderr %q", h.errs())
	}
	// The kits of a sandbox can have no way to continue.
	h = runBox(t, api.Sandbox{Agent: "shell", Kit: &api.SandboxKitSummary{}})
	h.term.isTerm = true
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int { return 0 }
	h.mustRun(0, "run", "shell", "--continue")
	if !strings.Contains(h.errs(), "The kits of sandbox claude-app cannot continue a conversation, so the agent starts a new one.") || strings.Contains(h.errs(), "no earlier conversation") {
		t.Errorf("stderr %q", h.errs())
	}
	// Only the daemon knows if the kits can run a prompt.
	h.mustRun(0, "run", "shell", "--prompt", "x")
}

// TestRunStopped checks the message for a sandbox that stops while the
// terminal is attached to its agent.
func TestRunStopped(t *testing.T) {
	for _, tc := range []struct {
		agent, want string
		state       api.SandboxState
		drop        bool
		code        int
	}{
		{"claude", "\nSandbox claude-app was stopped. Start it again with: sandpit run claude --continue\n", api.SandboxStateStopping, false, 143},
		{"claude", "\nSandbox claude-app was stopped. Start it again with: sandpit run claude --continue\n", api.SandboxStateStopped, true, 125},
		{"shell", "\nSandbox claude-app was stopped. Start it again with: sandpit run shell\n", api.SandboxStateStopped, false, 143},
	} {
		h := runBox(t, api.Sandbox{Agent: tc.agent})
		h.term.isTerm = true
		h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
			h.srv.SetState("claude-app", tc.state)
			if tc.drop {
				// The daemon does not know yet that the agent ended.
				x.Drop()
				<-x.Ctx.Done()
			}
			return 143
		}
		h.mustRun(tc.code, "run", tc.agent)
		if !strings.Contains(h.errs(), tc.want) || strings.Contains(h.errs(), "still runs") {
			t.Errorf("%+v: stderr %q", tc, h.errs())
		}
	}
	// The CLI lost only the session.
	h := runBox(t, api.Sandbox{})
	h.term.isTerm = true
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int { x.Drop(); <-x.Ctx.Done(); return 0 }
	h.mustRun(125, "run", "claude")
	if !strings.Contains(h.errs(), "the connection to the session closed, but the agent still runs in sandbox claude-app") ||
		strings.Contains(h.errs(), "The agent ended") || strings.Contains(h.errs(), "was stopped") {
		t.Errorf("stderr %q", h.errs())
	}
}

// TestRunPromptSignal checks Ctrl-C and SIGTERM during a headless run: an
// agent that then ends with code 0 did not do its task.
func TestRunPromptSignal(t *testing.T) {
	for _, tc := range []struct {
		sig         os.Signal
		agent, want int
	}{{os.Interrupt, 0, 130}, {syscall.SIGTERM, 0, 143}, {os.Interrupt, 7, 7}} {
		h := runBox(t, api.Sandbox{})
		h.srv.ExecFunc = func(x *clienttest.ExecIO) int { <-x.Signals; return tc.agent }
		done := make(chan int, 1)
		go func() { done <- h.run("run", "claude", "--prompt", "x") }()
		waitUntil(t, "the run waits for signals", func() bool { return h.signal(tc.sig) })
		if code := <-done; code != tc.want {
			t.Errorf("%v and code %d: exit %d, want %d", tc.sig, tc.agent, code, tc.want)
		}
	}
}

// TestRunWhileAgentRuns checks a run with arguments when the agent session
// runs: the arguments never get lost with no message.
func TestRunWhileAgentRuns(t *testing.T) {
	setup := func(t *testing.T) *harness {
		h := runBox(t, api.Sandbox{})
		h.srv.ExecFunc = func(x *clienttest.ExecIO) int { _, _ = x.Stdout.Write([]byte(strings.Join(x.Cmd, " "))); return 0 }
		h.mustRun(0, "run", "claude", "-d")
		h.term.isTerm = true
		return h
	}
	t.Run("attach", func(t *testing.T) {
		h := setup(t)
		h.stdin = strings.NewReader("\n")
		h.mustRun(0, "run", "claude", "--", "--model", "x")
		if h.out() != "claude" || !strings.Contains(h.errs(), "runs already, so it cannot get the arguments of this run") {
			t.Errorf("output %q, stderr %q", h.out(), h.errs())
		}
	})
	t.Run("no", func(t *testing.T) {
		h := setup(t)
		h.stdin = strings.NewReader("n\n")
		if code := h.run("run", "claude", "--", "--model", "x"); code != exitFailed || h.out() != "" || !strings.Contains(h.errs(), "sandpit stop claude-app") {
			t.Errorf("exit %d, output %q, stderr %q", code, h.out(), h.errs())
		}
	})
	t.Run("no question", func(t *testing.T) {
		h := setup(t)
		for _, args := range [][]string{{"--no-input", "run", "claude", "--", "--model", "x"}, {"run", "claude", "-d", "--continue"}} {
			h.mustRun(125, args...)
			if !strings.Contains(h.errs(), "runs already") || !strings.Contains(h.errs(), "sandpit attach claude-app") {
				t.Errorf("stderr %q", h.errs())
			}
		}
	})
	t.Run("continue", func(t *testing.T) {
		h := setup(t)
		h.mustRun(0, "run", "claude", "--continue")
		if h.out() != "claude" || !strings.Contains(h.errs(), "runs already, so --continue has no effect. To continue an earlier conversation, end the agent and run: sandpit run claude --continue\n") {
			t.Errorf("output %q, stderr %q", h.out(), h.errs())
		}
	})
	t.Run("prompt", func(t *testing.T) {
		// A headless run is beside the session.
		h := setup(t)
		h.mustRun(0, "run", "claude", "--prompt", "x")
		if h.out() != "claude -p x" || len(h.execs()) != 2 {
			t.Errorf("output %q, %d execs", h.out(), len(h.execs()))
		}
	})
}

// TestRunKeptArgs checks a sandbox of create AGENT -- ARGS, or of an earlier
// version of Sandpit, that keeps arguments.
func TestRunKeptArgs(t *testing.T) {
	kept := []string{"-p", "hello\x1b[2J" + strings.Repeat("x", 300)}
	h := runBox(t, api.Sandbox{AgentArgs: &kept})
	h.setSecret("openai", nil)
	h.term.isTerm = true
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int { return 0 }
	h.mustRun(0, "run", "claude")
	if !strings.Contains(h.errs(), "The agent gets the arguments that sandbox claude-app keeps: -p hello") || strings.Contains(h.errs(), "\x1b") ||
		!strings.Contains(h.errs(), "xxx... To leave them out for one run, add -- at the end") && !strings.Contains(h.errs(), "xxx.... To leave") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "run", "claude", "--")
	if x := h.lastExec(); x.AgentArgs == nil || len(*x.AgentArgs) != 0 || strings.Contains(h.errs(), "keeps") {
		t.Errorf("request %+v, stderr %q", x, h.errs())
	}
	// create stores the arguments.
	h.mustRun(0, "create", "codex", "--no-start", "--", "--model", "x")
	var got api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &got)
	if got.AgentArgs == nil || len(*got.AgentArgs) != 2 {
		t.Errorf("create body %+v", got)
	}
	if strings.Contains(h.errs(), "keeps its own") {
		t.Errorf("stderr %q", h.errs())
	}
	// The operations of the daemon do not tell the arguments.
	h.mustRun(0, "run", "codex")
	if !strings.Contains(h.errs(), "Starting sandbox codex-app") || !strings.Contains(h.errs(), "The agent gets the arguments that sandbox codex-app keeps: --model x.") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "stop", "codex-app")
	h.mustRun(0, "attach", "codex-app")
	if !strings.Contains(h.errs(), "The agent gets the arguments that sandbox codex-app keeps: --model x.") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "stop", "codex-app")
	h.term.isTerm = false
	h.mustRun(0, "run", "codex")
	if !strings.Contains(h.errs(), "sandbox codex-app keeps: --model x.") || strings.Contains(h.errs(), "use --prompt") {
		t.Errorf("stderr %q", h.errs())
	}
	// A sandbox that exists keeps its own arguments.
	h.mustRun(0, "create", "codex", "--", "--model", "x")
	if strings.Contains(h.errs(), "keeps its own") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "create", "codex", "--", "--model", "y")
	if !strings.Contains(h.errs(), "sandbox codex-app exists, so these options have no effect: the agent arguments. For the arguments of one run, use: sandpit run --name codex-app codex -- ARGS") {
		t.Errorf("stderr %q", h.errs())
	}
	if strings.Contains(h.out(), "--model") {
		t.Errorf("stdout %q", h.out())
	}
}

// TestRunOldDaemon checks a daemon with no agent-run function: it refuses the
// new fields.
func TestRunOldDaemon(t *testing.T) {
	h := runBox(t, api.Sandbox{})
	h.setSecret("openai", nil)
	h.srv.Info.Features = nil
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int { return 0 }
	h.term.isTerm = true
	h.mustRun(0, "run", "claude")
	h.mustRun(0, "run", "codex", "-d", "--", "--model", "x")
	var got api.SandboxCreate
	h.body("POST", "/v1/sandboxes", &got)
	if got.AgentArgs == nil || got.StartAgent != nil {
		t.Errorf("create body %+v", got)
	}
	for _, args := range [][]string{{"run", "claude", "--prompt", "x"}, {"run", "claude", "--continue"}, {"run", "claude", "--", "--model", "x"}} {
		h.mustRun(125, args...)
		if !strings.Contains(h.errs(), "the daemon is older than this CLI") || !strings.Contains(h.errs(), "sandpit daemon restart") {
			t.Errorf("%q: stderr %q", args, h.errs())
		}
	}
}
