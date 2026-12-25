package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// The test data of the fake. The values are fixed, so that the SDK tests
// can check them. Only the approval of --approval and the test events have
// the time of the run.

// fixtureTime is the base time of the test data.
var fixtureTime = time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)

// The IDs and the names of the test sandboxes.
const (
	idClaude   = "5d6b0c000001"
	idCodex    = "5d6b0c000002"
	idShell    = "5d6b0c000003"
	nameClaude = "sdk-claude"
	nameCodex  = "sdk-codex"
	nameShell  = "sdk-shell"
)

// The file of the test data: GET /v1/sandboxes/{id}/files with this path
// gives a tar stream with one file, for each sandbox that runs.
const (
	fixtureFilePath = "/home/sdk/hello.txt"
	fixtureFileName = "hello.txt"
	fixtureFileText = "hello from the SDK fake\n"
)

// testHosts are the hosts of the test network events.
var testHosts = []struct {
	host     string
	port     int
	decision api.NetworkRecordDecision
	rule     string
}{
	{"api.anthropic.com", 443, api.NetworkRecordDecisionAllow, "preset:anthropic"},
	{"github.com", 443, api.NetworkRecordDecisionAllow, "preset:github"},
	{"telemetry.example.net", 443, api.NetworkRecordDecisionDeny, "builtin:default"},
	{"registry.npmjs.org", 443, api.NetworkRecordDecisionAllow, "preset:npm"},
}

// maxLogRecords is the largest number of network records that the fake
// keeps when it sends test events.
const maxLogRecords = 1000

func ptr[T any](v T) *T { return &v }

// loadFixtures adds the test sandboxes, templates, rules, network records,
// secrets and the test file to the fake.
func loadFixtures(fake *clienttest.Server) {
	gib := int64(1 << 30)
	started := fixtureTime.Add(-30 * time.Minute)
	fake.AddSandbox(api.Sandbox{
		Id: idClaude, Name: nameClaude, Agent: "claude", Backend: "gvisor",
		State: api.SandboxStateRunning, Mode: api.Direct,
		CreatedAt: fixtureTime.Add(-2 * time.Hour), StartedAt: &started,
		Workspace: ptr("/home/sdk/src/app"), Workdir: ptr("/home/sdk/src/app"),
		Mounts:    []api.Mount{{Source: "/home/sdk/src/app", Destination: "/home/sdk/src/app"}},
		Labels:    &map[string]string{"project": "app"},
		Resources: api.Resources{Cpus: ptr(2), MemoryBytes: ptr(4 * gib), DiskBytes: ptr(20 * gib)},
		Services:  &[]string{"anthropic", "github"},
		Template:  api.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/claude-code:1"},
		Ports: &[]api.Port{{
			GuestPort: 3000, HostPort: 3000, HostIp: ptr("127.0.0.1"),
			Protocol: ptr(api.PortProtocolTcp), State: ptr(api.PortStateListening), Sandbox: ptr(nameClaude),
		}},
		Display: &api.DisplaySize{Width: 1280, Height: 800},
	})
	fake.AddSandbox(api.Sandbox{
		Id: idCodex, Name: nameCodex, Agent: "codex", Backend: "gvisor",
		State: api.SandboxStateStopped, Mode: api.Review, CreatedAt: fixtureTime.Add(-26 * time.Hour),
		Workspace: ptr("/home/sdk/src/api"),
		Mounts:    []api.Mount{{Source: "/home/sdk/src/api", Destination: "/home/sdk/src/api", Review: ptr(true)}},
		Services:  &[]string{"openai"},
		Template:  api.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/codex:1"},
	})
	fake.AddSandbox(api.Sandbox{
		Id: idShell, Name: nameShell, Agent: "shell", Backend: "gvisor",
		State: api.SandboxStateError, Mode: api.Mountless, CreatedAt: fixtureTime.Add(-5 * time.Minute),
		Error:    ptr("The sandbox stopped: the disk limit (2 GiB) is full."),
		Template: api.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/base:1"},
	})

	fake.Lock()
	defer fake.Unlock()
	fake.Models = map[string][]api.ModelInfo{"ollama": {{Name: "coder:30b", ContextWindow: ptr(65536)}, {Name: "tiny:latest"}}}
	fake.CPUUsage[idClaude] = int64(42 * time.Second)
	fake.Logs = map[string][]api.SandboxLogEntry{idClaude: {
		{Source: api.LogSourceHelper, Time: &started, Message: "level=INFO msg=\"the sandbox runs\""},
		{Source: api.LogSourceAgent, Time: ptr(started.Add(time.Second)), Message: "Welcome back."},
		{Source: api.LogSourceAgent, Time: ptr(started.Add(2 * time.Second)), Message: "All tests pass."},
	}}
	fake.Templates = []api.Template{
		{Id: "sha256-c1a0de", Ref: "ghcr.io/itbm-labs/sandpit/claude-code:1", Digest: "sha256:c1a0de0000000000000000000000000000000000000000000000000000000001", Agent: ptr("claude"), SizeBytes: 912 << 20, PulledAt: fixtureTime.Add(-48 * time.Hour), InUse: true},
		{Id: "sha256-c0de20", Ref: "ghcr.io/itbm-labs/sandpit/codex:1", Digest: "sha256:c0de200000000000000000000000000000000000000000000000000000000002", Agent: ptr("codex"), SizeBytes: 875 << 20, PulledAt: fixtureTime.Add(-30 * time.Hour), InUse: true},
		{Id: "sha256-ba5e00", Ref: "ghcr.io/itbm-labs/sandpit/base:1", Digest: "sha256:ba5e000000000000000000000000000000000000000000000000000000000003", SizeBytes: 402 << 20, PulledAt: fixtureTime.Add(-80 * time.Hour), InUse: true},
	}
	fake.Rules = []api.PolicyRule{
		{Id: "r-user-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"*.internal.example.com"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-user-2", Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"telemetry.example.net"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-sb-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"pypi.org"}, Source: api.PolicyRuleSourceApproval, Sandbox: ptr(nameClaude)},
	}
	for i, h := range testHosts[:3] {
		fake.LogRecords = append(fake.LogRecords, record(h.host, h.port, h.decision, h.rule, fixtureTime.Add(time.Duration(i-3)*time.Minute)))
	}
	fake.Secrets["user/anthropic"] = api.Secret{Scope: "user", Name: "anthropic", Kind: api.SecretKindService, Env: &[]string{"ANTHROPIC_API_KEY"}, Hosts: &[]string{"api.anthropic.com"}, Store: ptr("file"), UpdatedAt: ptr(fixtureTime.Add(-24 * time.Hour))}
	fake.Secrets["user/github"] = api.Secret{Scope: "user", Name: "github", Kind: api.SecretKindService, Env: &[]string{"GH_TOKEN", "GITHUB_TOKEN"}, Hosts: &[]string{"api.github.com", "github.com"}, Store: ptr("file"), UpdatedAt: ptr(fixtureTime.Add(-24 * time.Hour))}
	fake.Files["*:"+fixtureFilePath] = fixtureTar()
}

// fixtureTar returns the tar stream of the test file.
func fixtureTar() []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	hdr := &tar.Header{
		Name: fixtureFileName, Mode: 0o644, Size: int64(len(fixtureFileText)),
		ModTime: fixtureTime, Typeflag: tar.TypeReg, Format: tar.FormatPAX,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		panic(fmt.Sprintf("write the test tar header: %v", err))
	}
	if _, err := tw.Write([]byte(fixtureFileText)); err != nil {
		panic(fmt.Sprintf("write the test tar data: %v", err))
	}
	if err := tw.Close(); err != nil {
		panic(fmt.Sprintf("close the test tar stream: %v", err))
	}
	return b.Bytes()
}

// record returns a network record of the sandbox sdk-claude.
func record(host string, port int, decision api.NetworkRecordDecision, rule string, at time.Time) api.NetworkRecord {
	r := api.NetworkRecord{
		Sandbox: nameClaude, Host: host, Port: port, Decision: decision, RuleId: rule,
		PathType: api.PathTypeIntercepted, Time: at,
	}
	if decision == api.NetworkRecordDecisionDeny {
		r.Reason = ptr("No rule allows this host.")
	}
	return r
}

// approvalID is the ID of the approval of --approval.
const approvalID = "ap-sdk-1"

// addApproval turns the approvals on, adds a network approval that waits,
// and sends its event. The approval expires one hour after now.
func addApproval(fake *clienttest.Server, now time.Time) {
	now = now.UTC().Truncate(time.Second)
	a := api.Approval{
		Id: approvalID, Kind: ptr(api.ApprovalKindNetwork), Sandbox: nameClaude,
		Host: "api.example.org", Port: 443, Ip: ptr("198.51.100.20"),
		PathType:  ptr(api.PathTypeIntercepted),
		Process:   &api.ProcessInfo{Pid: ptr(4242), Command: ptr("node /usr/local/bin/claude"), User: ptr("sdk")},
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	fake.Lock()
	fake.Policy.Approvals = api.ApprovalSettings{Enabled: true, TimeoutSeconds: 3600}
	fake.Info.Approvals = fake.Policy.Approvals
	fake.Approvals = append(fake.Approvals, a)
	fake.Unlock()
	fake.Publish("approval.requested", a.Sandbox, toMap(a))
}

// tick sends a test network event at each interval, until ctx ends. With
// agentStates, it also changes the state of an agent each time.
func (d *daemon) tick(ctx context.Context, every time.Duration, agentStates bool) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			d.step(now)
			if agentStates {
				d.stepAgent()
			}
		}
	}
}

// stepAgent changes the state of the agent of the sandbox sdk-claude, and
// sends its agent.state event.
func (d *daemon) stepAgent() {
	state := api.AgentStateWorking
	if d.n%2 == 0 {
		state = api.AgentStateFinished
	}
	d.fake.SetAgentState(idClaude, api.AgentStatus{State: state})
}

// step adds one network record, and sends its network.decision event.
func (d *daemon) step(now time.Time) {
	h := testHosts[d.n%len(testHosts)]
	d.n++
	r := record(h.host, h.port, h.decision, h.rule, now.UTC())
	d.fake.Lock()
	d.fake.LogRecords = append(d.fake.LogRecords, r)
	if len(d.fake.LogRecords) > maxLogRecords {
		d.fake.LogRecords = d.fake.LogRecords[len(d.fake.LogRecords)-maxLogRecords:]
	}
	d.fake.CPUUsage[idClaude] += int64(time.Second)
	d.fake.Unlock()
	d.fake.Publish("network.decision", r.Sandbox, toMap(r))
}

// toMap converts an API value to the data of an event.
func toMap(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("marshal the test data: %v", err))
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		panic(fmt.Sprintf("unmarshal the test data: %v", err))
	}
	return m
}
