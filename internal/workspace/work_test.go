package workspace

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func scratch(t *testing.T, repo string) *ObjectStore {
	t.Helper()
	s, err := OpenScratch(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func newTree(t *testing.T, s *ObjectStore, base string) *Tree {
	t.Helper()
	tr, err := s.NewTree(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tr.Close)
	return tr
}

// moveWork copies a commit of a scratch store to the repository, as the
// daemon does.
func moveWork(t *testing.T, s *ObjectStore, repo, commit, base string) {
	t.Helper()
	ctx := context.Background()
	var pack bytes.Buffer
	if err := s.WritePack(ctx, &pack, []string{commit}, []string{base}); err != nil {
		t.Fatal(err)
	}
	real := openStore(t, repo)
	if err := real.ImportPack(ctx, &pack, 1<<20); err != nil {
		t.Fatal(err)
	}
	if err := real.CheckConnected(ctx, []string{commit}, []string{base}); err != nil {
		t.Fatal(err)
	}
}

func TestTreeCommit(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	write(t, filepath.Join(repo, ".gitignore"), "out/\n")
	write(t, filepath.Join(repo, "gone"), "x\n")
	write(t, filepath.Join(repo, "sub/dir"), "a file that becomes a folder\n")
	write(t, filepath.Join(repo, ".gitattributes"), "*.txt text\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "files")
	base := git(t, repo, "rev-parse", "HEAD")
	// A hook and a filter of the repository must not run.
	marker := filepath.Join(t.TempDir(), "ran")
	write(t, filepath.Join(repo, ".git/hooks/reference-transaction"), "#!/bin/sh\ntouch "+filepath.ToSlash(marker)+"\n")
	if err := os.Chmod(filepath.Join(repo, ".git/hooks/reference-transaction"), 0o755); err != nil {
		t.Fatal(err)
	}

	s := scratch(t, repo)
	tr := newTree(t, s, base)
	if err := tr.Write(".gitignore", false, strings.NewReader("out/\n*.log\n")); err != nil {
		t.Fatal(err)
	}
	ignored, err := tr.Ignored(ctx, []string{"out/a/b.js", "new.log", "README", "sub/dir/new", "w.txt", ":(top)x"})
	if err != nil || len(ignored) != 2 || !ignored["out/a/b.js"] || !ignored["new.log"] {
		t.Fatalf("ignored %v, %v", ignored, err)
	}
	for p, data := range map[string]string{"README": "changed\n", "sub/dir/new file": "n\n", "w.txt": "a\r\nb\r\n"} {
		if err := tr.Write(p, p == "README", strings.NewReader(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tr.Symlink("link", "/etc/passwd"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"gone", "sub/dir"} {
		if err := tr.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	commit, err := tr.Commit(ctx, Identity{Name: "A <b>\n", Email: "a@example.com"}, "The work\n\nMore.")
	if err != nil {
		t.Fatal(err)
	}
	if have, _ := openStore(t, repo).HasCommits(ctx, []string{commit}); have[commit] {
		t.Error("the repository has the commit before the import")
	}
	moveWork(t, s, repo, commit, base)
	if err := SetBranch(ctx, repo, "work", commit, ""); err != nil {
		t.Fatal(err)
	}
	if err := SetBranch(ctx, repo, "work", base, ""); err == nil {
		t.Error("a create of a branch that exists: no error")
	}
	if got := git(t, repo, "log", "-1", "--format=%an <%ae> %cn %P %B", "work"); got != "A b <a@example.com> A b "+base+" The work\n\nMore." {
		t.Errorf("commit %q", got)
	}
	want := []string{
		"M\t.gitignore", "M\tREADME", "D\tgone", "A\tlink", "D\tsub/dir", "A\tsub/dir/new file", "A\tw.txt",
	}
	if got := strings.Split(git(t, repo, "diff-tree", "-r", "--name-status", base, "work"), "\n"); !slices.Equal(got, want) {
		t.Errorf("changes %q, want %q", got, want)
	}
	readme := "100755"
	if !hostModes {
		// A file of the base keeps its mode (TestTreeNoHostModes).
		readme = "100644"
	}
	if got := git(t, repo, "ls-tree", "work", "README", "link"); !strings.HasPrefix(got, readme) || !strings.Contains(got, "120000") {
		t.Errorf("modes %q", got)
	}
	if got := git(t, repo, "cat-file", "blob", "work:w.txt"); strings.Contains(got, "\r") {
		t.Errorf("the attribute text did not change the line ends: %q", got)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a hook of the repository ran")
	}
	if got := git(t, repo, "status", "--porcelain"); got != "" {
		t.Errorf("the work tree of the user changed: %q", got)
	}

	log, err := openStore(t, repo).Log(ctx, commit, []string{base}, 10)
	if err != nil || len(log) != 1 || log[0].Subject != "The work" || log[0].Author != "A b" || log[0].ID != commit || log[0].Time.IsZero() {
		t.Errorf("log %+v, %v", log, err)
	}
}

// On a host with no Unix modes, a new file has the mode of the sandbox, and a
// file of the base keeps its mode.
func TestTreeNoHostModes(t *testing.T) {
	needGit(t)
	isolateGit(t)
	old := hostModes
	hostModes = false
	t.Cleanup(func() { hostModes = old })
	ctx := context.Background()
	repo := newRepo(t)
	write(t, filepath.Join(repo, "run.sh"), "old\n")
	git(t, repo, "add", ".")
	git(t, repo, "update-index", "--chmod=+x", "run.sh")
	git(t, repo, "commit", "-q", "-m", "files")
	// A repository that a Linux host made.
	git(t, repo, "config", "core.fileMode", "true")
	base := git(t, repo, "rev-parse", "HEAD")
	s := scratch(t, repo)
	tr := newTree(t, s, base)
	for p, exec := range map[string]bool{"README": true, "run.sh": false, "new/tool": true, "new/text": false} {
		if err := tr.Write(p, exec, strings.NewReader("new\n")); err != nil {
			t.Fatal(err)
		}
	}
	commit, err := tr.Commit(ctx, Identity{}, "x")
	if err != nil {
		t.Fatal(err)
	}
	moveWork(t, s, repo, commit, base)
	for p, want := range map[string]string{"README": "100644", "run.sh": "100755", "new/tool": "100755", "new/text": "100644"} {
		if got := git(t, repo, "ls-tree", commit, p); !strings.HasPrefix(got, want) {
			t.Errorf("mode of %s: %q, want %s", p, got, want)
		}
	}
}

func TestTreeNoChange(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	base := git(t, repo, "rev-parse", "HEAD")
	tr := newTree(t, scratch(t, repo), base)
	if err := tr.Write("README", false, strings.NewReader(git(t, repo, "cat-file", "blob", "HEAD:README")+"\n")); err != nil {
		t.Fatal(err)
	}
	if got, err := tr.Commit(context.Background(), Identity{}, "x"); err != nil || got != base {
		t.Errorf("commit %q, %v, want the base", got, err)
	}
}

// TestTreeRefuses checks a file with a filter and a path in .git.
func TestTreeRefuses(t *testing.T) {
	needGit(t)
	home := isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	marker := filepath.Join(t.TempDir(), "ran")
	write(t, filepath.Join(home, ".gitconfig"), "[filter \"lfs\"]\n\tclean = touch "+filepath.ToSlash(marker)+"\n\trequired = true\n")
	base := git(t, repo, "rev-parse", "HEAD")
	tr := newTree(t, scratch(t, repo), base)
	if err := tr.Write(".gitattributes", false, strings.NewReader("*.bin filter=lfs\n")); err != nil {
		t.Fatal(err)
	}
	if err := tr.Write("a.bin", false, strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	var fe *FilterError
	if _, err := tr.Commit(ctx, Identity{}, "x"); !errors.As(err, &fe) || fe.Filter != "lfs" || !slices.Equal(fe.Paths, []string{"a.bin"}) {
		t.Errorf("a file with a filter: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the filter of the user ran")
	}

	tr = newTree(t, scratch(t, repo), base)
	if err := tr.Write("x/.Git/config", false, strings.NewReader("[core]\n")); err == nil {
		t.Error("a path in .git: no error")
	}
	if err := tr.Write("../out", false, strings.NewReader("x")); err == nil {
		t.Error("a path out of the work tree: no error")
	}
}

func TestTreeWorkFiles(t *testing.T) {
	needGit(t)
	home := isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	write(t, filepath.Join(repo, "sub/a"), "a\n")
	write(t, filepath.Join(repo, "gone"), "x\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "files")
	base := git(t, repo, "rev-parse", "HEAD")
	write(t, filepath.Join(home, ".config/git/ignore"), "*.swp\n")
	write(t, filepath.Join(repo, ".git/info/exclude"), "secret\n")
	write(t, filepath.Join(repo, "README"), "changed\n")
	write(t, filepath.Join(repo, "x.swp"), "")
	write(t, filepath.Join(repo, "secret"), "")
	write(t, filepath.Join(repo, "sub/new"), "n\n")
	if err := os.Remove(filepath.Join(repo, "gone")); err != nil {
		t.Fatal(err)
	}
	// A repository in the work tree, with a config that runs a command.
	marker := filepath.Join(t.TempDir(), "ran")
	git(t, repo, "init", "-q", "nested")
	write(t, filepath.Join(repo, "nested/f"), "f\n")
	git(t, filepath.Join(repo, "nested"), "add", ".")
	git(t, filepath.Join(repo, "nested"), "commit", "-q", "-m", "n")
	git(t, filepath.Join(repo, "nested"), "config", "core.fsmonitor", "touch "+filepath.ToSlash(marker))
	git(t, repo, "config", "core.fsmonitor", "touch "+filepath.ToSlash(marker))

	tr := newTree(t, scratch(t, repo), base)
	files, repos, err := tr.WorkFiles(ctx, repo, filepath.Join(repo, ".git"), "")
	if err != nil {
		t.Fatal(err)
	}
	if want := []WorkFile{{"README", false}, {"gone", true}, {"sub/new", false}}; !slices.Equal(files, want) {
		t.Errorf("files %+v, want %+v", files, want)
	}
	if !slices.Equal(repos, []string{"nested"}) {
		t.Errorf("repositories %q", repos)
	}
	if files, _, err = tr.WorkFiles(ctx, repo, filepath.Join(repo, ".git"), "sub"); err != nil || !slices.Equal(files, []WorkFile{{"sub/new", false}}) {
		t.Errorf("files of sub %+v, %v", files, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a command of the configuration ran")
	}
}

// TestTreeWorkFilesSameTime changes a file in the same second as the index,
// with the same size. Git then sees the change only from the time of the
// index.
func TestTreeWorkFilesSameTime(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	file, index := filepath.Join(repo, "a"), filepath.Join(repo, ".git/index")
	tr := newTree(t, scratch(t, repo), commitFile(t, repo, "a", "one\n"))
	at := time.Now().Add(-time.Minute).Truncate(time.Second)
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "update-index", "--refresh")
	write(t, file, "two\n")
	for _, p := range []string{file, index} {
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	files, _, err := tr.WorkFiles(ctx, repo, filepath.Join(repo, ".git"), "")
	if want := []WorkFile{{"a", false}}; err != nil || !slices.Equal(files, want) {
		t.Errorf("files %+v, %v, want %+v", files, err, want)
	}
}

func TestHasFolder(t *testing.T) {
	needGit(t)
	isolateGit(t)
	repo := newRepo(t)
	addSubmodule(t, repo, "lib")
	git(t, repo, "add", ".")
	// Windows permits no file with this name, so only the index gets it.
	blob := git(t, repo, "rev-parse", "HEAD:README")
	git(t, repo, "-c", "core.protectNTFS=false", "update-index", "--add", "--cacheinfo", "100644,"+blob+",web/*app/a.txt")
	head := git(t, repo, "commit-tree", "-p", "HEAD", "-m", "files", git(t, repo, "write-tree"))
	s := openStore(t, repo)
	for p, want := range map[string]bool{"web": true, "web/*app": true, "web/*": false, "web/*app/a.txt": false, "lib": false, "none": false, "-r": false} {
		if got, err := s.HasFolder(context.Background(), head, p); err != nil || got != want {
			t.Errorf("%q: %v, %v", p, got, err)
		}
	}
	if _, err := s.HasFolder(context.Background(), "HEAD", "web"); err == nil {
		t.Error("a bad commit gave no error")
	}
}

func TestBranchOf(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	base := git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "branch", "a/b")
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, repo, "worktree", "add", "-q", "-b", "linked", wt)
	for name, want := range map[string]Branch{
		"a/b": {Commit: base}, "a": {}, "linked": {Commit: base, CheckedOut: wt}, "main": {Commit: base, CheckedOut: repo},
	} {
		if got, err := BranchOf(ctx, repo, name); err != nil || got.Commit != want.Commit || (got.CheckedOut != "") != (want.CheckedOut != "") {
			t.Errorf("branch %s: %+v, %v, want %+v", name, got, err, want)
		}
	}
	if _, err := BranchOf(ctx, repo, "-x"); err == nil {
		t.Error("a bad name: no error")
	}
	if c, b, err := HeadOf(ctx, wt); err != nil || c != base || b != "linked" {
		t.Errorf("HeadOf = %q, %q, %v", c, b, err)
	}
	git(t, wt, "checkout", "-q", "--detach")
	if c, b, err := HeadOf(ctx, wt); err != nil || c != base || b != "" {
		t.Errorf("HeadOf of a detached HEAD = %q, %q, %v", c, b, err)
	}
	next := commitFile(t, repo, "one", "1")
	s := openStore(t, repo)
	if ok, err := s.IsAncestor(ctx, base, next); err != nil || !ok {
		t.Errorf("IsAncestor = %v, %v", ok, err)
	}
	if ok, err := s.IsAncestor(ctx, next, base); err != nil || ok {
		t.Errorf("IsAncestor = %v, %v", ok, err)
	}
	want := strings.TrimSpace(git(t, repo, "log", "-1", "--format=%ct", next))
	if got, err := s.CommitTime(ctx, next); err != nil || strconv.FormatInt(got.Unix(), 10) != want {
		t.Errorf("CommitTime = %v, %v, want %s", got, err, want)
	}
	if err := SetBranch(ctx, repo, "a/b", next, next); err == nil {
		t.Error("a move from the wrong commit: no error")
	}
	if err := SetBranch(ctx, repo, "a/b", next, base); err != nil {
		t.Error(err)
	}
}
