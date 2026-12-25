//go:build desktope2e && linux

package e2e

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The IDs and names of the demo sandboxes.
const (
	idClaude   = "5a1d0c0ffee1"
	idCodex    = "5a1d0c0ffee2"
	idGemini   = "5a1d0c0ffee3"
	idShell    = "5a1d0c0ffee4"
	nameClaude = "claude-my-app"
	nameCodex  = "codex-api"
)

func ptr[T any](v T) *T { return &v }

// newFake starts a fake daemon with the demo data. It stops at the end of
// the test.
func newFake(t testing.TB) *clienttest.Server {
	t.Helper()
	f := clienttest.New(t)
	loadDemo(f, time.Now())
	return f
}

// agentTemplate returns the reference of an official agent template of this
// version, so that the app shows the agent as ready.
func agentTemplate(name string) string {
	ref, err := officialtemplates.RefFor(name, officialtemplates.DefaultBaseImage())
	if err != nil {
		panic(err)
	}
	return ref
}

// loadDemo adds the demo sandboxes, templates, rules, network records,
// secrets and review changes to a fake daemon.
func loadDemo(f *clienttest.Server, now time.Time) {
	now = now.UTC().Truncate(time.Second)
	gib := int64(1 << 30)
	started := now.Add(-42 * time.Minute)
	f.AddSandbox(api.Sandbox{
		Id: idClaude, Name: nameClaude, Agent: "claude", Backend: "gvisor",
		State: api.SandboxStateRunning, Mode: api.Direct, CreatedAt: now.Add(-2 * time.Hour), StartedAt: &started,
		Workspace: ptr("/home/demo/src/my-app"), Workdir: ptr("/home/demo/src/my-app"),
		Mounts:           []api.Mount{{Source: "/home/demo/src/my-app", Destination: "/home/demo/src/my-app"}},
		Resources:        api.Resources{Cpus: ptr(4), MemoryBytes: ptr(8 * gib), DiskBytes: ptr(20 * gib)},
		MemoryUsageBytes: ptr(int64(1536) << 20),
		DiskUsageBytes:   ptr(int64(2300) << 20),
		Services:         &[]string{"anthropic", "github"},
		Template:         api.TemplateRef{Ref: agentTemplate("claude-code")},
		Ports: &[]api.Port{{
			GuestPort: 3000, HostPort: 3000, HostIp: ptr("127.0.0.1"),
			Protocol: ptr(api.PortProtocolTcp), State: ptr(api.PortStateListening), Sandbox: ptr(nameClaude),
		}},
	})
	f.AddSandbox(api.Sandbox{
		Id: idCodex, Name: nameCodex, Agent: "codex", Backend: "gvisor",
		State: api.SandboxStateRunning, Mode: api.Review, CreatedAt: now.Add(-26 * time.Hour), StartedAt: &started,
		Workspace:        ptr("/home/demo/src/api"),
		Mounts:           []api.Mount{{Source: "/home/demo/src/api", Destination: "/home/demo/src/api", Review: ptr(true)}},
		Resources:        api.Resources{Cpus: ptr(2), MemoryBytes: ptr(4 * gib)},
		MemoryUsageBytes: ptr(int64(812) << 20),
		Services:         &[]string{"openai"},
		Template:         api.TemplateRef{Ref: agentTemplate("codex")},
	})
	f.AddSandbox(api.Sandbox{
		Id: idGemini, Name: "gemini-docs", Agent: "gemini", Backend: "gvisor",
		State: api.SandboxStateStopped, Mode: api.Clone, CreatedAt: now.Add(-72 * time.Hour),
		Workspace: ptr("/home/demo/src/docs"),
		Template:  api.TemplateRef{Ref: agentTemplate("gemini")},
	})
	f.AddSandbox(api.Sandbox{
		Id: idShell, Name: "shell-scratch", Agent: "shell", Backend: "gvisor",
		State: api.SandboxStateStopped, Mode: api.Mountless, CreatedAt: now.Add(-5 * time.Minute),
		Template: api.TemplateRef{Ref: "ghcr.io/itbm-labs/sandpit/base:1"},
	})
	f.SetReview(idCodex, api.ReviewDiff{Changes: []api.ReviewChange{
		{
			Path: "internal/server/handler.go", Kind: api.ReviewChangeKindModified,
			Old:          &api.ReviewSide{Type: api.ReviewSideTypeFile, Mode: ptr(0o644), Size: ptr(int64(2048))},
			New:          &api.ReviewSide{Type: api.ReviewSideTypeFile, Mode: ptr(0o644), Size: ptr(int64(2190))},
			LinesAdded:   ptr(6),
			LinesDeleted: ptr(2),
			OldDigest:    ptr("sha256:1111111111111111111111111111111111111111111111111111111111111111"),
			NewDigest:    ptr("sha256:2222222222222222222222222222222222222222222222222222222222222222"),
		},
		{
			Path: "internal/server/handler_test.go", Kind: api.ReviewChangeKindAdded,
			New:        &api.ReviewSide{Type: api.ReviewSideTypeFile, Mode: ptr(0o644), Size: ptr(int64(812))},
			LinesAdded: ptr(31),
			NewDigest:  ptr("sha256:3333333333333333333333333333333333333333333333333333333333333333"),
		},
		{
			Path: "docs/old-notes.md", Kind: api.ReviewChangeKindDeleted,
			Old:          &api.ReviewSide{Type: api.ReviewSideTypeFile, Mode: ptr(0o644), Size: ptr(int64(304))},
			LinesDeleted: ptr(12),
			OldDigest:    ptr("sha256:4444444444444444444444444444444444444444444444444444444444444444"),
		},
	}}, demoPatch)

	f.Lock()
	defer f.Unlock()
	f.CPUUsage[idClaude] = int64(95 * time.Second)
	f.CPUUsage[idCodex] = int64(12 * time.Second)
	f.Templates = []api.Template{
		{Id: "sha256-c1a0de", Ref: agentTemplate("claude-code"), Digest: "sha256:c1a0de0000000000000000000000000000000000000000000000000000000001", Agent: ptr("claude"), SizeBytes: 912 << 20, PulledAt: now.Add(-48 * time.Hour), InUse: true},
		{Id: "sha256-c0de20", Ref: agentTemplate("codex"), Digest: "sha256:c0de200000000000000000000000000000000000000000000000000000000002", Agent: ptr("codex"), SizeBytes: 875 << 20, PulledAt: now.Add(-30 * time.Hour), InUse: true},
		{Id: "sha256-6e1111", Ref: agentTemplate("gemini"), Digest: "sha256:6e11110000000000000000000000000000000000000000000000000000000003", Agent: ptr("gemini"), SizeBytes: 901 << 20, PulledAt: now.Add(-80 * time.Hour), InUse: true},
		{Id: "sha256-ba5e00", Ref: "ghcr.io/itbm-labs/sandpit/base:1", Digest: "sha256:ba5e000000000000000000000000000000000000000000000000000000000004", SizeBytes: 402 << 20, PulledAt: now.Add(-80 * time.Hour), InUse: true},
	}
	f.Rules = []api.PolicyRule{
		{Id: "r-user-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"*.internal.example.com"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-user-2", Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"telemetry.example.net"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-sb-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"pypi.org"}, Source: api.PolicyRuleSourceApproval, Sandbox: ptr(nameClaude)},
	}
	for i, h := range []struct {
		host     string
		decision api.NetworkRecordDecision
		rule     string
	}{
		{"api.anthropic.com", api.NetworkRecordDecisionAllow, "preset:anthropic"},
		{"registry.npmjs.org", api.NetworkRecordDecisionAllow, "preset:npm"},
		{"github.com", api.NetworkRecordDecisionAllow, "preset:github"},
		{"telemetry.example.net", api.NetworkRecordDecisionDeny, "r-user-2"},
		{"pypi.org", api.NetworkRecordDecisionAllow, "r-sb-1"},
		{"downloads.example.org", api.NetworkRecordDecisionDeny, "preset:default-deny"},
	} {
		r := api.NetworkRecord{
			Sandbox: nameClaude, Host: h.host, Port: 443, Decision: h.decision, RuleId: h.rule,
			PathType: api.PathTypeIntercepted, Time: now.Add(time.Duration(i-6) * time.Minute),
		}
		if h.decision == api.NetworkRecordDecisionAllow {
			r.BytesSent, r.BytesReceived = ptr(int64(i+1)*48<<10), ptr(int64(i+2)*310<<10)
		}
		if h.decision == api.NetworkRecordDecisionDeny {
			r.Reason = ptr("No rule allows this host.")
		}
		f.LogRecords = append(f.LogRecords, r)
	}
	f.Secrets["global/anthropic"] = api.Secret{Scope: "global", Name: "anthropic", Kind: api.SecretKindService, Env: &[]string{"ANTHROPIC_API_KEY"}, Hosts: &[]string{"api.anthropic.com"}, Store: ptr("file"), UpdatedAt: ptr(now.Add(-24 * time.Hour))}
	f.Secrets["global/github"] = api.Secret{Scope: "global", Name: "github", Kind: api.SecretKindService, Env: &[]string{"GH_TOKEN", "GITHUB_TOKEN"}, Hosts: &[]string{"api.github.com", "github.com"}, Store: ptr("file"), UpdatedAt: ptr(now.Add(-24 * time.Hour))}
	f.Policy.Approvals = api.ApprovalSettings{Enabled: true, TimeoutSeconds: 60}
	f.Info.Approvals = f.Policy.Approvals
}

// addDemoCheckpoints adds checkpoints to the first demo sandbox.
func addDemoCheckpoints(f *clienttest.Server) {
	now := time.Now().UTC().Truncate(time.Second)
	cp := func(id, name string, reason api.CheckpointReason, age time.Duration, mib int64, files int) api.Checkpoint {
		c := api.Checkpoint{
			Id: id, Reason: reason, CreatedAt: now.Add(-age),
			Disk:      &api.CheckpointDisk{Bytes: mib << 20, Shared: ptr(true)},
			Workspace: &api.CheckpointWorkspace{Bytes: 3 << 20, Files: files, Path: "/home/demo/src/my-app"},
		}
		if name != "" {
			c.Name = &name
		}
		return c
	}
	f.SetCheckpoints(
		idClaude,
		cp("cp-91c3d4e0", "", api.CheckpointReasonRun, 100*time.Minute, 38, 204),
		cp("cp-5b1f0a72", "before-refactor", api.CheckpointReasonManual, 40*time.Minute, 50, 212),
		cp("cp-2c9e7d10", "tests-green", api.CheckpointReasonManual, 12*time.Minute, 62, 219),
	)
}

// addDemoMCP adds MCP servers to a fake daemon: one with a secret, one that
// needs a login, and one of an environment file that waits for approval.
func addDemoMCP(f *clienttest.Server) {
	f.AddMCPServer(api.McpServer{
		Name: ptr("github"), Scope: ptr("global"), Transport: api.McpTransportHTTP,
		Url:  ptr("https://api.githubcopilot.com/mcp/"),
		Auth: &api.McpAuth{Secret: ptr("github"), Kind: ptr(api.McpAuthKindBearer)},
	})
	f.AddMCPServer(api.McpServer{
		Name: ptr("linear"), Scope: ptr("global"), Transport: api.McpTransportHTTP,
		Url:  ptr("https://mcp.linear.app/mcp"),
		Auth: &api.McpAuth{Oauth: ptr(true)},
	})
	f.AddMCPServer(api.McpServer{
		Name: ptr("files"), Scope: ptr(nameClaude), Source: ptr(api.McpServerSourceEnv), Approved: ptr(false),
		Transport: api.McpTransportStdio,
		Command:   &[]string{"npx", "-y", "@modelcontextprotocol/server-filesystem", "/home/demo/src/my-app"},
		Secrets:   &map[string]string{"API_TOKEN": "files-token"},
	})
}

// demoPatch is the patch of the review changes of the demo.
const demoPatch = `diff --git a/internal/server/handler.go b/internal/server/handler.go
--- a/internal/server/handler.go
+++ b/internal/server/handler.go
@@ -40,8 +40,12 @@ func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
 	if r.Method != http.MethodGet {
-		http.Error(w, "bad method", http.StatusBadRequest)
-		return
+		w.Header().Set("Allow", http.MethodGet)
+		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
+		return
 	}
+	if r.URL.Path == "/healthz" {
+		w.WriteHeader(http.StatusNoContent)
+		return
+	}
 	h.next.ServeHTTP(w, r)
 }
`

// addApproval adds an approval that waits to a fake daemon, and sends its
// event.
func addApproval(f *clienttest.Server, a api.Approval) {
	f.Lock()
	f.Approvals = append(f.Approvals, a)
	f.Unlock()
	f.Publish("approval.requested", a.Sandbox, toMap(a))
}

// networkApproval returns a network approval of the demo.
func networkApproval(id, host, command string) api.Approval {
	now := time.Now().UTC().Truncate(time.Second)
	return api.Approval{
		Id: id, Kind: ptr(api.ApprovalKindNetwork), Sandbox: nameClaude,
		Host: host, Port: 443, Ip: ptr("198.51.100.20"),
		PathType:  ptr(api.PathTypeIntercepted),
		Process:   &api.ProcessInfo{Pid: ptr(4242), Command: ptr(command), User: ptr("demo")},
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
}

// toMap converts an API value to the data of an event.
func toMap(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		panic(err)
	}
	return m
}

// answer returns the answer of an approval at the fake daemon.
func answer(f *clienttest.Server, id string) (api.ApprovalAnswer, bool) {
	f.Lock()
	defer f.Unlock()
	a, ok := f.Answers[id]
	return a, ok
}

// sandboxState returns the state of a sandbox of the fake daemon.
func sandboxState(f *clienttest.Server, id string) api.SandboxState {
	f.Lock()
	defer f.Unlock()
	if sb := f.Sandboxes[id]; sb != nil {
		return sb.State
	}
	return ""
}

// setState sets the state of a sandbox of the fake daemon.
func setState(f *clienttest.Server, id string, st api.SandboxState) {
	f.Lock()
	defer f.Unlock()
	if sb := f.Sandboxes[id]; sb != nil {
		sb.State = st
	}
}

// poll calls check until it returns nil, or fails the test after timeout.
func poll(t testing.TB, timeout time.Duration, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v (after %s)", what, err, timeout)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
