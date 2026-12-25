package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tasks"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
)

type fakeTasks struct {
	task  *tasks.Task
	specs []tasks.Spec
	log   []string
	dir   string
}

func (f *fakeTasks) Create(_ context.Context, sp tasks.Spec) (*tasks.Task, error) {
	f.specs = append(f.specs, sp)
	return f.task, nil
}
func (f *fakeTasks) Usage() int64        { return 2048 }
func (f *fakeTasks) List() []*tasks.Task { return []*tasks.Task{f.task} }
func (f *fakeTasks) Get(key string) (*tasks.Task, error) {
	if key != f.task.Name {
		return nil, &sandbox.Error{Code: sandbox.CodeNotFound, Message: "no task"}
	}
	return f.task, nil
}
func (f *fakeTasks) Stop(_ context.Context, key string, n int) (*tasks.Task, error) {
	f.log = append(f.log, "stop")
	return f.Get(key)
}
func (f *fakeTasks) Remove(_ context.Context, key string, force bool) error {
	if !force {
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: "it runs"}
	}
	return nil
}
func (f *fakeTasks) Pick(_ context.Context, key string, n int, branch string) (*sandbox.BranchResult, error) {
	return &sandbox.BranchResult{Work: f.task.Attempts[0].Result.Work, Branch: branch, Created: true}, nil
}
func (f *fakeTasks) Diff(_ context.Context, w io.Writer, _ string, n, to int) error {
	if n == 2 {
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: "no result"}
	}
	_, err := io.WriteString(w, "diff --git a/x b/x\n")
	return err
}
func (f *fakeTasks) Log(_ string, _ int, check bool) (*os.File, error) {
	name := filepath.Join(f.dir, "log")
	return os.Open(name)
}

func newFakeTasks(t *testing.T, h *harness, repo string) *fakeTasks {
	t.Helper()
	f := &fakeTasks{dir: t.TempDir()}
	writeTestFile(t, filepath.Join(f.dir, "log"), "0123456789")
	code := 0
	f.task = &tasks.Task{ID: "0123456789ab", Repository: repo, Base: strings.Repeat("a", 40), CreatedAt: time.Unix(1, 0).UTC(),
		Spec: tasks.Spec{Name: "fix", Prompt: "Fix it", Check: "make test", Timeout: time.Hour, Sandbox: tasks.SandboxSpec{Mode: sandbox.ModeClone}},
		Attempts: []*tasks.Attempt{{Number: 1, Agent: "claude", Sandbox: "fix-1", State: tasks.StateChecking, ExitCode: &code,
			Result: &tasks.Result{Files: 2, LinesAdded: 3, LinesDeleted: 1, Work: sandbox.Work{Repository: repo, Base: "a", Commit: "b", CommitCount: 1,
				Commits: []workspace.Commit{{ID: "b", Subject: "s"}}}},
			Check: &tasks.Check{ExitCode: &code, Duration: 1500 * time.Millisecond}}}}
	h.srv.opts.Tasks = f
	return f
}

func TestTasksAPI(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "GET", "/v1/tasks", nil)
	repo := t.TempDir()
	f := newFakeTasks(t, h, repo)
	var list api.TaskList
	h.expect(http.StatusOK, "GET", "/v1/tasks", nil, &list)
	if len(list.Items) != 1 {
		t.Fatalf("list %+v", list)
	}
	var got api.Task
	h.expect(http.StatusOK, "GET", "/v1/tasks/fix", nil, &got)
	a := got.Attempts[0]
	if !got.Active || got.Mode != api.Clone || *got.TimeoutS != 3600 || a.State != api.TaskStateChecking || a.Result.Files != 2 || len(a.Result.Work.Commits) != 1 ||
		!a.Check.Passed || a.Check.DurationMs != 1500 {
		t.Errorf("task %+v", got)
	}
	if got.Resources != nil || got.KeepRunning != nil {
		t.Errorf("a task with the default limits has the resources %+v and keep_running %v", got.Resources, got.KeepRunning)
	}
	f.task.Sandbox.Resources, f.task.KeepRunning = backend.Resources{CPUs: 2, MemoryBytes: 4 << 30}, true
	h.expect(http.StatusOK, "GET", "/v1/tasks/fix", nil, &got)
	if r := got.Resources; r == nil || *r.Cpus != 2 || *r.MemoryBytes != 4<<30 || r.DiskBytes != nil || got.KeepRunning == nil || !*got.KeepRunning {
		t.Errorf("resources %+v, keep_running %v", r, got.KeepRunning)
	}
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/tasks/other", nil)

	h.expect(http.StatusCreated, "POST", "/v1/tasks", map[string]any{
		"prompt": "Fix it", "agents": []string{"claude", "codex"}, "count": 2, "check": "make test", "parallel": 3, "timeout_s": 60,
		"sandbox": map[string]any{"agent": "", "workspace": repo, "mode": "clone", "env": map[string]string{"A": "b"}},
	}, nil)
	want := tasks.Spec{Prompt: "Fix it", Agents: []string{"claude", "codex"}, Count: 2, Check: "make test", Parallel: 3, Timeout: time.Minute,
		Sandbox: tasks.SandboxSpec{Workspace: repo, Mode: sandbox.ModeClone, Env: map[string]string{"A": "b"}}}
	if len(f.specs) != 1 || !reflect.DeepEqual(f.specs[0], want) {
		t.Errorf("spec %+v, want %+v", f.specs, want)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/tasks", map[string]any{"prompt": "x", "sandbox": map[string]any{"agent": "claude", "workspace": repo, "worktree": "w"}})

	if resp, body := h.do("GET", "/v1/tasks/fix/attempts/1/log?offset=4", nil); string(body) != "456789" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("log %q %v", body, resp.Header)
	}
	if resp, body := h.do("GET", "/v1/tasks/fix/attempts/1/log?offset=40", nil); resp.StatusCode != http.StatusOK || len(body) != 0 {
		t.Errorf("log after its end: %d %q", resp.StatusCode, body)
	}
	if resp, body := h.do("GET", "/v1/tasks/fix/attempts/1/diff", nil); string(body) != "diff --git a/x b/x\n" || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/x-diff") {
		t.Errorf("diff %q %v", body, resp.Header)
	}
	h.expectError(http.StatusConflict, "conflict", "GET", "/v1/tasks/fix/attempts/2/diff", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/tasks/fix/attempts/1/diff?to=0", nil)

	var b api.SandboxBranch
	h.expect(http.StatusOK, "POST", "/v1/tasks/fix/attempts/1/pick", map[string]any{"branch": "try"}, &b)
	if b.Branch != "try" || !b.Created || b.Work.CommitCount != 1 {
		t.Errorf("branch %+v", b)
	}
	h.expect(http.StatusOK, "POST", "/v1/tasks/fix/stop", nil, nil)
	h.expectError(http.StatusConflict, "conflict", "DELETE", "/v1/tasks/fix", nil)
	h.expect(http.StatusNoContent, "DELETE", "/v1/tasks/fix?force=true", nil, nil)
}

// fakeBranchManager adds the branch method to the fake manager.
type fakeBranchManager struct {
	*fakeManager
	reqs []sandbox.BranchRequest
}

func (m *fakeBranchManager) MakeBranch(_ context.Context, req sandbox.BranchRequest) (*sandbox.Operation, error) {
	if req.Branch == "bad" {
		return nil, errors.New("bad")
	}
	m.reqs = append(m.reqs, req)
	return &sandbox.Operation{ID: "op-1", Kind: sandbox.OpBranch, State: sandbox.OpSucceeded, CreatedAt: time.Now(),
		Branch: &sandbox.BranchResult{Branch: req.Branch, Moved: true}}, nil
}

func TestBranchAPI(t *testing.T) {
	th := newTokenHarness(t)
	th.withFakeManager()
	th.expectError(http.StatusNotImplemented, "not_implemented", "POST", "/v1/sandboxes/box/branch", map[string]any{})
	m := &fakeBranchManager{fakeManager: newFakeManager()}
	th.mgr, th.srv.mgr = m.fakeManager, m
	base := t.TempDir()
	repo := filepath.Join(base, "repo")
	sub := filepath.Join(repo, "sub")
	writeTestFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeTestFile(t, filepath.Join(sub, "x"), "x")
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", Mode: sandbox.ModeReview, Workspace: sub})
	var op api.Operation
	th.expect(http.StatusAccepted, "POST", "/v1/sandboxes/box/branch", map[string]any{"branch": "try", "committed": true, "message": "m"}, &op)
	want := []sandbox.BranchRequest{{Sandbox: "box", Branch: "try", WorkRequest: sandbox.WorkRequest{Committed: true, Message: "m"}}}
	if op.Branch == nil || op.Branch.Branch != "try" || !op.Branch.Moved || op.Branch.Work.Commits == nil || !reflect.DeepEqual(m.reqs, want) {
		t.Errorf("operation %+v, requests %+v", op, m.reqs)
	}

	// The branch goes to the repository, which must be in the roots.
	_, all := th.token("all", tokens.ScopeRun, base)
	_, narrow := th.token("narrow", tokens.ScopeRun, sub)
	newFakeTasks(t, th.harness, repo)
	for _, tc := range []struct {
		name, token, path string
		body              map[string]any
		status            int
	}{
		{"branch", all, "/v1/sandboxes/box/branch", map[string]any{}, http.StatusAccepted},
		{"branch outside", narrow, "/v1/sandboxes/box/branch", map[string]any{}, http.StatusForbidden},
		{"pick", all, "/v1/tasks/fix/attempts/1/pick", map[string]any{}, http.StatusOK},
		{"pick outside", narrow, "/v1/tasks/fix/attempts/1/pick", map[string]any{}, http.StatusForbidden},
		{"task", all, "/v1/tasks", map[string]any{"prompt": "x", "sandbox": map[string]any{"agent": "claude", "workspace": sub}}, http.StatusCreated},
		{"task outside", narrow, "/v1/tasks", map[string]any{"prompt": "x", "sandbox": map[string]any{"agent": "claude", "workspace": sub}}, http.StatusForbidden},
	} {
		if ans := th.send(TransportSSH, "POST", tc.path, tc.token, tc.body); ans.status != tc.status {
			t.Errorf("%s: %d %s", tc.name, ans.status, ans.body)
		}
	}
}
