package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// demo fills the fake daemon with demo data and sends demo events.
type demo struct {
	fake *clienttest.Server
	now  time.Time
	n    int
}

func newDemo(fake *clienttest.Server, now time.Time) *demo {
	return &demo{fake: fake, now: now.UTC().Truncate(time.Second)}
}

func ptr[T any](v T) *T { return &v }

// agentTemplate returns the reference of an official agent template of this
// version, so that the app shows the agent as ready.
func agentTemplate(name string) string {
	ref, err := officialtemplates.RefFor(name, officialtemplates.DefaultBaseImage())
	if err != nil {
		panic(err)
	}
	return ref
}

// The IDs of the demo sandboxes.
// The screen size of the display of the demo sandbox claude-my-app.
const (
	demoDisplayWidth  = 1280
	demoDisplayHeight = 800
)

const (
	idClaude = "5a1d0c0ffee1"
	idCodex  = "5a1d0c0ffee2"
	idGemini = "5a1d0c0ffee3"
	idShell  = "5a1d0c0ffee4"
)

// demoHosts are the hosts of the demo network events.
var demoHosts = []struct {
	host     string
	port     int
	decision api.NetworkRecordDecision
	rule     string
}{
	{"api.anthropic.com", 443, api.NetworkRecordDecisionAllow, "preset:anthropic"},
	{"registry.npmjs.org", 443, api.NetworkRecordDecisionAllow, "preset:npm"},
	{"github.com", 443, api.NetworkRecordDecisionAllow, "preset:github"},
	{"telemetry.example.net", 443, api.NetworkRecordDecisionDeny, "builtin:default"},
	{"pypi.org", 443, api.NetworkRecordDecisionAllow, "preset:pypi"},
	{"203.0.113.7", 22, api.NetworkRecordDecisionDeny, "builtin:default"},
}

// load adds the demo sandboxes, templates, rules, network records and
// secrets, and sets the demo shell as the command of the terminal
// sessions.
func (d *demo) load() {
	gib := int64(1 << 30)
	started := d.now.Add(-42 * time.Minute)
	d.fake.AddSandbox(api.Sandbox{
		Id: idClaude, Name: "claude-my-app", Agent: "claude", Backend: "gvisor",
		State: api.SandboxStateRunning, Mode: api.Direct, CreatedAt: d.now.Add(-2 * time.Hour), StartedAt: &started,
		Workspace: ptr("/home/demo/src/my-app"), Workdir: ptr("/home/demo/src/my-app"),
		Mounts:           []api.Mount{{Source: "/home/demo/src/my-app", Destination: "/home/demo/src/my-app"}},
		Resources:        api.Resources{Cpus: ptr(4), MemoryBytes: ptr(8 * gib), DiskBytes: ptr(20 * gib)},
		MemoryUsageBytes: ptr(int64(1536) << 20),
		Services:         &[]string{"anthropic", "github"},
		Template:         api.TemplateRef{Ref: agentTemplate("claude-code")},
		Ports: &[]api.Port{{
			GuestPort: 3000, HostPort: 3000, HostIp: ptr("127.0.0.1"),
			Protocol: ptr(api.PortProtocolTcp), State: ptr(api.PortStateListening), Sandbox: ptr("claude-my-app"),
		}},
		Display: &api.DisplaySize{Width: demoDisplayWidth, Height: demoDisplayHeight},
	})
	d.fake.AddSandbox(api.Sandbox{
		Id: idCodex, Name: "codex-api", Agent: "codex", Backend: "libkrun",
		State: api.SandboxStateRunning, Mode: api.Review, CreatedAt: d.now.Add(-26 * time.Hour), StartedAt: &started,
		Workspace:        ptr("/home/demo/src/api"),
		Mounts:           []api.Mount{{Source: "/home/demo/src/api", Destination: "/home/demo/src/api", Review: ptr(true)}},
		Resources:        api.Resources{Cpus: ptr(2), MemoryBytes: ptr(4 * gib)},
		MemoryUsageBytes: ptr(int64(812) << 20),
		Services:         &[]string{"openai"},
		Template:         api.TemplateRef{Ref: agentTemplate("codex")},
	})
	d.fake.AddSandbox(api.Sandbox{
		Id: idGemini, Name: "gemini-docs", Agent: "gemini", Backend: "gvisor",
		State: api.SandboxStateStopped, Mode: api.Clone, CreatedAt: d.now.Add(-72 * time.Hour),
		Workspace: ptr("/home/demo/src/docs"),
		Template:  api.TemplateRef{Ref: agentTemplate("gemini")},
	})
	d.fake.AddSandbox(api.Sandbox{
		Id: idShell, Name: "shell-scratch", Agent: "shell", Backend: "gvisor",
		State: api.SandboxStateError, Mode: api.Mountless, CreatedAt: d.now.Add(-5 * time.Minute),
		Error:    ptr("The sandbox stopped: the disk limit (2 GiB) is full."),
		Template: api.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/base:1"},
	})
	// The display of claude-my-app shows the demo desktop.
	d.fake.SetDisplayHandler(func(sandbox string, c net.Conn) {
		_ = serveDemoDisplay(demoDisplayWidth, demoDisplayHeight, sandbox+":99 (demo)", c)
	})

	d.fake.Lock()
	defer d.fake.Unlock()
	d.fake.ExecFunc = demoExec
	d.fake.CPUUsage[idClaude] = int64(95 * time.Second)
	d.fake.CPUUsage[idCodex] = int64(12 * time.Second)
	d.fake.Templates = []api.Template{
		{Id: "sha256-c1a0de", Ref: agentTemplate("claude-code"), Digest: "sha256:c1a0de0000000000000000000000000000000000000000000000000000000001", Agent: ptr("claude"), SizeBytes: 912 << 20, PulledAt: d.now.Add(-48 * time.Hour), InUse: true},
		{Id: "sha256-c0de20", Ref: agentTemplate("codex"), Digest: "sha256:c0de200000000000000000000000000000000000000000000000000000000002", Agent: ptr("codex"), SizeBytes: 875 << 20, PulledAt: d.now.Add(-30 * time.Hour), InUse: true},
		{Id: "sha256-6e1111", Ref: agentTemplate("gemini"), Digest: "sha256:6e11110000000000000000000000000000000000000000000000000000000003", Agent: ptr("gemini"), SizeBytes: 901 << 20, PulledAt: d.now.Add(-80 * time.Hour), InUse: true},
		{Id: "sha256-ba5e00", Ref: "ghcr.io/itbm-labs/sandpit/base:1", Digest: "sha256:ba5e000000000000000000000000000000000000000000000000000000000004", SizeBytes: 402 << 20, PulledAt: d.now.Add(-80 * time.Hour), InUse: true},
	}
	d.fake.Rules = []api.PolicyRule{
		{Id: "r-user-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"*.internal.example.com"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-user-2", Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"telemetry.example.net"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-sb-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"pypi.org"}, Source: api.PolicyRuleSourceApproval, Sandbox: ptr("claude-my-app")},
	}
	for i, h := range demoHosts {
		d.fake.LogRecords = append(d.fake.LogRecords, d.record(h.host, h.port, h.decision, h.rule, d.now.Add(time.Duration(i-len(demoHosts))*time.Minute)))
	}
	d.fake.Secrets["global/anthropic"] = api.Secret{Scope: "global", Name: "anthropic", Kind: api.SecretKindService, Env: &[]string{"ANTHROPIC_API_KEY"}, Hosts: &[]string{"api.anthropic.com"}, Store: ptr("file"), UpdatedAt: ptr(d.now.Add(-24 * time.Hour))}
	d.fake.Secrets["global/github"] = api.Secret{Scope: "global", Name: "github", Kind: api.SecretKindService, Env: &[]string{"GH_TOKEN", "GITHUB_TOKEN"}, Hosts: &[]string{"api.github.com", "github.com"}, Store: ptr("file"), UpdatedAt: ptr(d.now.Add(-24 * time.Hour))}
	d.fake.Policy.Approvals = api.ApprovalSettings{Enabled: true, TimeoutSeconds: 60}
	d.fake.Info.Approvals = d.fake.Policy.Approvals
}

// record returns a demo network record.
func (d *demo) record(host string, port int, decision api.NetworkRecordDecision, rule string, at time.Time) api.NetworkRecord {
	r := api.NetworkRecord{
		Sandbox: "claude-my-app", Host: host, Port: port, Decision: decision, RuleId: rule,
		PathType: api.PathTypeIntercepted, Time: at,
	}
	if port == 22 {
		r.PathType = api.PathTypeTcp
		r.Ip, r.Host = ptr(host), ""
	}
	if decision == api.NetworkRecordDecisionDeny {
		r.Reason = ptr("No rule allows this host.")
	}
	return r
}

// addApproval adds a network approval that waits, and sends its event.
func (d *demo) addApproval() {
	a := api.Approval{
		Id: "ap-demo-1", Kind: ptr(api.ApprovalKindNetwork), Sandbox: "claude-my-app",
		Host: "api.example.org", Port: 443, Ip: ptr("198.51.100.20"),
		PathType:  ptr(api.PathTypeIntercepted),
		Process:   &api.ProcessInfo{Pid: ptr(4242), Command: ptr("node /usr/local/bin/claude"), User: ptr("demo")},
		CreatedAt: d.now, ExpiresAt: d.now.Add(time.Hour),
	}
	d.fake.Lock()
	d.fake.Approvals = append(d.fake.Approvals, a)
	d.fake.Unlock()
	d.fake.Publish("approval.requested", a.Sandbox, toMap(a))
}

// tick sends a demo network event and adds CPU time to the running demo
// sandboxes at each interval, until ctx ends.
func (d *demo) tick(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			d.step(now)
		}
	}
}

// step sends one demo network event.
func (d *demo) step(now time.Time) {
	h := demoHosts[d.n%len(demoHosts)]
	d.n++
	r := d.record(h.host, h.port, h.decision, h.rule, now.UTC())
	d.fake.Lock()
	d.fake.LogRecords = append(d.fake.LogRecords, r)
	if len(d.fake.LogRecords) > 1000 {
		d.fake.LogRecords = d.fake.LogRecords[len(d.fake.LogRecords)-1000:]
	}
	d.fake.CPUUsage[idClaude] += int64(1500 * time.Millisecond)
	d.fake.CPUUsage[idCodex] += int64(200 * time.Millisecond)
	d.fake.Unlock()
	d.fake.Publish("network.decision", r.Sandbox, toMap(r))
}

// toMap converts an API value to the data of an event.
func toMap(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("marshal demo data: %v", err))
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		panic(fmt.Sprintf("unmarshal demo data: %v", err))
	}
	return m
}
