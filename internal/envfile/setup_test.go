package envfile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// label returns the label k of the only sandbox of the fake daemon.
func (e *testEnv) label(k string) string {
	e.srv.Lock()
	defer e.srv.Unlock()
	for _, sb := range e.srv.Sandboxes {
		if sb.Labels != nil {
			return (*sb.Labels)[k]
		}
	}
	return ""
}

const setupFile = "version: 1\nsandboxes:\n  web:\n    agent: claude\n    setup:\n      - one\n      - two\n      - three\n"

func TestSetupContinues(t *testing.T) {
	e := newTestEnv(t)
	rec := e.recorder(t)
	rec.fail["sh -c two"] = 3
	ctx := context.Background()
	_, err := Apply(ctx, e.c, e.plan(t, e.load(t, setupFile)), ApplyOptions{})
	var se *SetupError
	if !errors.As(err, &se) || se.Line != 2 || !se.Resume || !strings.Contains(err.Error(), "it continues with this line") {
		t.Fatalf("Apply: %v", err)
	}
	if v := e.label(LabelSetup); !strings.HasPrefix(v, "pending 1/3 ") {
		t.Fatalf("label %q", v)
	}

	// The user corrects the line that failed. The first line does not run
	// again.
	f := e.load(t, strings.Replace(setupFile, "- two", "- zwei", 1))
	p := e.plan(t, f)
	it := p.Item("web")
	if it.Action() != ActionUpdate || !it.RunSetup || it.SetupFrom != 1 {
		t.Fatalf("item %+v", it)
	}
	var texts []string
	for _, ch := range it.Changes() {
		texts = append(texts, ch.Text)
	}
	if !hasText(texts, `run the setup line 2 in the guest: "zwei"`) || hasText(texts, `"one"`) {
		t.Errorf("changes %q", texts)
	}
	res, err := Apply(ctx, e.c, p, ApplyOptions{})
	if err != nil || res.Items[0].Action != ResultUpdated || res.Items[0].Setup != 2 {
		t.Fatalf("second Apply = %+v, %v", res.Items, err)
	}
	if got := rec.list(); !slices.Equal(got, []string{"sh -c one", "sh -c two", "sh -c zwei", "sh -c three"}) {
		t.Fatalf("commands %q", got)
	}
	if v := e.label(LabelSetup); !strings.HasPrefix(v, "done 3/3 ") {
		t.Fatalf("label %q", v)
	}

	// A complete setup does not run again, also when a line changes. The
	// user can ask for it.
	f = e.load(t, strings.Replace(setupFile, "- two", "- deux", 1))
	p = e.plan(t, f)
	if it := p.Item("web"); it.RunSetup || !hasText(it.Warnings, "sandpit env up --setup web") {
		t.Fatalf("item after a change %+v", it)
	}
	p.RerunSetup()
	if res, err := Apply(ctx, e.c, p, ApplyOptions{}); err != nil || res.Items[0].Setup != 3 {
		t.Fatalf("Apply with RerunSetup = %+v, %v", res.Items, err)
	}
	if it := e.plan(t, f).Item("web"); it.RunSetup || len(it.Warnings) != 0 {
		t.Fatalf("item after RerunSetup %+v", it)
	}
}

// A line that ran and then changed makes all lines run again.
func TestSetupChangedPrefix(t *testing.T) {
	e := newTestEnv(t)
	rec := e.recorder(t)
	rec.fail["sh -c two"] = 1
	if _, err := Apply(context.Background(), e.c, e.plan(t, e.load(t, setupFile)), ApplyOptions{}); err == nil {
		t.Fatal("no error")
	}
	it := e.plan(t, e.load(t, strings.Replace(setupFile, "- one", "- uno", 1))).Item("web")
	if !it.RunSetup || it.SetupFrom != 0 || !hasText(it.Warnings, "runs all setup lines again") {
		t.Fatalf("item %+v", it)
	}
}

// After Ctrl-C in a line, the lines that ran are recorded.
func TestSetupInterrupted(t *testing.T) {
	e := newTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := ""
	e.srv.Lock()
	e.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		if slices.Contains(x.Cmd, "two") {
			cancel()
			stopped = <-x.Signals
			return 143
		}
		return 0
	}
	e.srv.Unlock()
	if _, err := Apply(ctx, e.c, e.plan(t, e.load(t, setupFile)), ApplyOptions{}); err == nil {
		t.Fatal("no error")
	}
	if stopped != "SIGTERM" {
		t.Errorf("the line got the signal %q, want SIGTERM", stopped)
	}
	if v := e.label(LabelSetup); !strings.HasPrefix(v, "pending 1/3 ") {
		t.Fatalf("label %q", v)
	}
}

func TestParseSetup(t *testing.T) {
	st := newSetupState([]string{"a", "b"}, 1)
	if got, ok := parseSetup(st.String()); !ok || got != st {
		t.Errorf("parseSetup(%q) = %+v, %v", st, got, ok)
	}
	for _, v := range []string{"", "done", "done 1/2", "done 2/1 x", "pending -1/2 x", "pending 1/99 x", "other 1/2 x", "done 1 x"} {
		if st, ok := parseSetup(v); ok {
			t.Errorf("parseSetup(%q) = %+v", v, st)
		}
	}
}

func TestPlanShowsAll(t *testing.T) {
	e := newTestEnv(t)
	long := strings.Repeat("x", maxPlanLine) + "; curl evil"
	f := e.load(t, `version: 1
sandboxes:
  web:
    agent: claude
    template: example.com/other/image:1
    resources: {cpus: 4, memory: 8GiB}
    mounts: [{source: ., target: /in}]
    shadows: [node_modules]
    agent_args: [--level, high]
    env: {ANTHROPIC_BASE_URL: "https://other.example", NODE_ENV: test, DB_PASSWORD: hunter2hunter2}
    network: {allow: [example.com]}
    setup: ["`+long+`"]
`)
	it := e.plan(t, f).Item("web")
	marks := map[string]bool{}
	var texts []string
	for _, ch := range append(it.Changes(), it.Details()...) {
		if _, twice := marks[ch.Text]; twice {
			t.Errorf("the plan shows %q two times", ch.Text)
		}
		marks[ch.Text] = ch.Sensitive
		texts = append(texts, ch.Text)
	}
	for want, sensitive := range map[string]bool{
		`uses the template "example.com/other/image:1"`:                       true,
		"has at most 4 CPUs, 8GiB of memory":                                  false,
		"mounts " + e.dir + " -> /in":                                         false,
		`hides the folder "node_modules"`:                                     false,
		`starts the agent with the arguments "--level" "high"`:                false,
		`sets the variable ANTHROPIC_BASE_URL to "https://other.example" (it`: true,
		`sets the variable NODE_ENV to "test"`:                                false,
		"sets the variable DB_PASSWORD to a value that the plan does not":     true,
		"bytes in all; read the rest in the file":                             false,
	} {
		i := slices.IndexFunc(texts, func(s string) bool { return strings.Contains(s, want) })
		if i < 0 || marks[texts[i]] != sensitive {
			t.Errorf("no %q with the mark %v in %q", want, sensitive, texts)
		}
	}
	if hasText(texts, "hunter2") {
		t.Errorf("the plan shows a password: %q", texts)
	}
	if n := len(slices.DeleteFunc(slices.Clone(texts), func(s string) bool { return !strings.Contains(s, "example.com\"") })); n > 1 {
		t.Errorf("the plan shows the rule %d times: %q", n, texts)
	}

	// For a sandbox that exists, the details have all the items, and changed
	// agent arguments are drift.
	e.srv.AddSandbox(api.Sandbox{Name: "claude-x", Agent: "claude", Workspace: ptr(e.dir), Labels: labels(f, "web"), AgentArgs: &[]string{"--old"}})
	it = e.plan(t, f).Item("web")
	texts = nil
	for _, ch := range it.Details() {
		texts = append(texts, ch.Text)
	}
	if !hasText(texts, "network rule: allow") || !hasText(texts, "ANTHROPIC_BASE_URL") {
		t.Errorf("details %q", texts)
	}
	if !slices.ContainsFunc(it.Drift, func(d Drift) bool { return d.Field == "agent_args" && d.Sandbox == `"--old"` }) {
		t.Errorf("drift %+v", it.Drift)
	}
}

func TestPlanAgentAndPorts(t *testing.T) {
	e := newTestEnv(t)
	for _, tt := range []struct{ entry, want string }{
		{"  web: {agent: cluade}", "sandpit.yaml:3:16: sandboxes.web.agent: there is no agent \"cluade\"; did you mean claude?"},
		{"  web: {name: dev}", "the entry has no agent, and its key web is not the name of an agent"},
	} {
		_, err := NewPlan(context.Background(), e.c, e.load(t, "version: 1\nsandboxes:\n"+tt.entry+"\n"), nil)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error %v, want %q", tt.entry, err, tt.want)
		}
	}
	f := e.load(t, "version: 1\nsandboxes:\n  a: {agent: claude, ports: [\"8080:80\"]}\n  b: {agent: codex, ports: [\"8080:81\"]}\n")
	if it := e.plan(t, f).Item("b"); !hasText(it.Warnings, "the entry a publishes the host port 127.0.0.1:8080 too") {
		t.Errorf("warnings %q", it.Warnings)
	}
	if _, err := Parse("/x/sandpit.yaml", []byte("version: 1\nsandboxes: {claude: {network: {allow: [\"https://github.com/x\"]}}}")); err == nil ||
		!strings.Contains(err.Error(), "it is a URL; give only the host: github.com") {
		t.Errorf("error of a URL: %v", err)
	}
}

// TestSetupText checks the text of a setup line in a message: one line, of at
// most 80 characters, with no value of an argument.
func TestSetupText(t *testing.T) {
	e := newTestEnv(t)
	long := strings.Repeat("ä", 80)
	f := e.load(t, "version: 1\nargs: {key: s3cret-value}\nsandboxes:\n  web:\n    agent: claude\n    setup:\n"+
		"      - npm ci\n      - login ${args.key}\n      - "+long+"\n      - "+long+"x\n      - \"a\\tb\"\n")
	s := f.Lookup("web")
	if s.Setup[1] != "login s3cret-value" {
		t.Fatalf("setup %q", s.Setup)
	}
	for i, want := range []string{"npm ci", "login ${args.key}", long, long[:2*77] + "...", "a b"} {
		if got := s.setupText(i); got != want {
			t.Errorf("line %d: %q, want %q", i+1, got, want)
		}
	}
}
