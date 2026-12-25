package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestAPICloneInfo(t *testing.T) {
	id := strings.Repeat("a", 40)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	base := sandbox.CloneState{Source: "/src", Remote: "sandpit-x", Path: "/src"}
	ready, checked := base, base
	ready.Ready = true
	checked.Ready, checked.CheckedAt, checked.UnmergedCommits, checked.UncommittedFiles = true, at, 2, 1
	checked.Branch, checked.Head, checked.Branches = "main", id, []sandbox.CloneBranch{{Name: "main", Commit: id}}
	checked.Note = "note"
	common := `{"path":"/src","ready":true,"remote":"sandpit-x","source":"/src"`
	for _, tc := range []struct {
		name  string
		state sandbox.CloneState
		want  string
	}{
		{"not made", base, `{"path":"/src","ready":false,"remote":"sandpit-x","source":"/src"}`},
		// No number: a client must not read "no commits".
		{"no check", ready, common + `,"unchecked":true}`},
		{"checked", checked, common + `,"branch":"main","branches":[{"commit":"` + id + `","name":"main"}],"checked_at":"2026-01-02T03:04:05Z","head":"` + id +
			`","note":"note","stashes":0,"unchecked":false,"uncommitted_files":1,"unfetched_commits":0,"unmerged_commits":2}`},
	} {
		b, err := json.Marshal(apiCloneInfo(&tc.state))
		if err != nil {
			t.Fatal(err)
		}
		var got, want any
		if json.Unmarshal(b, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil {
			t.Fatal("bad JSON")
		}
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		if string(g) != string(w) {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, g, w)
		}
	}
}

func TestCheckSandboxClone(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "cl", Mode: sandbox.ModeClone, State: sandbox.StateRunning,
		Clone: &sandbox.CloneState{Ready: true, CheckedAt: time.Now(), UnfetchedCommits: 3}})
	var sb api.Sandbox
	h.expect(http.StatusOK, http.MethodPost, "/v1/sandboxes/cl/clone/check", nil, &sb)
	if sb.Clone == nil || deref(sb.Clone.UnfetchedCommits) != 3 {
		t.Errorf("sandbox %+v", sb.Clone)
	}
	h.expectError(http.StatusNotFound, "not_found", http.MethodPost, "/v1/sandboxes/none/clone/check", nil)
}

func TestCreateRequestHostFiles(t *testing.T) {
	from, off, on := "v1.2", false, true
	req, err := createRequest(api.SandboxCreate{Agent: "shell", WorktreeFrom: &from, Include: &[]string{".env*"}, IncludeUncommitted: &on, CloneOrigin: &off})
	if err != nil {
		t.Fatal(err)
	}
	if req.WorktreeFrom != from || !slices.Equal(req.Include, []string{".env*"}) || !req.IncludeUncommitted || req.CloneOrigin == nil || *req.CloneOrigin {
		t.Errorf("request %+v", req)
	}
	if req, err = createRequest(api.SandboxCreate{Agent: "shell"}); err != nil || req.CloneOrigin != nil || req.IncludeUncommitted || req.Include != nil {
		t.Errorf("empty request %+v, %v", req, err)
	}
}

func TestAPISandboxHostFields(t *testing.T) {
	out := apiSandbox(&sandbox.Sandbox{ID: "0123456789ab", Name: "wt",
		Worktree:    &sandbox.WorktreeState{Repo: "/src", Branch: "feat/a", NewBranch: true},
		CopiedFiles: &sandbox.CopiedFiles{Count: 2, Names: []string{".env", "a.txt"}},
		Shadows:     []string{"/w/a", "/w/.env"},
		ShadowFiles: []string{"/w/.env"},
		SharedWith:  []string{"other"}})
	if !slices.Equal(deref(out.ShadowFiles), []string{"/w/.env"}) {
		t.Errorf("shadow files %v", deref(out.ShadowFiles))
	}
	if w := out.Worktree; w == nil || w.Repository != "/src" || w.Branch != "feat/a" || !w.NewBranch {
		t.Errorf("worktree %+v", w)
	}
	if c := out.CopiedFiles; c == nil || c.Count != 2 || !slices.Equal(c.Names, []string{".env", "a.txt"}) {
		t.Errorf("copied files %+v", c)
	}
	if !slices.Equal(deref(out.SharedWith), []string{"other"}) {
		t.Errorf("shared with %v", deref(out.SharedWith))
	}
	if out = apiSandbox(&sandbox.Sandbox{}); out.Worktree != nil || out.CopiedFiles != nil || out.SharedWith != nil {
		t.Errorf("empty sandbox %+v", out)
	}
}

func TestAPICloneDiff(t *testing.T) {
	d := &review.Diff{Clone: &review.CloneRange{Base: "b", Head: "h", Branch: "main", Commits: 2, Uncommitted: true},
		Changes: []review.Change{{Path: "a", Kind: review.KindAdded, New: &review.Side{Type: review.TypeFile, Mode: 0o644}}}}
	out := apiReviewDiff("cl", "/src", d, true)
	if c := out.Clone; c == nil || c.Base != "b" || c.Head != "h" || deref(c.Branch) != "main" || c.Commits != 2 || !c.Uncommitted {
		t.Errorf("clone %+v", c)
	}
	// The size is not known, and the Git and ignored lists are for review
	// mode only.
	if out.Git != nil || out.Ignored != nil || len(out.Changes) != 1 || out.Changes[0].New.Size != nil {
		t.Errorf("diff %+v", out)
	}
	if out = apiReviewDiff("rv", "/src", &review.Diff{Changes: []review.Change{{Path: "a", New: &review.Side{Type: review.TypeFile}}}}, false); out.Clone != nil || out.Changes[0].New.Size == nil {
		t.Errorf("review diff %+v", out)
	}
}

func TestDeleteSandboxWorktree(t *testing.T) {
	h := newHarness(t)
	m := h.withFakeManager()
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	m.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "wt", Workspace: repo, State: sandbox.StateStopped})
	s := &server{}
	if e := s.authorizeWorktreeRemove(requestAs(principal{scope: "admin"}), m, "wt"); e != nil {
		t.Errorf("admin: %+v", e)
	}
	if e := s.authorizeWorktreeRemove(requestAs(runPrincipal(repo)), m, "wt"); e != nil {
		t.Errorf("run token with the root: %+v", e)
	}
	if e := s.authorizeWorktreeRemove(requestAs(runPrincipal(t.TempDir())), m, "wt"); e == nil || e.Status != http.StatusForbidden || e.Hint == "" {
		t.Errorf("run token with no root: %+v", e)
	}
	var op api.Operation
	h.expect(http.StatusAccepted, http.MethodDelete, "/v1/sandboxes/wt?worktree=true&force=true", nil, &op)
	if !m.withTree || !m.force {
		t.Errorf("worktree %v, force %v", m.withTree, m.force)
	}
	h.expect(http.StatusAccepted, http.MethodDelete, "/v1/sandboxes/wt", nil, &op)
	if m.withTree || m.force {
		t.Errorf("a plain removal: worktree %v, force %v", m.withTree, m.force)
	}
}
