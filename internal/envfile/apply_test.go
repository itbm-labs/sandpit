package envfile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// fakePrompter answers the questions of Apply and Down.
type fakePrompter struct {
	mu        sync.Mutex
	yes       bool
	value     string
	questions []string
	prompts   []string
}

func (p *fakePrompter) Confirm(_ context.Context, q string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.questions = append(p.questions, q)
	return p.yes, nil
}

func (p *fakePrompter) Secret(_ context.Context, prompt string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prompts = append(p.prompts, prompt)
	return p.value, nil
}

// fakeOutput records the output of Apply and Down.
type fakeOutput struct {
	mu     sync.Mutex
	lines  []string
	stdout bytes.Buffer
}

func (o *fakeOutput) Progress(key, msg string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.lines = append(o.lines, key+": "+msg)
}

func (o *fakeOutput) Warn(key, msg string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.lines = append(o.lines, key+": warning: "+msg)
}

func (o *fakeOutput) SetupOutput(string) (io.Writer, io.Writer) { return &o.stdout, io.Discard }

func (o *fakeOutput) text() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return strings.Join(o.lines, "\n")
}

// execRecorder records the commands that run in the fake daemon.
type execRecorder struct {
	mu   sync.Mutex
	cmds []string
	// fail is the exit code of the command with this text.
	fail map[string]int
}

func (r *execRecorder) run(x *clienttest.ExecIO) int {
	cmd := strings.Join(x.Cmd, " ")
	r.mu.Lock()
	r.cmds = append(r.cmds, cmd)
	code := r.fail[cmd]
	r.mu.Unlock()
	_, _ = io.WriteString(x.Stdout, "ran "+cmd+"\n")
	return code
}

func (r *execRecorder) list() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.cmds)
}

const secretValue = "sk-test-0123456789abcdef"

const applyFile = `version: 1
sandboxes:
  web:
    agent: claude
    name: web-dev
    ports: ["8080:3000"]
    network:
      allow: [registry.npmjs.org]
    secrets:
      custom:
        stripe-key: {host: api.stripe.com}
    setup:
      - npm ci
      - make build
`

func (e *testEnv) recorder(t *testing.T) *execRecorder {
	t.Helper()
	r := &execRecorder{fail: map[string]int{}}
	e.srv.Lock()
	e.srv.ExecFunc = r.run
	e.srv.Unlock()
	return r
}

// TestApplyRunningAgent checks that a second Apply neither starts an agent
// that runs, nor tells that it does.
func TestApplyRunningAgent(t *testing.T) {
	for _, tt := range []struct {
		running bool
		want    string
	}{{true, ""}, {false, "web: Starting the agent"}} {
		e := newTestEnv(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude}\n")
		e.srv.AddSandbox(api.Sandbox{Name: "claude-x", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct,
			State: api.SandboxStateRunning, Labels: labels(f, "web"), AgentSession: &api.AgentSession{Running: tt.running}})
		out := &fakeOutput{}
		res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Prompter: &fakePrompter{}, Output: out})
		if err != nil || res.Items[0].Action != ResultUnchanged {
			t.Fatalf("running %v: Apply = %+v, %v", tt.running, res, err)
		}
		if got := out.text(); got != tt.want {
			t.Errorf("running %v: output %q, want %q", tt.running, got, tt.want)
		}
	}
}

func TestApplyGroups(t *testing.T) {
	const file = "version: 1\nsandboxes:\n  web:\n    agent: claude\n    name: web-dev\n    network: {groups: [playwright]}\n"
	e := newTestEnv(t)
	f := e.load(t, file)
	out := &fakeOutput{}
	apply := func() error {
		_, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Prompter: &fakePrompter{}, Output: out})
		return err
	}
	// An older daemon has no groups: the error tells what to do.
	e.srv.Lock()
	e.srv.NoGroups = true
	e.srv.Unlock()
	if err := apply(); err == nil || !strings.Contains(err.Error(), "older than this CLI") || !strings.Contains(err.Error(), "playwright") {
		t.Errorf("error %v", err)
	}
	e.srv.Lock()
	e.srv.NoGroups = false
	e.srv.Unlock()
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	e.srv.Lock()
	defer e.srv.Unlock()
	if len(e.srv.Rules) != 1 || e.srv.Rules[0].Kind != api.Group || e.srv.Rules[0].Source != api.PolicyRuleSourceEnv {
		t.Errorf("rules %+v", e.srv.Rules)
	}
}

func TestApplyTwice(t *testing.T) {
	e := newTestEnv(t)
	rec := e.recorder(t)
	f := e.load(t, applyFile)
	pr := &fakePrompter{value: secretValue}
	out := &fakeOutput{}
	var before []api.SandboxCreate
	opts := ApplyOptions{Prompter: pr, Output: out, beforeCreate: func(_ context.Context, req api.SandboxCreate) error {
		before = append(before, req)
		return nil
	}}

	res, err := Apply(context.Background(), e.c, e.plan(t, f), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("result %+v", res)
	}
	ri := res.Items[0]
	if ri.Key != "web" || ri.Name != "web-dev" || ri.Action != ResultCreated || ri.Setup != 2 || ri.State != string(api.SandboxStateRunning) || ri.Error != "" {
		t.Fatalf("result item %+v", ri)
	}
	if len(before) != 1 || str(before[0].Name) != "web-dev" {
		t.Fatalf("beforeCreate calls %+v", before)
	}
	if got := rec.list(); !slices.Equal(got, []string{"sh -c npm ci", "sh -c make build"}) {
		t.Fatalf("commands %q", got)
	}
	if !strings.Contains(out.stdout.String(), "ran sh -c make build") {
		t.Fatalf("setup output %q", out.stdout.String())
	}

	// The create request: stopped, with the labels.
	creates := e.srv.RequestsTo("POST", "/v1/sandboxes")
	if len(creates) != 1 {
		t.Fatalf("%d creates", len(creates))
	}
	var req api.SandboxCreate
	if err := json.Unmarshal(creates[0].Body, &req); err != nil {
		t.Fatal(err)
	}
	if req.Start == nil || *req.Start || (*req.Labels)[LabelFile] != f.Path || (*req.Labels)[LabelKey] != "web" {
		t.Fatalf("create request %s", creates[0].Body)
	}

	e.srv.Lock()
	var sb *api.Sandbox
	for _, s := range e.srv.Sandboxes {
		sb = s
	}
	nsb := len(e.srv.Sandboxes)
	rules := slices.Clone(e.srv.Rules)
	value := e.srv.SecretValues["web-dev/stripe-key"]
	_, agent := e.srv.Execs[sb.Id+".agent"]
	e.srv.Unlock()
	if nsb != 1 || sb.Ports == nil || len(*sb.Ports) != 1 || (*sb.Ports)[0].HostPort != 8080 {
		t.Fatalf("sandbox %+v", sb)
	}
	if len(rules) != 1 || rules[0].Source != api.PolicyRuleSourceEnv || str(rules[0].Sandbox) != "web-dev" || rules[0].Hosts[0] != "registry.npmjs.org" {
		t.Fatalf("rules %+v", rules)
	}
	if value != secretValue || len(pr.prompts) != 1 || !strings.Contains(pr.prompts[0], "stripe-key") {
		t.Fatalf("secret %q, prompts %q", value, pr.prompts)
	}
	if !agent {
		t.Fatal("the agent did not start")
	}

	// The second Apply finds the sandbox by its labels and changes
	// nothing.
	p2 := e.plan(t, f)
	if it := p2.Item("web"); it.FoundBy != FoundByLabels || it.Action() != ActionNone {
		t.Fatalf("second plan: %+v, action %s", it, it.Action())
	}
	res, err = Apply(context.Background(), e.c, p2, opts)
	if err != nil {
		t.Fatal(err)
	}
	if ri := res.Items[0]; ri.Action != ResultUnchanged || ri.Setup != 0 {
		t.Fatalf("second result %+v", ri)
	}
	if got := rec.list(); len(got) != 2 {
		t.Fatalf("setup ran again: %q", got)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes")); n != 1 || len(before) != 1 {
		t.Fatalf("%d creates", n)
	}
	if len(e.srv.RequestsTo("POST", "/v1/policy/rules")) != 1 || len(e.srv.RequestsTo("POST", "/v1/sandboxes/web-dev/ports")) != 1 {
		t.Fatal("the second Apply changed rules or ports")
	}
	if len(pr.prompts) != 1 {
		t.Fatalf("prompts %q", pr.prompts)
	}

	// No output and no result has the secret value.
	all := out.text()
	for _, ri := range res.Items {
		all += ri.Error + strings.Join(ri.Warnings, "")
	}
	if strings.Contains(all, secretValue) || strings.Contains(strings.Join(pr.prompts, ""), secretValue) {
		t.Fatal("the secret value is in the output")
	}
}

func TestApplyStopped(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    network: {allow: [a.example]}\n    ports: [\"8080:3000\"]\n    setup: [\"true\"]\n")
	e.srv.AddSandbox(api.Sandbox{Name: "claude-x", Agent: "claude", Workspace: ptr(e.dir), State: api.SandboxStateStopped, Labels: labels(f, "web"),
		Ports: &[]api.Port{{HostIp: ptr("127.0.0.1"), HostPort: 8080, GuestPort: 4000, Protocol: ptr(api.PortProtocolTcp)}}})
	e.srv.Lock()
	e.srv.Rules = []api.PolicyRule{envRule("claude-x", api.RuleDecisionAllow, "old.example")}
	e.srv.Unlock()
	res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ri := res.Items[0]; ri.Action != ResultUpdated || ri.State != string(api.SandboxStateRunning) || ri.Setup != 0 {
		t.Fatalf("result %+v", ri)
	}
	e.srv.Lock()
	rules := slices.Clone(e.srv.Rules)
	sb := *e.srv.Sandboxes[func() string {
		for id := range e.srv.Sandboxes {
			return id
		}
		return ""
	}()]
	e.srv.Unlock()
	if len(rules) != 1 || rules[0].Hosts[0] != "a.example" {
		t.Fatalf("rules %+v", rules)
	}
	if sb.Ports == nil || len(*sb.Ports) != 1 || (*sb.Ports)[0].GuestPort != 3000 {
		t.Fatalf("ports %+v", sb.Ports)
	}

	// A stopped sandbox with no other change only starts.
	e.srv.Lock()
	for _, s := range e.srv.Sandboxes {
		s.State = api.SandboxStateStopped
	}
	e.srv.Unlock()
	res, err = Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{})
	if err != nil || res.Items[0].Action != ResultStarted {
		t.Fatalf("Apply = %+v, %v", res, err)
	}
}

// TestApplyFreePort checks that env up tells the host port that the daemon
// selected, and that the next env up keeps it.
func TestApplyFreePort(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	out := &fakeOutput{}
	f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, ports: [3000]}\n")
	if _, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Output: out}); err != nil {
		t.Fatal(err)
	}
	if want := "Published 127.0.0.1:3000 -> 3000/tcp"; !strings.Contains(out.text(), want) {
		t.Fatalf("output %q has no %q", out.text(), want)
	}
	if it := e.plan(t, f).Item("web"); it.Action() != ActionNone {
		t.Fatalf("second plan: %+v, action %s", it, it.Action())
	}
}

// TestApplyChangedPort checks that Apply removes a port that an earlier Apply
// published and that the file no longer has, and that it keeps the ports of the
// user.
func TestApplyChangedPort(t *testing.T) {
	ctx := context.Background()
	const file = "version: 1\nsandboxes:\n  web: {agent: claude, name: web, ports: [%s]}\n"
	setup := func(t *testing.T) (e *testEnv, up func(ports string) []string, user func(host, guest int)) {
		e = newTestEnv(t)
		e.recorder(t)
		up = func(ports string) []string {
			t.Helper()
			res, err := Apply(ctx, e.c, e.plan(t, e.load(t, fmt.Sprintf(file, ports))), ApplyOptions{})
			if err != nil {
				t.Fatal(err)
			}
			return res.Items[0].Warnings
		}
		user = func(host, guest int) {
			t.Helper()
			if _, err := e.c.PublishPort(ctx, "web", api.Port{HostPort: host, GuestPort: guest}); err != nil {
				t.Fatal(err)
			}
		}
		return e, up, user
	}
	check := func(t *testing.T, e *testEnv, want ...int) {
		t.Helper()
		list, err := e.c.ListPorts(ctx, "web")
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, p := range list {
			got = append(got, p.HostPort)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("host ports %v, want %v", got, want)
		}
	}
	t.Run("changed", func(t *testing.T) {
		e, up, user := setup(t)
		up(`"18080:3000", "18081:3001"`)
		user(19000, 3000)
		if w := up(`"18090:3000", "18081:3001"`); len(w) != 0 {
			t.Errorf("warnings %q", w)
		}
		check(t, e, 18081, 18090, 19000)
		up("")
		check(t, e, 19000)
	})
	t.Run("in the plan", func(t *testing.T) {
		e, up, _ := setup(t)
		up(`"18080:3000"`)
		it := e.plan(t, e.load(t, fmt.Sprintf(file, `"18090:3000"`))).Item("web")
		if !hasText(changeTexts(it), "remove the published port 127.0.0.1:18080 -> 3000/tcp") {
			t.Errorf("plan %q", changeTexts(it))
		}
	})
	t.Run("free host port", func(t *testing.T) {
		e, up, _ := setup(t)
		up(`"18080:3000"`)
		up("3000")
		check(t, e, 18080)
		up(`"18090:3000"`)
		check(t, e, 18090)
	})
	t.Run("a port of the user that the file has too", func(t *testing.T) {
		e, up, user := setup(t)
		up("")
		user(18080, 3000)
		up(`"18080:3000"`)
		up(`"18090:3000"`)
		check(t, e, 18080, 18090)
	})
	t.Run("the user published the port again", func(t *testing.T) {
		e, up, user := setup(t)
		up(`"18080:3000"`)
		if err := e.c.UnpublishPort(ctx, "web", 18080); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond) // for a clock with coarse steps
		user(18080, 3000)
		up(`"18090:3000"`)
		check(t, e, 18080, 18090)
	})
	t.Run("no record", func(t *testing.T) {
		e, up, user := setup(t)
		up(`"18080:3000"`)
		e.srv.Lock()
		for _, sb := range e.srv.Sandboxes {
			delete(*sb.Labels, LabelPorts)
		}
		e.srv.Unlock()
		user(19000, 4000)
		want := "the published port 127.0.0.1:18080 -> 3000/tcp stays, and the file does not have it. To remove it, run: sandpit port rm web 127.0.0.1:18080"
		if w := up(`"18090:3000"`); !slices.Equal(w, []string{want}) {
			t.Errorf("warnings %q", w)
		}
		check(t, e, 18080, 18090, 19000)
		// The port that this Apply published has a record.
		up(`"18091:3000"`)
		check(t, e, 18080, 18091, 19000)
	})
	t.Run("a new port before the change of an old one", func(t *testing.T) {
		e, up, _ := setup(t)
		up(`"18080:3000"`)
		e.srv.Lock()
		for _, sb := range e.srv.Sandboxes {
			delete(*sb.Labels, LabelPorts)
		}
		e.srv.Unlock()
		if w := up(`"18080:3000", "18081:3001"`); len(w) != 0 {
			t.Errorf("warnings %q", w)
		}
		want := "the published port 127.0.0.1:18080 -> 3000/tcp stays, and the file does not have it. To remove it, run: sandpit port rm web 127.0.0.1:18080"
		if w := up(`"18090:3000", "18091:3001"`); !slices.Equal(w, []string{want}) {
			t.Errorf("warnings %q", w)
		}
		check(t, e, 18080, 18090, 18091)
		// With no old port, the record is complete.
		if err := e.c.UnpublishPort(ctx, "web", 18080); err != nil {
			t.Fatal(err)
		}
		up(`"18090:3000", "18092:3001"`)
		if _, err := e.c.PublishPort(ctx, "web", api.Port{HostPort: 19000, GuestPort: 3000}); err != nil {
			t.Fatal(err)
		}
		if w := up(`"18093:3000", "18092:3001"`); len(w) != 0 {
			t.Errorf("warnings %q", w)
		}
		check(t, e, 18092, 18093, 19000)
	})
	t.Run("a publish that fails", func(t *testing.T) {
		e, up, _ := setup(t)
		up("")
		other := e.srv.AddSandbox(api.Sandbox{Name: "other", Agent: "claude"})
		if _, err := e.c.PublishPort(ctx, other.Name, api.Port{HostPort: 18081, GuestPort: 3001}); err != nil {
			t.Fatal(err)
		}
		if _, err := Apply(ctx, e.c, e.plan(t, e.load(t, fmt.Sprintf(file, `"18080:3000", "18081:3001"`))), ApplyOptions{}); err == nil {
			t.Fatal("no error for a host port that is in use")
		}
		check(t, e, 18080)
		up(`"18090:3000"`)
		check(t, e, 18090)
	})
}

// TestApplyFailedPort checks that a second Apply tries a failed port again,
// and that a port that stays failed is a warning and stops nothing.
func TestApplyFailedPort(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, ports: [\"8080:3000\"]}\n")
	e.recorder(t)
	e.srv.AddSandbox(api.Sandbox{Name: "claude-x", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct,
		State: api.SandboxStateRunning, Labels: labels(f, "web"),
		Ports: &[]api.Port{{HostIp: ptr("127.0.0.1"), HostPort: 8080, GuestPort: 3000, Protocol: ptr(api.PortProtocolTcp), State: ptr(api.PortStateFailed)}}})
	e.srv.Lock()
	e.srv.FailPublish = &api.Error{Code: "conflict", Message: "the host address 127.0.0.1:8080 is in use", Hint: ptr("Stop the other program.")}
	e.srv.Unlock()
	out := &fakeOutput{}
	res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Prompter: &fakePrompter{}, Output: out})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(out.text(), "web: Starting the agent") {
		t.Errorf("Apply did not continue after the port: %s", out.text())
	}
	want := "sandbox claude-x cannot open the published port 127.0.0.1:8080 -> 3000/tcp: the host address 127.0.0.1:8080 is in use (Stop the other program.)"
	if ri := res.Items[0]; ri.Action != ResultUnchanged || !slices.Contains(ri.Warnings, want) {
		t.Fatalf("result %+v", ri)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes/claude-x/ports")); n != 1 {
		t.Fatalf("%d publish requests, want 1", n)
	}
}

func TestApplyNeedInput(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	f := e.load(t, applyFile)
	res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{})
	if !errors.Is(err, ErrNeedInput) || !strings.Contains(err.Error(), "web: ") || !strings.Contains(err.Error(), "stripe-key") {
		t.Fatalf("Apply: %v", err)
	}
	if ri := res.Items[0]; ri.Action != ResultFailed || ri.Error == "" {
		t.Fatalf("result %+v", ri)
	}
	// Apply asks before the create, so no sandbox stays.
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Fatalf("%d creates", n)
	}
	// A short value is refused before it goes to the daemon.
	e2 := newTestEnv(t)
	e2.recorder(t)
	f2 := e2.load(t, applyFile)
	_, err = Apply(context.Background(), e2.c, e2.plan(t, f2), ApplyOptions{Prompter: &fakePrompter{value: "short"}})
	if err == nil || !strings.Contains(err.Error(), "at least 8 bytes") || strings.Contains(err.Error(), "short") {
		t.Fatalf("short value: %v", err)
	}
}

func TestApplyUndo(t *testing.T) {
	e := newTestEnv(t)
	rec := e.recorder(t)
	f := e.load(t, applyFile)
	e.srv.Lock()
	e.srv.FailPublish = &api.Error{Code: "conflict", Message: "the host port 8080 is in use"}
	e.srv.Unlock()
	pr := &fakePrompter{value: secretValue}
	res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Prompter: pr})
	if err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatalf("Apply: %v", err)
	}
	if ri := res.Items[0]; ri.Action != ResultFailed || ri.Sandbox != nil {
		t.Fatalf("result %+v", ri)
	}
	// The new sandbox is gone, so the next Apply creates it again and
	// runs the setup.
	e.srv.Lock()
	n := len(e.srv.Sandboxes)
	e.srv.FailPublish = nil
	e.srv.Unlock()
	if n != 0 {
		t.Fatalf("%d sandboxes stay", n)
	}
	res, err = Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Prompter: pr})
	if err != nil || res.Items[0].Action != ResultCreated || res.Items[0].Setup != 2 {
		t.Fatalf("second Apply = %+v, %v", res.Items, err)
	}
	if got := rec.list(); len(got) != 2 {
		t.Fatalf("commands %q", got)
	}
}

// hookTransport sends the requests to the socket of the fake daemon, and
// calls after when a request got an answer.
type hookTransport struct {
	rt    http.RoundTripper
	after func(*http.Request)
}

func (h *hookTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := h.rt.RoundTrip(r)
	if err == nil {
		h.after(r)
	}
	return resp, err
}

// TestApplyCreateInterrupted checks that Ctrl-C during the wait for a
// create cancels the create, so that the daemon removes the new sandbox. A
// daemon that cannot cancel it completes the create first, and Apply then
// removes the sandbox. So the next Apply creates it again and runs the
// setup.
func TestApplyCreateInterrupted(t *testing.T) {
	t.Run("cancel", func(t *testing.T) { testApplyCreateInterrupted(t, false) })
	t.Run("old daemon", func(t *testing.T) { testApplyCreateInterrupted(t, true) })
}

func testApplyCreateInterrupted(t *testing.T, oldDaemon bool) {
	e := newTestEnv(t)
	rec := e.recorder(t)
	e.srv.Lock()
	e.srv.OpPolls = 3
	e.srv.NoCreateCancel = oldDaemon
	e.srv.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// The user presses Ctrl-C when the daemon accepted the create.
	rt := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", e.srv.Socket)
	}}
	defer rt.CloseIdleConnections()
	hc := &http.Client{Transport: &hookTransport{rt: rt, after: func(r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes" {
			cancel()
		}
	}}}
	c, err := client.New(e.srv.Host(), client.WithHTTPClient(hc), client.WithPollInterval(time.Millisecond, 10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    setup: [\"npm ci\"]\n")
	out := &fakeOutput{}
	res, err := Apply(ctx, c, e.plan(t, f), ApplyOptions{Output: out})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Apply: %v", err)
	}
	if len(res.Items) != 1 || res.Items[0].Action != ResultFailed || len(res.Items[0].Warnings) != 0 {
		t.Fatalf("result %+v", res.Items)
	}
	e.srv.Lock()
	n := len(e.srv.Sandboxes)
	e.srv.OpPolls = 1
	e.srv.Unlock()
	if n != 0 {
		t.Fatalf("%d sandboxes stay; output %q", n, out.text())
	}
	if text := out.text(); !strings.Contains(text, "Waiting for the end of the create") || strings.Contains(text, "Removing the new sandbox") != oldDaemon {
		t.Fatalf("output %q", text)
	}
	res, err = Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{})
	if err != nil || res.Items[0].Action != ResultCreated || res.Items[0].Setup != 1 {
		t.Fatalf("second Apply = %+v, %v", res.Items, err)
	}
	if got := rec.list(); len(got) != 1 {
		t.Fatalf("commands %q", got)
	}
}

// Apply shows each new progress text of the create and the start: a create
// can download a template for minutes.
func TestApplyProgress(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	e.srv.Lock()
	e.srv.OpPolls = 3
	e.srv.Unlock()
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n")
	out := &fakeOutput{}
	if _, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Output: out}); err != nil {
		t.Fatal(err)
	}
	text := out.text()
	if want := "web: Creating the sandbox\nweb: step 1\nweb: step 2\nweb: step 3\nweb: Starting sandbox "; !strings.Contains(text, want) {
		t.Errorf("output %q, want %q", text, want)
	}
	if n := strings.Count(text, "web: step 2\n"); n != 2 {
		t.Errorf("%d lines of step 2, want one for the create and one for the start: %q", n, text)
	}
}

// CreateError changes the error of a create.
func TestApplyCreateError(t *testing.T) {
	e := newTestEnv(t)
	e.srv.Lock()
	e.srv.RefuseCreate = &api.Error{Code: "not_found", Message: "no template"}
	e.srv.Unlock()
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n")
	res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{CreateError: func(_ context.Context, err error) error {
		if !client.IsNotFound(err) {
			t.Errorf("error %v", err)
		}
		return errors.New("start the daemon again")
	}})
	if err == nil || err.Error() != "web: start the daemon again" || res.Items[0].Error != "start the daemon again" {
		t.Errorf("Apply = %+v, %v", res, err)
	}
}

func TestApplyRequiredSecret(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    secrets: {require: [github]}\n  api:\n    agent: codex\n    mode: mountless\n")
	e.recorder(t)
	res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{})
	if err == nil || !strings.Contains(err.Error(), "web: the required secrets github do not exist; set each one with: sandpit secret set github") {
		t.Fatalf("Apply: %v", err)
	}
	// Apply continues with the next entry.
	if len(res.Items) != 2 || res.Items[0].Action != ResultFailed || res.Items[1].Action != ResultCreated {
		t.Fatalf("result %+v", res.Items)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes")); n != 1 {
		t.Fatalf("%d creates, want 1", n)
	}
}

func TestApplySetupFails(t *testing.T) {
	e := newTestEnv(t)
	rec := e.recorder(t)
	rec.fail["sh -c make build"] = 3
	f := e.load(t, applyFile)
	res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Prompter: &fakePrompter{value: secretValue}})
	if err == nil || !strings.Contains(err.Error(), "setup line 2 exited with code 3") || strings.Contains(err.Error(), "make build") {
		t.Fatalf("Apply: %v", err)
	}
	if ri := res.Items[0]; ri.Action != ResultCreated || ri.Setup != 1 || ri.Error == "" {
		t.Fatalf("result %+v", ri)
	}
	// The sandbox stays. With a daemon that cannot keep the state of the
	// setup, the setup does not run again.
	e.srv.Lock()
	for _, sb := range e.srv.Sandboxes {
		delete(*sb.Labels, LabelSetup)
	}
	e.srv.Unlock()
	res, err = Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Prompter: &fakePrompter{value: secretValue}})
	if err != nil || res.Items[0].Action != ResultUnchanged {
		t.Fatalf("second Apply = %+v, %v", res.Items, err)
	}
	if got := rec.list(); len(got) != 2 {
		t.Fatalf("commands %q", got)
	}
}

func TestApplyDrift(t *testing.T) {
	setup := func(t *testing.T) (*testEnv, *File) {
		e := newTestEnv(t)
		e.recorder(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    template: ghcr.io/itbm-labs/sandpit/claude:2\n    setup: [\"echo hi\"]\n")
		e.srv.AddSandbox(api.Sandbox{Name: "claude-x", Agent: "claude", Workspace: ptr(e.dir), Labels: labels(f, "web"),
			Template: api.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/claude:1"}})
		return e, f
	}
	t.Run("warn", func(t *testing.T) {
		e, f := setup(t)
		res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if ri := res.Items[0]; ri.Action != ResultUnchanged || !hasText(ri.Warnings, "drift: template") {
			t.Fatalf("result %+v", ri)
		}
	})
	t.Run("recreate needs an answer", func(t *testing.T) {
		e, f := setup(t)
		_, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Recreate: true})
		if !errors.Is(err, ErrNeedInput) {
			t.Fatalf("Apply: %v", err)
		}
	})
	t.Run("recreate declined", func(t *testing.T) {
		e, f := setup(t)
		pr := &fakePrompter{}
		res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Recreate: true, Prompter: pr})
		if err != nil || len(pr.questions) != 1 || !hasText(res.Items[0].Warnings, "drift") {
			t.Fatalf("Apply = %+v, %v; questions %q", res, err, pr.questions)
		}
		if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
			t.Fatalf("%d creates", n)
		}
	})
	t.Run("recreate", func(t *testing.T) {
		e, f := setup(t)
		res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Recreate: true, Yes: true})
		if err != nil {
			t.Fatal(err)
		}
		if ri := res.Items[0]; ri.Action != ResultRecreated || ri.Setup != 1 {
			t.Fatalf("result %+v", ri)
		}
		e.srv.Lock()
		defer e.srv.Unlock()
		if len(e.srv.Sandboxes) != 1 {
			t.Fatalf("%d sandboxes", len(e.srv.Sandboxes))
		}
		for _, sb := range e.srv.Sandboxes {
			if sb.Template.Ref != "ghcr.io/itbm-labs/sandpit/claude:2" {
				t.Fatalf("template %s", sb.Template.Ref)
			}
		}
	})
}

func TestApplyRecreateSecrets(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    name: dev\n    template: t:2\n    secrets: {custom: {tok: {host: a.example}}}\n")
	e.srv.AddSandbox(api.Sandbox{Name: "dev", Agent: "claude", Workspace: ptr(e.dir), Labels: labels(f, "web"), Template: api.TemplateRef{Ref: "t:1"}})
	e.srv.Lock()
	e.srv.Secrets["dev/tok"] = api.Secret{Scope: "dev", Name: "tok", Kind: api.SecretKindCustom, Hosts: &[]string{"a.example"}, Env: &[]string{"TOK"}, Store: ptr("file")}
	e.srv.Unlock()
	// With no answer, the sandbox stays, and the result has its state.
	res, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Recreate: true, Yes: true})
	if !errors.Is(err, ErrNeedInput) {
		t.Fatalf("Apply: %v", err)
	}
	if ri := res.Items[0]; ri.Action != ResultFailed || ri.Name != "dev" || ri.State == "" || ri.Sandbox == nil {
		t.Errorf("result %+v", ri)
	}
	if n := len(e.srv.RequestsTo("DELETE", "/v1/sandboxes/dev")); n != 0 {
		t.Fatalf("%d removals", n)
	}
	// The removal removes the secrets of the scope, so Apply asks for
	// the value of each custom secret before it.
	pr := &fakePrompter{value: secretValue}
	res, err = Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{Recreate: true, Yes: true, Prompter: pr})
	if err != nil || res.Items[0].Action != ResultRecreated {
		t.Fatalf("Apply = %+v, %v", res, err)
	}
	if len(pr.prompts) != 1 {
		t.Fatalf("prompts %q", pr.prompts)
	}
}

func TestApplyBeforeCreateFails(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude}\n")
	boom := errors.New("no template")
	_, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{beforeCreate: func(context.Context, api.SandboxCreate) error { return boom }})
	if !errors.Is(err, boom) {
		t.Fatalf("Apply: %v", err)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes")); n != 0 {
		t.Fatalf("%d creates", n)
	}
}

func TestDown(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    name: web-dev\n  api:\n    agent: codex\n    mode: mountless\n")
	if _, err := Apply(context.Background(), e.c, e.plan(t, f), ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	res, err := Down(ctx, e.c, f, nil, DownOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 || res.Items[0].Key != "web" || res.Items[0].Action != ResultStopped || res.Items[1].Action != ResultStopped {
		t.Fatalf("result %+v", res.Items)
	}
	res, err = Down(ctx, e.c, f, []string{"api"}, DownOptions{})
	if err != nil || len(res.Items) != 1 || res.Items[0].Action != ResultUnchanged {
		t.Fatalf("second Down = %+v, %v", res, err)
	}
	if _, err := Down(ctx, e.c, f, []string{"nope"}, DownOptions{}); err == nil {
		t.Fatal("Down of an unknown entry")
	}

	// A removal asks one time.
	if _, err := Down(ctx, e.c, f, nil, DownOptions{Remove: true}); !errors.Is(err, ErrNeedInput) {
		t.Fatalf("remove with no prompter: %v", err)
	}
	e.srv.SetCheckpoints("web-dev", api.Checkpoint{Id: "cp-00000001", Reason: api.CheckpointReasonManual}, api.Checkpoint{Id: "cp-00000002", Reason: api.CheckpointReasonRestore})
	pr := &fakePrompter{}
	if _, err := Down(ctx, e.c, f, nil, DownOptions{Remove: true, Prompter: pr}); !errors.Is(err, ErrDeclined) {
		t.Fatalf("remove declined: %v", err)
	}
	if len(pr.questions) != 1 || !strings.Contains(pr.questions[0], "web-dev") || !strings.HasSuffix(pr.questions[0], " are lost. The checkpoints that you made are lost too (web-dev: 1).") {
		t.Fatalf("questions %q", pr.questions)
	}
	e.srv.Lock()
	n := len(e.srv.Sandboxes)
	e.srv.Unlock()
	if n != 2 {
		t.Fatalf("a declined removal removed sandboxes: %d stay", n)
	}
	pr.yes = true
	res, err = Down(ctx, e.c, f, nil, DownOptions{Remove: true, Prompter: pr})
	if err != nil || res.Items[0].Action != ResultRemoved || res.Items[1].Action != ResultRemoved {
		t.Fatalf("remove = %+v, %v", res, err)
	}
	e.srv.Lock()
	n = len(e.srv.Sandboxes)
	e.srv.Unlock()
	if n != 0 {
		t.Fatalf("%d sandboxes stay", n)
	}
	res, err = Down(ctx, e.c, f, nil, DownOptions{Remove: true, Yes: true})
	if err != nil || res.Items[0].Action != ResultMissing || res.Items[1].Action != ResultMissing {
		t.Fatalf("Down of missing sandboxes = %+v, %v", res, err)
	}
}

func TestDownByName(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, name: dev}\n")
	e.srv.AddSandbox(api.Sandbox{Name: "dev", Agent: "codex"})
	if _, err := Down(context.Background(), e.c, f, nil, DownOptions{}); err == nil || !strings.Contains(err.Error(), "exists for the agent codex") {
		t.Fatalf("Down: %v", err)
	}
	e2 := newTestEnv(t)
	f2 := e2.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, name: dev}\n")
	e2.srv.AddSandbox(api.Sandbox{Name: "dev", Agent: "claude"})
	res, err := Down(context.Background(), e2.c, f2, nil, DownOptions{})
	if err != nil || res.Items[0].Action != ResultStopped {
		t.Fatalf("Down = %+v, %v", res, err)
	}
}

// mcpDef returns the definition scope/name of the fake daemon, or nil.
func (e *testEnv) mcpDef(t *testing.T, scope, name string) *api.McpServer {
	t.Helper()
	srv, err := e.c.MCPServer(context.Background(), scope, name)
	if client.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

func approved(srv *api.McpServer) bool { return srv != nil && srv.Approved != nil && *srv.Approved }

func TestApplyMCP(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	ctx := context.Background()
	f := e.load(t, mcpPlanFile)
	out := &fakeOutput{}
	res, err := Apply(ctx, e.c, e.plan(t, f), ApplyOptions{Output: out})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"linear,fetch", "fetch", ""} {
		ri := res.Items[i]
		if ri.Action != ResultCreated || strings.Join(ri.MCPApproval, ",") != want {
			t.Fatalf("result %+v: want MCPApproval %s", ri, want)
		}
	}
	// Each definition has the scope of its sandbox, the source env, and
	// waits for an approval.
	for _, key := range []string{"web-dev/linear", "web-dev/fetch", "api-dev/fetch"} {
		scope, name, _ := strings.Cut(key, "/")
		srv := e.mcpDef(t, scope, name)
		if srv == nil || srv.Source == nil || *srv.Source != api.McpServerSourceEnv || approved(srv) {
			t.Fatalf("%s: %+v", key, srv)
		}
	}
	if e.mcpDef(t, "db-dev", "fetch") != nil || e.mcpDef(t, "global", "fetch") != nil {
		t.Fatal("a definition that the file does not give")
	}
	if !strings.Contains(out.text(), "web: warning: the MCP server linear waits for an approval. Check it and approve it with: sandpit mcp approve linear --sandbox web-dev") {
		t.Fatalf("output %q", out.text())
	}
	puts := len(e.srv.RequestsTo("PUT", "/v1/mcp/servers/web-dev/linear"))
	if puts != 1 {
		t.Fatalf("%d puts", puts)
	}

	// An approval stays: the second Apply changes nothing.
	if _, err := e.c.ApproveMCPServer(ctx, "web-dev", "linear"); err != nil {
		t.Fatal(err)
	}
	res, err = Apply(ctx, e.c, e.plan(t, f), ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ri := res.Items[0]; ri.Action != ResultUnchanged || strings.Join(ri.MCPApproval, ",") != "fetch" || hasText(ri.Warnings, "server linear") {
		t.Fatalf("second result %+v", ri)
	}
	if n := len(e.srv.RequestsTo("PUT", "/v1/mcp/servers/web-dev/linear")); n != puts || !approved(e.mcpDef(t, "web-dev", "linear")) {
		t.Fatalf("%d puts; the approval did not stay", n)
	}

	// A change of the file puts the definition again, and it waits for
	// an approval again. A server that the entry does not select any
	// more goes.
	f = e.load(t, strings.NewReplacer("team=web", "team=api", "api: {agent: codex, name: api-dev, mcp: [fetch]}", "api: {agent: codex, name: api-dev, mcp: []}").Replace(mcpPlanFile))
	p := e.plan(t, f)
	if it := p.Item("web"); len(it.AddMCP) != 1 || it.AddMCP[0].Reason != MCPChanged {
		t.Fatalf("plan %+v", it.AddMCP)
	}
	res, err = Apply(ctx, e.c, p, ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ri := res.Items[0]; ri.Action != ResultUpdated || strings.Join(ri.MCPApproval, ",") != "linear,fetch" {
		t.Fatalf("result %+v", ri)
	}
	if srv := e.mcpDef(t, "web-dev", "linear"); approved(srv) || str(srv.Url) != "https://mcp.linear.app/u/abc123secret/mcp?team=api" {
		t.Fatalf("linear %+v", srv)
	}
	if ri := res.Items[1]; ri.Action != ResultUpdated || e.mcpDef(t, "api-dev", "fetch") != nil {
		t.Fatalf("api: result %+v", ri)
	}

	// A definition with the source user stays, with a warning.
	user := api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mine.example/mcp")}
	if err := e.c.DeleteMCPServer(ctx, "web-dev", "fetch"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.PutMCPServer(ctx, "web-dev", "fetch", user); err != nil {
		t.Fatal(err)
	}
	out = &fakeOutput{}
	res, err = Apply(ctx, e.c, e.plan(t, f), ApplyOptions{Output: out})
	if err != nil {
		t.Fatal(err)
	}
	srv := e.mcpDef(t, "web-dev", "fetch")
	if str(srv.Url) != "https://mine.example/mcp" || *srv.Source != api.McpServerSourceUser || !approved(srv) {
		t.Fatalf("user definition %+v", srv)
	}
	if ri := res.Items[0]; strings.Join(ri.MCPApproval, ",") != "linear" ||
		strings.Count(strings.Join(ri.Warnings, "\n"), "already has the MCP server fetch") != 1 {
		t.Fatalf("result %+v", ri)
	}
}

// A new sandbox gets the definitions also when the scope already has
// some: a definition with the source env that the file does not have goes,
// and a definition with the source user stays.
func TestApplyMCPNewScope(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	ctx := context.Background()
	f := e.load(t, mcpPlanFile)
	env := api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://old.example/mcp"), Source: ptr(api.McpServerSourceEnv)}
	for _, name := range []string{"old", "linear"} {
		if _, err := e.c.PutMCPServer(ctx, "web-dev", name, env); err != nil {
			t.Fatal(err)
		}
	}
	res, err := Apply(ctx, e.c, e.plan(t, f, "web"), ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ri := res.Items[0]; ri.Action != ResultCreated || strings.Join(ri.MCPApproval, ",") != "linear,fetch" {
		t.Fatalf("result %+v", ri)
	}
	if e.mcpDef(t, "web-dev", "old") != nil || !strings.Contains(str(e.mcpDef(t, "web-dev", "linear").Url), "mcp.linear.app") {
		t.Fatal("the scope is not as the file tells")
	}
}

func TestApplyMCPRecreate(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	ctx := context.Background()
	text := "version: 1\nmcp: {servers: [{name: docs, url: \"https://docs.example.com/mcp\"}]}\nsandboxes:\n  web: {agent: claude, name: web-dev, template: \"t:2\"}\n"
	f := e.load(t, text)
	e.srv.AddSandbox(api.Sandbox{Name: "web-dev", Agent: "claude", Workspace: ptr(e.dir), Labels: labels(f, "web"), Template: api.TemplateRef{Ref: "t:1"}})
	if _, err := Apply(ctx, e.c, e.plan(t, f), ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.ApproveMCPServer(ctx, "web-dev", "docs"); err != nil {
		t.Fatal(err)
	}
	// The recreate removes the definitions with the sandbox, so the new
	// sandbox gets a new definition that waits for an approval.
	out := &fakeOutput{}
	res, err := Apply(ctx, e.c, e.plan(t, f), ApplyOptions{Recreate: true, Yes: true, Output: out})
	if err != nil {
		t.Fatal(err)
	}
	if ri := res.Items[0]; ri.Action != ResultRecreated || strings.Join(ri.MCPApproval, ",") != "docs" {
		t.Fatalf("result %+v", ri)
	}
	if srv := e.mcpDef(t, "web-dev", "docs"); srv == nil || approved(srv) {
		t.Fatalf("docs %+v", srv)
	}
	if n := len(e.srv.RequestsTo("DELETE", "/v1/mcp/servers/web-dev/docs")); n != 1 {
		t.Fatalf("%d removals of the definition; output %q", n, out.text())
	}
}

func TestDownMCP(t *testing.T) {
	e := newTestEnv(t)
	e.recorder(t)
	ctx := context.Background()
	f := e.load(t, mcpPlanFile)
	if _, err := Apply(ctx, e.c, e.plan(t, f), ApplyOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.c.ApproveMCPServer(ctx, "web-dev", "linear"); err != nil {
		t.Fatal(err)
	}
	user := api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mine.example/mcp")}
	if _, err := e.c.PutMCPServer(ctx, "web-dev", "mine", user); err != nil {
		t.Fatal(err)
	}

	// A stop keeps the definitions and their approval.
	if _, err := Down(ctx, e.c, f, nil, DownOptions{}); err != nil {
		t.Fatal(err)
	}
	if !approved(e.mcpDef(t, "web-dev", "linear")) || e.mcpDef(t, "api-dev", "fetch") == nil {
		t.Fatal("a stop changed the definitions")
	}

	// A removal removes the definitions with the source env of each
	// removed sandbox.
	out := &fakeOutput{}
	res, err := Down(ctx, e.c, f, []string{"web"}, DownOptions{Remove: true, Yes: true, Output: out})
	if err != nil || res.Items[0].Action != ResultRemoved {
		t.Fatalf("Down = %+v, %v", res, err)
	}
	if e.mcpDef(t, "web-dev", "linear") != nil || e.mcpDef(t, "web-dev", "fetch") != nil {
		t.Fatal("the definitions of the removed sandbox stay")
	}
	if e.mcpDef(t, "web-dev", "mine") == nil || e.mcpDef(t, "api-dev", "fetch") == nil {
		t.Fatal("Down removed a definition of the user, or of another sandbox")
	}
	if !strings.Contains(out.text(), "web: Removing the MCP server linear") {
		t.Fatalf("output %q", out.text())
	}

	// A daemon with no MCP gateway is not an error.
	c := e.noMCPClient(t)
	res, err = Down(ctx, c, f, []string{"api"}, DownOptions{Remove: true, Yes: true})
	if err != nil || res.Items[0].Action != ResultRemoved || len(res.Items[0].Warnings) != 0 {
		t.Fatalf("Down = %+v, %v", res, err)
	}
}
