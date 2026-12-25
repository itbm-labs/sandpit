package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func makeWorktree(t *testing.T, repo string, o WorktreeOptions) *Worktree {
	t.Helper()
	wt, err := CreateWorktree(context.Background(), repo, o)
	if err != nil {
		t.Fatal(err)
	}
	return wt
}

func write(t *testing.T, name, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeName(t *testing.T) {
	for p, want := range map[string]string{
		"/src/app":                       "app",
		"/src/app.worktrees/x":           "x",
		"/src/app.worktrees/feat/x":      "feat/x",
		"/src/app.worktrees/feat/x/":     "feat/x",
		"/src/app.worktrees":             "app.worktrees",
		"/src/.worktrees/x":              "x",
		"/a.worktrees/b/c.worktrees/d/e": "d/e",
		"/":                              string(filepath.Separator),
	} {
		if got := WorktreeName(p); got != want {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
}

// A worktree of a worktree is next to the main work tree, and starts at the
// HEAD of the work tree that the caller gave.
func TestCreateWorktreeInWorktree(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	a := makeWorktree(t, repo, WorktreeOptions{Branch: "feat/a"})
	if !a.New || !a.NewBranch || a.Repo != repo || a.Branch != "feat/a" {
		t.Errorf("first worktree %+v", a)
	}
	write(t, filepath.Join(a.Path, "a.txt"), "a")
	git(t, a.Path, "add", ".")
	git(t, a.Path, "commit", "-q", "-m", "a")
	b := makeWorktree(t, filepath.Join(a.Path, "sub"), WorktreeOptions{Branch: "b"})
	if b.Path != filepath.Join(repo+".worktrees", "b") || b.Repo != repo {
		t.Errorf("worktree of a worktree %+v", b)
	}
	if git(t, b.Path, "rev-parse", "HEAD") != git(t, a.Path, "rev-parse", "HEAD") {
		t.Error("the new branch does not start at the HEAD of the worktree")
	}
	info, err := Inspect(a.Path)
	if err != nil {
		t.Fatal(err)
	}
	if got := WorktreeFolder(info, "b"); got != b.Path {
		t.Errorf("WorktreeFolder = %s, want %s", got, b.Path)
	}
	if again := makeWorktree(t, a.Path, WorktreeOptions{Branch: "b"}); again.New || again.NewBranch || again.Path != b.Path || again.Repo != repo {
		t.Errorf("an existing worktree %+v", again)
	}
}

func TestCreateWorktreeFrom(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	first := git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "tag", "v1")
	git(t, repo, "branch", "old")
	write(t, filepath.Join(repo, "new.txt"), "n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "new")
	git(t, repo, "update-ref", "refs/remotes/origin/dev", first)
	for i, from := range []string{"v1", "origin/dev", first[:12], "main~1"} {
		b := string(rune('a' + i))
		wt := makeWorktree(t, repo, WorktreeOptions{Branch: b, From: from})
		if got := git(t, wt.Path, "rev-parse", "HEAD"); got != first {
			t.Errorf("from %s: HEAD %s, want %s", from, got, first)
		}
		if got := git(t, repo, "for-each-ref", "--format=%(upstream)", "refs/heads/"+b); got != "" {
			t.Errorf("from %s: the branch follows %s", from, got)
		}
	}
	// A branch that exists must contain the commit.
	if _, err := CreateWorktree(ctx, repo, WorktreeOptions{Branch: "old", From: "main"}); err == nil || !strings.Contains(err.Error(), `the branch "old" exists and does not contain "main"`) {
		t.Errorf("an old branch: %v", err)
	}
	if wt := makeWorktree(t, repo, WorktreeOptions{Branch: "old", From: "v1"}); wt.NewBranch || !wt.New {
		t.Errorf("a branch that contains the commit: %+v", wt)
	}
	for _, bad := range []string{"nothing", "-x", "--all", "HEAD:README", "a\nb", "^main", strings.Repeat("a", 2000)} {
		if _, err := CreateWorktree(ctx, repo, WorktreeOptions{Branch: "z", From: bad}); err == nil || !strings.Contains(err.Error(), "the repository has no commit ") {
			t.Errorf("from %.20q: %v", bad, err)
		}
	}
	if got := git(t, repo, "branch", "--list", "z"); got != "" {
		t.Errorf("a refused create made the branch %q", got)
	}
}

func TestCreateWorktreeEmptyRepository(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := filepath.Join(t.TempDir(), "empty")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	if _, err := CreateWorktree(context.Background(), repo, WorktreeOptions{Branch: "x"}); !errors.Is(err, ErrNoCommits) {
		t.Errorf("error %v", err)
	}
	if _, err := os.Lstat(repo + ".worktrees"); !os.IsNotExist(err) {
		t.Errorf("the worktrees folder: %v", err)
	}
	if _, err := OpenHostTree(context.Background(), repo); !errors.Is(err, ErrNoCommits) {
		t.Errorf("OpenHostTree: %v", err)
	}
}

func TestWorktreeUndo(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	git(t, repo, "branch", "old")
	ctx, cancel := context.WithCancel(context.Background())
	a := makeWorktree(t, repo, WorktreeOptions{Branch: "feat/a"})
	b := makeWorktree(t, repo, WorktreeOptions{Branch: "old"})
	again := makeWorktree(t, repo, WorktreeOptions{Branch: "old"})
	cancel()
	again.Undo(ctx)
	if !isDirPath(b.Path) {
		t.Fatal("the undo removed a worktree that existed")
	}
	a.Undo(ctx)
	b.Undo(ctx)
	if got := git(t, repo, "branch", "--format=%(refname:short)"); got != "main\nold" {
		t.Errorf("branches %q", got)
	}
	if got := git(t, repo, "worktree", "list"); strings.Contains(got, "\n") {
		t.Errorf("worktrees %q", got)
	}
	if _, err := os.Lstat(repo + ".worktrees"); !os.IsNotExist(err) {
		t.Errorf("the worktrees folder: %v", err)
	}
}

func TestInspectAndRemoveWorktree(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	write(t, filepath.Join(repo, ".gitignore"), "*.log\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "ignore")
	wt := makeWorktree(t, repo, WorktreeOptions{Branch: "feat/a"})
	inspect := func(drop string) *WorktreeStatus {
		t.Helper()
		s, err := InspectWorktree(ctx, wt.Path, drop)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	write(t, filepath.Join(wt.Path, "x.log"), "ignored")
	if s := inspect("feat/a"); len(s.Files) != 0 || s.Commits != 0 || s.Branch != "feat/a" || s.Repo != repo || s.Locked || s.Submodules {
		t.Errorf("a clean worktree: %+v", s)
	}
	// The empty file of a shadow file is no work, but its content is.
	write(t, filepath.Join(wt.Path, "conf", ".env"), "")
	write(t, filepath.Join(wt.Path, "README"), "")
	for want, places := range map[string][]string{"README conf/.env": nil, "README": {"conf/.env", "README"}} {
		if s, err := InspectWorktree(ctx, wt.Path, "", places...); err != nil || strings.Join(s.Files, " ") != want {
			t.Errorf("places %q: %+v, %v", places, s, err)
		}
	}
	write(t, filepath.Join(wt.Path, "conf", ".env"), "KEY=1")
	if s, err := InspectWorktree(ctx, wt.Path, "", "conf/.env"); err != nil || len(s.Files) != 2 {
		t.Errorf("a file with content: %+v, %v", s, err)
	}
	if err := os.RemoveAll(filepath.Join(wt.Path, "conf")); err != nil {
		t.Fatal(err)
	}
	// Changes, new files and a repository in the worktree.
	write(t, filepath.Join(wt.Path, "README"), "changed")
	write(t, filepath.Join(wt.Path, "new", "a.txt"), "a")
	git(t, wt.Path, "init", "-q", "nested")
	write(t, filepath.Join(wt.Path, "nested", "f"), "f")
	if s := inspect(""); !slices.Equal(s.Files, []string{"README", "nested/", "new/a.txt"}) {
		t.Errorf("files %q", s.Files)
	}
	if err := os.RemoveAll(filepath.Join(wt.Path, "nested")); err != nil {
		t.Fatal(err)
	}
	git(t, wt.Path, "add", ".")
	git(t, wt.Path, "commit", "-q", "-m", "a")
	// The commit is only on the branch: it is lost only with the branch.
	if s := inspect("feat/a"); len(s.Files) != 0 || s.Commits != 1 {
		t.Errorf("a commit on the branch: %+v", s)
	}
	if s := inspect(""); s.Commits != 0 {
		t.Errorf("the branch stays: %+v", s)
	}
	// A detached HEAD has a commit of its own.
	git(t, wt.Path, "switch", "-q", "--detach")
	write(t, filepath.Join(wt.Path, "b.txt"), "b")
	git(t, wt.Path, "add", ".")
	git(t, wt.Path, "commit", "-q", "-m", "b")
	if s := inspect(""); s.Commits != 1 || s.Branch != "" {
		t.Errorf("a detached HEAD: %+v", s)
	}
	if s := inspect("feat/a"); s.Commits != 2 {
		t.Errorf("a detached HEAD and the branch: %+v", s)
	}
	git(t, wt.Path, "switch", "-q", "feat/a")
	git(t, repo, "worktree", "lock", wt.Path)
	if s := inspect(""); !s.Locked {
		t.Error("a locked worktree is not locked")
	}
	git(t, repo, "worktree", "unlock", wt.Path)
	git(t, repo, "merge", "-q", "feat/a")

	// A filter driver must not run, and a hook must not run.
	marker := filepath.Join(t.TempDir(), "ran")
	git(t, repo, "config", "core.fsmonitor", "touch "+marker)
	write(t, filepath.Join(repo, ".git", "hooks", "reference-transaction"), "#!/bin/sh\ntouch "+marker+"\n")
	if err := os.Chmod(filepath.Join(repo, ".git", "hooks", "reference-transaction"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := inspect("feat/a")
	if s.Commits != 0 || len(s.Files) != 0 {
		t.Fatalf("a merged worktree: %+v", s)
	}
	if b, err := s.Remove(ctx); err != nil || b != "feat/a" {
		t.Fatalf("remove: %q %v", b, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a command of the repository ran")
	}
	git(t, repo, "config", "--unset", "core.fsmonitor")
	if _, err := os.Lstat(repo + ".worktrees"); !os.IsNotExist(err) {
		t.Errorf("the worktrees folder: %v", err)
	}
	if got := git(t, repo, "worktree", "list"); strings.Contains(got, "\n") {
		t.Errorf("worktrees %q", got)
	}
	if got := git(t, repo, "branch", "--list", "feat/a"); got != "" {
		t.Errorf("branches %q", got)
	}
	if _, err := InspectWorktree(ctx, repo, ""); err == nil {
		t.Error("the main work tree is not refused")
	}
}

// TestInspectWorktreeRepos checks the Git repositories in the ignored folders of
// a worktree.
func TestInspectWorktreeRepos(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	write(t, filepath.Join(repo, ".gitignore"), "deps/\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "ignore")
	wt := makeWorktree(t, repo, WorktreeOptions{Branch: "a"})
	want := func(repos ...string) {
		t.Helper()
		s, err := InspectWorktree(ctx, wt.Path, "a")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(s.Repos, repos) || s.Unsearched || len(s.Files) != 0 {
			t.Errorf("repositories %q, want %q; %+v", s.Repos, repos, s)
		}
	}
	commit := func(dir, name string) {
		t.Helper()
		write(t, filepath.Join(dir, name), name)
		git(t, dir, "add", ".")
		git(t, dir, "commit", "-q", "-m", name)
	}
	want()
	// A clone with the commits of its remote, and a repository with no commit.
	clone := filepath.Join(wt.Path, "deps", "clone")
	git(t, repo, "tag", "v1")
	git(t, repo, "clone", "-q", repo, clone)
	git(t, wt.Path, "init", "-q", "deps/empty")
	want()
	// A commit, also when a tag has it, a detached HEAD and a stash entry.
	commit(clone, "one")
	want("deps/clone")
	git(t, clone, "tag", "mine")
	want("deps/clone")
	git(t, clone, "push", "-q", "origin", "HEAD:refs/heads/pushed")
	want()
	git(t, clone, "switch", "-q", "--detach")
	commit(clone, "two")
	want("deps/clone")
	git(t, clone, "switch", "-q", "-")
	git(t, clone, "reflog", "expire", "--expire=now", "--all")
	want()
	write(t, filepath.Join(clone, "one"), "changed")
	git(t, clone, "stash")
	want("deps/clone")
	git(t, clone, "stash", "drop")
	want()
	// A repository with no remote, a bare one, and one that git cannot read.
	own := filepath.Join(wt.Path, "deps", "a", "own")
	git(t, wt.Path, "init", "-q", own)
	commit(own, "one")
	git(t, repo, "init", "-q", "--bare", filepath.Join(wt.Path, "deps", "bare.git"))
	git(t, own, "push", "-q", filepath.Join(wt.Path, "deps", "bare.git"), "HEAD:refs/heads/x")
	bad := filepath.Join(wt.Path, "deps", "bad")
	git(t, wt.Path, "init", "-q", bad)
	write(t, filepath.Join(bad, ".git", "config"), "[core\n")
	want("deps/a/own", "deps/bad", "deps/bare.git")

	// A command of the configuration must not run.
	marker := filepath.Join(t.TempDir(), "ran")
	git(t, own, "config", "core.fsmonitor", "touch "+marker)
	git(t, own, "config", "core.pager", "touch "+marker)
	want("deps/a/own", "deps/bad", "deps/bare.git")
	if _, err := os.Stat(marker); err == nil {
		t.Error("a command of the nested repository ran")
	}

	// The end of the context, and the bound.
	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := nestedRepos(done, wt.Path); err == nil {
		t.Error("no error after the end of the context")
	}
	rs := openRoots([]string{wt.Path})
	defer closeRoots(rs)
	w := newWalker(rs, nil)
	w.maxDirs = 2
	if _, complete := findGitDirs(w, nil); complete {
		t.Error("the search is complete above its bound")
	}
}

// A branch that another work tree uses stays, and so does a branch that got a
// commit after the check.
func TestRemoveWorktreeKeepsBranch(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	a := makeWorktree(t, repo, WorktreeOptions{Branch: "a"})
	git(t, a.Path, "switch", "-q", "-c", "other")
	git(t, repo, "switch", "-q", "a")
	s, err := InspectWorktree(ctx, a.Path, "a")
	if err != nil {
		t.Fatal(err)
	}
	if b, err := s.Remove(ctx); err != nil || b != "" {
		t.Errorf("remove: %q %v", b, err)
	}
	if got := git(t, repo, "branch", "--format=%(refname:short)"); got != "a\nmain\nother" {
		t.Errorf("branches %q", got)
	}

	c := makeWorktree(t, repo, WorktreeOptions{Branch: "c"})
	if s, err = InspectWorktree(ctx, c.Path, "c"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(c.Path, "late.txt"), "l")
	git(t, c.Path, "add", ".")
	git(t, c.Path, "commit", "-q", "-m", "late")
	if _, err := s.Remove(ctx); err == nil || !strings.Contains(err.Error(), "delete the branch c") {
		t.Errorf("a late commit: %v", err)
	}
	if got := git(t, repo, "branch", "--list", "c"); got == "" {
		t.Error("the branch with a late commit is gone")
	}
}
