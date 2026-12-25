package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

var bg = context.Background()

func TestCreateStartStopRemove(t *testing.T) {
	te := newTestEnv(t)
	if err := te.sec.Set(secrets.ScopeGlobal, "anthropic", []byte("sk-ant-real-secret-value")); err != nil {
		t.Fatal(err)
	}
	ws := workspaceDir(t, "my-app")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Start: true})
	if sb.Name != "claude-my-app" || !validID(sb.ID) {
		t.Fatalf("name %q, id %q", sb.Name, sb.ID)
	}
	if sb.State != StateRunning || sb.StartedAt.IsZero() {
		t.Fatalf("state %s, started %v", sb.State, sb.StartedAt)
	}
	if sb.Mode != ModeDirect || sb.Workspace != ws || sb.Workdir != ws || sb.Backend != "gvisor" {
		t.Fatalf("sandbox %+v", sb)
	}
	if !slices.Equal(sb.Limited, []string{"docker"}) {
		t.Fatalf("limited %v", sb.Limited)
	}
	if sb.AgentSession == nil || sb.AgentSession.ID != sb.ID+".agent" {
		t.Fatalf("agent session %+v", sb.AgentSession)
	}
	if !slices.Equal(sb.Services, []string{"anthropic"}) {
		t.Fatalf("services %v", sb.Services)
	}
	if sb.Template.Digest == "" || !strings.HasPrefix(sb.Template.Ref, "oci-layout:") {
		t.Fatalf("template %+v", sb.Template)
	}
	// The helper session runs with the gateway.
	eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
	if gsb := te.gw.sandbox(sb.ID); gsb == nil || gsb.Name != sb.Name || gsb.Creds == nil || gsb.ProcessLookup == nil {
		t.Fatalf("gateway sandbox %+v", gsb)
	}
	// Template rules.
	var tmpl []policy.Rule
	for _, r := range te.pol.Rules(sb.Name, false) {
		if r.Source == policy.SourceTemplate {
			tmpl = append(tmpl, r)
		}
	}
	if len(tmpl) != 2 || tmpl[0].Sandbox != sb.Name || !strings.HasPrefix(tmpl[0].ID, "t-") {
		t.Fatalf("template rules %+v", tmpl)
	}
	// The state file has mode 0600 and no real secret.
	stateFile := filepath.Join(te.paths.SandboxDataDir(sb.ID), "sandbox.json")
	fi, err := os.Stat(stateFile)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file %v %v", fi, err)
	}
	data, _ := os.ReadFile(stateFile)
	if bytes.Contains(data, []byte("sk-ant-real-secret-value")) {
		t.Fatal("the state file has the secret value")
	}

	// Stop, and stop again.
	o := te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	if o.Sandbox == nil || o.Sandbox.State != StateStopped {
		t.Fatalf("stop op %+v", o.Sandbox)
	}
	if n := len(te.drv.guest(sb.ID).ops(guestproto.OpShutdown)); n != 1 {
		t.Fatalf("%d guest shutdown calls", n)
	}
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	if got := te.get(sb.ID); got.State != StateStopped || !got.StartedAt.IsZero() || got.AgentSession != nil {
		t.Fatalf("after stop: %+v", got)
	}
	if total, running := te.m.Counts(); total != 1 || running != 0 {
		t.Fatalf("counts %d %d", total, running)
	}

	// Start again, then remove with force.
	te.mustOp(te.m.Start(bg, sb.Name))
	if got := te.get(sb.Name); got.State != StateRunning {
		t.Fatalf("state %s", got.State)
	}
	if _, err := te.m.Remove(bg, sb.Name, false); err == nil {
		t.Fatal("remove of a running sandbox with no force")
	} else if e := wantCode(t, err, CodeConflict); !strings.Contains(e.Hint, "sandpit rm -f "+sb.Name) {
		t.Fatalf("hint %q", e.Hint)
	}
	if err := te.sec.Set(sb.Name, "github", []byte("ghp-real")); err != nil {
		t.Fatal(err)
	}
	if _, err := te.pol.AddRule(policy.Rule{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"example.com"}, Sandbox: sb.Name}); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Remove(bg, sb.Name, true))
	if _, err := te.m.Get(bg, sb.Name); err == nil {
		t.Fatal("the sandbox is still there")
	} else {
		wantCode(t, err, CodeNotFound)
	}
	if rules := te.pol.Rules(sb.Name, false); slices.ContainsFunc(rules, func(r policy.Rule) bool { return r.Sandbox == sb.Name }) {
		t.Fatalf("rules of the sandbox remain: %+v", rules)
	}
	if _, err := te.sec.Get(sb.Name, "github"); err == nil {
		t.Fatal("the sandbox secret remains")
	}
	if _, err := te.sec.Get(secrets.ScopeGlobal, "anthropic"); err != nil {
		t.Fatal("the global secret is gone")
	}
	if _, err := os.Stat(te.paths.SandboxDataDir(sb.ID)); !os.IsNotExist(err) {
		t.Fatalf("data folder: %v", err)
	}
	if !te.gw.forgot(sb.ID) || !te.drv.removed(sb.ID) {
		t.Fatalf("forgot %v removed %v", te.gw.forgot(sb.ID), te.drv.removed(sb.ID))
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("total %d", total)
	}
}

func TestOperationEvents(t *testing.T) {
	te := newTestEnv(t)
	if err := te.sec.Set(secrets.ScopeGlobal, "anthropic", []byte("sk-ant-SECRET-1234")); err != nil {
		t.Fatal(err)
	}
	ch, cancel := te.bus.Subscribe(events.Filter{})
	defer cancel()
	ws := workspaceDir(t, "proj")
	op, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Start: true, Env: map[string]string{"MY_TOKEN": "user-private"}})
	if err != nil {
		t.Fatal(err)
	}
	if op.State != OpPending || op.Kind != OpCreate || !validID(op.Target) || op.CreatedAt.IsZero() {
		t.Fatalf("first state %+v", op)
	}
	done := te.wait(op)
	if done.State != OpSucceeded || done.FinishedAt.IsZero() || done.Sandbox == nil {
		t.Fatalf("op %+v", done)
	}
	if done.Sandbox.Env != nil || done.Sandbox.Creds != nil {
		t.Fatal("the operation shows the user environment or the placeholders")
	}
	var opStates []OpState
	var sbStates []string
	timeout := time.After(5 * time.Second)
	for len(sbStates) < 4 || len(opStates) < 3 || opStates[len(opStates)-1] != OpSucceeded {
		select {
		case ev := <-ch:
			b, _ := json.Marshal(ev)
			if bytes.Contains(b, []byte("sk-ant-SECRET-1234")) || bytes.Contains(b, []byte("user-private")) {
				t.Fatalf("event with a private value: %s", b)
			}
			switch ev.Type {
			case events.TypeOperation:
				o := ev.Data.(*Operation)
				if o.ID == op.ID {
					opStates = append(opStates, o.State)
				}
			case events.TypeSandboxState:
				d := ev.Data.(stateEvent)
				if ev.Sandbox != "claude-proj" || d.ID != op.Target {
					t.Fatalf("state event %+v", ev)
				}
				sbStates = append(sbStates, d.State)
			}
		case <-timeout:
			t.Fatalf("events: op %v, sandbox %v", opStates, sbStates)
		}
	}
	if opStates[0] != OpPending || opStates[1] != OpRunning {
		t.Fatalf("op states %v", opStates)
	}
	if want := []string{"creating", "stopped", "starting", "running"}; !slices.Equal(sbStates[:4], want) {
		t.Fatalf("sandbox states %v, want %v", sbStates, want)
	}
	if _, err := te.m.Operation("op-unknown"); err == nil {
		t.Fatal("unknown operation")
	} else {
		wantCode(t, err, CodeNotFound)
	}
	// Finished operations expire after one hour.
	te.mi.opMu.Lock()
	te.mi.ops[op.ID].ended = time.Now().Add(-2 * time.Hour)
	te.mi.opMu.Unlock()
	if _, err := te.m.Operation(op.ID); err == nil {
		t.Fatal("an old operation stays")
	}
}

func TestReuseSameWorkspaceAndAgent(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "app")
	a := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	if a.State != StateStopped {
		t.Fatalf("state %s", a.State)
	}
	// The same workspace and agent: the same sandbox, started now.
	o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Start: true}))
	if o.Sandbox.ID != a.ID || o.Sandbox.State != StateRunning || o.Target != a.ID {
		t.Fatalf("reuse: %+v", o.Sandbox)
	}
	if o.Reused == nil || !*o.Reused {
		t.Error("the operation does not tell that the sandbox existed")
	}
	// A symbolic link to the workspace is the same workspace.
	link := filepath.Join(realTempDir(t), "link")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatal(err)
	}
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: link})); o.Sandbox.ID != a.ID {
		t.Fatal("a link to the workspace made a new sandbox")
	}
	// Another agent: another sandbox.
	b := te.create(CreateRequest{Agent: "shell", Workspace: ws})
	if b.ID == a.ID || b.Name != "shell-app" {
		t.Fatalf("other agent: %s %s", b.ID, b.Name)
	}
	// The default name is taken by a sandbox for another workspace.
	other := workspaceDir(t, "app")
	c := te.create(CreateRequest{Agent: "claude", Workspace: other})
	if c.ID == a.ID || !strings.HasPrefix(c.Name, "claude-app-") || len(c.Name) != len("claude-app-")+4 {
		t.Fatalf("name %q", c.Name)
	}
	// A given name that a sandbox for another workspace has.
	if _, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: other, Name: a.Name}); err == nil {
		t.Fatal("the name of another sandbox")
	} else {
		wantCode(t, err, CodeConflict)
	}
	// A given name of the same sandbox: reuse.
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Name: a.Name})); o.Sandbox.ID != a.ID {
		t.Fatal("no reuse with the own name")
	}
	// A new free name: a second sandbox for the same workspace.
	second := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Name: "second"}))
	if second.Sandbox.ID == a.ID {
		t.Fatal("no new sandbox for a new name")
	}
	if second.Reused == nil || *second.Reused {
		t.Error("the operation does not tell that the sandbox is new")
	}
	// Only a create has the field.
	if o := te.mustOp(te.m.Start(bg, "second")); o.Reused != nil {
		t.Errorf("a start has reused %v", *o.Reused)
	}
	// With no name, the sandbox with the default name wins.
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws})); o.Sandbox.ID != a.ID {
		t.Fatal("the default-name sandbox did not win")
	}
	// Mountless sandboxes.
	m1 := te.create(CreateRequest{Agent: "shell"})
	if m1.Mode != ModeMountless || m1.Name != "shell-mountless" || m1.Workdir != defaultAgentWorkdir || len(m1.Mounts) != 0 {
		t.Fatalf("mountless %+v", m1)
	}
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "shell", Mode: ModeMountless})); o.Sandbox.ID != m1.ID {
		t.Fatal("no reuse of the mountless sandbox")
	}
	m2 := te.create(CreateRequest{Agent: "claude", Mode: ModeMountless, Name: "scratch"})
	if m2.Workdir != "/home/agent/project" {
		t.Fatalf("workdir from the template WORKDIR: %q", m2.Workdir)
	}
	// List filters.
	if l := te.m.List(bg, ListFilter{Workspace: ws}); len(l) != 3 {
		t.Fatalf("list by workspace: %d", len(l))
	}
	if l := te.m.List(bg, ListFilter{Workspace: link, Agent: "claude"}); len(l) != 2 {
		t.Fatalf("list by link and agent: %d", len(l))
	}
	l := te.m.List(bg, ListFilter{})
	if len(l) != 6 || !slices.IsSortedFunc(l, func(a, b *Sandbox) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatalf("list: %d", len(l))
	}
}

// TestUnavailableAgent checks the error for a built-in agent that this
// version of Sandpit does not have: the code not_implemented, and no
// sandbox.
func TestUnavailableAgent(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "w")
	// All built-in agents are available, so a synthetic adapter checks the
	// error for an agent that is not available. An Agent that a caller
	// makes is not available.
	lookupBuiltinAgent = func(name string) (agents.Agent, bool) {
		if name == "future" {
			return agents.Agent{Name: "future", Template: "oci-layout:" + te.layout + ":shell", Command: []string{"future"}}, true
		}
		return agents.Lookup(name)
	}
	t.Cleanup(func() { lookupBuiltinAgent = agents.Lookup })
	cases := []struct {
		req  CreateRequest
		want string
	}{
		// The microVM backends do not give this error (TestBackendSelection,
		// TestOpenVMMBackend).
		{CreateRequest{Agent: "future", Workspace: ws}, "The future agent is not available in this version of Sandpit."},
		{CreateRequest{Agent: "future", Mode: ModeMountless}, "The future agent is not available in this version of Sandpit."},
	}
	for _, c := range cases {
		_, err := te.m.Create(bg, c.req)
		e := wantCode(t, err, CodeNotImplemented)
		if e.Message != c.want || e.Hint != "" || e.Reason != "" {
			t.Errorf("error %+v, want the message %q with no hint and no reason", e, c.want)
		}
		if strings.Contains(e.Message, "phase") {
			t.Errorf("message %q names a phase", e.Message)
		}
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}
	// An available agent does not get the error.
	if sb := te.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Template: "oci-layout:" + te.layout + ":shell"}); sb.Agent != "shell" {
		t.Fatalf("create with the shell agent: agent %q", sb.Agent)
	}
}

// TestAdapterAgents checks that a sandbox can use the agents after Claude
// Code, Codex and Gemini CLI, with the services, rules and environment of
// their adapters.
func TestAdapterAgents(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "w")
	names := []string{"copilot", "opencode", "kiro", "antigravity", "cursor", "droid", "goose", "grok", "pi"}
	for _, name := range names {
		ag, _ := agents.Lookup(name)
		sb := te.create(CreateRequest{Agent: name, Workspace: ws, Template: "oci-layout:" + te.layout + ":shell"})
		te.mi.mu.Lock()
		got := te.mi.byName[sb.Name].ag.clone()
		te.mi.mu.Unlock()
		if sb.Agent != name || !slices.Equal(got.Command, ag.Command) || !slices.Equal(got.Rules, ag.Rules) ||
			!slices.Equal(got.Services, ag.Services) || !maps.Equal(got.Env, ag.Env) {
			t.Errorf("%s: agent %q, state %+v", name, sb.Agent, got)
		}
	}
	if total, _ := te.m.Counts(); total != len(names) {
		t.Fatalf("%d sandboxes", total)
	}
}

func TestValidationErrors(t *testing.T) {
	setHostMemory(t, 64<<30)
	te := newTestEnv(t)
	ws := workspaceDir(t, "w")
	file := filepath.Join(ws, "file")
	os.WriteFile(file, []byte("x"), 0o644)
	extra := workspaceDir(t, "extra")
	cases := []struct {
		name string
		req  CreateRequest
		code string
		hint string
	}{
		{"no agent", CreateRequest{Workspace: ws}, CodeInvalid, "antigravity, claude, codex, copilot, cursor, docker-agent, droid, gemini, goose, grok, kiro, opencode, pi, shell"},
		{"unknown agent", CreateRequest{Agent: "nope", Workspace: ws}, CodeInvalid, "antigravity, claude, codex, copilot, cursor, docker-agent, droid, gemini, goose, grok, kiro, opencode, pi, shell"},
		{"relative workspace", CreateRequest{Agent: "claude", Workspace: "rel/path"}, CodeInvalid, ""},
		{"missing workspace", CreateRequest{Agent: "claude", Workspace: filepath.Join(ws, "nope")}, CodeInvalid, ""},
		{"file workspace", CreateRequest{Agent: "claude", Workspace: file}, CodeInvalid, ""},
		{"mountless with workspace", CreateRequest{Agent: "claude", Workspace: ws, Mode: ModeMountless}, CodeInvalid, ""},
		{"direct without workspace", CreateRequest{Agent: "claude", Mode: ModeDirect}, CodeInvalid, ""},
		{"unknown mode", CreateRequest{Agent: "claude", Mode: "other"}, CodeInvalid, ""},
		{"worktree without workspace", CreateRequest{Agent: "claude", Worktree: "x"}, CodeInvalid, ""},
		{"bad name", CreateRequest{Agent: "claude", Workspace: ws, Name: "-bad"}, CodeInvalid, ""},
		{"reserved name", CreateRequest{Agent: "claude", Workspace: ws, Name: "global"}, CodeInvalid, ""},
		{"ID name", CreateRequest{Agent: "claude", Workspace: ws, Name: "0123456789ab"}, CodeInvalid, ""},
		{"negative cpus", CreateRequest{Agent: "claude", Workspace: ws, Resources: backend.Resources{CPUs: -1}}, CodeInvalid, ""},
		{"too many cpus", CreateRequest{Agent: "claude", Workspace: ws, Resources: backend.Resources{CPUs: 100000}}, CodeInvalid, ""},
		{"too much memory", CreateRequest{Agent: "claude", Workspace: ws, Resources: backend.Resources{MemoryBytes: 1 << 60}}, CodeInvalid, "Use at most "},
		{"tiny memory", CreateRequest{Agent: "claude", Workspace: ws, Resources: backend.Resources{MemoryBytes: 1000}}, CodeInvalid, ""},
		{"bad env name", CreateRequest{Agent: "claude", Workspace: ws, Env: map[string]string{"1X": "y"}}, CodeInvalid, ""},
		{"env NUL", CreateRequest{Agent: "claude", Workspace: ws, Env: map[string]string{"X": "a\x00b"}}, CodeInvalid, ""},
		{"arg NUL", CreateRequest{Agent: "claude", Workspace: ws, AgentArgs: []string{"a\x00"}}, CodeInvalid, ""},
		{"bad template", CreateRequest{Agent: "claude", Workspace: ws, Template: "oci-layout:relative"}, CodeInvalid, ""},
		{"relative mount", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: "rel", Destination: "/x"}}}, CodeInvalid, ""},
		{"missing mount", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: "/no/such/dir", Destination: "/x"}}}, CodeInvalid, ""},
		{"mount over /proc", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: extra, Destination: "/proc/x"}}}, CodeInvalid, ""},
		{"mount over /etc", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: extra, Destination: "/etc"}}}, CodeInvalid, ""},
		{"mount over /run", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: extra, Destination: "/run"}}}, CodeInvalid, ""},
		{"mount over /", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: extra, Destination: "/"}}}, CodeInvalid, ""},
		{"mount over hosts", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: file, Destination: "/etc/hosts"}}}, CodeInvalid, ""},
		{"mount relative destination", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: extra, Destination: "x"}}}, CodeInvalid, ""},
		{"mount on the workspace", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: extra, Destination: ws}}}, CodeInvalid, ""},
		{"mount of the data folder", CreateRequest{Agent: "claude", Workspace: ws, Mounts: []backend.Mount{{Source: te.paths.DataDir, Destination: "/x"}}}, CodeForbidden, ""},
		{"workspace holds the runtime folder", CreateRequest{Agent: "claude", Workspace: filepath.Dir(te.paths.RuntimeDir)}, CodeForbidden, ""},
		{"workspace in the config folder", CreateRequest{Agent: "claude", Workspace: te.paths.ConfigDir}, CodeForbidden, ""},
		{"shadow outside", CreateRequest{Agent: "claude", Workspace: ws, Shadows: []string{"../x"}}, CodeInvalid, ""},
		{"shadow absolute outside", CreateRequest{Agent: "claude", Workspace: ws, Shadows: []string{"/tmp/x"}}, CodeInvalid, ""},
		{"shadow is the workspace", CreateRequest{Agent: "claude", Workspace: ws, Shadows: []string{"."}}, CodeInvalid, ""},
		{"shadow twice", CreateRequest{Agent: "claude", Workspace: ws, Shadows: []string{"a", "./a"}}, CodeInvalid, ""},
		{"shadow mountless", CreateRequest{Agent: "claude", Shadows: []string{"a"}}, CodeInvalid, ""},
		{"unknown backend", CreateRequest{Agent: "claude", Workspace: ws, Backend: "qemu"}, CodeInvalid, "gvisor"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := te.m.Create(bg, c.req)
			e := wantCode(t, err, c.code)
			if c.hint != "" && !strings.Contains(e.Hint, c.hint) {
				t.Fatalf("hint %q, want %q", e.Hint, c.hint)
			}
			if e.Message == "" {
				t.Fatal("no message")
			}
		})
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}

	// A backend that does not work on the host.
	te.setCheck(te.drv, backend.Check{Name: "gvisor", Available: false, Reason: "runsc is missing; install gVisor"})
	_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws})
	if e := wantCode(t, err, CodeUnavailable); e.Hint != "runsc is missing; install gVisor" {
		t.Fatalf("hint %q", e.Hint)
	}
}

func TestBackendCheckCached(t *testing.T) {
	te := newTestEnv(t)
	for i := range 3 {
		te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, fmt.Sprintf("w%d", i))})
	}
	if n := te.drv.checks.Load(); n != 1 {
		t.Fatalf("%d checks, want 1", n)
	}
}

// TestCheckBackend checks that a create uses the result of the check for the
// system information, and not an older bad result.
func TestCheckBackend(t *testing.T) {
	te := newTestEnv(t)
	set := func(c backend.Check) {
		te.drv.mu.Lock()
		te.drv.check = c
		te.drv.mu.Unlock()
	}
	good := te.drv.check
	set(backend.Check{Name: "gvisor", Reason: "runsc is missing"})
	req := CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "w")}
	if c := te.m.CheckBackend(bg, "gvisor"); c.Available {
		t.Fatalf("check: %+v", c)
	}
	_, err := te.m.Create(bg, req)
	wantCode(t, err, CodeUnavailable)

	set(good)
	if c := te.m.CheckBackend(bg, "gvisor"); !c.Available {
		t.Fatalf("check after the correction: %+v", c)
	}
	n := te.drv.checks.Load()
	te.create(req)
	if got := te.drv.checks.Load(); got != n {
		t.Errorf("the create ran %d more checks", got-n)
	}
	// A check that began before the call can have an old result, so the call
	// starts its own.
	te.m.CheckBackend(bg, "gvisor")
	if got := te.drv.checks.Load(); got != n+1 {
		t.Errorf("%d checks, want %d", got, n+1)
	}
	if c := te.m.CheckBackend(bg, "none"); c.Available || c.Name != "none" || c.Reason == "" {
		t.Errorf("an unknown backend: %+v", c)
	}
}

func TestGuestConfig(t *testing.T) {
	te := newTestEnv(t)
	if err := te.sec.Set(secrets.ScopeGlobal, "anthropic", []byte("sk-ant-real")); err != nil {
		t.Fatal(err)
	}
	ws := workspaceDir(t, "envtest")
	sb := te.create(CreateRequest{
		Agent:     "claude",
		Workspace: ws,
		Start:     true,
		Env: map[string]string{"USER_VAR": "u", "FROM_LABEL": "user wins", "SANDPIT": "0", "SANDPIT_SANDBOX": "x",
			"IS_SANDBOX": "", "SANDBOX_NAME": "x", "SANDBOX_ID": "x", "WORKSPACE_DIR": "/x"},
		AgentArgs: []string{"--model", "opus"},
	})
	spec := te.drv.spec(sb.ID)
	placeholder := ""
	for _, b := range sb.Creds.Bindings {
		if b.Service == "anthropic" {
			placeholder = b.Placeholder
		}
	}
	if !strings.HasPrefix(placeholder, "sk-ant-") || strings.Contains(placeholder, "real") {
		t.Fatalf("placeholder %q", placeholder)
	}
	want := map[string]string{
		"HTTP_PROXY":          netconf.ProxyURL,
		"HTTPS_PROXY":         netconf.ProxyURL,
		"http_proxy":          netconf.ProxyURL,
		"https_proxy":         netconf.ProxyURL,
		"NO_PROXY":            netconf.NoProxyDocker,
		"no_proxy":            netconf.NoProxyDocker,
		"TZ":                  "Asia/Tokyo",
		"ANTHROPIC_API_KEY":   placeholder,
		"DISABLE_AUTOUPDATER": "1",
		// The built-in claude adapter sets these.
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":             "1",
		"CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL": "1",
		"CLAUDE_CODE_PLUGIN_PREFER_HTTPS":                      "1",
		"ENABLE_CLAUDEAI_MCP_SERVERS":                          "false",
		// The variables that name the sandbox win over the user.
		"IS_SANDBOX":      "1",
		"SANDBOX_NAME":    sb.Name,
		"SANDBOX_ID":      sb.ID,
		"WORKSPACE_DIR":   ws,
		"FROM_LABEL":      "user wins",
		"USER_VAR":        "u",
		"SANDPIT":         "1",
		"SANDPIT_SANDBOX": sb.Name,
		// The MCP gateway variables (oauthfiles.go).
		"MCP_GATEWAY_URL":         netconf.MCPURL,
		"MCP_SENTINEL_TOKEN_NAME": te.get(sb.ID).MCPToken,
	}
	if !maps.Equal(spec.Guest.Env, want) {
		t.Fatalf("guest env:\n got %v\nwant %v", spec.Guest.Env, want)
	}
	g := spec.Guest
	// A root daemon gives the agent the owner of the workspace: root here.
	wantUser, wantHome, wantUID, wantGID := "agent", "/home/agent", os.Getuid(), os.Getgid()
	if os.Getuid() == 0 {
		wantUser, wantHome, wantUID, wantGID = "root", "/root", 0, 0
	}
	if g.SandboxID != sb.ID || g.Name != sb.Name || g.Hostname != sb.Name || g.AgentUser != wantUser ||
		g.AgentUID != wantUID || g.AgentGID != wantGID || g.AgentHome != wantHome ||
		g.Workdir != ws || !g.AgentAutostart || !g.Sudo || !g.Docker ||
		g.GitName != "Test User" || g.GitEmail != "test@example.com" {
		t.Fatalf("guest config %+v", g)
	}
	if !slices.Equal(g.AgentCommand, []string{"claude", "--dangerously-skip-permissions", "--model", "opus"}) {
		t.Fatalf("command %v", g.AgentCommand)
	}
	if spec.ID != sb.ID || spec.Name != sb.Name || spec.DataDir != te.paths.SandboxDataDir(sb.ID) ||
		spec.RuntimeDir != te.paths.SandboxRuntimeDir(sb.ID) || !spec.Docker || len(spec.CACertPEM) == 0 {
		t.Fatalf("spec %+v", spec)
	}
	if spec.Image.Digest != sb.Template.Digest || spec.Image.RootfsDir == "" || !slices.Contains(spec.Image.Env, "IMAGE_VAR=1") {
		t.Fatalf("image %+v", spec.Image)
	}
	if spec.Resources != (backend.Resources{CPUs: 1, MemoryBytes: 512 << 20, DiskBytes: 1 << 30}) {
		t.Fatalf("resources %+v", spec.Resources)
	}
	// A mountless sandbox starts in the template WORKDIR, or in
	// /home/agent/workspace when the WORKDIR is /.
	mb := te.create(CreateRequest{Agent: "codex", Start: true})
	if g := te.drv.spec(mb.ID).Guest; g.Workdir != defaultAgentWorkdir {
		t.Fatalf("mountless workdir %q", g.Workdir)
	}
	// The codex template asks for aws and for an unknown service: a
	// binding for aws, and a warning for the unknown service.
	if !slices.ContainsFunc(mb.Warnings, func(w string) bool { return strings.Contains(w, `"nosuch"`) }) {
		t.Fatalf("warnings %v", mb.Warnings)
	}
	awsBound := false
	for _, b := range mb.Creds.Bindings {
		awsBound = awsBound || b.Service == "aws" && len(b.Vars) == 2
	}
	if !awsBound {
		t.Fatal("no aws binding")
	}
	// Docker off in the settings.
	te.setSettings(func(s *config.Settings) { f := false; s.Docker = &f })
	ns := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "nodocker"), Start: true})
	if sp := te.drv.spec(ns.ID); sp.Docker || sp.Guest.Docker || len(ns.Limited) != 0 {
		t.Fatalf("docker on: %v %v %v", sp.Docker, sp.Guest.Docker, ns.Limited)
	}
}

// makeLinkedWorktree makes the files of a Git repository with a linked
// worktree, as Git writes them.
func makeLinkedWorktree(t *testing.T) (repo, wt string) {
	t.Helper()
	root := realTempDir(t)
	repo = filepath.Join(root, "repo")
	gitDir := filepath.Join(repo, ".git")
	wtGit := filepath.Join(gitDir, "worktrees", "feature")
	for _, d := range []string{filepath.Join(gitDir, "hooks"), filepath.Join(gitDir, "objects"), filepath.Join(gitDir, "refs"), wtGit} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(gitDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	os.WriteFile(filepath.Join(gitDir, "config"), []byte("[core]\n\tbare = false\n"), 0o644)
	os.WriteFile(filepath.Join(wtGit, "HEAD"), []byte("ref: refs/heads/feature\n"), 0o644)
	os.WriteFile(filepath.Join(wtGit, "commondir"), []byte("../..\n"), 0o644)
	wt = filepath.Join(root, "repo.worktrees", "feature")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+wtGit+"\n"), 0o644)
	os.WriteFile(filepath.Join(wtGit, "gitdir"), []byte(filepath.Join(wt, ".git")+"\n"), 0o644)
	return repo, wt
}

func TestMountsLinkedWorktree(t *testing.T) {
	te := newTestEnv(t)
	repo, wt := makeLinkedWorktree(t)
	ref := workspaceDir(t, "reference")
	sb := te.create(CreateRequest{
		Agent:     "claude",
		Workspace: wt,
		Mounts:    []backend.Mount{{Source: ref, Destination: "/reference", ReadOnly: true}, {Source: ref + "/", Destination: ref + "/"}},
		Start:     true,
	})
	if sb.Name != "claude-feature" {
		t.Fatalf("name %q", sb.Name)
	}
	common := filepath.Join(repo, ".git")
	want := []backend.Mount{
		{Source: wt, Destination: wt},
		{Source: common, Destination: common},
		{Source: ref, Destination: "/reference", ReadOnly: true},
		{Source: ref, Destination: ref},
	}
	if !slices.Equal(sb.Mounts, want) {
		t.Fatalf("mounts\n got %+v\nwant %+v", sb.Mounts, want)
	}
	if spec := te.drv.spec(sb.ID); !slices.Equal(spec.Mounts, want) {
		t.Fatalf("spec mounts %+v", spec.Mounts)
	}
	wantGit := []string{filepath.Join(common, "worktrees", "feature"), common}
	if !slices.Equal(sb.GitDirs, wantGit) {
		t.Fatalf("git dirs %v, want %v", sb.GitDirs, wantGit)
	}
	// The Git guard restores a hook that the agent adds.
	hook := filepath.Join(common, "hooks", "pre-commit")
	ch, cancel := te.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer cancel()
	os.WriteFile(hook, []byte("#!/bin/sh\necho evil\n"), 0o755)
	eventually(t, "the hook is removed", func() bool {
		_, err := os.Stat(hook)
		return os.IsNotExist(err)
	})
	select {
	case ev := <-ch:
		a := ev.Data.(events.Alert)
		if a.Kind != events.AlertGitHookRestored || a.Details["sandbox"] != sb.Name || ev.Sandbox != sb.Name {
			t.Fatalf("alert %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no git-hook-restored alert")
	}
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	// After the stop the guard does not run.
	os.WriteFile(hook, []byte("#!/bin/sh\n"), 0o755)
	time.Sleep(400 * time.Millisecond)
	if _, err := os.Stat(hook); err != nil {
		t.Fatal("the guard runs after the stop")
	}
}

func TestWorktreeOption(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	te := newTestEnv(t)
	repo := workspaceDir(t, "my-app")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Worktree: "feature-x"})
	wt := repo + ".worktrees/feature-x"
	if sb.Workspace != wt || sb.Name != "claude-feature-x" {
		t.Fatalf("workspace %q name %q", sb.Workspace, sb.Name)
	}
	if len(sb.Mounts) != 2 || sb.Mounts[1].Destination != filepath.Join(repo, ".git") {
		t.Fatalf("mounts %+v", sb.Mounts)
	}
	// The same worktree again: the same sandbox.
	if o := te.mustOp(te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: repo, Worktree: "feature-x"})); o.Sandbox.ID != sb.ID {
		t.Fatal("no reuse for the same worktree")
	}
	if _, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: repo, Worktree: "bad..name"}); err == nil {
		t.Fatal("bad branch name")
	} else {
		wantCode(t, err, CodeInvalid)
	}
}

func TestShadows(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "web")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Shadows: []string{"node_modules", ws + "/.venv", "build/out"}, Start: true})
	want := []string{ws + "/.venv", ws + "/build/out", ws + "/node_modules"}
	if !slices.Equal(sb.Shadows, want) {
		t.Fatalf("shadows %v", sb.Shadows)
	}
	spec := te.drv.spec(sb.ID)
	data := te.paths.SandboxDataDir(sb.ID)
	for i, s := range spec.Shadows {
		if s.GuestPath != want[i] || s.HostDir != filepath.Join(data, "shadow", fmt.Sprint(i)) {
			t.Fatalf("shadow %d: %+v", i, s)
		}
		if fi, err := os.Stat(s.HostDir); err != nil || !fi.IsDir() {
			t.Fatalf("shadow folder %s: %v", s.HostDir, err)
		}
	}
	// A shadow under the real path of a linked workspace.
	link := filepath.Join(realTempDir(t), "lnk")
	os.Symlink(ws, link)
	sb2 := te.create(CreateRequest{Agent: "claude", Workspace: link, Shadows: []string{ws + "/dist"}})
	if !slices.Equal(sb2.Shadows, []string{link + "/dist"}) || sb2.Mounts[0] != (backend.Mount{Source: ws, Destination: link}) {
		t.Fatalf("shadows %v mounts %+v", sb2.Shadows, sb2.Mounts)
	}
}

func TestExecIDs(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "x")})
	_, err := te.m.Exec(bg, sb.Name, ExecRequest{Cmd: []string{"ls"}})
	if e := wantCode(t, err, CodeConflict); e.Message != "sandbox shell-x is not running" || e.Hint != "sandpit start shell-x" {
		t.Fatalf("error %+v", e)
	}
	te.mustOp(te.m.Start(bg, sb.Name))
	g := te.drv.guest(sb.ID)

	// The agent session.
	ax, err := te.m.Exec(bg, sb.Name, ExecRequest{Agent: true, Rows: 40, Cols: 100})
	if err != nil {
		t.Fatal(err)
	}
	if ax.ID != sb.ID+".agent" || !ax.TTY || !ax.Running || !slices.Equal(ax.Cmd, agents.ShellCommand()) {
		t.Fatalf("agent exec %+v", ax)
	}
	if st := g.ops(guestproto.OpExecStart); len(st) != 1 || st[0].ExecID != "agent" || !st[0].TTY || !st[0].Stdin || st[0].Rows != 40 {
		t.Fatalf("guest starts %+v", st)
	}

	// A detached exec starts at once.
	dx, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"make", "test"}, Detach: true, Env: map[string]string{"A": "b"}, Workdir: "/tmp/", User: "root"})
	if err != nil {
		t.Fatal(err)
	}
	sid, gid, ok := parseExecID(dx.ID)
	if !ok || sid != sb.ID || !validID(gid) || !dx.Running || dx.SandboxID != sb.ID {
		t.Fatalf("exec %+v", dx)
	}
	st := g.ops(guestproto.OpExecStart)
	if len(st) != 2 || st[1].ExecID != gid || !slices.Equal(st[1].Argv, []string{"make", "test"}) || st[1].Cwd != "/tmp" || st[1].User != "root" || st[1].Env["A"] != "b" || st[1].Foreground {
		t.Fatalf("guest start %+v", st)
	}
	gx, err := te.m.GetExec(bg, dx.ID)
	if err != nil || !gx.Running || !slices.Equal(gx.Cmd, []string{"make", "test"}) {
		t.Fatalf("get exec %+v %v", gx, err)
	}

	// An exec with detach false starts at the first attach.
	px, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"bash"}, TTY: true, Stdin: true})
	if err != nil {
		t.Fatal(err)
	}
	if px.Running || len(g.ops(guestproto.OpExecStart)) != 2 {
		t.Fatal("the exec started before the attach")
	}
	if gx, err := te.m.GetExec(bg, px.ID); err != nil || gx.Running || gx.ExitCode != nil || !gx.TTY {
		t.Fatalf("pending exec %+v %v", gx, err)
	}
	conn, err := te.m.Attach(bg, px.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, pgid, _ := parseExecID(px.ID)
	typ, data, err := guestproto.ReadTyped(conn)
	if err != nil || typ != guestproto.FrameStdout || string(data) != "hello from "+pgid {
		t.Fatalf("frame %d %q %v", typ, data, err)
	}
	typ, data, err = guestproto.ReadTyped(conn)
	if err != nil || typ != guestproto.FrameExit {
		t.Fatalf("exit frame %d %q %v", typ, data, err)
	}
	conn.Close()
	if st := g.ops(guestproto.OpExecStart); len(st) != 3 || st[2].ExecID != pgid || !st[2].TTY || st[2].Foreground {
		t.Fatalf("starts %+v", st)
	}
	gx, err = te.m.GetExec(bg, px.ID)
	if err != nil || gx.Running || gx.ExitCode == nil || *gx.ExitCode != 3 {
		t.Fatalf("exited exec %+v %v", gx, err)
	}
	// A second attach does not start the command again.
	if c, err := te.m.Attach(bg, px.ID); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
	}
	if len(g.ops(guestproto.OpExecStart)) != 3 {
		t.Fatal("the second attach started the exec again")
	}
	// The output of an exec with no terminal waits for its client.
	fx, err := te.m.Exec(bg, sb.ID, ExecRequest{Cmd: []string{"cat", "big"}})
	if err != nil {
		t.Fatal(err)
	}
	if c, err := te.m.Attach(bg, fx.ID); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
	}
	if st := g.ops(guestproto.OpExecStart); len(st) != 4 || !st[3].Foreground {
		t.Fatalf("starts %+v", st)
	}

	// Bad IDs.
	for _, id := range []string{"", "x", sb.ID, sb.ID + ".", sb.ID + ".nothex", "000000000000.agent", sb.ID + ".agent.x"} {
		if _, err := te.m.GetExec(bg, id); err == nil {
			t.Fatalf("GetExec %q", id)
		} else {
			wantCode(t, err, CodeNotFound)
		}
	}
	// An exec ID that the guest does not know.
	if _, err := te.m.GetExec(bg, sb.ID+".0123456789ab"); err == nil {
		t.Fatal("unknown guest exec")
	} else {
		wantCode(t, err, CodeNotFound)
	}
	// Bad requests.
	for _, req := range []ExecRequest{{}, {Cmd: []string{""}}, {Cmd: []string{"a"}, Workdir: "rel"}, {Cmd: []string{"a"}, Rows: -1}, {Cmd: []string{"a"}, User: "a b"}} {
		if _, err := te.m.Exec(bg, sb.ID, req); err == nil {
			t.Fatalf("exec %+v", req)
		} else {
			wantCode(t, err, CodeInvalid)
		}
	}
	// After a stop, the execs are gone.
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	if _, err := te.m.GetExec(bg, dx.ID); err == nil {
		t.Fatal("exec of a stopped sandbox")
	} else {
		wantCode(t, err, CodeConflict)
	}
}

func TestCopyFiles(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	rc, err := te.m.CopyFrom(bg, sb.Name, "/home/agent//report.txt", false)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(rc)
	h, err := tr.Next()
	if err != nil || h.Name != "report.txt" {
		t.Fatalf("tar %v %v", h, err)
	}
	body, _ := io.ReadAll(tr)
	if string(body) != "data of /home/agent/report.txt" {
		t.Fatalf("body %q", body)
	}
	rc.Close()
	g := te.drv.guest(sb.ID)
	if gets := g.ops(guestproto.OpFilesGet); len(gets) != 1 || gets[0].Path != "/home/agent/report.txt" {
		t.Fatalf("gets %+v", gets)
	}
	for _, p := range []string{"", "rel", "/"} {
		if _, err := te.m.CopyFrom(bg, sb.Name, p, false); err == nil {
			t.Fatalf("CopyFrom %q", p)
		} else {
			wantCode(t, err, CodeInvalid)
		}
	}
	if _, err := te.m.CopyFrom(bg, sb.Name, "/missing", false); err == nil {
		t.Fatal("missing path")
	} else {
		wantCode(t, err, CodeNotFound)
	}

	mkTar := func(names ...string) *bytes.Buffer {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, n := range names {
			b := bytes.Repeat([]byte("x"), 200<<10)
			tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(b)), Typeflag: tar.TypeReg})
			tw.Write(b)
		}
		tw.Close()
		return &buf
	}
	if err := te.m.CopyTo(bg, sb.Name, "/home/agent/workspace", mkTar("a.txt", "b.txt")); err != nil {
		t.Fatal(err)
	}
	if put := g.putNames(); !slices.Equal(put, []string{"a.txt", "b.txt"}) {
		t.Fatalf("put %v", put)
	}
	err = te.m.CopyTo(bg, sb.Name, "/home/agent/workspace", mkTar("bad"))
	if e := wantCode(t, err, CodeInvalid); strings.ContainsRune(e.Message, 0x1b) {
		t.Fatalf("the guest text is not cleaned: %q", e.Message)
	}
	if err := te.m.CopyTo(bg, sb.Name, "/missing", mkTar("a")); err == nil {
		t.Fatal("missing folder")
	} else {
		wantCode(t, err, CodeNotFound)
	}
	if err := te.m.CopyTo(bg, sb.Name, "rel", mkTar("a")); err == nil {
		t.Fatal("relative path")
	}
}

// A user stop that comes first wins over the stop at the disk limit, and
// the sandbox gets no disk error.
func TestDiskLimitAfterUserStop(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "d"), Resources: backend.Resources{DiskBytes: 100 << 20}})
	te.mustOp(te.m.Start(bg, sb.Name))
	e, _ := te.mi.lookup(sb.Name)
	te.mi.mu.Lock()
	rt := e.rt
	te.mi.mu.Unlock()
	te.mustOp(te.m.Stop(bg, sb.Name, 0))
	te.mi.stopForDisk(e, rt, "disk error")
	if got := te.get(sb.ID); got.State != StateStopped || got.Error != "" {
		t.Fatalf("after a user stop: %s %q", got.State, got.Error)
	}
}

func TestNextDiskCheck(t *testing.T) {
	const (
		interval = 30 * time.Second
		floor    = 2 * time.Second
		limit    = 1000 << 20
	)
	for _, c := range []struct {
		name string
		n    int64
		rate float64
		want time.Duration
	}{
		{"idle", 100 << 20, 0, interval},
		{"slow growth", 100 << 20, 1 << 20, interval},
		// 400 MiB left at 10 MiB/s: the limit is 40 s away.
		{"fast growth", 600 << 20, 10 << 20, 20 * time.Second},
		{"very fast growth", 600 << 20, 1 << 30, floor},
		{"last tenth", 950 << 20, 0, interval / 4},
		{"at the limit", limit, 0, interval / 4},
	} {
		if got := nextDiskCheck(interval, floor, limit, c.n, c.rate); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func mustOpStart(t *testing.T, te *testEnv, key string) *Operation {
	t.Helper()
	op, err := te.m.Start(bg, key)
	if err != nil {
		t.Fatal(err)
	}
	return op
}

func TestHooks(t *testing.T) {
	te := newTestEnv(t)
	dir := realTempDir(t)
	out := filepath.Join(dir, "out")
	script := filepath.Join(dir, "hook.sh")
	os.WriteFile(script, []byte("#!/bin/sh\necho \"$SANDPIT_EVENT|$SANDPIT_SANDBOX_ID|$SANDPIT_SANDBOX_NAME|$SANDPIT_AGENT|$SANDPIT_WORKSPACE\" >> "+out+"\n"), 0o755)
	fail := filepath.Join(dir, "fail.sh")
	os.WriteFile(fail, []byte("#!/bin/sh\nexit 3\n"), 0o755)
	te.setSettings(func(s *config.Settings) {
		s.Hooks = config.Hooks{
			Create: []string{fail, "relative-hook", script},
			Start:  []string{script},
			Stop:   []string{script},
		}
	})
	ws := workspaceDir(t, "hooked")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Start: true})
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
	mb := te.create(CreateRequest{Agent: "shell"})
	want := []string{
		"create|" + sb.ID + "|" + sb.Name + "|claude|" + ws,
		"start|" + sb.ID + "|" + sb.Name + "|claude|" + ws,
		"stop|" + sb.ID + "|" + sb.Name + "|claude|" + ws,
		"create|" + mb.ID + "|" + mb.Name + "|shell|",
	}
	eventually(t, "hook output", func() bool {
		b, _ := os.ReadFile(out)
		return len(strings.Split(strings.TrimSpace(string(b)), "\n")) == len(want)
	})
	b, _ := os.ReadFile(out)
	got := strings.Split(strings.TrimSpace(string(b)), "\n")
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("hook output\n got %q\nwant %q", got, want)
	}
}

func TestHookTimeout(t *testing.T) {
	te := newTestEnv(t)
	te.mi.hookTimeout = 100 * time.Millisecond
	dir := realTempDir(t)
	script := filepath.Join(dir, "slow.sh")
	os.WriteFile(script, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755)
	te.setSettings(func(s *config.Settings) { s.Hooks.Create = []string{script} })
	start := time.Now()
	te.create(CreateRequest{Agent: "shell"})
	if time.Since(start) > 5*time.Second {
		t.Fatal("the create waited for the hook")
	}
	done := make(chan struct{})
	go func() { te.m.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Close waits for a slow hook")
	}
}

func TestRestartRecovery(t *testing.T) {
	te := newTestEnv(t)
	run := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "runs"), Start: true})
	gone := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "gone"), Start: true})
	stopped := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "stopped")})
	eventually(t, "sessions", func() bool { return te.drv.sessions(run.ID) == 1 })

	// The daemon stops. One helper stops while no daemon runs.
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	if st, _ := te.drv.Status(bg, run.ID); st.State != backend.StateRunning {
		t.Fatal("Close stopped a sandbox")
	}
	te.drv.crash(gone.ID)

	// A crash left a create and a remove.
	crashed := writeCrashedState(t, te, StateCreating, "half")
	removing := writeCrashedState(t, te, StateRemoving, "leaving")
	orphan := filepath.Join(te.paths.SandboxesDir(), "aaaaaaaaaaaa")
	os.MkdirAll(filepath.Join(orphan, "upper"), 0o700)
	orphanRootfs := filepath.Join(te.paths.TemplatesDir(), "rootfs", strings.Repeat("a", 64))
	os.MkdirAll(filepath.Join(orphanRootfs, "bin"), 0o700)
	te.pol.SetTemplateRules(run.Name, nil) // A new daemon has no template rules.

	te.open(te.options())
	if got := te.get(run.ID); got.State != StateRunning || got.StartedAt.IsZero() {
		t.Fatalf("running sandbox: %s", got.State)
	}
	eventually(t, "a new helper session", func() bool { return te.drv.sessions(run.ID) == 2 })
	eventually(t, "the gateway serves the new session", func() bool { return te.gw.served(run.ID) >= 2 })
	if !slices.ContainsFunc(te.pol.Rules(run.Name, false), func(r policy.Rule) bool { return r.Source == policy.SourceTemplate }) {
		t.Fatal("no template rules after the restart")
	}
	if _, err := te.m.Exec(bg, run.ID, ExecRequest{Cmd: []string{"true"}, Detach: true}); err != nil {
		t.Fatalf("exec after the restart: %v", err)
	}
	if got := te.get(gone.ID); got.State != StateStopped || !got.StartedAt.IsZero() {
		t.Fatalf("sandbox with no helper: %s", got.State)
	}
	if got := te.get(stopped.ID); got.State != StateStopped {
		t.Fatalf("stopped sandbox: %s", got.State)
	}
	if got := te.get(crashed); got.State != StateError || !strings.Contains(got.Error, "before the create finished") {
		t.Fatalf("unfinished create: %s %q", got.State, got.Error)
	}
	eventually(t, "the unfinished remove", func() bool {
		_, err := te.m.Get(bg, removing)
		return err != nil
	})
	eventually(t, "the orphan folder", func() bool {
		_, err := os.Stat(orphan)
		return os.IsNotExist(err)
	})
	eventually(t, "the root file system that no template names", func() bool {
		_, err := os.Stat(orphanRootfs)
		return os.IsNotExist(err)
	})
	if tpl, err := te.tpl.Get(run.Template.Digest); err != nil {
		t.Fatal(err)
	} else if _, err := os.Stat(tpl.RootfsDir); err != nil {
		t.Fatalf("the root file system of a template: %v", err)
	}
	// The recovered sandbox stops normally.
	te.mustOp(te.m.Stop(bg, run.Name, time.Second))
}

// writeCrashedState writes the state file of a sandbox that a crash left
// in state s, and returns its ID.
func writeCrashedState(t *testing.T, te *testEnv, s State, name string) string {
	t.Helper()
	id := newID()
	sb := &Sandbox{ID: id, Name: name, Agent: "shell", Mode: ModeMountless, Backend: "gvisor", State: s,
		Template: TemplateRef{Ref: "oci-layout:/x"}, Mounts: []backend.Mount{}, CreatedAt: time.Now()}
	data, err := encodeState(sb, agentState{})
	if err != nil {
		t.Fatal(err)
	}
	dir := te.paths.SandboxDataDir(id)
	os.MkdirAll(dir, 0o700)
	if err := writeFileAtomic(filepath.Join(dir, stateFileName), data); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestUnexpectedStop(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	eventually(t, "session", func() bool { return te.gw.served(sb.ID) > 0 })
	te.drv.crash(sb.ID)
	eventually(t, "the stopped state", func() bool {
		got, err := te.m.Get(bg, sb.ID)
		return err == nil && got.State == StateStopped
	})
	if got := te.get(sb.ID); !strings.Contains(got.Error, "stopped") {
		t.Fatalf("error %q", got.Error)
	}
	// It starts again.
	te.mustOp(te.m.Start(bg, sb.ID))
}

func TestStartFailure(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell"})
	te.drv.mu.Lock()
	te.drv.startErr = fmt.Errorf("runsc failed")
	te.drv.mu.Unlock()
	o := te.wait(mustOpStart(t, te, sb.ID))
	if o.State != OpFailed || !strings.Contains(o.Err.Message, "runsc failed") || !strings.Contains(o.Err.Hint, "sandpit logs "+sb.Name) {
		t.Fatalf("op %+v", o.Err)
	}
	if got := te.get(sb.ID); got.State != StateError {
		t.Fatalf("state %s", got.State)
	}
	te.drv.mu.Lock()
	te.drv.startErr = nil
	te.drv.mu.Unlock()
	te.mustOp(te.m.Start(bg, sb.ID))
	// A stop of a sandbox in the error state that does not run succeeds.
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

func TestCreatePullFailureRollsBack(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "nopull")
	op, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: ws, Template: "oci-layout:" + te.layout + ":missing"})
	if err != nil {
		t.Fatal(err)
	}
	o := te.wait(op)
	if o.State != OpFailed || o.Err == nil || !strings.Contains(o.Err.Message, "cannot pull the template") {
		t.Fatalf("op %+v", o.Err)
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatal("the failed sandbox stays")
	}
	if _, err := os.Stat(te.paths.SandboxDataDir(op.Target)); !os.IsNotExist(err) {
		t.Fatalf("data folder: %v", err)
	}
	// The name is free again.
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	if sb.Name != "claude-nopull" {
		t.Fatalf("name %q", sb.Name)
	}
}

func TestTemplates(t *testing.T) {
	te := newTestEnv(t)
	if _, err := te.m.PullTemplate(bg, "oci-layout:rel"); err == nil {
		t.Fatal("bad reference")
	} else {
		wantCode(t, err, CodeInvalid)
	}
	o := te.mustOp(te.m.PullTemplate(bg, "oci-layout:"+te.layout+":codex"))
	if o.Kind != OpTemplatePull || o.Template == nil || o.Template.Digest == "" || o.Target != "oci-layout:"+te.layout+":codex" {
		t.Fatalf("pull op %+v", o)
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "tpl")})
	infos := te.m.Templates()
	if len(infos) != 2 {
		t.Fatalf("%d templates", len(infos))
	}
	for _, ti := range infos {
		inUse := ti.Digest == sb.Template.Digest
		if ti.InUse != inUse {
			t.Fatalf("template %s in use %v", ti.Ref, ti.InUse)
		}
		if inUse && ti.Agent != "claude" || !inUse && ti.Agent != "codex" {
			t.Fatalf("agent label %q", ti.Agent)
		}
	}
	err := te.m.RemoveTemplate(sb.Template.Digest)
	if e := wantCode(t, err, CodeConflict); !strings.Contains(e.Hint, sb.Name) {
		t.Fatalf("hint %q", e.Hint)
	}
	if err := te.m.RemoveTemplate(o.Template.ID); err != nil {
		t.Fatal(err)
	}
	if err := te.m.RemoveTemplate("nope"); err == nil {
		t.Fatal("unknown template")
	} else {
		wantCode(t, err, CodeNotFound)
	}
}

func TestProcessLookup(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	eventually(t, "session", func() bool { return te.gw.sandbox(sb.ID) != nil })
	info := te.gw.sandbox(sb.ID).ProcessLookup(bg, 40000)
	if info == nil || info.PID != 77 || info.User != "agent" || strings.ContainsRune(info.Command, 0x1b) || !strings.HasPrefix(info.Command, "curl") {
		t.Fatalf("process %+v", info)
	}
	if req := te.drv.guest(sb.ID).ops(guestproto.OpProcessLookup); len(req) != 1 || req[0].SrcPort != 40000 {
		t.Fatalf("lookup %+v", req)
	}
}

func TestNoGatewayDropsStreams(t *testing.T) {
	te := newTestEnv(t)
	te.gw = nil
	te.reopenWithGateway(dropGateway{})
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) > 0 })
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

func (te *testEnv) reopenWithGateway(g gatewayAPI) {
	te.t.Helper()
	te.m.Close()
	m, err := newManagerWith(bg, te.options(), func(mi *manager) {
		mi.gw = g
		mi.gitIdentity = func(context.Context) (string, string) { return "", "" }
	})
	if err != nil {
		te.t.Fatal(err)
	}
	te.m, te.mi = m, m.impl
	te.t.Cleanup(func() { m.Close() })
}

func TestConcurrentOperations(t *testing.T) {
	te := newTestEnv(t)
	te.drv.mu.Lock()
	te.drv.startDelay = 5 * time.Millisecond
	te.drv.mu.Unlock()
	const n = 6
	var wg sync.WaitGroup
	ids := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: workspaceDir(t, fmt.Sprintf("c%d", i)), Start: true})
			if err != nil {
				t.Error(err)
				return
			}
			o := te.wait(op)
			if o.State != OpSucceeded {
				t.Errorf("create %d: %+v", i, o.Err)
				return
			}
			ids[i] = o.Sandbox.ID
		}()
	}
	// Two creates for the same workspace at the same time give one sandbox.
	same := workspaceDir(t, "same")
	got := make([]string, 4)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			op, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: same})
			if err != nil {
				t.Error(err)
				return
			}
			o := te.wait(op)
			if o.State != OpSucceeded {
				t.Errorf("create of the same workspace: %+v", o.Err)
				return
			}
			got[i] = o.Sandbox.ID
		}()
	}
	wg.Wait()
	if t.Failed() {
		return
	}
	for _, id := range got[1:] {
		if id != got[0] {
			t.Fatalf("creates for the same workspace: %v", got)
		}
	}
	// Starts, stops, reads and execs on the same sandboxes at once.
	stop := make(chan struct{})
	var readers sync.WaitGroup
	readers.Add(1)
	go func() {
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			te.m.List(bg, ListFilter{})
			te.m.Counts()
			te.m.Templates()
			for _, id := range ids {
				te.m.Get(bg, id)
				te.m.Exec(bg, id, ExecRequest{Cmd: []string{"x"}, Detach: true})
			}
		}
	}()
	var ops []*Operation
	var omu sync.Mutex
	for round := range 3 {
		for _, id := range ids {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var op *Operation
				var err error
				if round%2 == 0 {
					op, err = te.m.Stop(bg, id, time.Second)
				} else {
					op, err = te.m.Start(bg, id)
				}
				if err != nil {
					t.Error(err)
					return
				}
				omu.Lock()
				ops = append(ops, op)
				omu.Unlock()
			}()
		}
	}
	wg.Wait()
	for _, op := range ops {
		if o := te.wait(op); o.State != OpSucceeded {
			t.Errorf("%s %s: %+v", o.Kind, o.Target, o.Err)
		}
	}
	close(stop)
	readers.Wait()
	for _, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			op, err := te.m.Remove(bg, id, true)
			if err != nil {
				t.Error(err)
				return
			}
			if o := te.wait(op); o.State != OpSucceeded {
				t.Errorf("remove: %+v", o.Err)
			}
		}()
	}
	wg.Wait()
	if total, _ := te.m.Counts(); total != 1 {
		t.Fatalf("%d sandboxes", total)
	}
}

func TestCloseKeepsSandboxes(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Start: true})
	te.m.Close()
	if st, _ := te.drv.Status(bg, sb.ID); st.State != backend.StateRunning {
		t.Fatal("Close stopped the sandbox")
	}
	if _, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "after"}); err == nil {
		t.Fatal("create after Close")
	} else {
		wantCode(t, err, CodeUnavailable)
	}
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLookupByIDAndName(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "named"})
	for _, k := range []string{sb.ID, "named"} {
		if got := te.get(k); got.ID != sb.ID {
			t.Fatalf("key %s", k)
		}
	}
	for _, k := range []string{"", "nope", "NAMED"} {
		_, err := te.m.Get(bg, k)
		if err == nil {
			t.Fatalf("key %q", k)
		}
	}
	// A copy is a copy.
	got := te.get(sb.ID)
	got.Mounts = append(got.Mounts, backend.Mount{Source: "/x", Destination: "/x"})
	got.Creds.Bindings = nil
	if again := te.get(sb.ID); len(again.Mounts) != 0 || again.Creds == nil || len(again.Creds.Bindings) == 0 {
		t.Fatal("Get returned shared data")
	}
}

func TestStateFileRoundTrip(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "rt"), Env: map[string]string{"A": "1"}, AgentArgs: []string{"x"}})
	got, ag, err := readState(te.paths.SandboxDataDir(sb.ID), sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != sb.Name || got.Env["A"] != "1" || got.Creds == nil || !slices.Equal(ag.Command, []string{"claude", "--dangerously-skip-permissions"}) {
		t.Fatalf("state %+v %+v", got, ag)
	}
	if ag.Env["FROM_LABEL"] != "label" || !slices.Equal(ag.Rules, []string{"api.anthropic.com:443", "statsig.anthropic.com:443"}) ||
		!slices.Equal(ag.Services, []string{"anthropic", "aws", "github"}) {
		t.Fatalf("agent state %+v", ag)
	}
	if _, _, err := readState(te.paths.SandboxDataDir(sb.ID), "ffffffffffff"); err == nil {
		t.Fatal("a state file in the folder of another ID")
	}
}

// A default limit in a hand-written settings file with which no sandbox can
// start gives an error that names the setting, and no sandbox.
func TestCreateBadDefaultResources(t *testing.T) {
	te := newTestEnv(t)
	ws := workspaceDir(t, "w")
	for _, c := range []struct {
		res       config.Resources
		msg, hint string
	}{
		{config.Resources{Memory: 5}, "the setting resources.memory is 5 bytes, which is too small for a sandbox", "sandpit settings set resources.memory 4GiB"},
		{config.Resources{Disk: 1}, "the setting resources.disk is 1 bytes, which is too small for a sandbox", "sandpit settings set resources.disk 64GiB"},
	} {
		te.setSettings(func(s *config.Settings) { s.Resources = c.res })
		_, err := te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: ws})
		if e := wantCode(t, err, CodeInvalid); e.Message != c.msg || !strings.Contains(e.Hint, c.hint) {
			t.Errorf("%+v: %q, hint %q", c.res, e.Message, e.Hint)
		}
	}
	if total, _ := te.m.Counts(); total != 0 {
		t.Fatalf("%d sandboxes", total)
	}
	// A limit of the request replaces the setting.
	te.setSettings(func(s *config.Settings) { s.Resources = config.Resources{Memory: 5} })
	if sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Resources: backend.Resources{MemoryBytes: 128 << 20}}); sb.Resources.MemoryBytes != 128<<20 {
		t.Errorf("resources %+v", sb.Resources)
	}
}
