package sandbox

import (
	"io"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// setConversation tells the fake guest if it has a conversation of the
// agent, and if it can look for one.
func (g *fakeGuest) setConversation(can, found bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.features = slices.DeleteFunc(slices.Clone(g.features), func(f string) bool { return f == guestproto.FeatureAgentConversation })
	if can {
		g.features = append(g.features, guestproto.FeatureAgentConversation)
	}
	g.conversation = found
}

// keepAgent keeps the agent session of the fake guest until endAgent. Without
// it, the session ends at the first attach, also at the one of the logs.
func (g *fakeGuest) keepAgent() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.attach = func(_ guestproto.Request, st net.Conn) { _, _ = io.Copy(io.Discard, st) }
}

// endAgent ends the agent session of the fake guest.
func (g *fakeGuest) endAgent() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.exited[guestproto.AgentExecID] = 0
}

func (g *fakeGuest) lastStart(t *testing.T) guestproto.Request {
	t.Helper()
	st := g.ops(guestproto.OpExecStart)
	if len(st) == 0 {
		t.Fatal("no exec start")
	}
	return st[len(st)-1]
}

func args(a ...string) *[]string { return &a }

// TestAgentRunArgs checks that the arguments of a run are for that run, and
// that the sandbox keeps its own ones.
func TestAgentRunArgs(t *testing.T) {
	te := newTestEnv(t)
	op := te.mustOp(te.m.Create(WithoutAgent(bg), CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "x"), AgentArgs: []string{"--kept"}, Start: true}))
	sb := op.Sandbox
	if te.drv.spec(sb.ID).Guest.AgentAutostart {
		t.Error("the agent starts with the sandbox")
	}
	base := []string{"claude", "--dangerously-skip-permissions"}
	if got := te.drv.spec(sb.ID).Guest.AgentCommand; !slices.Equal(got, append(slices.Clone(base), "--kept")) {
		t.Errorf("the command of the boot config is %q", got)
	}
	g := te.drv.guest(sb.ID)
	g.keepAgent()
	run := func(req ExecRequest) *Exec {
		t.Helper()
		req.Agent = true
		x, err := te.m.Exec(bg, sb.ID, req)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}

	x := run(ExecRequest{AgentArgs: args("--once"), Rows: 30, Cols: 90})
	st := g.lastStart(t)
	want := append(slices.Clone(base), "--once")
	if !slices.Equal(st.Argv, want) || !st.New || !st.TTY || st.Rows != 30 || !slices.Equal(x.Cmd, want) || !x.Started || x.Resumed || !x.TTY {
		t.Errorf("start %+v, exec %+v", st, x)
	}
	if got, err := te.m.GetExec(bg, x.ID); err != nil || !slices.Equal(got.Cmd, want) {
		t.Errorf("GetExec = %+v, %v", got, err)
	}

	// The session runs: a request with arguments must not lose them.
	for _, req := range []ExecRequest{{Agent: true, AgentArgs: args("--other")}, {Agent: true, AgentArgs: args()}, {Agent: true, Resume: true}} {
		_, err := te.m.Exec(bg, sb.ID, req)
		if e := wantCode(t, err, CodeConflict); e.Reason != ReasonAgentRunning || !strings.Contains(e.Hint, "sandpit attach "+sb.Name) {
			t.Errorf("error %+v", e)
		}
	}
	if x := run(ExecRequest{}); x.Started || !x.Running || !slices.Equal(x.Cmd, want) {
		t.Errorf("the running session: %+v", x)
	}

	// The next plain start uses the arguments that the sandbox keeps.
	g.endAgent()
	if x := run(ExecRequest{}); !x.Started || !slices.Equal(x.Cmd, append(slices.Clone(base), "--kept")) {
		t.Errorf("a plain start: %+v", x)
	}
	if st := g.lastStart(t); st.New || len(st.Argv) != 0 {
		t.Errorf("a plain start: %+v", st)
	}
	g.endAgent()
	run(ExecRequest{AgentArgs: args()})
	if st := g.lastStart(t); !slices.Equal(st.Argv, base) {
		t.Errorf("a start with no arguments: %q", st.Argv)
	}

	// A start of the sandbox starts the agent again, unless the client
	// starts it.
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	if !te.drv.spec(sb.ID).Guest.AgentAutostart {
		t.Error("a start does not start the agent")
	}
	got, err := te.m.Get(bg, sb.ID)
	if err != nil || !slices.Equal(got.AgentArgs, []string{"--kept"}) {
		t.Errorf("arguments %q, %v", got.AgentArgs, err)
	}
	if x := run(ExecRequest{}); !slices.Equal(x.Cmd, append(slices.Clone(base), "--kept")) {
		t.Errorf("the command after a start of the sandbox: %q", x.Cmd)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(WithoutAgent(bg), sb.ID))
	if te.drv.spec(sb.ID).Guest.AgentAutostart {
		t.Error("the agent starts with the sandbox")
	}
}

func TestAgentRunResume(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "x")
	base := []string{"claude", "--dangerously-skip-permissions"}
	sb := te.mustOp(te.m.Create(WithoutAgent(bg), CreateRequest{Agent: "claude", Workspace: ws, Start: true})).Sandbox
	g := te.drv.guest(sb.ID)
	for _, tc := range []struct {
		name         string
		can, found   bool
		req          ExecRequest
		argv         []string // after the start command; nil means the command of the boot config
		resumed, old bool
	}{
		{"resume", true, true, ExecRequest{Resume: true}, []string{"--continue"}, true, true},
		{"resume with arguments", true, true, ExecRequest{Resume: true, AgentArgs: args("--model", "x")}, []string{"--continue", "--model", "x"}, true, true},
		{"no conversation", true, false, ExecRequest{Resume: true}, []string{}, false, false},
		{"an old guest", false, true, ExecRequest{Resume: true}, []string{"--continue"}, true, false},
		{"plain", true, true, ExecRequest{}, nil, false, true},
		{"plain and new", true, false, ExecRequest{}, nil, false, false},
	} {
		te.mustOp(te.m.Stop(bg, sb.ID, 0))
		g.setConversation(tc.can, tc.found)
		te.mustOp(te.m.Start(WithoutAgent(bg), sb.ID))
		tc.req.Agent = true
		x, err := te.m.Exec(bg, sb.ID, tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var want []string
		if tc.argv != nil {
			want = append(slices.Clone(base), tc.argv...)
		}
		if st := g.lastStart(t); !slices.Equal(st.Argv, want) || x.Resumed != tc.resumed || x.Conversation != tc.old || !x.Started {
			t.Errorf("%s: argv %q, want %q; exec %+v", tc.name, st.Argv, want, x)
		}
	}
	// Only a prompt can continue the conversation of a prompt.
	g.setConversation(true, false)
	g.mu.Lock()
	g.promptConversation = true
	g.mu.Unlock()
	for _, tc := range []struct {
		req                   ExecRequest
		resumed, old, prompts bool
	}{
		{ExecRequest{Resume: true}, false, false, true},
		{ExecRequest{}, false, false, false},
		{ExecRequest{Resume: true, Prompt: "x", Detach: true}, true, true, false},
	} {
		te.mustOp(te.m.Stop(bg, sb.ID, 0))
		te.mustOp(te.m.Start(WithoutAgent(bg), sb.ID))
		tc.req.Agent = true
		x, err := te.m.Exec(bg, sb.ID, tc.req)
		if err != nil {
			t.Fatal(err)
		}
		if x.Resumed != tc.resumed || x.Conversation != tc.old || x.PromptConversation != tc.prompts {
			t.Errorf("%+v: exec %+v", tc.req, x)
		}
	}
	find := g.ops(guestproto.OpAgentConversation)
	if len(find) == 0 {
		t.Fatal("no search for a conversation")
	}
	if f := find[0].Find; len(f) != 1 || !strings.HasPrefix(f[0].Glob, ".claude/projects/-") || !strings.HasSuffix(f[0].Glob, "/*.jsonl") {
		t.Errorf("find %+v", f)
	}
}

func TestAgentRunHeadless(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "x"), AgentArgs: []string{"--kept"}, Start: true})
	g := te.drv.guest(sb.ID)
	// The daemon reads the features of the guest when it connects.
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	g.setConversation(true, true)
	te.mustOp(te.m.Start(bg, sb.ID))
	for _, tc := range []struct {
		name string
		req  ExecRequest
		want []string
	}{
		{"headless", ExecRequest{Headless: true}, []string{"claude", "--dangerously-skip-permissions", "--kept"}},
		{"headless with arguments", ExecRequest{Headless: true, AgentArgs: args("-p", "hi"), Stdin: true}, []string{"claude", "--dangerously-skip-permissions", "-p", "hi"}},
		{"prompt", ExecRequest{Prompt: "fix it"}, []string{"claude", "--dangerously-skip-permissions", "-p", "fix it"}},
		{"prompt with a dash", ExecRequest{Prompt: "--help"}, []string{"claude", "--dangerously-skip-permissions", "-p", " --help"}},
		{"prompt with arguments", ExecRequest{Prompt: "fix it", AgentArgs: args("--model", "x")}, []string{"claude", "--dangerously-skip-permissions", "-p", "fix it", "--model", "x"}},
		{"prompt and resume", ExecRequest{Prompt: "go on", Resume: true}, []string{"claude", "--dangerously-skip-permissions", "--continue", "-p", "go on"}},
	} {
		tc.req.Agent, tc.req.Detach = true, true
		x, err := te.m.Exec(bg, sb.ID, tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		st := g.lastStart(t)
		if !slices.Equal(st.Argv, tc.want) || st.TTY || st.Stdin != tc.req.Stdin || st.ExecID == guestproto.AgentExecID || st.New {
			t.Errorf("%s: start %+v, want %q", tc.name, st, tc.want)
		}
		if x.TTY || !x.Started || x.Resumed != tc.req.Resume || !x.Conversation || !slices.Equal(x.Cmd, tc.want) {
			t.Errorf("%s: exec %+v", tc.name, x)
		}
	}

	// With no conversation, the prompt starts a new one.
	g.setConversation(true, false)
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.mustOp(te.m.Start(bg, sb.ID))
	x, err := te.m.Exec(bg, sb.ID, ExecRequest{Agent: true, Prompt: "go on", Resume: true, Detach: true})
	if err != nil || x.Resumed || slices.Contains(x.Cmd, "--continue") {
		t.Errorf("exec %+v, %v", x, err)
	}

	for name, req := range map[string]ExecRequest{
		"no agent":        {Cmd: []string{"ls"}, Prompt: "x"},
		"no agent resume": {Cmd: []string{"ls"}, Resume: true},
		"terminal":        {Agent: true, Prompt: "x", TTY: true},
		"blank":           {Agent: true, Prompt: " \n"},
		"long":            {Agent: true, Prompt: strings.Repeat("x", MaxAgentPrompt+1)},
		"NUL":             {Agent: true, Prompt: "secret\x00"},
		"not UTF-8":       {Agent: true, Prompt: "secret\xff"},
		"NUL argument":    {Agent: true, AgentArgs: args("a\x00")},
	} {
		_, err := te.m.Exec(bg, sb.ID, req)
		if e := wantCode(t, err, CodeInvalid); strings.Contains(e.Message, "secret") {
			t.Errorf("%s: the error has the prompt: %s", name, e.Message)
		}
	}

	shell := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "y"), Start: true})
	_, err = te.m.Exec(bg, shell.ID, ExecRequest{Agent: true, Prompt: "x"})
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "shell cannot run a prompt") || !strings.Contains(e.Hint, "sandpit exec") {
		t.Errorf("error %+v", e)
	}
}

// TestAgentRunKits checks the commands of a kit sandbox: the interactive
// launch of the kits for the session, the Entrypoint and the Cmd for a run
// with no terminal, and the session verbs for a prompt and a resume.
func TestAgentRunKits(t *testing.T) {
	te := newTestEnv(t)
	ref := writeRuntimeKitLayout(t, func(c *v1.Config) {
		sessionImage(c)
		c.User = "sbxagent"
	}, kitCap(t, "sbx@1", false),
		lifecycleCap(t, spec.Lifecycle{Interactive: []string{"--tui"}}),
		capWithConfig(t, spec.CapabilityAgentSessions, false, spec.AgentSessions{
			Prompt:   []string{"-p", spec.SessionPromptPlaceholder},
			Resume:   []string{"-p", "--resume", spec.SessionIDPlaceholder, spec.SessionPromptPlaceholder},
			Continue: []string{"-p", "--continue", spec.SessionPromptPlaceholder},
		}),
		capWithConfig(t, spec.CapabilityAgentInteractiveSessions, false, spec.AgentInteractiveSessions{Continue: []string{"--continue"}}))
	startSessionBox(te, "kitrun", ref, "--kept")
	sb, err := te.m.Get(bg, "kitrun")
	if err != nil {
		t.Fatal(err)
	}
	g := te.drv.guest(sb.ID)
	bash := []string{"/bin/bash", "-c", `exec "$@"`, "bash"}
	verb := func(v ...string) []string { return append([]string{guestproto.KitSessionCommand}, v...) }
	for _, tc := range []struct {
		name string
		req  ExecRequest
		want []string
	}{
		{"session", ExecRequest{AgentArgs: args("--once")}, append(slices.Clone(bash), "/usr/bin/agent", "--yes", "--tui", "--once")},
		{"plain session", ExecRequest{}, nil},
		{"resume", ExecRequest{Resume: true}, verb(guestproto.KitSessionInteractive, "continue")},
		{"headless", ExecRequest{Headless: true}, append(slices.Clone(bash), "/usr/bin/agent", "--yes", "--default", "--kept")},
		{"prompt", ExecRequest{Prompt: "fix it"}, verb("prompt", "fix it")},
		{"prompt and resume", ExecRequest{Prompt: "-x", Resume: true}, verb("continue", " -x")},
	} {
		g.endAgent()
		tc.req.Agent, tc.req.Detach = true, true
		if _, err := te.m.Exec(bg, sb.ID, tc.req); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if st := g.lastStart(t); !slices.Equal(st.Argv, tc.want) {
			t.Errorf("%s: argv %q, want %q", tc.name, st.Argv, tc.want)
		}
	}
	g.endAgent()
	for _, req := range []ExecRequest{{Agent: true, Prompt: "x", AgentArgs: args("--a")}, {Agent: true, Resume: true, AgentArgs: args("--a")}} {
		_, err := te.m.Exec(bg, sb.ID, req)
		wantCode(t, err, CodeInvalid)
	}

	// A new start of the daemon keeps the verbs of a sandbox that runs.
	te.reopen()
	for _, tc := range []struct {
		req  ExecRequest
		want []string
	}{
		{ExecRequest{Resume: true}, verb(guestproto.KitSessionInteractive, "continue")},
		{ExecRequest{Prompt: "fix it", Resume: true}, verb("continue", "fix it")},
	} {
		g.endAgent()
		tc.req.Agent, tc.req.Detach = true, true
		x, err := te.m.Exec(bg, sb.ID, tc.req)
		if err != nil {
			t.Fatal(err)
		}
		if st := g.lastStart(t); !slices.Equal(st.Argv, tc.want) || !x.Resumed {
			t.Errorf("after a restart of the daemon: argv %q, resumed %v, want %q", st.Argv, x.Resumed, tc.want)
		}
	}

	// A guest agent of an earlier version cannot run a verb as the agent
	// session.
	g.mu.Lock()
	features := g.features
	g.features = slices.DeleteFunc(slices.Clone(features), func(f string) bool { return f == guestproto.FeatureAgentConversation })
	g.mu.Unlock()
	te.reopen()
	g.endAgent()
	starts := len(g.ops(guestproto.OpExecStart))
	_, err = te.m.Exec(bg, sb.ID, ExecRequest{Agent: true, Resume: true, Detach: true})
	if e := wantCode(t, err, CodeUnavailable); !strings.Contains(e.Hint, "sandpit stop kitrun && sandpit start kitrun") {
		t.Errorf("hint %q", e.Hint)
	}
	if n := len(g.ops(guestproto.OpExecStart)); n != starts {
		t.Errorf("an old guest got the verb: %q", g.lastStart(t).Argv)
	}
	g.mu.Lock()
	g.features = features
	g.mu.Unlock()
	te.reopen()

	// A start with no agent session.
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	n := len(g.ops(guestproto.OpExecStart))
	te.mustOp(te.m.Start(WithoutAgent(bg), sb.ID))
	if got := len(g.ops(guestproto.OpExecStart)); got != n {
		t.Errorf("%d exec starts, want %d", got, n)
	}
}
