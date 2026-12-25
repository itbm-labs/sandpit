package services

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// clock is a time that a test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestSandboxListCPU(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	e := newEnv(t, func(d *Deps) { d.Now = clk.Now })
	e.srv.AddSandbox(api.Sandbox{Id: "aaa", Name: "limited", Agent: "claude-code", Resources: api.Resources{Cpus: ptr(2)}})
	e.srv.AddSandbox(api.Sandbox{Id: "bbb", Name: "nolimit", Agent: "claude-code"})
	e.srv.AddSandbox(api.Sandbox{Id: "ccc", Name: "stopped", Agent: "claude-code", State: api.SandboxStateStopped})
	setCPU := func(a, b int64) {
		e.srv.Lock()
		e.srv.CPUUsage = map[string]int64{"aaa": a, "bbb": b, "ccc": 5}
		e.srv.Unlock()
	}
	setCPU(0, 0)
	rows, err := e.set.Sandbox.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d", len(rows))
	}
	for _, r := range rows {
		if r.CPUPercent != nil {
			t.Errorf("%s: CPU at the first List = %v", r.Sandbox.Name, *r.CPUPercent)
		}
	}
	if q := e.srv.RequestsTo("GET", "/v1/sandboxes"); len(q) == 0 || !strings.Contains(q[0].Query, "usage=true") {
		t.Errorf("List did not ask for usage: %+v", q)
	}

	// One second later: aaa used 1 CPU second of its 2 CPUs (50 %), bbb
	// used 2 CPU seconds of the 4 host CPUs (50 %).
	clk.add(time.Second)
	setCPU(1e9, 2e9)
	rows, err = e.set.Sandbox.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*float64{}
	for _, r := range rows {
		got[r.Sandbox.Name] = r.CPUPercent
	}
	for name, want := range map[string]float64{"limited": 50, "nolimit": 50} {
		if got[name] == nil || *got[name] < want-0.01 || *got[name] > want+0.01 {
			t.Errorf("%s: CPU = %v, want %v", name, got[name], want)
		}
	}
	if got["stopped"] != nil {
		t.Errorf("stopped sandbox has CPU %v", *got["stopped"])
	}
}

func TestCPUSamplesClamp(t *testing.T) {
	clk := &clock{t: time.Unix(1000, 0)}
	c := newCPUSamples(clk.Now, 1)
	sb := func(ns int64) []api.Sandbox {
		return []api.Sandbox{{Id: "x", State: api.SandboxStateRunning, CpuUsageNs: &ns}}
	}
	c.rows(sb(0))
	clk.add(time.Second)
	if r := c.rows(sb(5e9)); r[0].CPUPercent == nil || *r[0].CPUPercent != 100 {
		t.Errorf("CPU over the limit = %v, want 100", r[0].CPUPercent)
	}
	clk.add(time.Second)
	// A counter that goes back (a restart) gives no value.
	if r := c.rows(sb(1)); r[0].CPUPercent != nil {
		t.Errorf("CPU after a restart = %v", *r[0].CPUPercent)
	}
	// No time between the samples gives no value.
	if r := c.rows(sb(2)); r[0].CPUPercent != nil {
		t.Errorf("CPU with no time = %v", *r[0].CPUPercent)
	}
	// Another part of the app lists the sandboxes a moment later: it gets the
	// same value, and the next sample measures from the first of the two.
	clk.add(time.Second)
	if r := c.rows(sb(5e8 + 1)); r[0].CPUPercent == nil || *r[0].CPUPercent != 50 {
		t.Errorf("CPU = %v, want 50", r[0].CPUPercent)
	}
	clk.add(10 * time.Millisecond)
	if r := c.rows(sb(51e7 + 1)); r[0].CPUPercent == nil || *r[0].CPUPercent != 50 {
		t.Errorf("CPU after a short time = %v, want 50", r[0].CPUPercent)
	}
	clk.add(990 * time.Millisecond)
	if r := c.rows(sb(6e8 + 1)); r[0].CPUPercent == nil || *r[0].CPUPercent != 10 {
		t.Errorf("CPU = %v, want 10", r[0].CPUPercent)
	}
	// A sandbox that is gone is forgotten.
	c.rows(nil)
	if len(c.last) != 0 {
		t.Errorf("samples = %v", c.last)
	}
}

func TestOpenFolder(t *testing.T) {
	e := newEnv(t)
	ws := t.TempDir()
	file := filepath.Join(ws, "file.txt")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.srv.AddSandbox(api.Sandbox{Id: "ws1", Name: "good", Agent: "claude-code", Workspace: ptr(ws)})
	e.srv.AddSandbox(api.Sandbox{Id: "cl1", Name: "clone", Agent: "claude-code", Clone: &api.CloneInfo{Source: ws}})
	e.srv.AddSandbox(api.Sandbox{Id: "rel", Name: "relative", Agent: "claude-code", Workspace: ptr("home/u/project")})
	e.srv.AddSandbox(api.Sandbox{Id: "dot", Name: "dotdot", Agent: "claude-code", Workspace: ptr(ws + "/../etc")})
	e.srv.AddSandbox(api.Sandbox{Id: "gone", Name: "missing", Agent: "claude-code", Workspace: ptr(filepath.Join(ws, "nope"))})
	e.srv.AddSandbox(api.Sandbox{Id: "file", Name: "file", Agent: "claude-code", Workspace: ptr(file)})
	e.srv.AddSandbox(api.Sandbox{Id: "none", Name: "mountless", Agent: "claude-code", Mode: api.Mountless})
	e.srv.AddSandbox(api.Sandbox{Id: "opt", Name: "option", Agent: "claude-code", Workspace: ptr("--help")})

	ctx := context.Background()
	for _, id := range []string{"ws1", "cl1"} {
		if err := e.set.Sandbox.OpenFolder(ctx, id); err != nil {
			t.Fatalf("OpenFolder(%s): %v", id, err)
		}
	}
	want := [][]string{{fakeFileManager, ws}, {fakeFileManager, ws}}
	if got := e.runner.all(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("runs = %q, want %q", got, want)
	}

	for _, id := range []string{"rel", "dot", "gone", "file", "none", "opt"} {
		if err := e.set.Sandbox.OpenFolder(ctx, id); errCode(err) != CodeInvalid {
			t.Errorf("OpenFolder(%s) = %v, want invalid_argument", id, err)
		}
	}
	// The front end gives an ID, never a path: a path is an unknown
	// sandbox.
	for _, id := range []string{ws, "/etc", "../../etc"} {
		if err := e.set.Sandbox.OpenFolder(ctx, id); errCode(err) != CodeNotFound {
			t.Errorf("OpenFolder(%q) = %v, want not_found", id, err)
		}
	}
	for _, id := range []string{"", "a\nb", strings.Repeat("x", 300)} {
		if err := e.set.Sandbox.OpenFolder(ctx, id); errCode(err) != CodeInvalid {
			t.Errorf("OpenFolder(%q) = %v, want invalid_argument", id, err)
		}
	}
	if n := len(e.runner.all()); n != 2 {
		t.Fatalf("refused calls ran a program: %q", e.runner.all())
	}
}

func TestOpenInEditor(t *testing.T) {
	e := newEnv(t)
	ws := t.TempDir()
	e.srv.AddSandbox(api.Sandbox{Id: "ws1", Name: "good", Agent: "claude-code", Workspace: ptr(ws)})
	ctx := context.Background()

	// No editor preference and no SSH: the first editor of the automatic
	// choice in PATH opens the host folder.
	e.writePrefs(t, "editor_remote: false\n")
	if err := e.set.Sandbox.OpenInEditor(ctx, "ws1"); err != nil {
		t.Fatal(err)
	}
	e.writePrefs(t, "editor: zed\n")
	if err := e.set.Sandbox.OpenInEditor(ctx, "ws1"); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{fakeProgram("code"), ws}, {fakeProgram("zed"), ws}}
	if got := e.runner.all(); !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("runs = %q, want %q", got, want)
	}

	// A bad editor setting never reaches the opener.
	for _, bad := range []string{"editor: \"code --new-window\"\n", "editor: vim\n", "editor: \"/bin/sh\"\n", "editor: [\n"} {
		e.writePrefs(t, bad)
		if err := e.set.Sandbox.OpenInEditor(ctx, "ws1"); errCode(err) != CodeInvalid {
			t.Errorf("OpenInEditor with %q = %v, want invalid_argument", bad, err)
		}
	}
	// A known editor that is not in PATH.
	e.writePrefs(t, "editor: subl\n")
	if err := e.set.Sandbox.OpenInEditor(ctx, "ws1"); err == nil {
		t.Error("OpenInEditor with an editor that is not in PATH worked")
	}
	if n := len(e.runner.all()); n != 2 {
		t.Fatalf("refused calls ran a program: %q", e.runner.all())
	}
}

func TestSandboxLifecycle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	op, err := e.set.Sandbox.Create(ctx, api.SandboxCreate{Agent: "claude-code", Name: ptr("demo")})
	if err != nil {
		t.Fatal(err)
	}
	op, err = e.set.Sandbox.Wait(ctx, op.Id)
	if err != nil || op.State != api.OperationStateSucceeded {
		t.Fatalf("Wait = %+v, %v", op, err)
	}
	sb, err := e.set.Sandbox.Get(ctx, "demo")
	if err != nil || sb.State != api.SandboxStateRunning {
		t.Fatalf("Get = %+v, %v", sb, err)
	}
	for _, f := range []func(context.Context, string) (*api.Operation, error){e.set.Sandbox.Stop, e.set.Sandbox.Start} {
		op, err := f(ctx, "demo")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.set.Sandbox.Wait(ctx, op.Id); err != nil {
			t.Fatal(err)
		}
	}
	op, err = e.set.Sandbox.Remove(ctx, "demo", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Sandbox.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Sandbox.Get(ctx, "demo"); errCode(err) != CodeNotFound {
		t.Fatalf("Get after Remove = %v", err)
	}
	if _, err := e.set.Sandbox.Wait(ctx, ""); errCode(err) != CodeInvalid {
		t.Fatalf("Wait with no ID = %v", err)
	}
}

func TestSandboxRemoveWithWorktree(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Name: "wt", Agent: "shell", State: api.SandboxStateStopped, Workspace: ptr("/src/app.worktrees/x")})
	e.srv.Lock()
	e.srv.WorktreeRefusal = "the worktree has 1 file that is not committed: a.txt"
	e.srv.Unlock()
	if _, err := e.set.Sandbox.RemoveWithWorktree(ctx, "wt", true); errCode(err) != CodeConflict {
		t.Fatalf("RemoveWithWorktree of a worktree with work = %v", err)
	}
	e.srv.Lock()
	e.srv.WorktreeRefusal = ""
	e.srv.Unlock()
	op, err := e.set.Sandbox.RemoveWithWorktree(ctx, "wt", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Sandbox.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	e.srv.Lock()
	defer e.srv.Unlock()
	if len(e.srv.RemovedWorktrees) != 1 {
		t.Errorf("removed worktrees %v", e.srv.RemovedWorktrees)
	}
	if _, err := e.set.Sandbox.RemoveWithWorktree(ctx, "", false); errCode(err) != CodeInvalid {
		t.Errorf("RemoveWithWorktree with no ID = %v", err)
	}
}

// TestCreateSensitiveFolder checks that the user accepts a folder with
// private data in a native dialog, and that the front end cannot.
func TestCreateSensitiveFolder(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	home := t.TempDir()
	e.srv.SensitiveFolders = map[string]string{home: "the workspace is your \x1bhome folder"}
	req := api.SandboxCreate{Agent: "claude", Workspace: &home, AllowSensitiveFolders: ptr(true)}

	_, err := e.set.Sandbox.Create(ctx, req)
	if errCode(err) != CodeForbidden || AsError(err).Hint != sensitiveHint {
		t.Errorf("Create after the answer no = %v", err)
	}
	if e.dialogs.confirms() != 1 || !strings.HasPrefix(e.dialogs.messages[0], "The workspace is your  home folder.\n\n") {
		t.Errorf("dialogs %q", e.dialogs.messages)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes")); n != 1 {
		t.Errorf("%d create requests, want 1", n)
	}

	e.dialogs.answer = true
	op, err := e.set.Sandbox.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Sandbox.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes")); n != 3 || e.dialogs.confirms() != 2 {
		t.Errorf("%d create requests and %d dialogs, want 3 and 2", n, e.dialogs.confirms())
	}

	// A usual folder needs no answer.
	ws := t.TempDir()
	if _, err := e.set.Sandbox.Create(ctx, api.SandboxCreate{Agent: "claude", Workspace: &ws}); err != nil || e.dialogs.confirms() != 2 {
		t.Errorf("Create = %v with %d dialogs", err, e.dialogs.confirms())
	}
}

func TestSandboxPorts(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Id: "p1", Name: "web", Agent: "claude-code"})
	p, err := e.set.Sandbox.PublishPort(ctx, "p1", api.Port{HostPort: 18080, GuestPort: 8080})
	if err != nil {
		t.Fatal(err)
	}
	if p.HostPort != 18080 {
		t.Fatalf("PublishPort = %+v", p)
	}
	ports, err := e.set.Sandbox.Ports(ctx, "p1")
	if err != nil || len(ports) != 1 {
		t.Fatalf("Ports = %+v, %v", ports, err)
	}
	for _, hp := range []int{0, -1, 65536} {
		if err := e.set.Sandbox.UnpublishPort(ctx, "p1", "", hp); errCode(err) != CodeInvalid {
			t.Errorf("UnpublishPort(%d) = %v", hp, err)
		}
	}
	if err := e.set.Sandbox.UnpublishPort(ctx, "p1", "", 18080); err != nil {
		t.Fatal(err)
	}
	if ports, _ := e.set.Sandbox.Ports(ctx, "p1"); len(ports) != 0 {
		t.Fatalf("Ports after Unpublish = %+v", ports)
	}
}

func TestReview(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Id: "r1", Name: "rev", Agent: "claude-code", Mode: api.Review})
	e.srv.AddSandbox(api.Sandbox{Id: "d1", Name: "direct", Agent: "claude-code"})
	e.srv.SetReview("rev", api.ReviewDiff{Changes: []api.ReviewChange{
		{Path: "a.go", Kind: api.ReviewChangeKindAdded, New: &api.ReviewSide{Type: api.ReviewSideTypeFile}},
	}}, "diff --git a/a.go b/a.go\n+package a\n")
	d, err := e.set.Sandbox.Diff(ctx, "r1", nil, true)
	if err != nil || len(d.Changes) != 1 || d.Totals.Added != 1 {
		t.Errorf("Diff = %+v, %v", d, err)
	}
	p, err := e.set.Sandbox.Patch(ctx, "r1", []string{"a.go"}, -1)
	if err != nil || p.Text != "diff --git a/a.go b/a.go\n+package a\n" || p.Truncated {
		t.Errorf("Patch = %+v, %v", p, err)
	}
	res, err := e.set.Sandbox.Apply(ctx, "r1", api.ReviewApply{Paths: &[]string{"a.go"}})
	if err != nil || res.Applied != 1 {
		t.Errorf("Apply = %+v, %v", res, err)
	}
	if _, err := e.set.Sandbox.Diff(ctx, "d1", nil, false); errCode(err) != CodeInvalid {
		t.Errorf("Diff of a sandbox in direct mode = %v", err)
	}
	if _, err := e.set.Sandbox.Patch(ctx, "r1", nil, 101); errCode(err) != CodeInvalid {
		t.Errorf("Patch with 101 context lines = %v", err)
	}
	// PatchSeen sends the digests that the app showed. A change of the
	// sandbox after the diff gives a conflict and no patch.
	e.srv.SetReview("rev", api.ReviewDiff{Changes: []api.ReviewChange{
		{Path: "b.go", Kind: api.ReviewChangeKindAdded, New: &api.ReviewSide{Type: api.ReviewSideTypeFile},
			OldDigest: ptr("absent"), NewDigest: ptr("sha256:" + strings.Repeat("1", 64))},
	}}, "diff --git a/b.go b/b.go\n+package b\n")
	seen := []api.ReviewExpect{{Path: "b.go", OldDigest: ptr("absent"), NewDigest: ptr("sha256:" + strings.Repeat("1", 64))}}
	p, err = e.set.Sandbox.PatchSeen(ctx, "r1", []string{"b.go"}, seen, -1)
	if err != nil || p.Text != "diff --git a/b.go b/b.go\n+package b\n" {
		t.Errorf("PatchSeen = %+v, %v", p, err)
	}
	if n := len(e.srv.RequestsTo("POST", "/v1/sandboxes/r1/diff/patch")); n != 1 {
		t.Errorf("%d POST patch requests, want 1", n)
	}
	seen[0].NewDigest = ptr("sha256:" + strings.Repeat("2", 64))
	if _, err := e.set.Sandbox.PatchSeen(ctx, "r1", []string{"b.go"}, seen, -1); errCode(err) != CodeConflict {
		t.Errorf("PatchSeen of a changed file = %v", err)
	}
	if _, err := e.set.Sandbox.PatchSeen(ctx, "r1", nil, make([]api.ReviewExpect, maxSeenItems+1), -1); errCode(err) != CodeInvalid {
		t.Errorf("PatchSeen with too many expect items = %v", err)
	}
	if _, err := e.set.Sandbox.Diff(ctx, "r1", make([]string, maxDiffPaths+1), false); errCode(err) != CodeInvalid {
		t.Errorf("Diff with too many paths = %v", err)
	}
}

func TestToValidUTF8(t *testing.T) {
	if got := toValidUTF8([]byte("a\xffb")); got != "a�b" {
		t.Errorf("toValidUTF8 = %q", got)
	}
	if got := toValidUTF8([]byte("héllo")); got != "héllo" {
		t.Errorf("toValidUTF8 = %q", got)
	}
}
