package envfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
	"github.com/itbm/sandpit/pkg/client/clienttest"
)

// testEnv is a fake daemon, a client and the folder of a file.
type testEnv struct {
	srv *clienttest.Server
	c   *client.Client
	dir string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	srv := clienttest.New(t)
	c, err := client.New(srv.Host())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &testEnv{srv: srv, c: c, dir: dir}
}

// load writes text to sandpit.yaml in the folder and loads it.
func (e *testEnv) load(t *testing.T, text string) *File {
	t.Helper()
	p := filepath.Join(e.dir, FileName)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (e *testEnv) plan(t *testing.T, f *File, keys ...string) *Plan {
	t.Helper()
	p, err := NewPlan(context.Background(), e.c, f, keys)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// labels returns the labels of the entry key of f.
func labels(f *File, key string) *map[string]string {
	return &map[string]string{LabelFile: f.Path, LabelKey: key}
}

func envRule(sandbox string, decision api.RuleDecision, host string) api.PolicyRule {
	return api.PolicyRule{Id: "r-" + host, Decision: decision, Kind: api.Network, Hosts: []string{host},
		Sandbox: ptr(sandbox), Source: api.PolicyRuleSourceEnv}
}

func hasText(list []string, sub string) bool {
	return slices.ContainsFunc(list, func(s string) bool { return strings.Contains(s, sub) })
}

const webFile = `version: 1
sandboxes:
  web:
    agent: claude
    name: web-dev
    ports: ["8080:3000", "0.0.0.0:9000:9000"]
    network:
      allow: [registry.npmjs.org]
      http:
        - hosts: [api.example.com]
          methods: [GET]
    secrets:
      require: [github]
      custom:
        stripe-key: {host: api.stripe.com}
    setup: ["npm ci"]
`

func TestPlanNew(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, webFile)
	p := e.plan(t, f)
	if p.Digest != f.trustDigest() || p.Digest == f.Digest() || len(p.Items) != 1 || p.Item("web") == nil || p.Item("nope") != nil {
		t.Fatalf("plan %+v", p)
	}
	it := p.Item("web")
	if it.Action() != ActionCreate || it.Sandbox != nil || it.Name() != "web-dev" {
		t.Fatalf("item %+v", it)
	}
	req := it.Request
	if req.Agent != "claude" || str(req.Name) != "web-dev" || req.Start == nil || *req.Start ||
		str(req.Workspace) != e.dir || req.Mode == nil || *req.Mode != api.Direct {
		t.Fatalf("request %+v", req)
	}
	if l := *req.Labels; l[LabelFile] != f.Path || l[LabelKey] != "web" {
		t.Fatalf("labels %v", l)
	}
	if len(it.AddRules) != 2 || len(it.RemoveRules) != 0 {
		t.Fatalf("rules %+v", it.AddRules)
	}
	for _, r := range it.AddRules {
		if r.Source == nil || *r.Source != api.PolicyRuleCreateSourceEnv || str(r.Sandbox) != "web-dev" {
			t.Fatalf("rule %+v", r)
		}
	}
	if len(it.AddPorts) != 2 || it.AddPorts[0].HostIp != nil || str(it.AddPorts[1].HostIp) != "0.0.0.0" {
		t.Fatalf("ports %+v", it.AddPorts)
	}
	if len(it.Secrets) != 1 || it.Secrets[0].Name != "stripe-key" || it.Secrets[0].Reason != SecretNew {
		t.Fatalf("secrets %+v", it.Secrets)
	}
	if !slices.Equal(it.MissingSecrets, []string{"github"}) {
		t.Fatalf("missing %v", it.MissingSecrets)
	}
	for _, want := range []string{"network rule: allow", "network rule: allow http", "uses the secret github",
		"defines the custom secret stripe-key", "publishes the port 0.0.0.0:9000"} {
		if !hasText(it.Sensitive, want) {
			t.Errorf("Sensitive %q has no %q", it.Sensitive, want)
		}
	}
	if hasText(it.Sensitive, "8080") {
		t.Errorf("a loopback port is sensitive: %q", it.Sensitive)
	}
	var texts []string
	sensitive := 0
	for _, c := range it.Changes() {
		texts = append(texts, c.Text)
		if c.Sensitive {
			sensitive++
		}
	}
	for _, want := range []string{"create a sandbox for the agent claude with the name web-dev", "add the env rule",
		"publish the port 0.0.0.0:9000", "define the custom secret stripe-key", "the required secret github does not exist",
		`run once in the guest: "npm ci"`} {
		if !hasText(texts, want) {
			t.Errorf("Changes %q has no %q", texts, want)
		}
	}
	if sensitive < 5 {
		t.Errorf("only %d sensitive changes in %q", sensitive, texts)
	}

	// The required secret exists in the global scope.
	e.srv.Lock()
	e.srv.Secrets["global/github"] = api.Secret{Scope: "global", Name: "github", Kind: api.SecretKindService, Store: ptr("file")}
	e.srv.Unlock()
	if it := e.plan(t, f).Item("web"); len(it.MissingSecrets) != 0 {
		t.Fatalf("missing %v", it.MissingSecrets)
	}
}

func TestPlanExisting(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, webFile)
	e.srv.AddSandbox(api.Sandbox{Name: "web-dev", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct,
		State: api.SandboxStateStopped, Labels: labels(f, "web"),
		Ports: &[]api.Port{
			{HostIp: ptr("127.0.0.1"), HostPort: 8080, GuestPort: 4000, Protocol: ptr(api.PortProtocolTcp)},
			{HostIp: ptr("127.0.0.1"), HostPort: 7000, GuestPort: 7000, Protocol: ptr(api.PortProtocolTcp)},
		}})
	user := envRule("web-dev", api.RuleDecisionAllow, "user.example")
	user.Source = api.PolicyRuleSourceUser
	global := envRule("", api.RuleDecisionAllow, "global.example")
	global.Sandbox = nil
	e.srv.Lock()
	e.srv.Rules = []api.PolicyRule{
		envRule("web-dev", api.RuleDecisionAllow, "Registry.npmjs.org"),
		envRule("web-dev", api.RuleDecisionAllow, "old.example"),
		envRule("other", api.RuleDecisionAllow, "other.example"),
		user, global,
	}
	e.srv.Secrets["web-dev/stripe-key"] = api.Secret{Scope: "web-dev", Name: "stripe-key", Kind: api.SecretKindCustom,
		Hosts: &[]string{"API.stripe.com"}, Env: &[]string{"STRIPE_KEY"}, Store: ptr("file")}
	e.srv.Unlock()

	it := e.plan(t, f).Item("web")
	if it.Sandbox == nil || it.FoundBy != FoundByLabels || len(it.Warnings) != 0 || len(it.Drift) != 0 {
		t.Fatalf("item %+v", it)
	}
	if it.Action() != ActionUpdate {
		t.Fatalf("action %s", it.Action())
	}
	// The rule for registry.npmjs.org exists (host names are not case
	// sensitive). The HTTP rule is new, and the rule for old.example goes.
	if len(it.AddRules) != 1 || it.AddRules[0].Kind != api.Http {
		t.Fatalf("add rules %+v", it.AddRules)
	}
	if len(it.RemoveRules) != 1 || it.RemoveRules[0].Hosts[0] != "old.example" {
		t.Fatalf("remove rules %+v", it.RemoveRules)
	}
	// 8080 -> 4000 overlaps 8080:3000 and goes; 7000 is not in the file and
	// stays.
	if len(it.AddPorts) != 2 || len(it.RemovePorts) != 1 || it.RemovePorts[0].GuestPort != 4000 {
		t.Fatalf("ports add %+v remove %+v", it.AddPorts, it.RemovePorts)
	}
	if len(it.Secrets) != 0 {
		t.Fatalf("secrets %+v", it.Secrets)
	}
	texts := []string{}
	for _, c := range it.Changes() {
		texts = append(texts, c.Text)
	}
	for _, want := range []string{"start the sandbox web-dev", "remove the env rule r-old.example", "remove the published port 127.0.0.1:8080"} {
		if !hasText(texts, want) {
			t.Errorf("Changes %q has no %q", texts, want)
		}
	}
	if hasText(texts, "run once") {
		t.Errorf("setup of a sandbox that exists: %q", texts)
	}

	// The secret changes when its host or variables differ, or when it
	// has no value.
	for _, tc := range []struct {
		sec  api.Secret
		want string
	}{
		{api.Secret{Hosts: &[]string{"api.stripe.com"}, Env: &[]string{"STRIPE_KEY"}}, SecretNoValue},
		{api.Secret{Hosts: &[]string{"other.example"}, Env: &[]string{"STRIPE_KEY"}, Store: ptr("file")}, SecretChanged},
		{api.Secret{Hosts: &[]string{"api.stripe.com"}, Env: &[]string{"OTHER"}, Store: ptr("file")}, SecretChanged},
	} {
		tc.sec.Scope, tc.sec.Name, tc.sec.Kind = "web-dev", "stripe-key", api.SecretKindCustom
		e.srv.Lock()
		e.srv.Secrets["web-dev/stripe-key"] = tc.sec
		e.srv.Unlock()
		it := e.plan(t, f).Item("web")
		if len(it.Secrets) != 1 || it.Secrets[0].Reason != tc.want {
			t.Fatalf("secret %+v: changes %+v, want %s", tc.sec, it.Secrets, tc.want)
		}
	}
}

func TestPlanNone(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude}\n")
	e.srv.AddSandbox(api.Sandbox{Name: "claude-x", Agent: "claude", Workspace: ptr(e.dir), Labels: labels(f, "web")})
	it := e.plan(t, f).Item("web")
	if it.Action() != ActionNone || len(it.Changes()) != 0 {
		t.Fatalf("action %s, changes %+v", it.Action(), it.Changes())
	}
}

func TestPlanDrift(t *testing.T) {
	e := newTestEnv(t)
	data := filepath.Join(e.dir, "data")
	if err := os.Mkdir(data, 0o755); err != nil {
		t.Fatal(err)
	}
	f := e.load(t, `version: 1
sandboxes:
  web:
    agent: claude
    mode: direct
    template: ghcr.io/sandpit/claude:2
    backend: libkrun
    resources: {cpus: 4, memory: 8GiB}
    mounts: [{source: ./data, target: /data, read_only: true}]
    shadows: [node_modules]
    ssh_agent: {keys: ["SHA256:abc"]}
`)
	other := t.TempDir()
	e.srv.AddSandbox(api.Sandbox{Name: "claude-web", Agent: "claude", Workspace: ptr(other), Mode: api.Clone,
		Labels: labels(f, "web"), Backend: "gvisor",
		Template:  api.TemplateRef{Ref: "ghcr.io/sandpit/claude:1"},
		Resources: api.Resources{Cpus: ptr(2), MemoryBytes: ptr(int64(8 << 30))},
		Mounts:    []api.Mount{{Source: data, Destination: "/data"}, {Source: "/x", Destination: "/workspace"}},
	})
	it := e.plan(t, f).Item("web")
	got := map[string]bool{}
	for _, d := range it.Drift {
		got[d.Field] = true
		if d.String() == "" {
			t.Fatal("empty drift text")
		}
	}
	for _, want := range []string{"mode", "workspace", "template", "backend", "resources.cpus", "mounts", "shadows", "ssh_agent.enabled"} {
		if !got[want] {
			t.Errorf("no drift for %s in %+v", want, it.Drift)
		}
	}
	if got["resources.memory"] || got["agent"] {
		t.Errorf("drift for a field that is the same: %+v", it.Drift)
	}
	if !hasText(func() []string {
		var s []string
		for _, c := range it.Changes() {
			s = append(s, c.Text)
		}
		return s
	}(), "drift: template") {
		t.Errorf("Changes has no drift: %+v", it.Changes())
	}

	// A sandbox as the file tells has no drift. The template reference
	// can be in its normal form, and shadows are guest paths.
	e2 := newTestEnv(t)
	data2 := filepath.Join(e2.dir, "data")
	if err := os.Mkdir(data2, 0o755); err != nil {
		t.Fatal(err)
	}
	f2 := e2.load(t, `version: 1
sandboxes:
  web:
    agent: claude
    template: sandpit/claude:2
    backend: microvm
    mounts: [{source: data, target: /data}]
    shadows: [node_modules]
    ssh_agent: {keys: ["SHA256:abc"], confirm: false}
`)
	e2.srv.AddSandbox(api.Sandbox{Name: "claude-web", Agent: "claude", Workspace: ptr(e2.dir), Mode: api.Direct,
		Labels: labels(f2, "web"), Backend: "libkrun",
		Template: api.TemplateRef{Ref: "docker.io/sandpit/claude:2"},
		Mounts:   []api.Mount{{Source: data2, Destination: "/data"}},
		Shadows:  &[]string{"/workspace/node_modules"},
		SshAgent: &api.SSHAgentConfig{Enabled: ptr(true), Keys: &[]string{"SHA256:abc"}, Confirm: ptr(false)},
	})
	if it := e2.plan(t, f2).Item("web"); len(it.Drift) != 0 {
		t.Fatalf("drift %+v", it.Drift)
	}
}

func TestPlanFind(t *testing.T) {
	t.Run("name", func(t *testing.T) {
		e := newTestEnv(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, name: dev}\n")
		e.srv.AddSandbox(api.Sandbox{Name: "dev", Agent: "claude", Workspace: ptr(e.dir)})
		it := e.plan(t, f).Item("web")
		if it.FoundBy != FoundByName || !hasText(it.Warnings, "no labels") {
			t.Fatalf("item %+v", it)
		}
	})
	t.Run("name of another entry", func(t *testing.T) {
		e := newTestEnv(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, name: dev}\n")
		e.srv.AddSandbox(api.Sandbox{Name: "dev", Agent: "claude", Labels: &map[string]string{LabelFile: "/other/sandpit.yaml", LabelKey: "web"}})
		if _, err := NewPlan(context.Background(), e.c, f, nil); err == nil || !strings.Contains(err.Error(), "belongs to the entry web of /other/sandpit.yaml") {
			t.Fatalf("NewPlan: %v", err)
		}
	})
	t.Run("name with another agent", func(t *testing.T) {
		e := newTestEnv(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, name: dev}\n")
		e.srv.AddSandbox(api.Sandbox{Name: "dev", Agent: "codex"})
		if _, err := NewPlan(context.Background(), e.c, f, nil); err == nil || !strings.Contains(err.Error(), "exists for the agent codex") {
			t.Fatalf("NewPlan: %v", err)
		}
	})
	t.Run("workspace", func(t *testing.T) {
		e := newTestEnv(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude}\n")
		e.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Clone})
		e.srv.AddSandbox(api.Sandbox{Name: "b", Agent: "codex", Workspace: ptr(e.dir)})
		if it := e.plan(t, f).Item("web"); it.Sandbox != nil {
			t.Fatalf("found %s with another mode or agent", it.Sandbox.Name)
		}
		e.srv.AddSandbox(api.Sandbox{Name: "c", Agent: "claude", Workspace: ptr(e.dir)})
		it := e.plan(t, f).Item("web")
		if it.Sandbox == nil || it.Sandbox.Name != "c" || it.FoundBy != FoundByWorkspace || !hasText(it.Warnings, "workspace, agent and mode") {
			t.Fatalf("item %+v", it)
		}
		e.srv.AddSandbox(api.Sandbox{Name: "d", Agent: "claude", Workspace: ptr(e.dir)})
		if _, err := NewPlan(context.Background(), e.c, f, nil); err == nil || !strings.Contains(err.Error(), "give the entry a name") {
			t.Fatalf("two sandboxes: %v", err)
		}
	})
	t.Run("workspace of another entry", func(t *testing.T) {
		e := newTestEnv(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude}\n")
		e.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude", Workspace: ptr(e.dir), Labels: &map[string]string{LabelFile: "/other/sandpit.yaml", LabelKey: "x"}})
		if _, err := NewPlan(context.Background(), e.c, f, nil); err == nil || !strings.Contains(err.Error(), "belongs to the entry x") {
			t.Fatalf("NewPlan: %v", err)
		}
	})
	t.Run("two with labels", func(t *testing.T) {
		e := newTestEnv(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude}\n")
		e.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude", Labels: labels(f, "web")})
		e.srv.AddSandbox(api.Sandbox{Name: "b", Agent: "claude", Labels: labels(f, "web")})
		if _, err := NewPlan(context.Background(), e.c, f, nil); err == nil || !strings.Contains(err.Error(), "more than one sandbox has the labels") {
			t.Fatalf("NewPlan: %v", err)
		}
	})
	t.Run("mountless", func(t *testing.T) {
		e := newTestEnv(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, mode: mountless, workspace: sub}\n")
		e.srv.AddSandbox(api.Sandbox{Name: "a", Agent: "claude", Mode: api.Mountless})
		it := e.plan(t, f).Item("web")
		if it.Sandbox == nil || it.Request.Workspace != nil || !hasText(it.Warnings, "ignores the workspace") {
			t.Fatalf("item %+v", it)
		}
	})
}

func TestPlanErrors(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    workspace: missing\n  api:\n    agent: codex\n    env: {GH_TOKEN: x}\n")
	_, err := NewPlan(context.Background(), e.c, f, []string{"nope"})
	if err == nil || !strings.Contains(err.Error(), `no entry "nope"`) {
		t.Fatalf("unknown key: %v", err)
	}
	_, err = NewPlan(context.Background(), e.c, f, []string{"web"})
	var fe *Error
	if !errors.As(err, &fe) || fe.Pos.Line != 5 || !strings.Contains(fe.Msg, "does not exist") {
		t.Fatalf("missing workspace: %v", err)
	}
	// A guest variable of a credential service is refused.
	e.srv.Lock()
	e.srv.Services = []api.Service{{Name: "github", Hosts: []string{"api.github.com"}, Env: []string{"GH_TOKEN"}}}
	e.srv.Unlock()
	_, err = NewPlan(context.Background(), e.c, f, []string{"api"})
	if !errors.As(err, &fe) || fe.Pos.Line != 8 || !strings.Contains(fe.Msg, "the service github") || strings.Contains(err.Error(), ": x") {
		t.Fatalf("service variable: %v", err)
	}
	// So is a guest variable of a custom secret of the global scope.
	e.srv.Lock()
	e.srv.Services = nil
	e.srv.Secrets["global/gh"] = api.Secret{Scope: "global", Name: "gh", Kind: api.SecretKindCustom, Env: &[]string{"GH_TOKEN"}}
	e.srv.Unlock()
	if _, err = NewPlan(context.Background(), e.c, f, []string{"api"}); err == nil || !strings.Contains(err.Error(), "the custom secret gh") {
		t.Fatalf("custom secret variable: %v", err)
	}
}

func TestPlanSensitive(t *testing.T) {
	e := newTestEnv(t)
	outside := t.TempDir()
	home := t.TempDir()
	old := userHomeDir
	userHomeDir = func() (string, error) { return home, nil }
	t.Cleanup(func() { userHomeDir = old })
	if err := os.Mkdir(filepath.Join(home, "cache"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(e.dir, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := e.load(t, `version: 1
sandboxes:
  web:
    agent: claude
    workspace: `+outside+`
    backend: gvisor
    mounts:
      - {source: ~/cache, target: /cache}
      - {source: in, target: /in}
    ssh_agent: {keys: ["~/.ssh/id.pub"], confirm: false}
`)
	it := e.plan(t, f).Item("web")
	for _, want := range []string{"the workspace " + outside + " is outside", "the mount " + filepath.Join(home, "cache") + " -> /cache (with write access) is outside",
		"forwards the SSH agent", "with no approval before each signature", "uses the gvisor backend"} {
		if !hasText(it.Sensitive, want) {
			t.Errorf("Sensitive %q has no %q", it.Sensitive, want)
		}
	}
	if hasText(it.Sensitive, "/in") {
		t.Errorf("a mount in the folder is sensitive: %q", it.Sensitive)
	}
	// The key path starts at the home folder.
	if keys := strs(it.Request.SshAgent.Keys); len(keys) != 1 || keys[0] != filepath.Join(home, ".ssh", "id.pub") {
		t.Fatalf("keys %v", keys)
	}
}

func TestPlanLabelPath(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude}\n")
	f.Path = filepath.Join(e.dir, "bad\x01name", FileName)
	if _, err := NewPlan(context.Background(), e.c, f, nil); err == nil || !strings.Contains(err.Error(), "printable") {
		t.Fatalf("NewPlan: %v", err)
	}
}

func TestPlanRulesCanonical(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, `version: 1
sandboxes:
  web:
    agent: claude
    name: web-dev
    network:
      allow: [a.example, A.Example., a.example]
      http:
        - {hosts: [b.example], paths: ["/v1/"]}
        - {hosts: [B.example], paths: ["/v1"], methods: [ANY]}
`)
	// The daemon keeps one rule for rules with the same canonical form,
	// so the plan has one rule of each.
	it := e.plan(t, f).Item("web")
	if len(it.AddRules) != 2 {
		t.Fatalf("add rules %+v", it.AddRules)
	}
	e.srv.AddSandbox(api.Sandbox{Name: "web-dev", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct,
		State: api.SandboxStateRunning, Labels: labels(f, "web")})
	e.srv.Lock()
	e.srv.Rules = []api.PolicyRule{
		envRule("web-dev", api.RuleDecisionAllow, "a.example"),
		{Id: "r-http", Decision: api.RuleDecisionAllow, Kind: api.Http, Hosts: []string{"b.example"}, Paths: &[]string{"/v1"},
			Sandbox: ptr("web-dev"), Source: api.PolicyRuleSourceEnv},
	}
	e.srv.Unlock()
	it = e.plan(t, f).Item("web")
	if len(it.AddRules)+len(it.RemoveRules) != 0 || it.Action() != ActionNone {
		t.Fatalf("add %+v remove %+v action %s", it.AddRules, it.RemoveRules, it.Action())
	}
}

func TestPlanCustomServiceName(t *testing.T) {
	e := newTestEnv(t)
	e.srv.Lock()
	e.srv.Services = []api.Service{{Name: "github", Hosts: []string{"api.github.com"}, Env: []string{"GH_TOKEN"}}}
	e.srv.Unlock()
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    secrets:\n      custom:\n        github: {host: api.github.com, env: [MY_GH]}\n")
	_, err := NewPlan(context.Background(), e.c, f, nil)
	var fe *Error
	if !errors.As(err, &fe) || fe.Pos.Line != 7 || !strings.Contains(fe.Msg, "is the name of a credential service") {
		t.Fatalf("NewPlan: %v", err)
	}
}

func TestPlanDriftName(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, name: web-new}\n")
	e.srv.AddSandbox(api.Sandbox{Name: "web-old", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct, Labels: labels(f, "web")})
	it := e.plan(t, f).Item("web")
	if it.FoundBy != FoundByLabels || len(it.Drift) != 1 || it.Drift[0].Field != "name" || it.Name() != "web-old" {
		t.Fatalf("item %+v, drift %+v", it, it.Drift)
	}
}

// TestPlanDigestLinks checks that a changed symbolic link in the folder of
// the file changes the digest of the plan, and that Apply refuses the
// create of a plan that was made before the change.
func TestPlanDigestLinks(t *testing.T) {
	e := newTestEnv(t)
	in := filepath.Join(e.dir, "in")
	if err := os.Mkdir(in, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(e.dir, "cache")
	if err := os.Symlink(in, link); err != nil {
		t.Skip(err)
	}
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    mounts: [{source: cache, target: /cache}]\n")
	before := e.plan(t, f)
	if hasText(before.Item("web").Sensitive, "outside") {
		t.Fatalf("sensitive %q", before.Item("web").Sensitive)
	}
	if again := e.plan(t, f); again.Digest != before.Digest {
		t.Fatal("the digest changed with no change")
	}

	// An agent points the link at another folder. The file is the same.
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	after := e.plan(t, f)
	if after.Digest == before.Digest {
		t.Fatal("a changed link kept the digest of the plan")
	}
	if !hasText(after.Item("web").Sensitive, "is outside the folder of the file") {
		t.Fatalf("sensitive %q", after.Item("web").Sensitive)
	}
	creates := 0
	res, err := Apply(context.Background(), e.c, before, ApplyOptions{BeforeCreate: func(context.Context, api.SandboxCreate) error {
		creates++
		return nil
	}})
	if err == nil || !strings.Contains(err.Error(), "a symbolic link changed after the plan") || creates != 0 {
		t.Fatalf("Apply of the old plan: %v, %d creates", err, creates)
	}
	if len(res.Items) != 1 || res.Items[0].Action != ResultFailed {
		t.Fatalf("result %+v", res)
	}
	if list, err := e.c.ListSandboxes(context.Background(), nil); err != nil || len(list) != 0 {
		t.Fatalf("sandboxes %+v, %v", list, err)
	}
}

// TestApplyLinkDuringCreate checks that Apply removes a new sandbox when
// the daemon resolves a symbolic link that an agent changed after
// checkPaths, and that the error tells it.
func TestApplyLinkDuringCreate(t *testing.T) {
	for _, tc := range []struct{ name, entry string }{
		{"mount", "mounts: [{source: cache, target: /cache}]"},
		{"workspace", "workspace: cache"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			dir := filepath.Join(e.dir, "cache")
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    "+tc.entry+"\n")
			p := e.plan(t, f)
			if hasText(p.Item("web").Sensitive, "outside") {
				t.Fatalf("sensitive %q", p.Item("web").Sensitive)
			}
			// The agent swaps the folder for a link to a folder outside,
			// after checkPaths and before the daemon reads the path.
			outside := t.TempDir()
			swap := func(context.Context, api.SandboxCreate) error {
				if err := os.Rename(dir, dir+".old"); err != nil {
					return err
				}
				return os.Symlink(outside, dir)
			}
			out := &fakeOutput{}
			res, err := Apply(context.Background(), e.c, p, ApplyOptions{BeforeCreate: swap, Output: out})
			if err == nil || !strings.Contains(err.Error(), "a symbolic link changed during the create") {
				t.Fatalf("Apply: %v", err)
			}
			if len(res.Items) != 1 || res.Items[0].Action != ResultFailed || res.Items[0].Sandbox != nil {
				t.Fatalf("result %+v", res.Items)
			}
			if list, err := e.c.ListSandboxes(context.Background(), nil); err != nil || len(list) != 0 {
				t.Fatalf("sandboxes %+v, %v", list, err)
			}
			if !strings.Contains(out.text(), "Removing the new sandbox") {
				t.Fatalf("output %q", out.text())
			}
		})
	}
}

func TestPlanSensitiveKeyFile(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    ssh_agent: {keys: [\"./deploy.pub\", \"SHA256:abc\", \"me@laptop\"]}\n")
	it := e.plan(t, f).Item("web")
	want := "forwards the SSH key of the file " + filepath.Join(e.dir, "deploy.pub") + ", which is in the folder of the file"
	if !hasText(it.Sensitive, want) {
		t.Fatalf("Sensitive %q has no %q", it.Sensitive, want)
	}
	n := 0
	for _, x := range it.Sensitive {
		if strings.Contains(x, "SSH key of the file") {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("Sensitive %q: want one key file", it.Sensitive)
	}
	var changes []string
	for _, c := range it.Changes() {
		if c.Sensitive {
			changes = append(changes, c.Text)
		}
	}
	if !hasText(changes, want) {
		t.Fatalf("Changes %q has no %q", changes, want)
	}
}
