//go:build linux || darwin

package gitsnap

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// gitCmd runs git in the test repository dir with a fixed identity.
func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "HOME="+dir,
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// write writes files below dir. A name that ends with "*" is a program, and
// a text that starts with "-> " is the target of a symbolic link.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for n, text := range files {
		n, prog := strings.CutSuffix(n, "*")
		p := filepath.Join(dir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(text, "-> "); ok {
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			continue
		}
		mode := fs.FileMode(0o644)
		if prog {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
}

// read returns the files below dir in the form of write, with no .git.
func read(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case e.IsDir() && e.Name() == ".git":
			return filepath.SkipDir
		case e.IsDir():
			return nil
		case e.Type()&fs.ModeSymlink != 0:
			l, err := os.Readlink(p)
			out[rel] = "-> " + l
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if fi, err := e.Info(); err == nil && fi.Mode()&0o100 != 0 {
			rel += "*"
		}
		out[rel] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func sameFiles(t *testing.T, got, want map[string]string) {
	t.Helper()
	for n, w := range want {
		if g, ok := got[n]; !ok || g != w {
			t.Errorf("file %q is %q (there: %t), want %q", n, g, ok, w)
		}
	}
	for n := range got {
		if _, ok := want[n]; !ok {
			t.Errorf("file %q is there", n)
		}
	}
}

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "store.git"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func save(t *testing.T, s *Store, name, dir string) *Snapshot {
	t.Helper()
	snap, err := s.Save(t.Context(), name, dir, SaveOptions{})
	if err != nil {
		t.Fatalf("save %s: %v", name, err)
	}
	return snap
}

func restore(t *testing.T, s *Store, dir, name string) RestoreResult {
	t.Helper()
	now := save(t, s, "now", dir)
	res, err := s.Restore(t.Context(), dir, now, name, RestoreOptions{})
	if err != nil {
		t.Fatalf("restore %s: %v", name, err)
	}
	return res
}

// newRepo makes a repository with one commit, an index with a staged file,
// a file that Git tracks and ignores, and new and ignored files.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitCmd(t, dir, "init", "-q", "-b", "main")
	write(t, dir, map[string]string{
		".gitignore": "*.log\nbuild/\n", "a.txt": "a1\n", "dir/b.txt": "b1\n", "run.sh*": "#!/bin/sh\n",
		"link": "-> dir/b.txt", "tracked.log": "t1\n",
	})
	gitCmd(t, dir, "add", "-f", ".")
	gitCmd(t, dir, "commit", "-q", "-m", "first")
	write(t, dir, map[string]string{"staged.txt": "s1\n", "new.txt": "n1\n", "x.log": "ignored\n", "build/out": "ignored\n"})
	gitCmd(t, dir, "add", "staged.txt")
	return dir
}

func TestSaveRestore(t *testing.T) {
	dir := newRepo(t)
	odd := "odd \"name\"\\\n\t\u00e9"
	write(t, dir, map[string]string{odd: "odd"})
	if runtime.GOOS == "linux" {
		write(t, dir, map[string]string{"bad\xff\xfename": "raw"})
	}
	before := read(t, dir)
	s := openStore(t)
	snap := save(t, s, "cp-1", dir)
	if snap.Branch != "main" || snap.Head != strings.TrimSpace(gitCmd(t, dir, "rev-parse", "HEAD")) {
		t.Errorf("the copy has the branch %q and the commit %q", snap.Branch, snap.Head)
	}
	if want := len(before) - 2; snap.Files != want || snap.NoIndex || len(snap.Skipped) != 0 {
		t.Errorf("the copy has %d files, want %d; no index: %t; left out: %v", snap.Files, want, snap.NoIndex, snap.Skipped)
	}
	refs, status := gitCmd(t, dir, "for-each-ref"), gitCmd(t, dir, "status", "--porcelain=v2", "-z", "--branch")

	// The agent changes everything.
	for _, n := range []string{"a.txt", "tracked.log", "link", odd} {
		if err := os.Remove(filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(dir, "dir")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, map[string]string{
		"dir*": "now a program", "a.txt/in/side": "now a folder", "new.txt": "n2, longer\n", "extra/deep/file": "x",
		"x.log": "ignored 2\n", "link": "-> /etc/passwd",
	})
	if err := os.Chmod(filepath.Join(dir, "run.sh"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed := read(t, dir)

	res := restore(t, s, dir, "cp-1")
	if len(res.Kept) != 0 {
		t.Errorf("the restore did not change %v", res.Kept)
	}
	want := map[string]string{}
	for n, v := range before {
		want[n] = v
	}
	want["x.log"] = "ignored 2\n" // Not part of a copy.
	sameFiles(t, read(t, dir), want)
	if _, err := os.Lstat(filepath.Join(dir, "extra")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an empty folder stays: %v", err)
	}
	if got := gitCmd(t, dir, "for-each-ref"); got != refs {
		t.Errorf("the refs of the user changed:\n%s", got)
	}
	if got := gitCmd(t, dir, "status", "--porcelain=v2", "-z", "--branch"); got != status {
		t.Errorf("the status is\n%q, want\n%q", got, status)
	}

	// And back to the state before the restore.
	if res := restoreFrom(t, s, dir, "now"); len(res.Kept) != 0 {
		t.Errorf("the second restore did not change %v", res.Kept)
	}
	sameFiles(t, read(t, dir), changed)
}

// restoreFrom restores the copy name, which "now" of restore must not
// replace.
func restoreFrom(t *testing.T, s *Store, dir, name string) RestoreResult {
	t.Helper()
	now := save(t, s, "later", dir)
	res, err := s.Restore(t.Context(), dir, now, name, RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSavePlainFolder(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"a": "1", "sub/b": "2", ".gitignore": "c\n", "c": "ignored"})
	s := openStore(t)
	if snap := save(t, s, "cp-1", dir); snap.Files != 3 || snap.Head != "" || snap.Branch != "" {
		t.Fatalf("copy: %+v", snap)
	}
	write(t, dir, map[string]string{"a": "changed", "d": "new"})
	restore(t, s, dir, "cp-1")
	sameFiles(t, read(t, dir), map[string]string{"a": "1", "sub/b": "2", ".gitignore": "c\n", "c": "ignored"})

	// The copy also fills an empty folder.
	dst := t.TempDir()
	now := save(t, s, "empty", dst)
	if now.Files != 0 {
		t.Fatalf("the copy of an empty folder has %d files", now.Files)
	}
	if _, err := s.Restore(t.Context(), dst, now, "cp-1", RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	sameFiles(t, read(t, dst), map[string]string{"a": "1", "sub/b": "2", ".gitignore": "c\n"})
}

// The workspace can be a folder in a work tree. The .gitignore files of the
// parent folders apply.
func TestSaveSubfolder(t *testing.T) {
	top := newRepo(t)
	dir := filepath.Join(top, "dir")
	write(t, dir, map[string]string{"y.log": "ignored", "z": "z"})
	s := openStore(t)
	if snap := save(t, s, "cp-1", dir); snap.Files != 2 || snap.Branch != "main" {
		t.Fatalf("copy: %+v", snap)
	}
}

// A copy never runs a program that the config or the attributes of the
// workspace name.
func TestSaveRunsNothing(t *testing.T) {
	dir := newRepo(t)
	mark := filepath.Join(t.TempDir(), "ran")
	prog := filepath.Join(t.TempDir(), "prog")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\necho x >> "+mark+"\ncat\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{{"core.fsmonitor", prog}, {"filter.x.clean", prog}, {"filter.x.smudge", prog}, {"filter.x.required", "true"},
		{"diff.x.textconv", prog}, {"diff.x.command", prog}, {"core.hooksPath", filepath.Dir(prog)}} {
		gitCmd(t, dir, "config", kv[0], kv[1])
	}
	write(t, dir, map[string]string{".gitattributes": "* filter=x diff=x text eol=crlf\n", "a.txt": "a2\r\n"})
	s := openStore(t)
	save(t, s, "cp-1", dir)
	write(t, dir, map[string]string{"a.txt": "a3\n"})
	restore(t, s, dir, "cp-1")
	var patch bytes.Buffer
	if err := s.Patch(t.Context(), "now", "cp-1", &patch, 1<<20); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir)["a.txt"]; got != "a2\r\n" {
		t.Errorf("a.txt is %q", got)
	}
	if !strings.Contains(patch.String(), "+a2\r\n") {
		t.Errorf("patch:\n%s", patch.String())
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("a program of the workspace ran")
	}
}

func TestSaveSkips(t *testing.T) {
	dir := newRepo(t)
	write(t, dir, map[string]string{"big": strings.Repeat("x", 2000), "node_modules/m/i.js": "x", "sub/GIT~1/hooks/post-checkout*": "x"})
	other := filepath.Join(dir, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, other, "init", "-q")
	write(t, other, map[string]string{"file": "x"})
	s := openStore(t)
	snap, err := s.Save(t.Context(), "cp-1", dir, SaveOptions{MaxFileBytes: 1000, Exclude: []string{"node_modules"}})
	if err != nil {
		t.Fatal(err)
	}
	want := []Skipped{{Path: "big", Reason: SkipLarge}, {Path: "other", Reason: SkipRepository}, {Path: "sub/GIT~1/hooks/post-checkout", Reason: SkipGitName}}
	if !slices.EqualFunc(snap.Skipped, want, func(a, b Skipped) bool { return a.Path == b.Path && a.Reason == b.Reason }) {
		t.Errorf("left out: %v", snap.Skipped)
	}

	// Restore keeps a file that the copy left out.
	loaded, err := s.Load(t.Context(), "cp-1")
	if err != nil || loaded.Files != snap.Files || len(loaded.Skipped) != 3 || loaded.Commit != snap.Commit {
		t.Fatalf("load: %+v, %v", loaded, err)
	}
	now, err := s.Save(t.Context(), "now", dir, SaveOptions{Exclude: []string{"node_modules"}})
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.Restore(t.Context(), dir, now, "cp-1", RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, dir); got["big"] == "" || got["node_modules/m/i.js"] == "" {
		t.Errorf("the restore deleted a file that the copy does not have; it kept %v", res.Kept)
	}

	if _, err := s.Save(t.Context(), "cp-2", dir, SaveOptions{MaxFiles: 3}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a copy of too many files: %v", err)
	}
	if _, err := s.Save(t.Context(), "cp-2", dir, SaveOptions{MaxBytes: 100}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a copy of too many bytes: %v", err)
	}
	if names, err := s.Names(t.Context()); err != nil || !slices.Equal(names, []string{"cp-1", "now"}) {
		t.Errorf("names: %v, %v", names, err)
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir, "objects", "pack", "tmp_*")); len(left) != 0 {
		t.Errorf("files stay: %v", left)
	}
}

// A symbolic link that the agent left never leads a restore to another
// folder, for example to the hooks.
func TestRestoreFollowsNoLink(t *testing.T) {
	dir := newRepo(t)
	write(t, dir, map[string]string{"scripts/pre-commit*": "#!/bin/sh\n"})
	s := openStore(t)
	save(t, s, "cp-1", dir)
	out := t.TempDir()
	for _, target := range []string{".git/hooks", out} {
		if err := os.RemoveAll(filepath.Join(dir, "scripts")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "scripts")); err != nil {
			t.Fatal(err)
		}
		// The link is ignored, so the new copy does not have it, and the
		// restore does not delete it.
		if err := os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("/scripts\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res := restore(t, s, dir, "cp-1")
		if len(res.Kept) != 1 || res.Kept[0].Reason != ConflictFolder {
			t.Errorf("link to %s: kept %v", target, res.Kept)
		}
	}
	if _, err := os.Lstat(filepath.Join(dir, ".git", "hooks", "pre-commit")); err == nil {
		t.Error("the restore wrote a hook")
	}
	if ents, _ := os.ReadDir(out); len(ents) != 0 {
		t.Errorf("the restore wrote %v outside the workspace", ents)
	}
}

// Restore keeps each file that the last copy does not have in this state.
func TestRestoreKeepsNewWork(t *testing.T) {
	dir := newRepo(t)
	s := openStore(t)
	save(t, s, "cp-1", dir)
	write(t, dir, map[string]string{"a.txt": "a2\n", "dir/b.txt": "b2\n", "later.txt": "l1\n", "gone.txt": "g\n"})
	now := save(t, s, "now", dir)
	// The user goes on after the copy.
	write(t, dir, map[string]string{"a.txt": "a3 of the user\n", "later.txt": "l2 of the user\n"})
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	res, err := s.Restore(t.Context(), dir, now, "cp-1", RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for _, k := range res.Kept {
		kept = append(kept, k.Path+": "+k.Reason)
	}
	slices.Sort(kept)
	if want := []string{"a.txt: " + ConflictChanged, "later.txt: " + ConflictChanged}; !slices.Equal(kept, want) {
		t.Errorf("kept %q, want %q", kept, want)
	}
	got := read(t, dir)
	if got["a.txt"] != "a3 of the user\n" || got["later.txt"] != "l2 of the user\n" || got["dir/b.txt"] != "b1\n" {
		t.Errorf("files: %q", got)
	}

	// An ignored file at the path of a file of the copy stays.
	write(t, dir, map[string]string{"new.txt": "n1\n"})
	save(t, s, "cp-2", dir)
	if err := os.WriteFile(filepath.Join(dir, ".git", "info", "exclude"), []byte("/new.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	write(t, dir, map[string]string{"new.txt": "private\n"})
	res = restore(t, s, dir, "cp-2")
	if len(res.Kept) != 1 || res.Kept[0].Reason != ConflictExists || read(t, dir)["new.txt"] != "private\n" {
		t.Errorf("kept %v", res.Kept)
	}
}

// A second copy does not read the files that did not change.
func TestSaveCache(t *testing.T) {
	dir := newRepo(t)
	s := openStore(t)
	// The change times must be older than the slack.
	time.Sleep(keySlack + 100*time.Millisecond)
	save(t, s, "cp-1", dir)
	old := s.readCache(t.Context())
	if _, ok := old["a.txt"]; !ok || len(old) < 6 {
		t.Fatalf("the cache has %d files", len(old))
	}
	info, err := os.Stat(filepath.Join(dir, "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	// The same size and the same modification time: only the change time
	// tells that the file is new.
	write(t, dir, map[string]string{"a.txt": "a9\n"})
	if err := os.Chtimes(filepath.Join(dir, "a.txt"), info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	save(t, s, "cp-2", dir)
	list, more, err := s.Changes(t.Context(), "cp-1", "cp-2", 10)
	if err != nil || more || len(list) != 1 || list[0].Path != "a.txt" || list[0].Added != 1 || list[0].Deleted != 1 {
		t.Fatalf("changes: %+v, %t, %v", list, more, err)
	}
	// A cache of a copy that is gone has no use.
	if err := s.Delete(t.Context(), "cp-1", "cp-2", "cp-none"); err != nil {
		t.Fatal(err)
	}
	if old := s.readCache(t.Context()); old != nil {
		t.Errorf("the cache of a deleted copy has %d files", len(old))
	}
	if err := s.Compact(t.Context()); err != nil {
		t.Fatal(err)
	}
	save(t, s, "cp-3", dir)
}

func TestDeleteCompact(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t)
	data := make([]byte, 2<<20)
	for i := range data {
		data[i] = byte((i*i*7919 + i>>3) >> 5)
	}
	write(t, dir, map[string]string{"big": string(data)})
	save(t, s, "cp-1", dir)
	write(t, dir, map[string]string{"big": "small"})
	save(t, s, "cp-2", dir)
	with := s.Usage()
	if err := s.Rename(t.Context(), "cp-2", "cp-9"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(t.Context(), "cp-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := s.Usage(); n > with/2 {
		t.Errorf("the store has %d bytes after the delete, %d before", n, with)
	}
	if _, err := s.Load(t.Context(), "cp-1"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("load of a deleted copy: %v", err)
	}
	restore(t, s, dir, "cp-9")
	for _, n := range []string{"", "-x", "A", "a/b", "a..b", strings.Repeat("a", 65)} {
		if err := s.Delete(t.Context(), n); err == nil {
			t.Errorf("the name %q is accepted", n)
		}
	}
}

// An index that the store cannot read only leaves out the files that Git
// tracks and ignores.
func TestSaveForeignIndex(t *testing.T) {
	dir := newRepo(t)
	gitCmd(t, dir, "update-index", "--split-index")
	s := openStore(t)
	snap := save(t, s, "cp-1", dir)
	if !snap.NoIndex {
		t.Skip("this git reads the split index")
	}
	if snap.Files != 7 {
		t.Errorf("the copy has %d files", snap.Files)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "index"), []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if snap := save(t, s, "cp-2", dir); !snap.NoIndex {
		t.Error("a bad index is used")
	}
}

func TestSaveCancel(t *testing.T) {
	dir := newRepo(t)
	s := openStore(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Save(ctx, "cp-1", dir, SaveOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("save: %v", err)
	}
	save(t, s, "cp-1", dir)
}

// Open makes the store again after a crash in the middle of the first Open,
// and removes the files of a stopped command.
func TestOpenAfterCrash(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store.git")
	if err := os.MkdirAll(filepath.Join(dir, "objects"), 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	write(t, ws, map[string]string{"a": "1"})
	save(t, s, "cp-1", ws)
	lock := filepath.Join(dir, "packed-refs.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err = Open(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(t.Context(), "cp-1"); err != nil {
		t.Errorf("delete after a crash: %v", err)
	}
}

func TestPatchLimit(t *testing.T) {
	dir := newRepo(t)
	s := openStore(t)
	save(t, s, "cp-1", dir)
	write(t, dir, map[string]string{"a.txt": strings.Repeat("line\n", 1000)})
	save(t, s, "cp-2", dir)
	var b bytes.Buffer
	if err := s.Patch(t.Context(), "cp-1", "cp-2", &b, 100); !errors.Is(err, ErrPatchLimit) || b.Len() != 100 {
		t.Errorf("patch: %v, %d bytes", err, b.Len())
	}
	if list, more, err := s.Changes(t.Context(), "cp-1", "cp-2", 1); err != nil || more || len(list) != 1 {
		t.Errorf("changes: %v, %t, %v", list, more, err)
	}
}

func FuzzParseChanges(f *testing.F) {
	z, id := strings.Repeat("0", 40), strings.Repeat("a", 40)
	f.Add([]byte(":000000 100644 " + z + " " + id + " A\x00a\x00:100644 000000 " + id + " " + z + " D\x00b/c\x001\t0\ta\x00-\t-\tb/c\x00"))
	f.Add([]byte(":100644 120000 " + id + " " + id + " T\x00../x\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		list, _, err := parseChanges(bytes.NewReader(data), 3)
		if err != nil {
			return
		}
		if len(list) > 3 {
			t.Fatalf("%d changes", len(list))
		}
		for _, c := range list {
			if !validPath(c.Path) || c.Added < 0 || c.Deleted < 0 {
				t.Fatalf("bad change %+v", c)
			}
		}
	})
}

func FuzzParseCache(f *testing.F) {
	f.Add([]byte(strings.Repeat("a", 40) + "\x00644 3 1 2 4 a b\x00"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, keys, err := parseCache(bytes.NewReader(data))
		if err != nil {
			return
		}
		for p, k := range keys {
			if !validPath(p) || k.size < 0 {
				t.Fatalf("bad record %q %+v", p, k)
			}
		}
	})
}
