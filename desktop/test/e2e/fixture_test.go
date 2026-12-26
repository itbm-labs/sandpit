//go:build desktope2e && linux

package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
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
			if h.rule == "r-user-2" {
				r.Reason = ptr("Rule r-user-2 denies this host.")
			}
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

// addDemoTasks adds two tasks to a fake daemon: one that runs, and one that
// ended.
func addDemoTasks(f *clienttest.Server) {
	now := time.Now().UTC().Truncate(time.Second)
	ago := func(d time.Duration) *time.Time { return ptr(now.Add(-d)) }
	base := strings.Repeat("4f2a9c1b", 5)
	result := func(commits, files, added, deleted int) *api.TaskResult {
		w := api.SandboxWork{Base: base, Commit: strings.Repeat("b7d03e5a", 5), CommitCount: commits, Commits: []api.WorkCommit{}, Warnings: []string{}}
		for range commits {
			w.Commits = append(w.Commits, api.WorkCommit{Id: w.Commit, Subject: "Keep the spaces of a password"})
		}
		return &api.TaskResult{Files: files, LinesAdded: added, LinesDeleted: deleted, Work: w}
	}
	passed := &api.TaskCheck{Passed: true, ExitCode: ptr(0), DurationMs: 41_000}
	f.SetTasks(
		api.Task{
			Id: "7c1e90d2b4a6", Name: "fix-login", Mode: api.Clone, Repository: "/home/demo/src/my-app", Base: base,
			Prompt: "The login test fails when the password has a space. Find the cause, fix it, and add a test.",
			Check:  ptr("npm ci && npm test"), TimeoutS: ptr(7200), Active: true, CreatedAt: *ago(7 * time.Minute),
			Attempts: []api.TaskAttempt{
				{Number: 1, Agent: "claude", Sandbox: "fix-login-1", State: api.TaskStateSucceeded, StartedAt: ago(7 * time.Minute), FinishedAt: ago(168 * time.Second), EndedAt: ago(2 * time.Minute), ExitCode: ptr(0), Result: result(1, 2, 18, 3), Check: passed},
				{Number: 2, Agent: "codex", Sandbox: "fix-login-2", State: api.TaskStateSucceeded, StartedAt: ago(7 * time.Minute), FinishedAt: ago(230 * time.Second), EndedAt: ago(3 * time.Minute), ExitCode: ptr(0), Result: result(1, 1, 2, 1), Check: &api.TaskCheck{ExitCode: ptr(1), DurationMs: 38_000}},
				{Number: 3, Agent: "gemini", Sandbox: "fix-login-3", State: api.TaskStateRunning, StartedAt: ago(5 * time.Minute)},
			},
		},
		api.Task{
			Id: "1b9f3c70e8d5", Name: "dark-mode", Mode: api.Clone, Repository: "/home/demo/src/docs", Base: base,
			Prompt: "Add a dark mode that follows the setting of the system.", CreatedAt: *ago(26 * time.Hour),
			Attempts: []api.TaskAttempt{
				{Number: 1, Agent: "claude", Sandbox: "dark-mode-1", State: api.TaskStateSucceeded, StartedAt: ago(26 * time.Hour), FinishedAt: ago(25*time.Hour + 48*time.Minute), EndedAt: ago(25*time.Hour + 48*time.Minute), ExitCode: ptr(0), Result: result(2, 6, 143, 22), Branch: ptr("sandpit/dark-mode-1")},
			},
		},
	)
}

// addDemoHistory adds conversations to a fake daemon. The last one is of a
// sandbox that is gone.
func addDemoHistory(f *clienttest.Server) {
	now := time.Now().UTC().Truncate(time.Second)
	for i, c := range []struct {
		agent, sandbox, id, folder, title string
		messages                          int
		age                               time.Duration
	}{
		{"claude", nameClaude, idClaude, "/home/demo/src/my-app", "Fix the login test", 34, 6 * time.Minute},
		{"codex", nameCodex, idCodex, "/home/demo/src/api", "Answer other methods with 405", 12, 50 * time.Minute},
		{"claude", nameClaude, idClaude, "/home/demo/src/my-app", "Move the settings to one file", 58, 27 * time.Hour},
		{"gemini", "gemini-blog", "sb-gone", "/home/demo/src/blog", "Write a page about backups", 21, 6 * 24 * time.Hour},
	} {
		at := now.Add(-c.age)
		f.AddHistory(api.HistoryEntry{
			Id: fmt.Sprintf("h-%d", i+1), Agent: c.agent, Sandbox: c.sandbox, SandboxId: c.id, Session: fmt.Sprintf("session-%d", i+1),
			Title: &c.title, Messages: &c.messages, Workspace: &c.folder, SizeBytes: int64(c.messages) * 4096,
			StartedAt: ptr(at.Add(-20 * time.Minute)), UpdatedAt: at, SavedAt: at, Transcript: true, CanContinue: true,
		}, "# "+c.title+"\n")
	}
}

// addDemoUsage adds the use of tokens to a fake daemon, and a budget for the
// first demo sandbox.
func addDemoUsage(f *clienttest.Server) {
	item := func(requests, in, out, read int64, cost float64) api.UsageItem {
		return api.UsageItem{Requests: requests, Tokens: api.UsageTokens{Input: in, Output: out, CacheRead: read, Total: in + out + read}, CostUsd: &cost}
	}
	var items, days, claude []api.UsageItem
	for _, s := range []struct {
		name, id, agent string
		item            api.UsageItem
	}{
		{nameClaude, idClaude, "claude", item(170, 310_000, 96_000, 5_200_000, 3.83)},
		{nameCodex, idCodex, "codex", item(68, 120_000, 31_000, 1_400_000, 0.92)},
		{"gemini-blog", "sb-gone", "gemini", item(18, 44_000, 9_000, 210_000, 0.11)},
	} {
		s.item.Sandbox, s.item.SandboxId, s.item.Agent = &s.name, &s.id, &s.agent
		if s.id == "sb-gone" {
			s.item.Removed = ptr(true)
		}
		items = append(items, s.item)
	}
	for i, share := range []int64{4, 9, 14, 6, 3, 17, 11} {
		d := item(share*4, share*7_400, share*2_100, share*106_000, float64(share)*0.076)
		d.Day = ptr(time.Now().UTC().AddDate(0, 0, i-6).Format(time.DateOnly))
		days = append(days, d)
		// The shares of all days are 64. The days of the first sandbox
		// give its numbers of the report above.
		c := item(share*170/64, share*310_000/64, share*96_000/64, share*5_200_000/64, float64(share)*3.83/64)
		c.Day = d.Day
		claude = append(claude, c)
	}
	f.SetUsage(api.UsageReport{Items: items, Total: item(256, 474_000, 136_000, 6_810_000, 4.86)})
	f.SetUsageGroup(api.UsageGroupDay, days...)
	f.SetSandboxDays(idClaude, claude...)
	f.SetBudgetStatus(idClaude, api.BudgetStatus{
		Budget:  api.Budget{CostUsd: ptr(5.0), Period: ptr(api.BudgetPeriodTotal), Action: ptr(api.BudgetActionBlock)},
		Limited: true, Source: api.BudgetStatusSourceSandbox, UsedCostUsd: 3.83, UsedTokens: 5_606_000, UnpricedModels: []string{},
	})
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
