package envfile

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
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

// TestPlanPorts checks the forms of a port: a free host port, localhost and
// a range. A sandbox that has the ports has no changes.
func TestPlanPorts(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, `version: 1
sandboxes:
  web:
    agent: claude
    ports: [3000, "localhost:8000-8001:9000-9001", "0.0.0.0::4000"]
`)
	it := e.plan(t, f).Item("web")
	var got []string
	for _, p := range it.AddPorts {
		got = append(got, portText(p))
	}
	want := []string{"127.0.0.1:8000 -> 9000/tcp", "127.0.0.1:8001 -> 9001/tcp",
		"127.0.0.1:(free port) -> 3000/tcp", "0.0.0.0:(free port) -> 4000/tcp"}
	if !slices.Equal(got, want) {
		t.Fatalf("ports %q, want %q", got, want)
	}
	if !hasText(it.Sensitive, "publishes the port 0.0.0.0:(free port) -> 4000/tcp") || hasText(it.Sensitive, "127.0.0.1") {
		t.Fatalf("Sensitive %q", it.Sensitive)
	}

	port := func(ip string, host, guest int) api.Port {
		return api.Port{HostIp: ptr(ip), HostPort: host, GuestPort: guest, Protocol: ptr(api.PortProtocolTcp)}
	}
	e.srv.AddSandbox(api.Sandbox{Name: "claude-x", Agent: "claude", Workspace: ptr(e.dir), State: api.SandboxStateRunning, Labels: labels(f, "web"),
		Ports: &[]api.Port{port("127.0.0.1", 49152, 3000), port("127.0.0.1", 8000, 9000), port("127.0.0.1", 8001, 9001), port("127.0.0.1", 4000, 4000)}})
	it = e.plan(t, f).Item("web")
	// The guest port 4000 has a host port only on the loopback address.
	if len(it.AddPorts) != 1 || portText(it.AddPorts[0]) != "0.0.0.0:(free port) -> 4000/tcp" || len(it.RemovePorts) != 0 {
		t.Fatalf("ports add %+v remove %+v", it.AddPorts, it.RemovePorts)
	}

	// A port that the daemon published itself goes away with its program,
	// so up publishes it. It does not remove the port first.
	e.srv.Lock()
	for _, sb := range e.srv.Sandboxes {
		ports := *sb.Ports
		ports[0].Auto, ports[1].Auto = ptr(true), ptr(true)
	}
	e.srv.Unlock()
	it = e.plan(t, f).Item("web")
	got = nil
	for _, p := range it.AddPorts {
		got = append(got, portText(p))
	}
	want = []string{"127.0.0.1:8000 -> 9000/tcp", "127.0.0.1:(free port) -> 3000/tcp", "0.0.0.0:(free port) -> 4000/tcp"}
	if !slices.Equal(got, want) || len(it.RemovePorts) != 0 {
		t.Fatalf("ports add %q remove %+v", got, it.RemovePorts)
	}

	// A port that the daemon could not open: up tries it again, with the
	// host port that the daemon selected.
	e.srv.Lock()
	for _, sb := range e.srv.Sandboxes {
		ports := *sb.Ports
		ports[0].Auto, ports[1].Auto = nil, nil
		ports[0].State, ports[2].State = ptr(api.PortStateFailed), ptr(api.PortStateFailed)
	}
	e.srv.Unlock()
	it = e.plan(t, f).Item("web")
	got = nil
	for _, p := range it.RetryPorts {
		got = append(got, portText(p))
	}
	want = []string{"127.0.0.1:8001 -> 9001/tcp", "127.0.0.1:49152 -> 3000/tcp"}
	if !slices.Equal(got, want) || len(it.AddPorts) != 1 || len(it.RemovePorts) != 0 {
		t.Fatalf("ports retry %q add %+v remove %+v", got, it.AddPorts, it.RemovePorts)
	}
}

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
    template: ghcr.io/itbm-labs/sandpit/claude:2
    backend: libkrun
    resources: {cpus: 4, memory: 8GiB}
    mounts: [{source: ./data, target: /data, read_only: true}]
    shadows: [node_modules]
    caches: [npm]
    ssh_agent: {keys: ["SHA256:abc"]}
`)
	other := t.TempDir()
	e.srv.AddSandbox(api.Sandbox{Name: "claude-web", Agent: "claude", Workspace: ptr(other), Mode: api.Clone,
		Labels: labels(f, "web"), Backend: "gvisor",
		Template:  api.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/claude:1"},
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
	for _, want := range []string{"mode", "workspace", "template", "backend", "resources.cpus", "mounts", "shadows", "caches", "ssh_agent.enabled"} {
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
    shadows: [node_modules, "later.env:file"]
    caches: [npm, go]
    ssh_agent: {keys: ["SHA256:abc"], confirm: false}
`)
	e2.srv.AddSandbox(api.Sandbox{Name: "claude-web", Agent: "claude", Workspace: ptr(e2.dir), Mode: api.Direct,
		Labels: labels(f2, "web"), Backend: "libkrun",
		Template: api.TemplateRef{Ref: "docker.io/sandpit/claude:2"},
		Mounts:   []api.Mount{{Source: data2, Destination: "/data"}},
		Shadows:  &[]string{"/workspace/node_modules", "/workspace/later.env"},
		Caches:   &api.SandboxCaches{Names: []api.PackageCacheName{"go", "npm"}, Scope: api.PackageCacheScopeProject},
		SshAgent: &api.SSHAgentConfig{Enabled: ptr(true), Keys: &[]string{"SHA256:abc"}, Confirm: ptr(false)},
	})
	if it := e2.plan(t, f2).Item("web"); len(it.Drift) != 0 {
		t.Fatalf("drift %+v", it.Drift)
	}
}

// TestPlanDriftEnv checks that a changed env is drift, with no variable and
// no value in the text, and that a sandbox with no label of its env has no
// such drift.
func TestPlanDriftEnv(t *testing.T) {
	e := newTestEnv(t)
	load := func(env string) *File {
		return e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n"+env)
	}
	f := load("    env: {A: one, B: two}\n")
	req, err := f.request(f.Lookup("web"))
	if err != nil {
		t.Fatal(err)
	}
	if got := (*req.Labels)[LabelVars]; len(got) != 4 {
		t.Errorf("label %q", got)
	}
	sb := api.Sandbox{Name: "claude-web", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct, Labels: req.Labels}
	e.srv.AddSandbox(sb)
	for _, tt := range []struct {
		env   string
		drift bool
	}{
		{"    env: {B: two, A: one}\n", false},
		{"    env: {A: one, B: secret-three}\n", true},
		{"    env: {A: one}\n", true},
		{"", true},
	} {
		it := e.plan(t, load(tt.env)).Item("web")
		if got := len(it.Drift) == 1 && it.Drift[0].Field == "env"; got != tt.drift || !tt.drift && len(it.Drift) > 0 {
			t.Errorf("%q: drift %+v", tt.env, it.Drift)
		}
		for _, d := range it.Drift {
			if s := d.String(); strings.Contains(s, "three") || strings.Contains(s, "one") {
				t.Errorf("the drift shows a value: %s", s)
			}
		}
	}

	// A sandbox of an earlier version.
	e = newTestEnv(t)
	f = load("    env: {A: one}\n")
	sb.Workspace, sb.Labels = ptr(e.dir), labels(f, "web")
	e.srv.AddSandbox(sb)
	if it := e.plan(t, f).Item("web"); len(it.Drift) != 0 {
		t.Errorf("no label: drift %+v", it.Drift)
	}
}

func TestSameShadows(t *testing.T) {
	const ws = "/home/me/app"
	for _, tc := range []struct {
		want, have []string
		same       bool
	}{
		{nil, nil, true},
		{[]string{"node_modules", ".env:file"}, []string{ws + "/.env", ws + "/node_modules"}, true},
		{[]string{"node_modules"}, nil, false},
		{nil, []string{ws + "/.env"}, false},
		{[]string{".env"}, []string{ws + "/.env", ws + "/web/.env"}, false},
		// The sandbox has the paths that a pattern gave.
		{[]string{".env*"}, []string{ws + "/.env.local", ws + "/web/.env"}, true},
		{[]string{".env*"}, nil, true},
		{[]string{".env*", "node_modules"}, []string{ws + "/.env"}, false},
		{[]string{".env*"}, []string{ws + "/.env", ws + "/node_modules"}, false},
		{[]string{"config/*.pem"}, []string{ws + "/config/a.pem"}, true},
		{[]string{"config/*.pem"}, []string{ws + "/a.pem"}, false},
		{[]string{"app/[id]"}, []string{ws + "/app/[id]"}, true},
	} {
		if got := sameShadows(tc.want, tc.have); got != tc.same {
			t.Errorf("%q and %q: %v", tc.want, tc.have, got)
		}
	}
}

// A short name of a base template is no drift when the sandbox starts from a
// base template that has all that it has.
func TestPlanDriftBase(t *testing.T) {
	for _, tc := range []struct{ want, ref, have, drift string }{
		{"docker", "sandpit.invalid/claude-code:0123456789ab", "docker", ""},
		{"docker", "sandpit.invalid/claude-code:0123456789ab", "full", ""},
		{"docker", "sandpit.invalid/claude-code:0123456789ab", "", ""},
		{"docker", "sandpit.invalid/claude-code:0123456789ab", "slim", "template"},
		{"ghcr.io/me/claude:1", "ghcr.io/me/claude:1", "slim", ""},
	} {
		e := newTestEnv(t)
		f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, template: \""+tc.want+"\"}\n")
		var have *string
		if tc.have != "" {
			have = &tc.have
		}
		e.srv.AddSandbox(api.Sandbox{Name: "claude-x", Agent: "claude", Workspace: ptr(e.dir), Labels: labels(f, "web"),
			Template: api.TemplateRef{Ref: tc.ref, Base: have}})
		d := e.plan(t, f).Item("web").Drift
		if len(d) > 1 || (len(d) == 1) != (tc.drift != "") || len(d) == 1 && (d[0].Field != tc.drift || d[0].File != tc.want || d[0].Sandbox != tc.have) {
			t.Errorf("%+v: drift %+v", tc, d)
		}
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
	t.Run("create that did not end", func(t *testing.T) {
		for _, sb := range []api.Sandbox{{Name: "dev"}, {Name: "dev", Labels: &map[string]string{}}} {
			e := newTestEnv(t)
			f := e.load(t, "version: 1\nsandboxes:\n  web: {agent: claude, name: dev}\n")
			r := api.SandboxRepairCreate
			sb.Agent, sb.Workspace, sb.State, sb.Repair = "claude", ptr(e.dir), api.SandboxStateError, &r
			if sb.Labels != nil {
				sb.Labels = labels(f, "web")
			}
			e.srv.AddSandbox(sb)
			it := e.plan(t, f).Item("web")
			if it.Sandbox != nil || it.Action() != ActionCreate || it.FoundBy != "" || !hasText(it.Warnings, "did not end") || hasText(it.Warnings, "no labels") {
				t.Fatalf("item %+v", it)
			}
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

func TestPlanGroups(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, `version: 1
sandboxes:
  web:
    agent: claude
    name: web-dev
    network:
      groups: [playwright, rust, rust]
`)
	it := e.plan(t, f).Item("web")
	if len(it.AddRules) != 2 || it.AddRules[0].Kind != api.Group || !slices.Equal(strs(it.AddRules[0].Groups), []string{"playwright"}) || it.AddRules[0].Hosts == nil || len(it.AddRules[0].Hosts) != 0 {
		t.Fatalf("add rules %+v", it.AddRules)
	}
	// The user sees what the group opens.
	if !hasText(it.Sensitive, `network rule: allow group "playwright" (`) || !hasText(it.Sensitive, "cdn.playwright.dev") {
		t.Errorf("Sensitive %q", it.Sensitive)
	}
	e.srv.AddSandbox(api.Sandbox{Name: "web-dev", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct,
		State: api.SandboxStateRunning, Labels: labels(f, "web")})
	group := func(name string) api.PolicyRule {
		// The daemon gives the hosts of the group. They can change with a
		// new version of the daemon.
		return api.PolicyRule{Id: "r-" + name, Decision: api.RuleDecisionAllow, Kind: api.Group, Groups: &[]string{name}, Hosts: []string{"old.example"},
			Sandbox: ptr("web-dev"), Source: api.PolicyRuleSourceEnv}
	}
	e.srv.Lock()
	e.srv.Rules = []api.PolicyRule{group("rust"), group("go")}
	e.srv.Unlock()
	it = e.plan(t, f).Item("web")
	if len(it.AddRules) != 1 || strs(it.AddRules[0].Groups)[0] != "playwright" || len(it.RemoveRules) != 1 || it.RemoveRules[0].Id != "r-go" {
		t.Errorf("add %+v remove %+v", it.AddRules, it.RemoveRules)
	}
}

func TestPlanGitHubRepos(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    name: web-dev\n    network:\n      github_repos: [\"octo/app:ro\", octo/lib]\n")
	it := e.plan(t, f).Item("web")
	// The rule for the hosts is the same for the two repositories, and it
	// comes after the HTTP rules of the first one.
	want := len(policy.GitHubRepo{Owner: "octo", Name: "app", ReadOnly: true}.Rules()) + len(policy.GitHubRepo{Owner: "octo", Name: "lib"}.Rules()) - 1
	if len(it.AddRules) != want || it.AddRules[0].Kind != api.Http || !slices.Contains(strs(it.AddRules[0].Paths), "/octo/app.git/**") || str(it.AddRules[0].Sandbox) != "web-dev" {
		t.Errorf("%d rules, want %d: %+v", len(it.AddRules), want, it.AddRules)
	}
	if !hasText(it.Sensitive, "network rules: read the repository octo/app on GitHub") || !hasText(it.Sensitive, "network rules: read and change the repository octo/lib on GitHub") {
		t.Errorf("Sensitive %q", it.Sensitive)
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
	res, err := Apply(context.Background(), e.c, before, ApplyOptions{beforeCreate: func(context.Context, api.SandboxCreate) error {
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
			res, err := Apply(context.Background(), e.c, p, ApplyOptions{beforeCreate: swap, Output: out})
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

const mcpPlanFile = `version: 1
mcp:
  servers:
    - {name: linear, url: "https://mcp.linear.app/u/abc123secret/mcp?team=web", auth: {oauth: true}}
    - name: fetch
      command: uvx
      args: [mcp-server-fetch]
      secrets: {GITHUB_TOKEN: gh-token}
      network: {allow: [api.github.com]}
      forward: [sampling]
sandboxes:
  web: {agent: claude, name: web-dev}
  api: {agent: codex, name: api-dev, mcp: [fetch]}
  db: {agent: claude, name: db-dev, mode: mountless, mcp: []}
`

// putMCP puts a definition in the fake daemon, with the source of spec.
func (e *testEnv) putMCP(t *testing.T, scope, name string, spec api.McpServerSpec) {
	t.Helper()
	if _, err := e.c.PutMCPServer(context.Background(), scope, name, spec); err != nil {
		t.Fatal(err)
	}
}

func changeTexts(it *Item) []string {
	var out []string
	for _, c := range it.Changes() {
		out = append(out, c.Text)
	}
	return out
}

func TestPlanMCPNew(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, mcpPlanFile)
	p := e.plan(t, f)

	web := p.Item("web")
	if web.Action() != ActionCreate || len(web.AddMCP) != 2 || web.AddMCP[0].Name != "linear" || web.AddMCP[1].Name != "fetch" {
		t.Fatalf("web: action %s, add %+v", web.Action(), web.AddMCP)
	}
	for _, m := range web.AddMCP {
		if m.Reason != MCPNew || m.Spec.Source == nil || *m.Spec.Source != api.McpServerSourceEnv {
			t.Fatalf("change %+v", m)
		}
	}
	lin := web.AddMCP[0].Spec
	if lin.Transport != api.McpTransportHTTP || str(lin.Url) != "https://mcp.linear.app/u/abc123secret/mcp?team=web" || lin.Auth == nil || !boolOr(lin.Auth.Oauth) {
		t.Fatalf("linear spec %+v", lin)
	}
	fetch := web.AddMCP[1].Spec
	if fetch.Transport != api.McpTransportStdio || strings.Join(strs(fetch.Command), " ") != "uvx mcp-server-fetch" ||
		(*fetch.Secrets)["GITHUB_TOKEN"] != "gh-token" || (*fetch.Forward)[0] != api.McpForwardSampling {
		t.Fatalf("fetch spec %+v", fetch)
	}
	if api := p.Item("api"); len(api.AddMCP) != 1 || api.AddMCP[0].Name != "fetch" {
		t.Fatalf("api: add %+v", api.AddMCP)
	}
	if db := p.Item("db"); len(db.AddMCP) != 0 || hasText(db.Sensitive, "MCP server") {
		t.Fatalf("db: add %+v, sensitive %q", db.AddMCP, db.Sensitive)
	}

	// Sensitive names each server, the host of a remote server and not its
	// URL, the command, the hosts and the secrets of a local server.
	for _, want := range []string{
		"MCP server linear: connects to https://mcp.linear.app with an OAuth login of the host",
		`MCP server fetch: runs "uvx" "mcp-server-fetch" in a helper sandbox that can connect to "api.github.com", with the secrets gh-token; it can send sampling requests to the agent`,
	} {
		if !slices.Contains(web.Sensitive, want) {
			t.Errorf("Sensitive %q has no %q", web.Sensitive, want)
		}
	}
	texts := changeTexts(web)
	if !hasText(texts, "define the MCP server linear (new; it waits for an approval") {
		t.Errorf("Changes %q", texts)
	}
	for _, c := range web.Changes() {
		if strings.Contains(c.Text, "define the MCP server") && !c.Sensitive {
			t.Errorf("change %q is not sensitive", c.Text)
		}
	}
	// The secret of the local server does not exist.
	if !hasText(web.Warnings, "the MCP server fetch uses the secret gh-token, which does not exist") {
		t.Errorf("warnings %q", web.Warnings)
	}
	// No text of the plan has the query of the URL.
	all := strings.Join(append(append(texts, web.Sensitive...), web.Warnings...), "\n")
	if strings.Contains(all, "abc123secret") || strings.Contains(all, "/u/") || strings.Contains(all, "team=") {
		t.Fatalf("the plan shows the URL: %s", all)
	}

	// A custom secret of the entry, or a secret of the global scope, is
	// not missing.
	e.srv.Lock()
	e.srv.Secrets["global/gh-token"] = api.Secret{Scope: "global", Name: "gh-token", Kind: api.SecretKindCustom}
	e.srv.Unlock()
	if w := e.plan(t, f).Item("web").Warnings; hasText(w, "gh-token") {
		t.Fatalf("warnings %q", w)
	}
}

func TestPlanMCPExisting(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, mcpPlanFile)
	e.srv.AddSandbox(api.Sandbox{Name: "web-dev", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct,
		State: api.SandboxStateRunning, Labels: labels(f, "web"), AgentSession: &api.AgentSession{Running: true}})
	p := e.plan(t, f, "web")
	it := p.Item("web")
	// The scope has no definitions: both are new.
	if it.Action() != ActionUpdate || len(it.AddMCP) != 2 {
		t.Fatalf("action %s, add %+v", it.Action(), it.AddMCP)
	}

	// linear is the same as in the file, fetch changed, old is not in the
	// file, and a user definition has another name.
	env := func(spec api.McpServerSpec) api.McpServerSpec {
		spec.Source = ptr(api.McpServerSourceEnv)
		return spec
	}
	e.putMCP(t, "web-dev", "linear", it.AddMCP[0].Spec)
	changed := it.AddMCP[1].Spec
	changed.NetworkAllow = &[]string{"api.github.com", "uploads.github.com"}
	e.putMCP(t, "web-dev", "fetch", changed)
	e.putMCP(t, "web-dev", "old", env(api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://old.example/mcp")}))
	e.putMCP(t, "web-dev", "mine", api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mine.example/mcp")})
	e.putMCP(t, "other-dev", "old2", env(api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://old.example/mcp")}))

	it = e.plan(t, f, "web").Item("web")
	if len(it.AddMCP) != 1 || it.AddMCP[0].Name != "fetch" || it.AddMCP[0].Reason != MCPChanged {
		t.Fatalf("add %+v", it.AddMCP)
	}
	if !slices.Equal(it.RemoveMCP, []string{"old"}) {
		t.Fatalf("remove %q", it.RemoveMCP)
	}
	if !slices.Equal(it.mcpWaiting, []string{"linear"}) {
		t.Fatalf("waiting %q", it.mcpWaiting)
	}
	texts := changeTexts(it)
	for _, want := range []string{"remove the MCP server old", "define the MCP server fetch (changed;"} {
		if !hasText(texts, want) {
			t.Errorf("Changes %q has no %q", texts, want)
		}
	}

	// The file is as the scope: no change.
	e.putMCP(t, "web-dev", "fetch", it.AddMCP[0].Spec)
	if err := e.c.DeleteMCPServer(context.Background(), "web-dev", "old"); err != nil {
		t.Fatal(err)
	}
	it = e.plan(t, f, "web").Item("web")
	if it.Action() != ActionNone || len(it.AddMCP)+len(it.RemoveMCP) != 0 {
		t.Fatalf("action %s, add %+v, remove %q", it.Action(), it.AddMCP, it.RemoveMCP)
	}

	// A definition with the source user and a name of the file stays, with
	// a warning.
	e.putMCP(t, "web-dev", "linear", api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mine.example/mcp")})
	it = e.plan(t, f, "web").Item("web")
	if len(it.AddMCP)+len(it.RemoveMCP) != 0 || !hasText(it.Warnings, "sandbox web-dev already has the MCP server linear, which did not come from an environment file") {
		t.Fatalf("add %+v, remove %q, warnings %q", it.AddMCP, it.RemoveMCP, it.Warnings)
	}
}

// A daemon with no MCP gateway is not an error for an entry with no MCP
// servers.
func TestPlanMCPUnavailable(t *testing.T) {
	e := newTestEnv(t)
	c := e.noMCPClient(t)
	f := e.load(t, mcpPlanFile)
	e.srv.AddSandbox(api.Sandbox{Name: "web-dev", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct, Labels: labels(f, "web")})
	e.srv.AddSandbox(api.Sandbox{Name: "db-dev", Agent: "claude", Mode: api.Mountless, Labels: labels(f, "db")})
	if _, err := NewPlan(context.Background(), c, f, []string{"db"}); err != nil {
		t.Fatal(err)
	}
	_, err := NewPlan(context.Background(), c, f, []string{"web"})
	if err == nil || !strings.Contains(err.Error(), "read the MCP servers of sandbox web-dev") {
		t.Fatalf("error %v", err)
	}
	// A new sandbox with MCP servers stops at the plan too, before the
	// create.
	_, err = NewPlan(context.Background(), c, f, []string{"api"})
	if err == nil || !strings.Contains(err.Error(), "read the MCP servers of sandbox api-dev") {
		t.Fatalf("error %v", err)
	}
}

// The plan of a new sandbox reads the definitions that its scope already
// has, as Apply does after the create.
func TestPlanMCPNewScope(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, mcpPlanFile)
	env := api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://old.example/mcp"), Source: ptr(api.McpServerSourceEnv)}
	e.putMCP(t, "web-dev", "old", env)
	e.putMCP(t, "web-dev", "linear", api.McpServerSpec{Transport: api.McpTransportHTTP, Url: ptr("https://mine.example/mcp")})
	it := e.plan(t, f, "web").Item("web")
	if it.Action() != ActionCreate || len(it.AddMCP) != 1 || it.AddMCP[0].Name != "fetch" || it.AddMCP[0].Reason != MCPNew {
		t.Fatalf("action %s, add %+v", it.Action(), it.AddMCP)
	}
	if !slices.Equal(it.RemoveMCP, []string{"old"}) {
		t.Fatalf("remove %q", it.RemoveMCP)
	}
	if !hasText(it.Warnings, "sandbox web-dev already has the MCP server linear, which did not come from an environment file") {
		t.Fatalf("warnings %q", it.Warnings)
	}
}

// The sensitive item of a local server names its template, because the
// template gives the programs that run with the secrets of the server.
func TestPlanMCPSensitiveTemplate(t *testing.T) {
	f, err := parseText(t, mcpGoodFile)
	if err != nil {
		t.Fatal(err)
	}
	got := mcpSensitive(f.LookupMCP("fetch").def())
	want := `MCP server fetch: runs "uvx" "mcp-server-fetch" "--verbose" in a helper sandbox of the template "ghcr.io/example/fetch:1" that can connect to "api.github.com", with the secrets github`
	if got != want {
		t.Fatalf("Sensitive\n%s\nwant\n%s", got, want)
	}
	got = mcpSensitive(f.LookupMCP("search").def())
	want = "MCP server search: connects to https://search.example.com with the secret search-key; it can send sampling requests to the agent; only for the agents claude"
	if got != want {
		t.Fatalf("Sensitive\n%s\nwant\n%s", got, want)
	}
}

// noMCPTransport answers the list of MCP servers as a daemon with no MCP
// gateway, and sends the other requests to rt.
type noMCPTransport struct{ rt http.RoundTripper }

func (n noMCPTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/v1/mcp/servers" {
		body := `{"code":"unavailable","message":"the MCP gateway of the daemon is not available"}`
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 Service Unavailable", Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
			Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)),
			ContentLength: int64(len(body)), Request: r}, nil
	}
	return n.rt.RoundTrip(r)
}

// noMCPClient returns a client of the fake daemon that has no MCP gateway.
func (e *testEnv) noMCPClient(t *testing.T) *client.Client {
	t.Helper()
	rt := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", e.srv.Socket)
	}}
	t.Cleanup(rt.CloseIdleConnections)
	c, err := client.New(e.srv.Host(), client.WithHTTPClient(&http.Client{Transport: noMCPTransport{rt}}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPlanDisplay(t *testing.T) {
	e := newTestEnv(t)
	f := e.load(t, "version: 1\nsandboxes:\n  web:\n    agent: claude\n    name: claude-web\n    display: 1024x768\n  plain:\n    agent: claude\n    name: plain\n")
	it := e.plan(t, f).Item("web")
	if d := it.Request.Display; d == nil || d.Width != 1024 || d.Height != 768 {
		t.Fatalf("request display %+v", d)
	}
	var texts []string
	for _, c := range it.Changes() {
		texts = append(texts, c.Text)
	}
	if !hasText(texts, "with a display of 1024x768") {
		t.Errorf("Changes %q has no display", texts)
	}
	if d := e.plan(t, f).Item("plain").Request.Display; d != nil {
		t.Errorf("an entry with no display sent %+v", d)
	}

	// The display is fixed at create, so another size is drift.
	e.srv.AddSandbox(api.Sandbox{Name: "claude-web", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct,
		Labels: labels(f, "web"), Display: &api.DisplaySize{Width: 800, Height: 600}})
	e.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "claude", Workspace: ptr(e.dir), Mode: api.Direct,
		Labels: labels(f, "plain"), Display: &api.DisplaySize{Width: 1280, Height: 800}})
	p := e.plan(t, f)
	for key, want := range map[string]string{"web": "1024x768 800x600", "plain": "none 1280x800"} {
		var got []string
		for _, d := range p.Item(key).Drift {
			if d.Field == "display" {
				got = append(got, d.File, d.Sandbox)
			}
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: display drift %q, want %q (all: %+v)", key, got, want, p.Item(key).Drift)
		}
	}
}

// TestCustomSecretHosts checks a custom secret with more than one host, a
// wildcard and places: the validation, the text of the plan and the
// definition for the daemon.
func TestCustomSecretHosts(t *testing.T) {
	c := CustomSecret{Host: "api.example.com", Hosts: []string{"*.example.net:8443"}, In: []string{"header", "body"}}
	spec := customSpec(c)
	if spec.Host != nil || !slices.Equal(*spec.Hosts, []string{"api.example.com", "*.example.net:8443"}) || !slices.Equal(*spec.Places, []api.SecretPlace{"header", "body"}) {
		t.Errorf("spec = %+v", spec)
	}
	if got, want := customText(specHosts(spec), specPlaces(spec)), `the hosts "api.example.com", "*.example.net:8443" in the header and the body`; strings.ReplaceAll(got, `"`, "") != strings.ReplaceAll(want, `"`, "") {
		t.Errorf("text = %s, want %s", got, want)
	}
	// An older daemon knows only host.
	if spec := customSpec(CustomSecret{Host: "api.example.com"}); spec.Host == nil || spec.Hosts != nil || spec.Places != nil {
		t.Errorf("one host: %+v", spec)
	}
	if spec := customSpec(CustomSecret{Host: "*.example.com"}); spec.Host != nil {
		t.Errorf("a wildcard in host: %+v", spec)
	}

	have := func(hosts []string, places ...api.SecretPlace) []api.Secret {
		return []api.Secret{{Scope: "web", Name: "tok", Kind: api.SecretKindCustom, Hosts: &hosts, Places: &places, Env: &[]string{"TOK"}, Store: ptr("file")}}
	}
	for _, tt := range []struct {
		name    string
		want    CustomSecret
		have    []api.Secret
		changed bool
	}{
		{"same hosts in another order", CustomSecret{Hosts: []string{"b.example", "A.example."}}, have([]string{"a.example", "b.example"}, "header"), false},
		{"other host", CustomSecret{Hosts: []string{"b.example", "c.example"}}, have([]string{"a.example", "b.example"}, "header"), true},
		{"no places in the file", CustomSecret{Host: "a.example"}, have([]string{"a.example"}, "header", "query", "body"), false},
		{"same places", CustomSecret{Host: "a.example", In: []string{"body", "header"}}, have([]string{"a.example"}, "header", "body"), false},
		{"other places", CustomSecret{Host: "a.example", In: []string{"body"}}, have([]string{"a.example"}, "header"), true},
	} {
		s := &Spec{Secrets: Secrets{Custom: map[string]CustomSecret{"tok": tt.want}}}
		if got := len(diffSecrets(s, "web", tt.have)) > 0; got != tt.changed {
			t.Errorf("%s: changed %v, want %v", tt.name, got, tt.changed)
		}
	}
}
