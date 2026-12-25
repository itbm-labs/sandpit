package workspace

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func putFile(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func openTree(t *testing.T, repo string) *HostTree {
	t.Helper()
	h, err := OpenHostTree(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return h
}

// quotedFile is a file with a name that Git writes with quotes when it does
// not end the names with a NUL byte. Windows has no names with a double quote.
var quotedFile = func() string {
	if runtime.GOOS == "windows" {
		return "new dir/a\u00fcb"
	}
	return "new dir/a\"b"
}()

// filesRepo makes a repository with changes of each kind.
func filesRepo(t *testing.T) string {
	t.Helper()
	repo := newRepo(t)
	for _, n := range []string{"keep", "change", "gone", "staged", "sub/x"} {
		putFile(t, repo, n, n+"\n")
	}
	putFile(t, repo, ".gitignore", ".env*\nnode_modules/\ndist/\n!.env.example\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "files")
	putFile(t, repo, "change", "changed\n")
	putFile(t, repo, "staged", "staged change\n")
	putFile(t, repo, "added", "added\n")
	git(t, repo, "add", "staged", "added")
	putFile(t, repo, quotedFile, "new\n")
	git(t, repo, "rm", "-q", "--cached", "sub/x")
	if err := os.Remove(filepath.Join(repo, "gone")); err != nil {
		t.Fatal(err)
	}
	putFile(t, repo, ".env", "SECRET=1\n")
	putFile(t, repo, ".env.example", "SECRET=\n")
	putFile(t, repo, "app/.env.local", "A=1\n")
	putFile(t, repo, "node_modules/m/index.js", "js\n")
	putFile(t, repo, "node_modules/m/.env", "x\n")
	putFile(t, repo, "dist/out", "x\n")
	// The patterns of .git/info/exclude count too.
	putFile(t, repo, ".git/info/exclude", "private\n")
	putFile(t, repo, "private", "x\n")
	return repo
}

func TestHostTreeUncommitted(t *testing.T) {
	repo := filesRepo(t)
	// Another repository in the work tree does not count.
	if err := os.Mkdir(filepath.Join(repo, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, filepath.Join(repo, "nested"), "init", "-q")
	index := func() string {
		b, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	before := index()
	u, err := openTree(t, repo).Uncommitted(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{".env.example", "added", "change", quotedFile, "staged", "sub/x"}; !slices.Equal(u.Changed, want) {
		t.Errorf("changed %q, want %q", u.Changed, want)
	}
	if want := []string{"gone"}; !slices.Equal(u.Deleted, want) {
		t.Errorf("deleted %q, want %q", u.Deleted, want)
	}
	if index() != before {
		t.Error("the index of the user changed")
	}
	// A linked worktree has its own changes.
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, repo, "worktree", "add", "-q", wt)
	putFile(t, wt, "keep", "worktree\n")
	if u, err := openTree(t, wt).Uncommitted(context.Background()); err != nil || !slices.Equal(u.All(), []string{"keep"}) {
		t.Errorf("worktree: %+v %v", u, err)
	}
	// A repository with no commit.
	empty := t.TempDir()
	git(t, empty, "init", "-q")
	if _, err := OpenHostTree(context.Background(), empty); err == nil {
		t.Error("no error for a repository with no commit")
	}
}

// TestHostTreeRunsNoCommand checks that a filter driver and a file system
// monitor of the repository configuration do not run.
func TestHostTreeRunsNoCommand(t *testing.T) {
	repo := filesRepo(t)
	mark := filepath.ToSlash(filepath.Join(t.TempDir(), "ran"))
	putFile(t, repo, ".gitattributes", "* filter=evil\n")
	git(t, repo, "config", "filter.evil.clean", "touch "+mark+"; cat")
	git(t, repo, "config", "filter.evil.process", "touch "+mark)
	git(t, repo, "config", "core.fsmonitor", "touch "+mark)
	putFile(t, repo, WorktreeInclude, ".env\n")
	h := openTree(t, repo)
	if _, err := h.Uncommitted(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Included(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("a command of the repository configuration ran")
	}
}

func TestHostTreeMatch(t *testing.T) {
	repo := filesRepo(t)
	h := openTree(t, repo)
	for _, tc := range []struct {
		patterns []string
		want     []string
	}{
		{[]string{".env"}, []string{".env", "node_modules/m/.env"}},
		{[]string{"/.env"}, []string{".env"}},
		{[]string{".env*", "!node_modules/**"}, []string{".env", ".env.example", "app/.env.local"}},
		{[]string{"dist/"}, []string{"dist/out"}},
		{[]string{"new dir/"}, []string{quotedFile}},
		// Tracked files never match.
		{[]string{"keep", "change"}, nil},
		{[]string{"#x", "nothing"}, nil},
	} {
		for _, p := range tc.patterns {
			if err := CheckPattern(p); err != nil {
				t.Errorf("%q: %v", p, err)
			}
		}
		got, err := h.Match(context.Background(), tc.patterns)
		slices.Sort(got)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%q: %q %v, want %q", tc.patterns, got, err, tc.want)
		}
	}
	for _, p := range []string{"", "  ", "a\nb", "a\x00", "/", "//", "!", "\xff", strings.Repeat("a", maxPattern+1)} {
		if CheckPattern(p) == nil {
			t.Errorf("%q: no error", p)
		}
	}
}

// TestHostTreeIncluded checks the rules of .worktreeinclude: only files that
// Git ignores.
func TestHostTreeIncluded(t *testing.T) {
	repo := filesRepo(t)
	h := openTree(t, repo)
	if got, err := h.Included(context.Background()); got != nil || err != nil {
		t.Errorf("no file: %q %v", got, err)
	}
	putFile(t, repo, WorktreeInclude, "# comment\n\n.env*\n!node_modules/**\nkeep\nadded\nprivate\n")
	got, err := h.Included(context.Background())
	slices.Sort(got)
	// .env.example is not ignored: it is a new file that the user can commit.
	if want := []string{".env", "app/.env.local", "private"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("%q %v, want %q", got, err, want)
	}
	putFile(t, repo, WorktreeInclude, "keep\n.env.example\n")
	if got, err := h.Included(context.Background()); len(got) != 0 || err != nil {
		t.Errorf("only files that Git does not ignore: %q %v", got, err)
	}
	putFile(t, repo, WorktreeInclude, strings.Repeat("a", maxIncludeFile+1))
	if _, err := h.Included(context.Background()); err == nil {
		t.Error("no error for a large file")
	}
}

func TestFileSet(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	putFile(t, src, "a", "a")
	putFile(t, src, "d/e/run.sh", "#!/bin/sh")
	if err := os.Chmod(filepath.Join(src, "d/e/run.sh"), 0o750); err != nil {
		t.Fatal(err)
	}
	perm := fs.FileMode(0o750)
	if runtime.GOOS == "windows" {
		// Windows keeps only the write permission.
		perm = 0o666
	}
	outside := filepath.Join(t.TempDir(), "secret")
	putFile(t, filepath.Dir(outside), "secret", "secret")
	for name, target := range map[string]string{"good": "d/e/run.sh", "abs": outside, "up": "../x", "d/e/up": "../../../x", "git": ".git/config"} {
		if err := os.Symlink(target, filepath.Join(src, name)); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"a", "a", "d/e/run.sh", "good", "abs", "up", "d/e/up", "git", "gone", "d", "../a", "/a", ".git/config", "d/.GIT/x"}
	s, err := NewFileSet(src, names)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	want := []string{"a", "d/e/run.sh", "good"}
	if !slices.Equal(s.Names(), want) {
		t.Errorf("names %q, want %q", s.Names(), want)
	}
	if want := []string{"../a", ".git/config", "/a", "abs", "d", "d/.GIT/x", "d/e/up", "git", "up"}; !slices.Equal(s.Skipped, want) {
		t.Errorf("skipped %q, want %q", s.Skipped, want)
	}

	var buf bytes.Buffer
	if err := s.WriteTar(&buf); err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(&buf)
	var got []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, h.Name)
		if h.Name == "d/e/run.sh" && (h.Mode != int64(perm) || h.Size != 9) || h.Name == "good" && h.Linkname != "d/e/run.sh" {
			t.Errorf("header %+v", h)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("tar %q", got)
	}

	// The copy replaces a link of the target folder, and does not write
	// through it.
	if err := os.Symlink(outside, filepath.Join(dst, "a")); err != nil {
		t.Fatal(err)
	}
	if err := s.CopyTo(context.Background(), dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(outside); string(b) != "secret" {
		t.Errorf("the copy wrote through a link: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "good")); string(b) != "#!/bin/sh" {
		t.Errorf("good: %q", b)
	}
	if fi, err := os.Stat(filepath.Join(dst, "d/e/run.sh")); err != nil || fi.Mode().Perm() != perm {
		t.Errorf("run.sh: %v %v", fi, err)
	}
	// A parent folder that is a link out of the folder.
	dst2 := t.TempDir()
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(dst2, "d")); err != nil {
		t.Fatal(err)
	}
	if err := s.CopyTo(context.Background(), dst2); err == nil {
		t.Error("no error for a parent that leaves the folder")
	}
	if err := RemoveFiles(dst, []string{"a", "gone", "../x", ".git/config"}); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(filepath.Join(dst, "a")); err == nil {
		t.Error("a is still there")
	}
}
