package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestWorktreeCreate(t *testing.T) {
	bg := context.Background()
	te, gd := newGitEnv(t)
	repo := gd.repo
	first := strings.TrimSpace(runGitT(t, repo, "rev-parse", "HEAD"))
	commit(t, repo, "second.txt")
	put(t, repo, ".worktreeinclude", ".env\n")
	put(t, repo, ".gitignore", ".env\n")
	runGitT(t, repo, "add", ".")
	runGitT(t, repo, "commit", "-q", "-m", "include")
	put(t, repo, ".env", "secret")
	put(t, repo, "u.txt", "untracked")

	// The whole branch gives the name, and the ignored file comes along.
	a := te.create(CreateRequest{Agent: "shell", Workspace: repo, Worktree: "feat/y"})
	if want := filepath.Join(repo+".worktrees", "feat", "y"); a.Name != "shell-feat-y" || a.Workspace != want {
		t.Errorf("name %q, workspace %q", a.Name, a.Workspace)
	}
	if a.Worktree == nil || *a.Worktree != (WorktreeState{Repo: repo, Branch: "feat/y", NewBranch: true}) {
		t.Errorf("worktree %+v", a.Worktree)
	}
	if content(a.Workspace, ".env") != "secret" || content(a.Workspace, "u.txt") != "-" || a.CopiedFiles == nil || a.CopiedFiles.Count != 1 {
		t.Errorf("copied files %+v", a.CopiedFiles)
	}
	b := te.create(CreateRequest{Agent: "shell", Workspace: repo, Worktree: "fix/y", Include: []string{"u.*"}})
	if b.Name != "shell-fix-y" || content(b.Workspace, "u.txt") != "untracked" {
		t.Errorf("name %q, u.txt %q", b.Name, content(b.Workspace, "u.txt"))
	}
	// Another agent in the same worktree: no copy, and the branch is still a
	// branch of Sandpit.
	c := te.create(CreateRequest{Agent: "claude", Workspace: repo, Worktree: "feat/y", Include: []string{"u.txt"}})
	if c.Worktree == nil || !c.Worktree.NewBranch || content(c.Workspace, "u.txt") != "-" || !sbWarns(c, "was there before, so Sandpit copied no files into it") {
		t.Errorf("second sandbox %+v, warnings %q", c.Worktree, c.Warnings)
	}
	// A worktree of a worktree is next to the repository.
	d := te.create(CreateRequest{Agent: "shell", Workspace: a.Workspace, Worktree: "zz"})
	if d.Workspace != filepath.Join(repo+".worktrees", "zz") {
		t.Errorf("workspace %q", d.Workspace)
	}
	// From an older commit. A pattern does not replace a file of the branch.
	e := te.create(CreateRequest{Agent: "shell", Workspace: repo, Worktree: "old", WorktreeFrom: first})
	if got := strings.TrimSpace(runGitT(t, e.Workspace, "rev-parse", "HEAD")); got != first {
		t.Errorf("HEAD %s, want %s", got, first)
	}
	for _, tc := range []struct {
		req  CreateRequest
		want string
	}{
		{CreateRequest{Worktree: "x", WorktreeFrom: "nothing"}, `the repository has no commit "nothing"`},
		{CreateRequest{WorktreeFrom: first}, "the start commit is for the branch of a new worktree"},
		{CreateRequest{Worktree: "x", WorktreeFrom: first, IncludeUncommitted: true}, "starts at another commit than the changes"},
	} {
		tc.req.Agent, tc.req.Workspace = "shell", repo
		_, err := te.m.Create(bg, tc.req)
		if wantCode(t, err, CodeInvalid); !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v", tc.req, err)
		}
		if pathExists(repo+".worktrees/x") || runGitT(t, repo, "branch", "--list", "x") != "" {
			t.Fatalf("%+v left a worktree or a branch", tc.req)
		}
	}
	// The changes go into a worktree that starts at the same commit.
	put(t, repo, "second.txt", "changed")
	f := te.create(CreateRequest{Agent: "shell", Workspace: repo, Worktree: "wip", IncludeUncommitted: true})
	if content(f.Workspace, "second.txt") != "changed" || content(f.Workspace, "u.txt") != "untracked" {
		t.Error("the worktree does not have the changes")
	}
	// The state file keeps the worktree.
	te.reopen()
	if got := te.get("shell-feat-y"); got.Worktree == nil || got.Worktree.Branch != "feat/y" || got.CopiedFiles == nil {
		t.Errorf("after a restart: %+v", got.Worktree)
	}
}

func TestWorktreeEmptyRepository(t *testing.T) {
	te, gd := newGitEnv(t)
	runGitT(t, gd.repo, "update-ref", "-d", "HEAD")
	_, err := te.m.Create(context.Background(), CreateRequest{Agent: "shell", Workspace: gd.repo, Worktree: "x"})
	if wantCode(t, err, CodeInvalid); !strings.Contains(err.Error(), "the repository "+gd.repo+" has no commits") {
		t.Errorf("error %v", err)
	}
}

func TestRemoveWithWorktree(t *testing.T) {
	bg := context.Background()
	te, gd := newGitEnv(t)
	repo := gd.repo
	sb := te.create(CreateRequest{Agent: "shell", Workspace: repo, Worktree: "feat/y"})
	refused := func(what, want string) {
		t.Helper()
		_, err := te.m.RemoveWithWorktree(bg, sb.Name, false)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: %v, want %q", what, err, want)
		}
		if te.get(sb.Name) == nil || !pathExists(sb.Workspace) {
			t.Fatalf("%s: the refusal removed something", what)
		}
	}
	put(t, sb.Workspace, "u.txt", "x")
	refused("a new file", "has 1 file that is not committed: u.txt")
	commit(t, sb.Workspace, "u.txt")
	refused("a commit", "the branch feat/y has 1 commit that no other branch has")
	other := te.create(CreateRequest{Agent: "claude", Workspace: sb.Workspace})
	refused("another sandbox", "is also a folder of "+other.Name)
	te.mustOp(te.m.Remove(bg, other.Name, false))
	put(t, sb.Workspace, ".gitignore", "deps/\n")
	runGitT(t, sb.Workspace, "add", ".gitignore")
	runGitT(t, sb.Workspace, "commit", "-q", "-m", "ignore")
	own := filepath.Join(sb.Workspace, "deps", "own")
	runGitT(t, sb.Workspace, "init", "-q", own)
	commit(t, own, "work")
	refused("a repository in an ignored folder", "has ignored folders with Git repositories that can have commits that are nowhere else: deps/own")
	if err := os.RemoveAll(own); err != nil {
		t.Fatal(err)
	}
	runGitT(t, repo, "merge", "-q", "feat/y")
	op := te.mustOp(te.m.RemoveWithWorktree(bg, sb.Name, false))
	if op.Sandbox != nil && len(op.Sandbox.Warnings) > 0 {
		t.Errorf("warnings %q", op.Sandbox.Warnings)
	}
	if pathExists(repo+".worktrees") || strings.Contains(strings.TrimSpace(runGitT(t, repo, "worktree", "list")), "\n") || runGitT(t, repo, "branch", "--list", "feat/y") != "" {
		t.Error("the worktree or the branch stays")
	}

	// A branch of the user stays.
	runGitT(t, repo, "branch", "mine")
	sb = te.create(CreateRequest{Agent: "shell", Workspace: repo, Worktree: "mine"})
	commit(t, sb.Workspace, "m.txt")
	te.mustOp(te.m.RemoveWithWorktree(bg, sb.Name, false))
	if pathExists(sb.Workspace) || runGitT(t, repo, "branch", "--list", "mine") == "" {
		t.Error("the worktree stays, or the branch is gone")
	}

	// The empty file of a shadow file does not keep the worktree.
	sb = te.create(CreateRequest{Agent: "shell", Workspace: repo, Worktree: "shadow", Shadows: []string{"key.txt:file"}})
	put(t, sb.Workspace, "key.txt", "x")
	refused("a key of the user", "has 1 file that is not committed: key.txt")
	put(t, sb.Workspace, "key.txt", "")
	te.mustOp(te.m.RemoveWithWorktree(bg, sb.Name, false))
	if pathExists(sb.Workspace) {
		t.Error("the worktree with a shadow file stays")
	}

	// No worktree.
	sb = te.create(CreateRequest{Agent: "shell", Workspace: repo})
	refused("the main work tree", "is not a linked Git worktree")
	sb = te.create(CreateRequest{Agent: "shell"})
	_, err := te.m.RemoveWithWorktree(bg, sb.Name, false)
	wantCode(t, err, CodeInvalid)

	// A folder that is gone does not stop the remove.
	sb = te.create(CreateRequest{Agent: "shell", Workspace: repo, Worktree: "gone"})
	if err := os.RemoveAll(sb.Workspace); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.RemoveWithWorktree(bg, sb.Name, false))
	if _, err := te.m.Lookup(sb.Name); err == nil {
		t.Error("the sandbox stays")
	}
}

// The sandbox writes a file between the check and its stop: the worktree
// stays, with a warning.
func TestRemoveWithWorktreeLateChange(t *testing.T) {
	bg := context.Background()
	te, gd := newGitEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: gd.repo, Worktree: "late", Start: true})
	_, err := te.m.RemoveWithWorktree(bg, sb.Name, false)
	wantCode(t, err, CodeConflict)
	// The hint works for a sandbox that runs.
	put(t, sb.Workspace, "early.txt", "x")
	_, err = te.m.RemoveWithWorktree(bg, sb.Name, true)
	if e := asError(err, CodeInternal); !strings.Contains(e.Hint, "Or remove only the sandbox: sandpit rm -f "+sb.Name+".") {
		t.Errorf("hint %q", e.Hint)
	}
	runGitT(t, sb.Workspace, "clean", "-q", "-f")
	te.m.impl.opHook = func(kind, _, _ string) {
		if kind == OpRemove {
			put(t, sb.Workspace, "late.txt", "x")
		}
	}
	op := te.mustOp(te.m.RemoveWithWorktree(bg, sb.Name, true))
	if op.Sandbox == nil || len(op.Sandbox.Warnings) != 1 || !strings.Contains(op.Sandbox.Warnings[0], "its worktree "+sb.Workspace+" stays: the worktree") {
		t.Fatalf("operation %+v", op.Sandbox)
	}
	if content(sb.Workspace, "late.txt") != "x" {
		t.Error("the late file is gone")
	}
}

func TestSharedWith(t *testing.T) {
	bg := context.Background()
	te, gd := newGitEnv(t)
	repo := gd.repo
	a := te.create(CreateRequest{Agent: "shell", Workspace: repo, Name: "aa", Start: true})
	if len(a.SharedWith) != 0 {
		t.Errorf("one sandbox: %q", a.SharedWith)
	}
	b := te.create(CreateRequest{Agent: "shell", Workspace: repo, Name: "bb", Start: true})
	if !slices.Equal(b.SharedWith, []string{"aa"}) {
		t.Errorf("the second sandbox: %q", b.SharedWith)
	}
	// A parent folder counts. A worktree with the main Git directory, a clone
	// and a review sandbox do not.
	te.create(CreateRequest{Agent: "claude", Workspace: filepath.Dir(repo), Name: "parent", Start: true})
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Worktree: "wt", Name: "wt", Start: true})
	te.create(CreateRequest{Agent: "claude", Workspace: repo, Mode: ModeClone, Name: "cl", Start: true})
	if got := te.get("aa").SharedWith; !slices.Equal(got, []string{"bb", "parent"}) {
		t.Errorf("shared with %q", got)
	}
	if got := te.get("cl").SharedWith; got != nil {
		t.Errorf("a clone is shared with %q", got)
	}
	te.mustOp(te.m.Stop(bg, "bb", 0))
	for _, sb := range te.m.List(bg, ListFilter{}) {
		if sb.Name == "aa" && !slices.Equal(sb.SharedWith, []string{"parent"}) {
			t.Errorf("after a stop: %q", sb.SharedWith)
		}
	}
}

// The error of a name names the real difference.
func TestNameTakenDifference(t *testing.T) {
	te, gd := newGitEnv(t)
	te.create(CreateRequest{Agent: "claude", Workspace: gd.repo, Name: "app"})
	for _, tc := range []struct {
		req  CreateRequest
		want string
	}{
		{CreateRequest{Agent: "claude", Workspace: gd.repo, Mode: ModeClone}, "the name app is taken by a sandbox with another mode (direct, not clone)"},
		{CreateRequest{Agent: "shell", Workspace: gd.repo}, "the name app is taken by a sandbox with another agent (claude, not shell)"},
		{CreateRequest{Agent: "shell", Workspace: gd.base}, "the name app is taken by a sandbox with another agent (claude, not shell) and another workspace"},
		{CreateRequest{Agent: "claude"}, "the name app is taken by a sandbox with another mode (direct, not mountless)"},
	} {
		tc.req.Name = "app"
		_, err := te.m.Create(context.Background(), tc.req)
		if wantCode(t, err, CodeConflict); err.Error() != tc.want {
			t.Errorf("%+v: %q, want %q", tc.req, err.Error(), tc.want)
		}
	}
}
