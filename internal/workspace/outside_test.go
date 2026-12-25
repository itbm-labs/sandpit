package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// addSubmodule adds the new repository in folder p of repo as a submodule, and
// returns its folder.
func addSubmodule(t *testing.T, repo, p string) string {
	t.Helper()
	from := filepath.Join(t.TempDir(), "lib")
	git(t, repo, "init", "-q", from)
	write(t, filepath.Join(from, "lib.c"), "int x;\n")
	git(t, from, "add", ".")
	git(t, from, "commit", "-q", "-m", "lib")
	git(t, repo, "-c", "protocol.file.allow=always", "submodule", "--quiet", "add", from, p)
	return filepath.Join(repo, p)
}

func TestTreeChangedRepos(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	names := []string{"clean", "commit", "empty", "file", "gone", "in/new", "nested", "plain"}
	for _, p := range names {
		addSubmodule(t, repo, p)
	}
	nested := addSubmodule(t, filepath.Join(repo, "nested"), "deep")
	git(t, filepath.Join(repo, "nested"), "commit", "-q", "-m", "deep")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "submodules")
	base := git(t, repo, "rev-parse", "HEAD")
	tr := newTree(t, scratch(t, repo), base)
	if got, err := tr.ChangedRepos(ctx, repo, ""); err != nil || len(got) != 0 {
		t.Fatalf("changes before the work: %q, %v", got, err)
	}

	git(t, filepath.Join(repo, "commit"), "commit", "-q", "--allow-empty", "-m", "more")
	write(t, filepath.Join(repo, "file/lib.c"), "int y;\n")
	write(t, filepath.Join(repo, "in/new/n.c"), "n\n")
	write(t, filepath.Join(nested, "lib.c"), "int z;\n")
	for _, p := range []string{"empty", "gone", "plain"} {
		if err := os.RemoveAll(filepath.Join(repo, p)); err != nil {
			t.Fatal(err)
		}
	}
	// A submodule that is not in use has an empty folder.
	if err := os.Mkdir(filepath.Join(repo, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(repo, "plain/f"), "a file with no repository\n")
	// A configuration that runs a command.
	marker := filepath.Join(t.TempDir(), "ran")
	git(t, filepath.Join(repo, "file"), "config", "core.fsmonitor", "touch "+marker)

	got, err := tr.ChangedRepos(ctx, repo, "")
	if want := []string{"commit", "file", "gone", "in/new", "nested", "plain"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("changed submodules %q, %v, want %q", got, err, want)
	}
	if got, err := tr.ChangedRepos(ctx, repo, "in"); err != nil || !slices.Equal(got, []string{"in/new"}) {
		t.Errorf("changed submodules of a folder %q, %v", got, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a command of the configuration ran")
	}
	short, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := tr.ChangedRepos(short, repo, ""); err == nil {
		t.Error("no error after a cancel")
	}
}

func TestOutside(t *testing.T) {
	needGit(t)
	isolateGit(t)
	ctx := context.Background()
	repo := newRepo(t)
	pointer := func(oid string) string {
		return lfsVersion + "oid sha256:" + strings.Repeat(oid, 32) + "\nsize 12345\n"
	}
	write(t, filepath.Join(repo, "old.bin"), pointer("aa"))
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "base")
	base := git(t, repo, "rev-parse", "HEAD")

	git(t, repo, "mv", "old.bin", "moved.bin")
	write(t, filepath.Join(repo, "here.bin"), pointer("bb"))
	write(t, filepath.Join(repo, ".git/lfs/objects/bb/bb", strings.Repeat("bb", 32)), "content")
	write(t, filepath.Join(repo, "gone.bin"), pointer("cc"))
	write(t, filepath.Join(repo, "copy.bin"), pointer("cc"))
	write(t, filepath.Join(repo, "text"), "version https://git-lfs.github.com/spec/v1 is the first line of a pointer, but this is a text about it.\n")
	write(t, filepath.Join(repo, "large"), strings.Repeat("x", 5000))
	addSubmodule(t, repo, "lib")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "work")
	tip := git(t, repo, "rev-parse", "HEAD")

	s := openStore(t, repo)
	o, err := s.Outside(ctx, base, tip)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(o.Repos, []string{"lib"}) || !slices.Equal(o.LFS, []string{"here.bin"}) || !slices.Equal(o.LFSMissing, []string{"copy.bin", "gone.bin"}) {
		t.Errorf("got %+v", o)
	}
	if o, err = s.Outside(ctx, tip, tip); err != nil || o.Repos != nil || o.LFS != nil || o.LFSMissing != nil {
		t.Errorf("no change: %+v, %v", o, err)
	}
	if _, err := s.Outside(ctx, base, "--output=x"); err == nil {
		t.Error("a bad ID gave no error")
	}
}

func FuzzParseLFSPointer(f *testing.F) {
	good := lfsVersion + "oid sha256:" + strings.Repeat("0a", 32) + "\nsize 1\n"
	f.Add([]byte(good))
	f.Add([]byte(lfsVersion + "ext-0-x sha256:00\noid sha256:" + strings.Repeat("0A", 32) + "\r\nsize 1\n"))
	f.Add([]byte(lfsVersion + "oid sha256:../../x\n"))
	f.Add([]byte(lfsVersion))
	f.Fuzz(func(t *testing.T, b []byte) {
		oid, ok := parseLFSPointer(b)
		if !ok {
			if oid != "" {
				t.Errorf("an ID with no pointer: %q", oid)
			}
			return
		}
		// The ID is a part of a path of the host.
		if len(oid) != 64 || strings.Trim(oid, "0123456789abcdef") != "" {
			t.Errorf("bad ID %q", oid)
		}
	})
}
