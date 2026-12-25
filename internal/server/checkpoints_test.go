package server

import (
	"context"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeCheckpointManager adds the checkpoint methods to the fake manager.
type fakeCheckpointManager struct {
	*fakeManager

	cmu      sync.Mutex
	list     []*sandbox.Checkpoint
	diff     *sandbox.CheckpointDiff
	creates  []sandbox.CheckpointRequest
	restores []sandbox.RestoreRequest
	diffs    []sandbox.CheckpointDiffRequest
	forks    []sandbox.ForkRequest
	removed  []string
	cpErr    error
}

func (h *harness) withCheckpointManager() *fakeCheckpointManager {
	m := &fakeCheckpointManager{fakeManager: newFakeManager()}
	h.mgr = m.fakeManager
	h.srv.mgr = m
	return m
}

func (m *fakeCheckpointManager) Checkpoints(string) ([]*sandbox.Checkpoint, error) {
	return m.list, m.cpErr
}

func (m *fakeCheckpointManager) Checkpoint(_, cp string) (*sandbox.Checkpoint, error) {
	for _, c := range m.list {
		if c.ID == cp || c.Name == cp {
			return c, m.cpErr
		}
	}
	return nil, notFoundErr("checkpoint", cp)
}

func (m *fakeCheckpointManager) operation(kind, key string) (*sandbox.Operation, error) {
	if m.cpErr != nil {
		return nil, m.cpErr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	op := m.newOp(kind, key, m.findLocked(key))
	if len(m.list) > 0 {
		m.ops[op.ID].Checkpoint = m.list[0]
		op.Checkpoint = m.list[0]
	}
	return op, nil
}

func (m *fakeCheckpointManager) CreateCheckpoint(_ context.Context, req sandbox.CheckpointRequest) (*sandbox.Operation, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	m.creates = append(m.creates, req)
	return m.operation(sandbox.OpCheckpointCreate, req.Sandbox)
}

func (m *fakeCheckpointManager) RestoreCheckpoint(_ context.Context, req sandbox.RestoreRequest) (*sandbox.Operation, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	m.restores = append(m.restores, req)
	return m.operation(sandbox.OpCheckpointRestore, req.Sandbox)
}

func (m *fakeCheckpointManager) RemoveCheckpoint(_ context.Context, _, cp string) (*sandbox.Checkpoint, error) {
	c, err := m.Checkpoint("", cp)
	if err == nil {
		m.cmu.Lock()
		m.removed = append(m.removed, cp)
		m.cmu.Unlock()
	}
	return c, err
}

func (m *fakeCheckpointManager) DiffCheckpoint(_ context.Context, req sandbox.CheckpointDiffRequest) (*sandbox.CheckpointDiff, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	m.diffs = append(m.diffs, req)
	return m.diff, m.cpErr
}

func (m *fakeCheckpointManager) Fork(_ context.Context, req sandbox.ForkRequest) (*sandbox.Operation, error) {
	m.cmu.Lock()
	defer m.cmu.Unlock()
	m.forks = append(m.forks, req)
	return m.operation(sandbox.OpFork, req.Name)
}

func TestCheckpointEndpoints(t *testing.T) {
	h := newHarness(t)
	m := h.withCheckpointManager()
	at := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Mode: sandbox.ModeDirect, State: sandbox.StateRunning, Checkpoints: 2,
		ForkedFrom: &sandbox.ForkSource{ID: "ba9876543210", Name: "old", Checkpoint: "cp-00000009"}})
	const base = "/v1/sandboxes/box/checkpoints"

	var list api.CheckpointList
	h.expect(http.StatusOK, "GET", base, nil, &list)
	if list.Items == nil || len(list.Items) != 0 {
		t.Errorf("empty list = %+v", list)
	}
	m.list = []*sandbox.Checkpoint{
		{
			ID: "cp-00000001", Name: "good", SandboxID: "0123456789ab", Sandbox: "box", CreatedAt: at, Reason: sandbox.CheckpointManual,
			Disk:      &sandbox.DiskCopy{Bytes: 5, Shared: true, PausedMS: 7},
			Workspace: &sandbox.WorkspaceCopy{Path: "/w", Files: 2, Bytes: 9, Head: "abc", Branch: "main", Skipped: 1},
			Warnings:  []string{"no volumes"},
		},
		{ID: "cp-00000002", SandboxID: "0123456789ab", Sandbox: "box", CreatedAt: at, Reason: sandbox.CheckpointRestore},
	}
	h.expect(http.StatusOK, "GET", base, nil, &list)
	want := []api.Checkpoint{
		{
			Id: "cp-00000001", Name: ptr("good"), SandboxId: "0123456789ab", Sandbox: "box", CreatedAt: at, Reason: api.CheckpointReasonManual,
			Disk:      &api.CheckpointDisk{Bytes: 5, Shared: ptr(true), PausedMs: ptr(int64(7))},
			Workspace: &api.CheckpointWorkspace{Path: "/w", Files: 2, Bytes: 9, Head: ptr("abc"), Branch: ptr("main"), Skipped: ptr(1)},
			Warnings:  &[]string{"no volumes"},
		},
		{Id: "cp-00000002", SandboxId: "0123456789ab", Sandbox: "box", CreatedAt: at, Reason: api.CheckpointReasonRestore},
	}
	if !reflect.DeepEqual(list.Items, want) {
		t.Errorf("list = %+v", list.Items)
	}
	var cp api.Checkpoint
	h.expect(http.StatusOK, "GET", base+"/good", nil, &cp)
	if cp.Id != "cp-00000001" {
		t.Errorf("checkpoint = %+v", cp)
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", base+"/none", nil)

	var op api.Operation
	h.expect(http.StatusAccepted, "POST", base, map[string]any{"name": "good", "parts": []string{"disk"}}, &op)
	if op.Kind != "checkpoint.create" || op.Checkpoint == nil || op.Checkpoint.Id != "cp-00000001" {
		t.Errorf("operation = %+v", op)
	}
	h.expect(http.StatusAccepted, "POST", base, map[string]any{}, nil)
	if got, want := m.creates, []sandbox.CheckpointRequest{{Sandbox: "box", Name: "good", Parts: []sandbox.CheckpointPart{sandbox.CheckpointDisk}}, {Sandbox: "box"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("requests = %+v", got)
	}
	if e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", base, map[string]any{"parts": []string{"mem\x1bory"}}); strings.Contains(e.Message, "\x1b") {
		t.Errorf("message = %q", e.Message)
	}

	h.expect(http.StatusAccepted, "POST", base+"/latest/restore", map[string]any{"parts": []string{"workspace", "disk"}}, &op)
	if op.Kind != "checkpoint.restore" || !reflect.DeepEqual(m.restores, []sandbox.RestoreRequest{{Sandbox: "box", Checkpoint: "latest",
		Parts: []sandbox.CheckpointPart{sandbox.CheckpointWorkspace, sandbox.CheckpointDisk}}}) {
		t.Errorf("operation %+v, requests %+v", op, m.restores)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", base+"/latest/restore", map[string]any{"parts": []string{""}})

	h.expect(http.StatusOK, "DELETE", base+"/good", nil, &cp)
	if cp.Id != "cp-00000001" || !slices.Equal(m.removed, []string{"good"}) {
		t.Errorf("removed %v, answer %+v", m.removed, cp)
	}

	m.diff = &sandbox.CheckpointDiff{
		From: "cp-00000001", To: "current",
		Disk: &sandbox.CheckpointChanges{Changes: []sandbox.CheckpointChange{
			{Path: "/a", Status: sandbox.ChangeAdded, Folder: true, OldSize: -1, NewSize: -1},
			{Path: "/b", Status: sandbox.ChangeModified, OldSize: 0, NewSize: 4},
		}, More: true},
		Workspace: &sandbox.CheckpointChanges{Changes: []sandbox.CheckpointChange{{Path: "c", Status: sandbox.ChangeDeleted, OldSize: 3, NewSize: -1, Deleted: 2}}},
		Patch:     "diff", PatchMore: true, Notes: []string{"note"},
	}
	var d api.CheckpointDiff
	h.expect(http.StatusOK, "GET", base+"/good/diff?to=other&parts=disk&parts=workspace&patch=true", nil, &d)
	if !reflect.DeepEqual(d, api.CheckpointDiff{
		From: "cp-00000001", To: "current",
		Disk: &api.CheckpointChanges{Truncated: ptr(true), Changes: []api.CheckpointChange{
			{Path: "/a", Kind: api.CheckpointChangeKindAdded, Dir: ptr(true)},
			{Path: "/b", Kind: api.CheckpointChangeKindModified, OldSize: ptr(int64(0)), NewSize: ptr(int64(4))},
		}},
		Workspace: &api.CheckpointChanges{Changes: []api.CheckpointChange{{Path: "c", Kind: api.CheckpointChangeKindDeleted, OldSize: ptr(int64(3)), LinesDeleted: ptr(2)}}},
		Patch:     ptr("diff"), PatchTruncated: ptr(true), Notes: &[]string{"note"},
	}) {
		t.Errorf("diff = %+v", d)
	}
	h.expect(http.StatusOK, "GET", base+"/good/diff", nil, nil)
	if want := []sandbox.CheckpointDiffRequest{
		{Sandbox: "box", From: "good", To: "other", Parts: []sandbox.CheckpointPart{sandbox.CheckpointDisk, sandbox.CheckpointWorkspace}, Patch: true},
		{Sandbox: "box", From: "good"},
	}; !reflect.DeepEqual(m.diffs, want) {
		t.Errorf("requests = %+v", m.diffs)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", base+"/good/diff?parts=x", nil)

	var sb api.Sandbox
	h.expect(http.StatusOK, "GET", "/v1/sandboxes/box", nil, &sb)
	if deref(sb.Checkpoints) != 2 || sb.ForkedFrom == nil || *sb.ForkedFrom.Checkpoint != "cp-00000009" || sb.ForkedFrom.Name != "old" {
		t.Errorf("sandbox = %+v", sb)
	}

	m.cpErr = &sandbox.Error{Code: sandbox.CodeConflict, Message: "busy"}
	for _, c := range [][2]string{{"GET", ""}, {"POST", ""}, {"POST", "/good/restore"}, {"DELETE", "/good"}, {"GET", "/good/diff"}} {
		var body any
		if c[0] == "POST" {
			body = map[string]any{}
		}
		h.expectError(http.StatusConflict, "conflict", c[0], base+c[1], body)
	}
}

func TestForkEndpoint(t *testing.T) {
	h := newHarness(t)
	m := h.withCheckpointManager()
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Mode: sandbox.ModeDirect})
	dir := t.TempDir()
	var op api.Operation
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/box/fork", map[string]any{}, nil)
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/box/fork", map[string]any{
		"name": "two", "checkpoint": "good", "workspace": filepath.Join(dir, "a") + string(filepath.Separator), "start": true,
	}, &op)
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/box/fork", map[string]any{"worktree": "try"}, nil)
	if op.Kind != "sandbox.fork" || !reflect.DeepEqual(m.forks, []sandbox.ForkRequest{
		{Sandbox: "box"},
		{Sandbox: "box", Name: "two", Checkpoint: "good", Workspace: filepath.Join(dir, "a"), Start: true},
		{Sandbox: "box", Worktree: "try"},
	}) {
		t.Errorf("operation %+v, requests %+v", op, m.forks)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/sandboxes/box/fork", map[string]any{"workspace": "rel"})
	m.cpErr = &sandbox.Error{Code: sandbox.CodeConflict, Message: "busy"}
	h.expectError(http.StatusConflict, "conflict", "POST", "/v1/sandboxes/box/fork", map[string]any{})
}

// TestForkMCPServers checks that a fork knows the MCP servers that only its
// source has.
func TestForkMCPServers(t *testing.T) {
	h, _ := newMCPHarness(t)
	m := h.withCheckpointManager()
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Mode: sandbox.ModeDirect})
	for _, path := range []string{"global/all", "sandbox:box/docs", "sandbox:box/tickets", "sandbox:other/mail"} {
		h.expect(http.StatusOK, "PUT", "/v1/mcp/servers/"+path, map[string]any{"transport": "http", "url": "https://mcp.example.com/mcp"}, nil)
	}
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/0123456789ab/fork", map[string]any{}, nil)
	if len(m.forks) != 1 || !slices.Equal(m.forks[0].MCPServers, []string{"docs", "tickets"}) {
		t.Errorf("requests = %+v", m.forks)
	}
}

// TestForkRoots checks the new folder of a fork with a run token.
func TestForkRoots(t *testing.T) {
	th := newTokenHarness(t)
	m := th.withCheckpointManager()
	base, far := t.TempDir(), t.TempDir()
	repo := filepath.Join(base, "repo")
	writeTestFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Mode: sandbox.ModeDirect, Workspace: repo})
	_, both := th.token("both", tokens.ScopeRun, base)
	_, narrow := th.token("narrow", tokens.ScopeRun, repo)
	_, none := th.token("none", tokens.ScopeRun)
	_, read := th.token("read", tokens.ScopeRead)
	for _, tc := range []struct {
		name, token string
		body        map[string]any
		status      int
	}{
		{"same folder", none, map[string]any{}, http.StatusAccepted},
		{"folder in the root", both, map[string]any{"workspace": filepath.Join(base, "new")}, http.StatusAccepted},
		{"folder outside", both, map[string]any{"workspace": filepath.Join(far, "new")}, http.StatusForbidden},
		{"no roots", none, map[string]any{"workspace": filepath.Join(base, "new")}, http.StatusForbidden},
		{"worktree in the root", both, map[string]any{"worktree": "new"}, http.StatusAccepted},
		{"worktree outside", narrow, map[string]any{"worktree": "new"}, http.StatusForbidden},
		{"read token", read, map[string]any{}, http.StatusForbidden},
	} {
		if ans := th.send(TransportSSH, "POST", "/v1/sandboxes/box/fork", tc.token, tc.body); ans.status != tc.status {
			t.Errorf("%s: %d %s", tc.name, ans.status, ans.body)
		}
	}
	if len(m.forks) != 3 {
		t.Fatalf("%d forks", len(m.forks))
	}
	if f := m.forks[2].WorktreeAllowed; f == nil || f(workspace.Info{RealPath: far}) || !f(workspace.Info{RealPath: filepath.Join(base, "x")}) {
		t.Error("the request of a run token has no correct worktree check")
	}
	// A read token can list, and cannot compare: a comparison can show
	// the content of files.
	for path, status := range map[string]int{"/checkpoints": http.StatusOK, "/checkpoints/a/diff": http.StatusForbidden} {
		if ans := th.send(TransportSSH, "GET", "/v1/sandboxes/box"+path, read, nil); ans.status != status {
			t.Errorf("%s: %d %s", path, ans.status, ans.body)
		}
	}
}

// TestCheckpointsOldManager checks the answer of a manager with no
// checkpoints.
func TestCheckpointsOldManager(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager()
	for _, c := range [][2]string{
		{"GET", "/checkpoints"}, {"POST", "/checkpoints"}, {"GET", "/checkpoints/a"}, {"DELETE", "/checkpoints/a"},
		{"POST", "/checkpoints/a/restore"}, {"GET", "/checkpoints/a/diff"}, {"POST", "/fork"},
	} {
		h.expectError(http.StatusNotImplemented, "not_implemented", c[0], "/v1/sandboxes/box"+c[1], map[string]any{})
	}
}

func TestApplyResultCheckpoint(t *testing.T) {
	if got := apiReviewApplyResult(&review.ApplyResult{Checkpoint: "cp-00000001"}); deref(got.Checkpoint) != "cp-00000001" {
		t.Errorf("result = %+v", got)
	}
	if got := apiReviewApplyResult(&review.ApplyResult{CheckpointWarning: "w"}); deref(got.CheckpointWarning) != "w" {
		t.Errorf("result = %+v", got)
	}
	if got := apiReviewApplyResult(&review.ApplyResult{}); got.CheckpointWarning != nil || got.Checkpoint != nil {
		t.Errorf("result = %+v", got)
	}
}
