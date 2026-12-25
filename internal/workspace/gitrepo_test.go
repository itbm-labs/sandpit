package workspace

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openTestRepo(t *testing.T, dir string) (*Repo, error) {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	r, err := OpenRepo(root, dir)
	if err == nil {
		t.Cleanup(r.Close)
	}
	return r, err
}

// TestOpenRepo reads the files of a repository, and of a linked worktree with
// its own index.
func TestOpenRepo(t *testing.T) {
	repo := newRepo(t)
	if err := os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("*.tmp\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(t.TempDir(), "tree")
	git(t, repo, "worktree", "add", "-q", "-b", "other", tree)
	for _, dir := range []string{repo, tree} {
		r, err := openTestRepo(t, dir)
		if err != nil {
			t.Fatalf("OpenRepo(%s): %v", dir, err)
		}
		if b, err := r.Exclude(100); err != nil || string(b) != "*.tmp\n" {
			t.Errorf("Exclude = %q, %v", b, err)
		}
		if b, err := r.Config(); err != nil || !strings.Contains(string(b), "[core]") {
			t.Errorf("Config = %q, %v", b, err)
		}
		b, err := r.Index(1 << 20)
		if err != nil || !strings.HasPrefix(string(b), "DIRC") {
			t.Errorf("Index = %q, %v", b, err)
		}
		if _, err := r.Index(10); err == nil {
			t.Error("no error for an index over the limit")
		}
	}
	if err := os.Remove(filepath.Join(repo, ".git", "index")); err != nil {
		t.Fatal(err)
	}
	r, err := openTestRepo(t, repo)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := r.Index(100); b != nil || err != nil {
		t.Errorf("Index with no file = %q, %v", b, err)
	}
}

func TestOpenRepoNone(t *testing.T) {
	dir := t.TempDir()
	if _, err := openTestRepo(t, dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no .git: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := openTestRepo(t, dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an empty .git folder: %v", err)
	}
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /nonexistent/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := openTestRepo(t, dir); err == nil {
		t.Error("no error for a .git file to no folder")
	}
}
