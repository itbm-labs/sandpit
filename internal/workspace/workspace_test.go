package workspace

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/events"
)

func needGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
}

// isolateGit makes git in the test ignore the host configuration.
func isolateGit(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return home
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRepo makes a repository with one commit.
func newRepo(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	os.WriteFile(filepath.Join(repo, "README"), []byte("hi\n"), 0o644)
	os.MkdirAll(filepath.Join(repo, "sub", "deep"), 0o755)
	os.WriteFile(filepath.Join(repo, "sub", "deep", "f"), []byte("f\n"), 0o644)
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "init")
	return repo
}

func TestInspect(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)

	info, err := Inspect(repo)
	if err != nil {
		t.Fatal(err)
	}
	want := Info{Path: repo, RealPath: repo, GitDir: filepath.Join(repo, ".git"), WorkTree: repo}
	if info != want {
		t.Errorf("Inspect(repo) = %+v, want %+v", info, want)
	}

	// A symbolic link to the repository: Path keeps the link.
	link := filepath.Join(filepath.Dir(repo), "link")
	os.Symlink(repo, link)
	info, err = Inspect(link + "/")
	if err != nil {
		t.Fatal(err)
	}
	if info.Path != link || info.RealPath != repo || info.GitDir != filepath.Join(repo, ".git") {
		t.Errorf("Inspect(link) = %+v", info)
	}

	// A subfolder of the work tree.
	info, err = Inspect(filepath.Join(repo, "sub", "deep"))
	if err != nil {
		t.Fatal(err)
	}
	if info.GitDir != filepath.Join(repo, ".git") || info.WorkTree != repo || info.CommonDir != "" {
		t.Errorf("Inspect(subfolder) = %+v", info)
	}

	// A linked worktree.
	wt := filepath.Join(filepath.Dir(repo), "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "feature", wt)
	info, err = Inspect(wt)
	if err != nil {
		t.Fatal(err)
	}
	if info.GitDir != filepath.Join(repo, ".git", "worktrees", "wt") || info.CommonDir != filepath.Join(repo, ".git") || info.WorkTree != wt {
		t.Errorf("Inspect(worktree) = %+v", info)
	}

	// A .git file with a relative path.
	rel := filepath.Join(filepath.Dir(repo), "relwt")
	os.Mkdir(rel, 0o755)
	os.WriteFile(filepath.Join(rel, ".git"), []byte("gitdir: ../repo/.git/worktrees/wt\r\n"), 0o644)
	info, err = Inspect(rel)
	if err != nil {
		t.Fatal(err)
	}
	if info.GitDir != filepath.Join(repo, ".git", "worktrees", "wt") || info.CommonDir != filepath.Join(repo, ".git") {
		t.Errorf("Inspect(relative gitdir) = %+v", info)
	}

	// Not a repository.
	plain := t.TempDir()
	info, err = Inspect(plain)
	if err != nil || info.GitDir != "" || info.WorkTree != "" {
		t.Errorf("Inspect(plain) = %+v, %v", info, err)
	}
	// A broken .git file is not a repository.
	os.WriteFile(filepath.Join(plain, ".git"), []byte("nonsense"), 0o644)
	if info, err := Inspect(plain); err != nil || info.GitDir != "" {
		t.Errorf("Inspect(broken .git) = %+v, %v", info, err)
	}

	for _, bad := range []string{"", filepath.Join(plain, "missing"), filepath.Join(repo, "README"), "a\x00b"} {
		if _, err := Inspect(bad); err == nil {
			t.Errorf("Inspect(%q): no error", bad)
		}
	}
}

func TestCheckHardLinks(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	outside := filepath.Join(base, "outside")
	os.MkdirAll(filepath.Join(ws, "src"), 0o755)
	os.MkdirAll(filepath.Join(ws, ".git", "objects"), 0o755)
	os.MkdirAll(filepath.Join(ws, "node_modules"), 0o755)
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(ws, "src", "plain"), []byte("x"), 0o644)

	if w := Check(context.Background(), ws, nil, 0); len(w) != 0 {
		t.Fatalf("warnings with no links: %+v", w)
	}

	for _, n := range []string{"a", "b", "c"} {
		os.WriteFile(filepath.Join(outside, n), []byte(n), 0o644)
	}
	os.Link(filepath.Join(outside, "a"), filepath.Join(ws, "src", "a"))
	os.Link(filepath.Join(outside, "b"), filepath.Join(ws, ".git", "objects", "b"))
	os.Link(filepath.Join(outside, "c"), filepath.Join(ws, "node_modules", "c"))

	w := Check(context.Background(), ws, []string{"node_modules"}, 0)
	if len(w) != 1 || w[0].Kind != events.AlertHardLink {
		t.Fatalf("warnings = %+v", w)
	}
	if !strings.Contains(w[0].Message, `"src/a"`) || strings.Contains(w[0].Message, "objects") || strings.Contains(w[0].Message, `"node_modules/c"`) {
		t.Errorf("message = %s", w[0].Message)
	}
	if !strings.HasPrefix(w[0].Message, "1 workspace file has") {
		t.Errorf("message = %s", w[0].Message)
	}

	// Without the shadow, node_modules counts.
	w = Check(context.Background(), ws, nil, 0)
	if len(w) != 1 || !strings.Contains(w[0].Message, `"node_modules/c"`) || !strings.HasPrefix(w[0].Message, "2 workspace files have") {
		t.Errorf("warnings = %+v", w)
	}
	// An absolute shadow path works too.
	w = Check(context.Background(), ws, []string{filepath.Join(ws, "node_modules")}, 0)
	if len(w) != 1 || strings.Contains(w[0].Message, "node_modules") {
		t.Errorf("warnings = %+v", w)
	}

	// The limit stops the walk before the linked file. The walk is in
	// lexical order, so "0first" comes first.
	os.WriteFile(filepath.Join(ws, "0first"), []byte("x"), 0o644)
	w = Check(context.Background(), ws, []string{"node_modules"}, 1)
	if len(w) != 0 {
		t.Errorf("warnings with limit 1 = %+v", w)
	}

	// A canceled context stops the walk.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if w := Check(ctx, ws, nil, 0); len(w) != 0 {
		t.Errorf("warnings with canceled context = %+v", w)
	}
}

func TestCheckCloudFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // the home folder on Windows
	for _, f := range []string{"Dropbox/proj", "OneDrive - Example/proj", "Library/CloudStorage/GoogleDrive-x/proj", "Google Drive/x", "code/proj"} {
		os.MkdirAll(filepath.Join(home, f), 0o755)
	}
	for _, tc := range []struct {
		dir  string
		want bool
	}{
		{"Dropbox/proj", true},
		{"Dropbox", true},
		{"OneDrive - Example/proj", true},
		{"Library/CloudStorage/GoogleDrive-x/proj", true},
		{"Google Drive/x", true},
		{"code/proj", false},
	} {
		w := Check(context.Background(), filepath.Join(home, tc.dir), nil, 0)
		got := len(w) == 1 && w[0].Kind == events.AlertNetworkFolder
		if got != tc.want {
			t.Errorf("%s: warnings = %+v", tc.dir, w)
		}
	}
	// A symbolic link into a cloud folder counts.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(home, "Dropbox", "proj"), link); err != nil {
		t.Fatal(err)
	}
	if w := Check(context.Background(), link, nil, 0); len(w) != 1 {
		t.Errorf("link: warnings = %+v", w)
	}
}

func TestMatchFolder(t *testing.T) {
	for _, tc := range []struct {
		rel, f string
		want   bool
	}{
		{"Dropbox/x", "Dropbox", true},
		{"Dropboxes/x", "Dropbox", false},
		{"OneDrive/x", "OneDrive*", true},
		{"OneDrive - Corp", "OneDrive*", true},
		{"Library/Mobile Documents/x", "Library/Mobile Documents", true},
		{"Library", "Library/CloudStorage", false},
	} {
		if got := matchFolder(tc.rel, tc.f); got != tc.want {
			t.Errorf("matchFolder(%q, %q) = %v", tc.rel, tc.f, got)
		}
	}
}

// createPath makes a worktree with the default options and returns its path.
func createPath(ctx context.Context, repo, branch string) (string, error) {
	wt, err := CreateWorktree(ctx, repo, WorktreeOptions{Branch: branch})
	if err != nil {
		return "", err
	}
	return wt.Path, nil
}

func TestCreateWorktree(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	ctx := context.Background()

	// A post-checkout hook must not run on the host.
	marker := filepath.Join(t.TempDir(), "hook-ran")
	hook := "#!/bin/sh\ntouch " + marker + "\n"
	os.WriteFile(filepath.Join(repo, ".git", "hooks", "post-checkout"), []byte(hook), 0o755)

	p, err := createPath(ctx, filepath.Join(repo, "sub"), "feature/x")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(repo+".worktrees", "feature", "x"); p != want {
		t.Errorf("path = %s, want %s", p, want)
	}
	if got := git(t, p, "rev-parse", "--abbrev-ref", "HEAD"); got != "feature/x" {
		t.Errorf("branch = %s", got)
	}
	if _, err := os.Stat(filepath.Join(p, "README")); err != nil {
		t.Errorf("checkout: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the post-checkout hook ran")
	}

	// The same branch reuses the worktree.
	p2, err := createPath(ctx, repo, "feature/x")
	if err != nil || p2 != p {
		t.Errorf("second call = %s, %v", p2, err)
	}

	// An existing branch is checked out, not made.
	git(t, repo, "branch", "old")
	p3, err := createPath(ctx, repo, "old")
	if err != nil {
		t.Fatal(err)
	}
	if got := git(t, p3, "rev-parse", "--abbrev-ref", "HEAD"); got != "old" {
		t.Errorf("branch = %s", got)
	}

	// A removed worktree folder is pruned and made again.
	os.RemoveAll(p3)
	p4, err := createPath(ctx, repo, "old")
	if err != nil || p4 != p3 {
		t.Fatalf("after removal = %s, %v", p4, err)
	}

	// The branch of the main work tree fails.
	if _, err := createPath(ctx, repo, "main"); err == nil || !strings.Contains(err.Error(), "main work tree") {
		t.Errorf("main branch: %v", err)
	}
	// A folder in the way fails.
	os.MkdirAll(filepath.Join(repo+".worktrees", "busy"), 0o755)
	os.WriteFile(filepath.Join(repo+".worktrees", "busy", "f"), nil, 0o644)
	if _, err := createPath(ctx, repo, "busy"); err == nil {
		t.Error("folder in the way: no error")
	}
	for _, bad := range []string{"", "-x", "--force", "a..b", "@{-1}", "a b", "a~1", "x.lock", "HEAD", "a\nb"} {
		if _, err := createPath(ctx, repo, bad); err == nil {
			t.Errorf("branch %q: no error", bad)
		}
	}
	if _, err := createPath(ctx, t.TempDir(), "x"); err == nil {
		t.Error("not a repository: no error")
	}
}

// An agent can add a filter driver to the repository configuration after
// the manager checked it. Making a worktree runs no filter driver of the
// repository, keeps the line ending settings, and leaves a clean index.
func TestCreateWorktreeRunsNoFilter(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	ctx := context.Background()
	os.WriteFile(filepath.Join(repo, ".gitattributes"), []byte("* filter=evil\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "text.txt"), []byte("a\nb\n"), 0o644)
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "attributes")
	dir := t.TempDir()
	smudge, process := filepath.Join(dir, "smudge-ran"), filepath.Join(dir, "process-ran")
	git(t, repo, "config", "filter.evil.smudge", "sh -c 'touch "+smudge+"; cat'")
	os.MkdirAll(filepath.Join(repo, ".git", "info"), 0o755)
	os.WriteFile(filepath.Join(repo, ".git", "info", "attributes"), []byte("README filter=evil2\n"), 0o644)
	git(t, repo, "config", "filter.evil2.process", "sh -c 'touch "+process+"'")
	git(t, repo, "config", "core.autocrlf", "true")

	p, err := createPath(ctx, repo, "filtered")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{smudge, process} {
		if _, err := os.Stat(m); err == nil {
			t.Errorf("a filter driver ran: %s", m)
		}
	}
	if b, err := os.ReadFile(filepath.Join(p, "text.txt")); err != nil || string(b) != "a\r\nb\r\n" {
		t.Errorf("text.txt = %q, %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(p, "sub", "deep", "f")); err != nil || string(b) != "f\r\n" {
		t.Errorf("sub/deep/f = %q, %v", b, err)
	}
	git(t, repo, "config", "--unset", "filter.evil.smudge")
	git(t, repo, "config", "--unset", "filter.evil2.process")
	if got := git(t, p, "rev-parse", "--abbrev-ref", "HEAD"); got != "filtered" {
		t.Errorf("branch = %s", got)
	}
	if got := git(t, p, "status", "--porcelain"); got != "" {
		t.Errorf("status = %q", got)
	}
	git(t, p, "diff", "--cached", "--quiet")
}

// A checkout that fails leaves no worktree and no new branch.
func TestCreateWorktreeUndo(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	blob := git(t, repo, "rev-parse", "HEAD:README")
	if err := os.Remove(filepath.Join(repo, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := createPath(context.Background(), repo, "broken"); err == nil {
		t.Fatal("no error for a missing object")
	}
	if _, err := os.Lstat(repo + ".worktrees/broken"); !os.IsNotExist(err) {
		t.Errorf("worktree folder: %v", err)
	}
	if got := git(t, repo, "branch", "--list", "broken"); got != "" {
		t.Errorf("branch stays: %q", got)
	}
	if got := git(t, repo, "worktree", "list", "--porcelain"); strings.Count(got, "worktree ") != 1 {
		t.Errorf("worktrees:\n%s", got)
	}
}

func TestGitIdentity(t *testing.T) {
	needGit(t)
	home := isolateGit(t)
	if n, e := GitIdentity(context.Background()); n != "" || e != "" {
		t.Errorf("empty config = %q %q", n, e)
	}
	cfg := "[user]\n\tname = Ada Lovelace\n\temail = ada@example.com\n"
	os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(cfg), 0o644)
	n, e := GitIdentity(context.Background())
	if n != "Ada Lovelace" || e != "ada@example.com" {
		t.Errorf("identity = %q %q", n, e)
	}
}
