package review

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// upperOf gives the upper layer of a sandbox that started from the folder
// lower and has the content of the folder merged now.
func upperOf(t *testing.T, lower, merged string) *upper {
	t.Helper()
	u := newUpper()
	made := map[string]bool{}
	var parents func(p string)
	parents = func(p string) {
		if p == "" || made[p] {
			return
		}
		parents(parentPath(p))
		made[p] = true
		u.dir(p, 0o755)
	}
	walk := func(dir string, fn func(rel, full string)) {
		if err := filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
			if err == nil && de.Type().IsRegular() {
				rel, _ := filepath.Rel(dir, p)
				fn(filepath.ToSlash(rel), p)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	walk(merged, func(rel, full string) {
		b, err := os.ReadFile(full)
		if err != nil {
			t.Fatal(err)
		}
		if old, err := os.ReadFile(filepath.Join(lower, filepath.FromSlash(rel))); err == nil && bytes.Equal(old, b) {
			return
		}
		parents(parentPath(rel))
		u.file(rel, string(b), 0o644)
	})
	walk(lower, func(rel, _ string) {
		if _, err := os.Lstat(filepath.Join(merged, filepath.FromSlash(rel))); errors.Is(err, fs.ErrNotExist) {
			parents(parentPath(rel))
			u.whiteout(rel)
		}
	})
	return u
}

// TestCountCommits counts the commits that the real git makes in a sandbox.
func TestCountCommits(t *testing.T) {
	needUnix(t)
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			host := newHost(t).file("a", "a\n", 0o644)
			dir, run := gitRepo(t, host, format)
			git := func(args ...string) {
				t.Helper()
				if out, err := run(args...); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			git("branch", "old")
			// The host has the state of now, and the sandbox goes on.
			lower := newHost(t)
			copyTree(t, dir, lower.dir)
			count := func(want int, unknown, stash bool, f func(*fetcher)) {
				t.Helper()
				u := upperOf(t, lower.dir, dir)
				ft := &fetcher{u: u}
				d := compare(t, lower, u, CompareOptions{})
				if f != nil {
					f(ft)
				}
				if err := CountCommits(context.Background(), d, ft); err != nil {
					t.Fatal(err)
				}
				if d.Git.Commits != want || d.Git.CommitsUnknown != unknown || d.Git.Stash != stash {
					t.Errorf("Git %+v, want %d commits, unknown %v, stash %v", d.Git, want, unknown, stash)
				}
				if len(ft.calls) > 4 {
					t.Errorf("%d fetches", len(ft.calls))
				}
			}
			count(0, false, false, nil)
			// A commit of the host on another branch is not a new commit.
			git("checkout", "-q", "-b", "same")
			count(0, false, false, nil)
			for i := range 5 {
				git("commit", "-q", "--allow-empty", "-m", "c"+strconv.Itoa(i))
			}
			count(5, false, false, nil)
			// Two branches with a common part, and a merge.
			git("checkout", "-q", "-b", "side", "HEAD~2")
			git("commit", "-q", "--allow-empty", "-m", "side")
			git("merge", "-q", "-m", "merge", "same")
			count(7, false, false, nil)
			// A commit that no branch has does not count.
			git("commit", "-q", "--allow-empty", "-m", "gone")
			git("reset", "-q", "--hard", "HEAD~1")
			count(7, false, false, nil)
			// A detached HEAD.
			git("checkout", "-q", "--detach")
			git("commit", "-q", "--allow-empty", "-m", "detached")
			count(8, false, false, nil)
			// "git stash" of Git 2.43 does not work with SHA-256.
			id, err := run("commit-tree", "-p", "HEAD", "-m", "stash", "HEAD^{tree}")
			if err != nil {
				t.Fatalf("git commit-tree: %v\n%s", err, id)
			}
			git("update-ref", "refs/stash", strings.TrimSpace(id))
			count(8, false, true, nil)
			// The branches in packed-refs.
			git("pack-refs", "--all")
			count(8, false, true, nil)
			// With the log of HEAD gone, each round finds the parents.
			if err := os.RemoveAll(filepath.Join(dir, ".git", "logs")); err != nil {
				t.Fatal(err)
			}
			u := upperOf(t, lower.dir, dir)
			d := compare(t, lower, u, CompareOptions{})
			if err := CountCommits(context.Background(), d, &fetcher{u: u}); err != nil || d.Git.Commits != 8 || d.Git.CommitsUnknown {
				t.Errorf("Git %+v, %v", d.Git, err)
			}
			// An error of the sandbox gives an unknown number.
			ft := &fetcher{u: u, change: func(_, data string) string { return strings.ToUpper(data) }}
			if err := CountCommits(context.Background(), d, ft); err != nil || !d.Git.CommitsUnknown {
				t.Errorf("Git %+v, %v", d.Git, err)
			}
			// Commits in a pack file.
			git("gc", "-q", "--prune=now")
			u = upperOf(t, lower.dir, dir)
			d = compare(t, lower, u, CompareOptions{})
			if err := CountCommits(context.Background(), d, &fetcher{u: u}); err != nil || !d.Git.CommitsUnknown {
				t.Errorf("Git %+v, %v", d.Git, err)
			}
		})
	}
}

func TestCountCommitsNothing(t *testing.T) {
	d := &Diff{}
	if err := CountCommits(context.Background(), d, FetchFunc(func(context.Context, []string) (io.ReadCloser, error) {
		t.Error("CountCommits read a file")
		return nil, errors.New("no")
	})); err != nil || d.Git != (GitChanges{}) {
		t.Errorf("%+v, %v", d.Git, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	d = &Diff{Git: GitChanges{Changes: 1}, entries: map[string]*guestproto.ReviewEntry{
		".git/HEAD": {Path: ".git/HEAD", Type: guestproto.ReviewFile, Size: 1},
	}}
	if err := CountCommits(ctx, d, FetchFunc(func(ctx context.Context, _ []string) (io.ReadCloser, error) { return nil, ctx.Err() })); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
}

// deflate gives the zlib stream of s.
func deflate(t testing.TB, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	if _, err := io.WriteString(w, s); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func FuzzCommitParents(f *testing.F) {
	id := strings.Repeat("ab", 20)
	f.Add(deflate(f, "commit 9\x00tree "+id+"\nparent "+id+"\nparent "+id+"\nauthor a\n\nparent x\n"))
	f.Add(deflate(f, "blob 3\x00abc"))
	f.Add(deflate(f, "commit 9\x00tree "+strings.Repeat("a", 200000)))
	f.Add([]byte("x\x9c"))
	f.Fuzz(func(t *testing.T, data []byte) {
		ps, ok := commitParents(data)
		if !ok && len(ps) > 0 {
			t.Fatalf("parents %q of no commit", ps)
		}
		for _, p := range ps {
			if !isObjectID(p) {
				t.Fatalf("bad ID %q", p)
			}
		}
		heads, stash := packedRefs(data)
		if stash != "" {
			heads = append(heads, stash)
		}
		for _, ids := range [][]string{logIDs(data), heads} {
			for _, p := range ids {
				if !isObjectID(p) {
					t.Fatalf("bad ID %q", p)
				}
			}
		}
	})
}
