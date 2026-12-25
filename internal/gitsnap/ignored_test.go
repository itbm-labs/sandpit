//go:build linux || darwin

package gitsnap

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestRestoreKeepsIgnored removes the rules for ignored files after a copy.
// The restore must not delete the files that the copy never had.
func TestRestoreKeepsIgnored(t *testing.T) {
	for _, with := range []string{"", "cp-1"} {
		t.Run("with="+with, func(t *testing.T) {
			dir := t.TempDir()
			gitCmd(t, dir, "init", "-q")
			write(t, dir, map[string]string{
				".gitignore": "data/\n.env\n*.o\n", "a.c": "a", "a.o": "object", ".env": "secret", "data/big.db": "db",
				"only/x.o": "object", "sub/data/y": "y",
			})
			before := read(t, dir)
			s := openStore(t)
			if snap := save(t, s, "cp-1", dir); len(snap.Skipped) != 0 || snap.Files != 2 {
				t.Fatalf("copy: %+v", snap)
			}
			// The agent removes the rules, and adds a file that Git tracks now.
			write(t, dir, map[string]string{".gitignore": "", "new.c": "new", "only/new.c": "new", "sub/new.c": "new"})
			gitCmd(t, dir, "add", "-f", ".env")
			now, err := s.Save(t.Context(), "now", dir, SaveOptions{With: with})
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.Restore(t.Context(), dir, now, "cp-1", RestoreOptions{})
			if err != nil {
				t.Fatal(err)
			}
			sameFiles(t, read(t, dir), before)
			if res.Deleted != 3 || res.Written != 1 {
				t.Errorf("the restore deleted %d and wrote %d files", res.Deleted, res.Written)
			}
			var kept []string
			for _, k := range res.Kept {
				kept = append(kept, k.Path)
				if k.Reason != ConflictIgnored {
					t.Errorf("%s: %s", k.Path, k.Reason)
				}
			}
			slices.Sort(kept)
			want := []string{".env", "a.o", "data/big.db", "only/x.o", "sub/data/y"}
			if with != "" {
				want = nil // The copy of now does not have them.
			}
			if !slices.Equal(kept, want) {
				t.Errorf("kept %q, want %q", kept, want)
			}
			// And back: the copy of now does not delete them too.
			later, err := s.Save(t.Context(), "later", dir, SaveOptions{With: "now"})
			if err != nil {
				t.Fatal(err)
			}
			if res, err := s.Restore(t.Context(), dir, later, "now", RestoreOptions{}); err != nil || with != "" && len(res.Kept) != 0 {
				t.Errorf("the way back: %+v, %v", res, err)
			}
			for n, text := range before {
				if got := read(t, dir)[n]; n != ".gitignore" && got != text {
					t.Errorf("%s = %q after the way back", n, got)
				}
			}
		})
	}
}

// TestRestoreIgnoredMore checks a copy with a list of ignored files that is
// not complete: when the rules changed, a file with no known state stays.
func TestRestoreIgnoredMore(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{".gitignore": "*.o\n", "a.o": "object"})
	s := openStore(t)
	snap := save(t, s, "cp-1", dir)
	if snap.IgnoredMore || !slices.Equal(snap.Ignored, []rawPath{"a.o"}) {
		t.Fatalf("copy: %+v", snap)
	}
	long := rawPath(strings.Repeat("x", maxPathText/2))
	if list, more := capPaths([]rawPath{"a", long, long, "b"}); !more || len(list) != 2 {
		t.Fatalf("capPaths gave %d paths, more: %t", len(list), more)
	}

	// The description of a copy with too many ignored files.
	id := strings.TrimSpace(gitStore(t, s, `{"files":1,"bytes":4,"ignored_more":true}`, "commit-tree", snap.Commit+"^{tree}"))
	gitStore(t, s, "", "update-ref", refPrefix+"cp-1", id)
	write(t, dir, map[string]string{"b": "new"})
	if res := restore(t, s, dir, "cp-1"); res.Deleted != 1 || len(res.Kept) != 0 {
		t.Errorf("with the same rules, the restore gave %+v", res)
	}
	write(t, dir, map[string]string{".gitignore": "", "b": "new"})
	res := restore(t, s, dir, "cp-1")
	if res.Deleted != 0 || len(res.Kept) != 2 {
		t.Errorf("with other rules, the restore gave %+v", res)
	}
	sameFiles(t, read(t, dir), map[string]string{".gitignore": "*.o\n", "a.o": "object", "b": "new"})
}

// gitStore runs git in the store.
func gitStore(t *testing.T, s *Store, stdin string, args ...string) string {
	t.Helper()
	cmd := s.command(t.Context(), args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v: %s", args, err, stderr.String())
	}
	return string(out)
}

// TestSaveUserExcludes checks that a copy uses the ignore patterns that the
// user has for all repositories, as git status does.
func TestSaveUserExcludes(t *testing.T) {
	for _, name := range []string{"default", "config"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
			if name == "default" {
				write(t, home, map[string]string{".config/git/ignore": ".envrc\n.venv/\n"})
			} else {
				write(t, home, map[string]string{".gitconfig": "[core]\n\texcludesFile = ~/ignore\n", "ignore": ".envrc\n.venv/\n"})
			}
			dir := t.TempDir()
			gitCmd(t, dir, "init", "-q")
			write(t, dir, map[string]string{"a": "1"})
			s := openStore(t)
			save(t, s, "cp-1", dir)
			write(t, dir, map[string]string{"a": "2", ".envrc": "secret", ".venv/bin/python*": "python", "b": "new"})
			if snap := save(t, s, "cp-2", dir); snap.Files != 2 {
				t.Errorf("the copy has %d files", snap.Files)
			}
			if res := restore(t, s, dir, "cp-1"); res.Deleted != 1 || len(res.Kept) != 0 {
				t.Errorf("restore: %+v", res)
			}
			sameFiles(t, read(t, dir), map[string]string{"a": "1", ".envrc": "secret", ".venv/bin/python*": "python"})
		})
	}
}

// TestRestoreKeepsLeftOut makes a repository that the copy left out a normal
// folder. The restore must keep its files.
func TestRestoreKeepsLeftOut(t *testing.T) {
	dir := t.TempDir()
	gitCmd(t, dir, "init", "-q")
	write(t, dir, map[string]string{"a": "1", "vendor/lib/x.c": "x", "vendor/lib/deep/y.c": "y"})
	gitCmd(t, filepath.Join(dir, "vendor/lib"), "init", "-q")
	gitCmd(t, filepath.Join(dir, "vendor/lib"), "add", ".")
	gitCmd(t, filepath.Join(dir, "vendor/lib"), "commit", "-q", "-m", "lib")
	before := read(t, dir)
	s := openStore(t)
	if snap := save(t, s, "cp-1", dir); len(snap.Skipped) != 1 || snap.Skipped[0].Path != "vendor/lib" || snap.Skipped[0].Reason != SkipRepository {
		t.Fatalf("left out: %+v", snap.Skipped)
	}
	if err := os.RemoveAll(filepath.Join(dir, "vendor/lib/.git")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, map[string]string{"vendor/new.c": "new"})
	res := restore(t, s, dir, "cp-1")
	sameFiles(t, read(t, dir), before)
	want := []Skipped{{Path: "vendor/lib/x.c", Reason: ConflictLeftOut}, {Path: "vendor/lib/deep/y.c", Reason: ConflictLeftOut}}
	if res.Deleted != 1 || !slices.EqualFunc(res.Kept, want, func(a, b Skipped) bool { return a.Path == b.Path && a.Reason == b.Reason }) {
		t.Errorf("restore: %+v", res)
	}
}

// TestSaveInclude copies ignored files that the caller names, restores them,
// and goes back.
func TestSaveInclude(t *testing.T) {
	dir := t.TempDir()
	gitCmd(t, dir, "init", "-q")
	write(t, dir, map[string]string{
		".gitignore": ".env\nbuild/\n*.key\n", "a": "1", ".env": "original", "build/old": "old", "build/other": "other", "large.key": strings.Repeat("k", 100),
	})
	odd := "odd.key"
	if fsKeepsBytes(t) {
		odd = "odd\xff.key"
	}
	write(t, dir, map[string]string{odd: "odd"})
	before := read(t, dir)
	s := openStore(t)
	include := []string{".env", "build/old", "build/new", "large.key", "a", "new/deep/file", odd, "../up", ".git/config", "build"}
	snap, err := s.Save(t.Context(), "cp-1", dir, SaveOptions{Include: include, MaxFileBytes: 50})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Files != 5 {
		t.Errorf("the copy has %d files", snap.Files)
	}
	for p, want := range map[string]string{
		".env": "", "build/new": "", "a": "", "new/deep/file": "", odd: "", "other": "",
		"large.key": SkipLarge, "build/other": SkipIgnored, "build/deep/er": SkipIgnored, ".git/config": SkipGitName,
	} {
		if got := snap.Missing(p); got != want {
			t.Errorf("Missing(%q) = %q, want %q", p, got, want)
		}
	}
	change := map[string]string{".env": "agent", "build/new": "new", "a": "2", "new/deep/file": "new", odd: "agent"}
	write(t, dir, change)
	if err := os.Remove(filepath.Join(dir, "build/old")); err != nil {
		t.Fatal(err)
	}
	after := read(t, dir)
	now, err := s.Save(t.Context(), "now", dir, SaveOptions{With: "cp-1", MaxFileBytes: 50})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Restore(t.Context(), dir, now, "cp-1", RestoreOptions{})
	if err != nil || len(res.Kept) != 0 || res.Written != 4 || res.Deleted != 2 {
		t.Errorf("restore: %+v, %v", res, err)
	}
	sameFiles(t, read(t, dir), before)

	// The copy from before the restore also has the ignored files.
	later, err := s.Save(t.Context(), "later", dir, SaveOptions{With: "now", MaxFileBytes: 50})
	if err != nil {
		t.Fatal(err)
	}
	if res, err := s.Restore(t.Context(), dir, later, "now", RestoreOptions{}); err != nil || len(res.Kept) != 0 {
		t.Errorf("the way back: %+v, %v", res, err)
	}
	sameFiles(t, read(t, dir), after)
	_ = os.Remove(filepath.Join(dir, "large.key"))

	// A new folder gets no ignored files.
	dst := t.TempDir()
	write(t, dst, map[string]string{"build/x": "of the branch"})
	if res, err := s.Restore(t.Context(), dst, save(t, s, "empty", dst), "cp-1", RestoreOptions{NewFolder: true}); err != nil || len(res.Kept) != 0 {
		t.Errorf("the restore to a new folder: %+v, %v", res, err)
	}
	sameFiles(t, read(t, dst), map[string]string{".gitignore": ".env\nbuild/\n*.key\n", "a": "1"})

	// A comparison with a copy that did not look at these files does not
	// show them.
	save(t, s, "plain", dir)
	for _, p := range [][2]string{{"cp-1", "plain"}, {"plain", "cp-1"}} {
		list, more, err := s.Changes(t.Context(), p[0], p[1], 10)
		var got []string
		for _, c := range list {
			got = append(got, c.Path)
		}
		if err != nil || more || !slices.Equal(got, []string{"a", "new/deep/file"}) {
			t.Errorf("changes of %v: %q, more: %t, %v", p, got, more, err)
		}
		if list, more, err := s.Changes(t.Context(), p[0], p[1], 1); err != nil || !more || len(list) != 1 {
			t.Errorf("one change of %v: %v, more: %t, %v", p, list, more, err)
		}
		var b bytes.Buffer
		if err := s.Patch(t.Context(), p[0], p[1], &b, 1<<20); err != nil || strings.Contains(b.String(), "original") || !strings.Contains(b.String(), "new/deep/file") {
			t.Errorf("patch of %v: %v\n%s", p, err, b.String())
		}
	}
	list, _, err := s.Changes(t.Context(), "cp-1", "now", 0)
	if err != nil || len(list) != 6 {
		t.Errorf("changes of two copies with the ignored files: %+v, %v", list, err)
	}
}

// fsKeepsBytes tells if a file can have a name that is not UTF-8.
func fsKeepsBytes(t *testing.T) bool {
	return os.WriteFile(filepath.Join(t.TempDir(), "a\xff"), nil, 0o600) == nil
}

// TestSaveIncludeLimits checks that the files of Include never stop a Save.
func TestSaveIncludeLimits(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{".gitignore": "*.o\n", "a.o": strings.Repeat("a", 60), "b.o": strings.Repeat("b", 60), "c.o": "c"})
	s := openStore(t)
	for i, o := range []SaveOptions{{MaxBytes: 70}, {MaxFiles: 2}} {
		o.Include = []string{"a.o", "b.o", "c.o"}
		// The second time, the files come from the cache.
		for range 2 {
			snap, err := s.Save(t.Context(), "cp-1", dir, o)
			if err != nil {
				t.Fatal(err)
			}
			if snap.Missing("a.o") != "" || snap.Missing("b.o") != SkipLimit || (snap.Missing("c.o") == "") != (i == 0) {
				t.Errorf("%d: left out: %+v", i, snap.Skipped)
			}
		}
	}
}

// TestRestoreModes restores files and folders that are private or that the
// group can change.
func TestRestoreModes(t *testing.T) {
	dir := t.TempDir()
	modes := map[string]fs.FileMode{
		"a.txt": 0o644, "b.txt": 0o644, "c.txt": 0o644, "key.pem": 0o600, "group.txt": 0o664, "read.txt": 0o444, "tool": 0o700, "run": 0o755, "run2": 0o755,
		"open/x": 0o644, "secret/deep/x": 0o644, "keep": 0o644,
	}
	dirs := map[string]fs.FileMode{"open": 0o755, "secret": 0o700, "secret/deep": 0o755}
	for n := range modes {
		write(t, dir, map[string]string{n: n})
	}
	chmod := func(m map[string]fs.FileMode) {
		for n, mode := range m {
			if err := os.Chmod(filepath.Join(dir, n), mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	chmod(modes)
	chmod(dirs)
	s := openStore(t)
	save(t, s, "cp-1", dir)
	check := func(dir string) {
		t.Helper()
		for _, m := range []map[string]fs.FileMode{modes, dirs} {
			for n, want := range m {
				fi, err := os.Stat(filepath.Join(dir, n))
				if err != nil {
					t.Error(err)
				} else if got := fi.Mode().Perm(); got != want {
					t.Errorf("%s has the mode %o, want %o", n, got, want)
				}
			}
		}
	}
	for n := range modes {
		if err := os.RemoveAll(filepath.Join(dir, strings.SplitN(n, "/", 2)[0])); err != nil {
			t.Fatal(err)
		}
	}
	restore(t, s, dir, "cp-1")
	check(dir)
	dst := t.TempDir()
	if _, err := s.Restore(t.Context(), dst, save(t, s, "empty", dst), "cp-1", RestoreOptions{NewFolder: true}); err != nil {
		t.Fatal(err)
	}
	check(dst)

	// A restore never gives other users more rights than a file has now.
	write(t, dir, map[string]string{"key.pem": "new", "keep": "new"})
	chmod(map[string]fs.FileMode{"key.pem": 0o644, "keep": 0o600})
	modes["keep"] = 0o600
	restore(t, s, dir, "cp-1")
	check(dir)

	// It also takes away the rights of a file or a folder whose content is
	// still the same.
	chmod(map[string]fs.FileMode{"key.pem": 0o664, "tool": 0o755, "a.txt": 0o600, "secret": 0o755})
	modes["a.txt"] = 0o600
	res := restore(t, s, dir, "cp-1")
	check(dir)
	slices.Sort(res.Changed)
	if !slices.Equal(res.Changed, []string{"key.pem", "tool"}) || len(res.Kept) != 0 {
		t.Errorf("the restore of the modes changed %q and kept %v", res.Changed, res.Kept)
	}
}

// TestRestoreHardLinks checks that a restore writes each hard link of a file:
// the change of the first link changes the time of the file.
func TestRestoreHardLinks(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"a": "one", "x": "x"})
	for _, n := range []string{"b", "d/c", "d/z"} {
		if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(dir, "a"), filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	s := openStore(t)
	save(t, s, "cp-1", dir)
	want := read(t, dir)
	write(t, dir, map[string]string{"a": "two"}) // Each link has the same file.
	if err := os.Link(filepath.Join(dir, "a"), filepath.Join(dir, "new")); err != nil {
		t.Fatal(err)
	}
	if res := restore(t, s, dir, "cp-1"); len(res.Kept) != 0 || res.Written != 4 || res.Deleted != 1 {
		t.Errorf("the restore wrote %d files, deleted %d and kept %v", res.Written, res.Deleted, res.Kept)
	}
	sameFiles(t, read(t, dir), want)

	// A link that another program changes during the restore stays.
	write(t, dir, map[string]string{"b": "three"})
	if err := os.Remove(filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(dir, "b"), filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	now := save(t, s, "now", dir)
	first := true
	res, err := s.Restore(t.Context(), dir, now, "cp-1", RestoreOptions{Progress: func(int, int) {
		if first {
			first = false
			write(t, dir, map[string]string{"b": "a new version"})
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Kept) != 1 || res.Kept[0].Path != "b" || res.Kept[0].Reason != ConflictChanged {
		t.Errorf("the restore kept %v", res.Kept)
	}
	want["b"] = "a new version"
	sameFiles(t, read(t, dir), want)
}

func TestModeIndex(t *testing.T) {
	keys := map[string]fileKey{"a": {mode: 0o600}, "b": {mode: 0o600}, "c": {mode: 0o644}, "l": {mode: fs.ModeSymlink | 0o777}, "p": {mode: 0o755}}
	x := newModes(keys, map[string]fs.FileMode{"d": fs.ModeDir | 0o500}).index()
	for p, want := range map[string]fs.FileMode{"a": 0o600, "c": 0o644, "new": 0o600} {
		if got := x.file(p, false); got != want {
			t.Errorf("%s: %o, want %o", p, got, want)
		}
	}
	if x.file("p", true) != 0o644 || x.folder("d") != 0o700 || x.folder("new") != 0o700 {
		t.Error("the mode of a program or a folder is wrong")
	}
	// With a list that is not complete, a path that is not in it can be
	// private.
	more := (&fileModes{File: 0o644, Program: 0o755, Folder: 0o755, More: true, Other: map[string][]rawPath{"664": {"g"}, "x": {"bad"}}}).index()
	if more.file("a", false) != 0o600 || more.folder("d") != 0o700 || more.file("g", false) != 0o664 || more.file("bad", false) != 0o600 {
		t.Error("an unknown mode is not private")
	}
	var none *modeIndex
	if none.file("a", false) != 0o644 || none.folder("d") != 0o755 {
		t.Error("the default modes are wrong")
	}
	// Too many paths for the list.
	keys = map[string]fileKey{}
	for i := range 5 {
		keys[fmt.Sprint(i)] = fileKey{mode: 0o644}
	}
	long := strings.Repeat("x", maxPathText-1)
	keys["0"+long], keys["1"+long] = fileKey{mode: 0o600}, fileKey{mode: 0o600}
	if m := newModes(keys, nil); !m.More || len(m.Other["600"]) != 1 {
		t.Errorf("a long list: more: %t", m.More)
	}
}

func TestRawPath(t *testing.T) {
	for _, p := range []rawPath{"", "a/b", "é<&>", "bad\xff\xfe", "\x00"} {
		b, err := p.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		var got rawPath
		if err := got.UnmarshalJSON(b); err != nil || got != p {
			t.Errorf("%q becomes %s and %q, %v", p, b, got, err)
		}
	}
	for _, bad := range []string{`[]`, `["a","b"]`, `["%"]`, `{}`, `1`} {
		var p rawPath
		if err := p.UnmarshalJSON([]byte(bad)); err == nil {
			t.Errorf("%s is %q", bad, p)
		}
	}
}
