package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestObjectStoreDiff(t *testing.T) {
	needGit(t)
	home := isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	first := git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "switch", "-q", "-c", "work")
	write(t, filepath.Join(repo, "README"), "changed\n")
	write(t, filepath.Join(repo, "new [1].txt"), "n\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "work")
	head := git(t, repo, "rev-parse", "HEAD")
	git(t, repo, "switch", "-q", "main")
	write(t, filepath.Join(repo, "other"), "o\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "other")
	main := git(t, repo, "rev-parse", "HEAD")
	unrelated := git(t, repo, "commit-tree", "-m", "root", "HEAD^{tree}")

	// No program of the configuration runs, and it does not change the form.
	marker := filepath.Join(t.TempDir(), "ran")
	command := "touch " + filepath.ToSlash(marker)
	conf := "[diff]\n\texternal = " + command + "\n\tnoprefix = true\n\trenames = true\n[color]\n\tui = always\n[diff \"x\"]\n\ttextconv = " + command + "\n"
	write(t, filepath.Join(home, ".gitconfig"), conf)
	write(t, filepath.Join(repo, ".gitattributes"), "* diff=x\n")
	git(t, repo, "config", "diff.x.command", command)

	s, err := OpenObjects(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, tc := range []struct {
		others []string
		want   string
	}{
		{[]string{main}, first}, {[]string{main, head}, head}, {[]string{unrelated}, ""}, {[]string{unrelated, main}, first}, {nil, ""},
	} {
		if got, err := s.MergeBase(ctx, head, tc.others); err != nil || got != tc.want {
			t.Errorf("merge base with %v: %q %v, want %q", tc.others, got, err, tc.want)
		}
	}
	diff := func(o CloneDiffOptions, from string, paths ...string) string {
		t.Helper()
		var b strings.Builder
		if err := s.Diff(ctx, &b, o, from, head, paths); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if p := diff(CloneDiffOptions{Context: 1}, first); !strings.Contains(p, "--- a/README\n+++ b/README\n@@ -1 +1 @@\n-hi\n+changed\n") || !strings.Contains(p, "+++ b/new [1].txt") {
		t.Errorf("patch %q", p)
	}
	if p := diff(CloneDiffOptions{}, first, "new [1].txt"); strings.Contains(p, "README") || !strings.Contains(p, "new [1].txt") {
		t.Errorf("patch of one path %q", p)
	}
	if l := diff(CloneDiffOptions{List: true}, first); !strings.Contains(l, " M\x00README\x00") || !strings.Contains(l, "\x001\t1\tREADME\x00") {
		t.Errorf("list %q", l)
	}
	if l := diff(CloneDiffOptions{List: true}, s.EmptyTree()); !strings.Contains(l, " A\x00README\x00") {
		t.Errorf("list from the empty tree %q", l)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a program of the configuration ran")
	}
	if err := s.Diff(ctx, &strings.Builder{}, CloneDiffOptions{}, "--output=x", head, nil); err == nil {
		t.Error("a bad ID gives no error")
	}
}
