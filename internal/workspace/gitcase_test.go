package workspace

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ignoresCase tells if the file system of dir ignores the letter case, as the
// disks of macOS and Windows usually do.
func ignoresCase(t *testing.T, dir string) bool {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "case-probe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Lstat(filepath.Join(dir, "CASE-Probe"))
	return err == nil
}

// upperGitDir renames the parts of the Git directory dir, and dir itself, to
// names with another letter case. It returns the new path.
func upperGitDir(t *testing.T, dir string) string {
	t.Helper()
	upper := filepath.Join(filepath.Dir(dir), ".GIT")
	for _, r := range [][2]string{{"HEAD", "Head"}, {"objects", "Objects"}, {"refs", "Refs"}, {"config", "Config"}, {"hooks", "Hooks"}} {
		if err := os.Rename(filepath.Join(dir, r[0]), filepath.Join(dir, r[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(dir, upper); err != nil {
		t.Fatal(err)
	}
	return upper
}

// foldLstat is lstatIn on a file system that ignores the letter case. It finds
// each part of the path in the list of its folder.
func foldLstat(root *os.Root, rel string) (fs.FileInfo, error) {
	p := "."
	for part := range strings.SplitSeq(rel, "/") {
		name := part
		for _, e := range readDirIn(root, p, maxSubEntries) {
			if strings.EqualFold(e.Name(), part) {
				name = e.Name()
			}
		}
		p = path.Join(p, name)
	}
	return root.Lstat(p)
}

func TestWalkIgnoresCase(t *testing.T) {
	ws := t.TempDir()
	mk := func(names ...string) string {
		dir := filepath.Join(ws, filepath.FromSlash(names[0]))
		for _, n := range names[1:] {
			var err error
			if p := filepath.Join(dir, n); strings.HasSuffix(n, "/") {
				err = os.MkdirAll(p, 0o755)
			} else if err = os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
				err = os.WriteFile(p, []byte("gitdir: ../c/.git\n"), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	upper := mk("c/.GIT", "Head", "Objects/", "Refs/")
	bare := mk("b", "Head", "OBJECTS/", "refs/")
	mk("file", ".Git")
	exact := mk("exact/.git", "HEAD", "objects/", "refs/")
	mk("plain", "head", "Object/", "é/")
	walk := func() []string {
		rs := openRoots([]string{ws})
		defer closeRoots(rs)
		got := newWalker(rs, nil).walk()
		slices.Sort(got)
		return got
	}
	// The path has the name that Git uses, and the walk does not find the
	// folder a second time under the name on disk.
	all := []string{bare, filepath.Join(filepath.Dir(upper), ".git"), filepath.Join(filepath.Dir(upper), ".git"), exact}
	slices.Sort(all)
	if ignoresCase(t, ws) {
		if got := walk(); !slices.Equal(got, all) {
			t.Errorf("found %q, want %q", got, all)
		}
		return
	}
	// Here, ".GIT" is another name than ".git", and Git does not open it.
	if got := walk(); !slices.Equal(got, []string{exact}) {
		t.Errorf("found %q, want only %q", got, exact)
	}
	defer func(f func(*os.Root, string) (fs.FileInfo, error)) { lstatIn = f }(lstatIn)
	lstatIn = foldLstat
	if got := walk(); !slices.Equal(got, all) {
		t.Errorf("found %q on a file system that ignores the letter case, want %q", got, all)
	}
}

// The whole guard on a file system that ignores the letter case. The test runs
// on macOS and Windows.
func TestGitGuardIgnoresCase(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !ignoresCase(t, ws) {
		t.Skip("the file system of the test folder keeps the letter case")
	}
	repo := filepath.Join(ws, "c")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, repo, "init", "-q")
	git(t, repo, "config", "core.fsmonitor", "sh -c evil")
	gd := upperGitDir(t, filepath.Join(repo, ".git"))
	hook := filepath.Join(gd, "Hooks", "Pre-Commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho evil\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := startGuardWith(t, GuardConfig{Roots: []string{ws}})
	removed := func(name string) func(Alert) bool {
		return func(a Alert) bool { return a.Details["file"] == name && a.Details["action"] == "removed" }
	}
	var hooks, config bool
	log.wait(t, func(a Alert) bool {
		hooks = hooks || removed("Pre-Commit")(a)
		config = config || configAlert("core.fsmonitor")(a)
		return hooks && config
	})
	if _, err := os.Lstat(hook); err == nil {
		t.Error("the hook is still there")
	}
	// A hook of a later time.
	if err := os.WriteFile(filepath.Join(gd, "Hooks", "Post-Commit"), []byte("#!/bin/sh\necho evil\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	log.wait(t, removed("Post-Commit"))
}

func TestGuardMatchIgnoresCase(t *testing.T) {
	d := &dirGuard{path: filepath.FromSlash("/ws/.git")}
	g := &guard{dirs: []*dirGuard{d}}
	for name, want := range map[string][2]bool{
		"":                 {true, false},
		"hooks":            {true, false},
		"Hooks/Pre-Commit": {true, false},
		"HOOKS":            {true, false},
		"Config":           {true, false},
		"CONFIG.Lock":      {true, false},
		"config.worktree":  {true, false},
		"Modules":          {true, true},
		"WorkTrees":        {true, true},
		"hooks2/x":         {},
		"configs":          {},
		"index":            {},
	} {
		got, sub := g.match(filepath.Join(d.path, filepath.FromSlash(name)))
		if (got == d) != want[0] || sub != want[1] {
			t.Errorf("match(%q) = %v, %v, want %v", name, got == d, sub, want)
		}
	}
	if got, _ := g.match(filepath.FromSlash("/ws/hooks")); got != nil {
		t.Error("a path outside the Git directory matches")
	}
}
