package sandbox

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/workspace"
)

// remoteRefs returns the refs refs/remotes/* of the repository dir and the
// subjects of their commits, for example "sandpit-cl/main=add one".
func remoteRefs(t *testing.T, dir string) []string {
	t.Helper()
	out := strings.TrimSpace(runGitT(t, dir, "for-each-ref", "--format=%(refname:lstrip=2)=%(contents:subject)", "refs/remotes"))
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

// tagCommit makes a commit with the file name that no branch has, and goes back
// to the branch main. args are the arguments of git tag.
func tagCommit(t *testing.T, clone, name string, args ...string) {
	t.Helper()
	runGitT(t, clone, "switch", "-q", "--detach", "main")
	commit(t, clone, name)
	runGitT(t, clone, append([]string{"tag"}, args...)...)
	runGitT(t, clone, "switch", "-q", "main")
}

// TestCloneTags checks the commits that only a tag of the clone has.
func TestCloneTags(t *testing.T) {
	te, d := newGitEnv(t)
	ctx := context.Background()
	runGitT(t, d.repo, "tag", "-m", "old", "host-note")
	tagCommit(t, d.repo, "hosted", "host-only")
	clone := startClone(te, d, "cl")
	tagCommit(t, clone, "light", "v1")
	tagCommit(t, clone, "note", "-m", "a note", "rel/v2")
	tagCommit(t, clone, "nested", "-m", "inner", "inner")
	runGitT(t, clone, "tag", "-m", "outer", "outer", "inner")
	runGitT(t, clone, "tag", "-d", "inner")
	commit(t, clone, "one")
	// These tags have no commit that is only in them.
	runGitT(t, clone, "tag", "-m", "x", "on-main")
	runGitT(t, clone, "tag", "tree", "HEAD^{tree}")
	runGitT(t, clone, "tag", "-m", "x", "note-tree", "HEAD^{tree}")
	runGitT(t, clone, "tag", "blob", "HEAD:one")
	// The tag of a remote of the clone.
	up := filepath.Join(realTempDir(t), "up")
	runGitT(t, d.repo, "clone", "-q", d.repo, up)
	commit(t, up, "upstream")
	runGitT(t, up, "tag", "-m", "x", "up1")
	runGitT(t, clone, "fetch", "-q", "--tags", up, "+refs/heads/*:refs/remotes/up/*")

	te.mustOp(te.m.Stop(ctx, "cl", 10*time.Second))
	c := te.get("cl").Clone
	if c.UnmergedCommits != 4 || c.UnfetchedCommits != 0 || c.Unknown() || c.Lost() != "" || c.Note != "" {
		t.Errorf("clone %+v", c)
	}
	want := []string{"sandpit-cl/main=add one", "sandpit-cl/tags/outer=add nested", "sandpit-cl/tags/rel/v2=add note", "sandpit-cl/tags/v1=add light"}
	if got := remoteRefs(t, d.repo); !slices.Equal(got, want) {
		t.Errorf("refs on the host %q, want %q", got, want)
	}
	if got := strings.Fields(runGitT(t, d.repo, "tag")); !slices.Equal(got, []string{"host-note", "host-only"}) {
		t.Errorf("tags on the host %q", got)
	}
	if len(c.Branches) != 4 || c.Branches[0].Name != "main" || c.Branches[1].Name != "tags/outer" {
		t.Errorf("branches %+v", c.Branches)
	}
	runGitT(t, d.repo, "fsck")
	// The branch gets the commits of a tag: its ref goes.
	te.mustOp(te.m.Start(ctx, "cl"))
	runGitT(t, clone, "merge", "-q", "-m", "merge", "v1")
	te.mustOp(te.m.Stop(ctx, "cl", 10*time.Second))
	want = []string{"sandpit-cl/main=merge", "sandpit-cl/tags/outer=add nested", "sandpit-cl/tags/rel/v2=add note"}
	if got := remoteRefs(t, d.repo); !slices.Equal(got, want) {
		t.Errorf("refs on the host after a merge %q, want %q", got, want)
	}
	// The list still has the tags of the first fetch, so that a git fetch
	// --prune does not delete them.
	c = te.get("cl").Clone
	if len(c.Branches) != 3 || c.Branches[1].Name != "tags/outer" || c.Branches[2].Name != "tags/rel/v2" || c.Unknown() || c.Lost() != "" {
		t.Errorf("clone after a merge %+v", c)
	}
}

// TestCloneTagsFetchOff checks that a remove asks about the commits of a tag.
func TestCloneTagsFetchOff(t *testing.T) {
	te, d := newGitEnv(t)
	autoFetchOff(te)
	clone := startClone(te, d, "cl")
	commit(t, clone, "one")
	tagCommit(t, clone, "two", "-m", "x", "v1")
	te.mustOp(te.m.Stop(context.Background(), "cl", 10*time.Second))
	if c := te.get("cl").Clone; c.Lost() != "2 commits that are not on the host" || c.Unknown() {
		t.Errorf("clone %+v", c)
	}
	if got := remoteRefs(t, d.repo); got != nil {
		t.Errorf("refs on the host %q", got)
	}
}

// TestCloneNamesTaken checks a clone whose branches have the names that the
// fetch makes.
func TestCloneNamesTaken(t *testing.T) {
	te, d := newGitEnv(t)
	clone := startClone(te, d, "cl")
	tagCommit(t, clone, "light", "v1")
	runGitT(t, clone, "branch", "Tags/v1")
	runGitT(t, clone, "branch", "detached-HEAD")
	runGitT(t, clone, "switch", "-q", "--detach")
	commit(t, clone, "head")
	te.mustOp(te.m.Stop(context.Background(), "cl", 10*time.Second))
	want := []string{"sandpit-cl/Tags/v1=first", "sandpit-cl/detached-HEAD=first", "sandpit-cl/detached-HEAD-2=add head", "sandpit-cl/main=first", "sandpit-cl/tags-2/v1=add light"}
	first := strings.TrimSpace(runGitT(t, d.repo, "log", "-1", "--format=%s", "main"))
	for i := range want {
		want[i] = strings.ReplaceAll(want[i], "=first", "="+first)
	}
	if got := remoteRefs(t, d.repo); !slices.Equal(got, want) {
		t.Errorf("refs on the host %q, want %q", got, want)
	}
	if c := te.get("cl").Clone; c.UnmergedCommits != 2 || c.Note != "" || c.Unknown() {
		t.Errorf("clone %+v", c)
	}
}

// TestCloneFileHEAD checks a clone with files that have the names of commits:
// git must not take such a name for a path. On macOS, a file with the name
// "head" is enough.
func TestCloneFileHEAD(t *testing.T) {
	te, d := newGitEnv(t)
	ctx := context.Background()
	clone := startClone(te, d, "cl")
	tagCommit(t, clone, "light", "v1")
	commit(t, clone, "HEAD")
	commit(t, clone, strings.TrimSpace(runGitT(t, d.repo, "rev-parse", "main")))
	commit(t, clone, strings.TrimSpace(runGitT(t, clone, "rev-parse", "v1")))
	te.mustOp(te.m.Stop(ctx, "cl", 10*time.Second))
	c := te.get("cl").Clone
	if c.UnmergedCommits != 4 || c.UnfetchedCommits != 0 || c.Note != "" || c.Unknown() {
		t.Errorf("clone %+v", c)
	}
	if got := remoteRefs(t, d.repo); len(got) != 2 || !strings.HasPrefix(got[0], "sandpit-cl/main=") || got[1] != "sandpit-cl/tags/v1=add light" {
		t.Errorf("refs on the host %q", got)
	}
}

// TestCloneTagsFail checks that the fetch gets the branches when git cannot read
// the tags, and that the clone state then stays unknown.
func TestCloneTagsFail(t *testing.T) {
	te, d := newGitEnv(t)
	clone := startClone(te, d, "cl")
	commit(t, clone, "one")
	tagCommit(t, clone, "two", "v1")
	d.set(func(_ string, argv []string) ([]byte, int) {
		if argv[2] == cloneTagsScript {
			return nil, 128
		}
		return nil, 0
	})
	te.mustOp(te.m.Stop(context.Background(), "cl", 10*time.Second))
	c := te.get("cl").Clone
	if !c.Unknown() || c.UnmergedCommits != 1 || !strings.Contains(c.Note, "Sandpit cannot read the new tags of the clone: git cannot read the tags") {
		t.Errorf("clone %+v", c)
	}
	if got := remoteRefs(t, d.repo); !slices.Equal(got, []string{"sandpit-cl/main=add one"}) {
		t.Errorf("refs on the host %q", got)
	}
}

func TestFreeName(t *testing.T) {
	for _, tc := range []struct {
		branches []string
		want     string
	}{
		{nil, "tags"},
		{[]string{"main", "tagsx", "a/tags"}, "tags"},
		{[]string{"tags"}, "tags-2"},
		{[]string{"TAGS/a", "tags-2/x", "tags-3"}, "tags-4"},
	} {
		var refs []workspace.Ref
		for _, b := range tc.branches {
			refs = append(refs, workspace.Ref{Name: b})
		}
		if got := freeName("tags", refs); got != tc.want {
			t.Errorf("%q: %q, want %q", tc.branches, got, tc.want)
		}
	}
}

// TestCloneCopiedFiles checks that the files that Sandpit copied from the host
// do not count as work of the agent while they do not change.
func TestCloneCopiedFiles(t *testing.T) {
	te, d := newGitEnv(t)
	ctx := context.Background()
	dirtyRepo(t, d.repo)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: d.repo, Mode: ModeClone, Name: "cl", IncludeUncommitted: true, Start: true})
	clone := d.clone(sb.ID)
	files := func(when string, want int) {
		t.Helper()
		got, err := te.m.CheckClone(ctx, "cl")
		if err != nil {
			t.Fatal(err)
		}
		if got.Clone.UncommittedFiles != want {
			t.Errorf("%s: %d files, want %d; git status:\n%s", when, got.Clone.UncommittedFiles, want, runGitT(t, clone, "status", "--porcelain"))
		}
	}
	if n := strings.Count(runGitT(t, clone, "status", "--porcelain"), "\n"); n != 3 {
		t.Fatalf("git status shows %d files, want 3", n)
	}
	files("a new clone", 0)
	runGitT(t, clone, "add", "a.txt")
	files("a copy in the index", 0)
	writeFiles(t, clone, "x")
	files("a new file", 1)
	writeFiles(t, clone, "new/u.txt")
	files("a changed copy", 2)
	writeFiles(t, clone, "gone.txt")
	files("a deleted file that is back with a change", 3)
	runGitT(t, clone, "rm", "-q", "-f", "a.txt")
	files("a deleted copy", 4)
	runGitT(t, clone, "add", "--all")
	runGitT(t, clone, "commit", "-q", "-m", "all")
	files("after a commit", 0)
	te.mustOp(te.m.Stop(ctx, "cl", 10*time.Second))
	if c := te.get("cl").Clone; c.Lost() != "" || c.UnmergedCommits != 1 {
		t.Errorf("clone %+v", c)
	}
}

// Without the list of the copies, all files count.
func TestCloneCopiedFilesNoList(t *testing.T) {
	te, d := newGitEnv(t)
	dirtyRepo(t, d.repo)
	d.set(func(_ string, argv []string) ([]byte, int) {
		if argv[0] == "sh" && argv[2] == cloneCopiedScript {
			return nil, 1
		}
		return nil, 0
	})
	te.create(CreateRequest{Agent: "claude", Workspace: d.repo, Mode: ModeClone, Name: "cl", IncludeUncommitted: true, Start: true})
	got, err := te.m.CheckClone(context.Background(), "cl")
	if err != nil || got.Clone.UncommittedFiles != 3 || got.State != StateRunning {
		t.Errorf("%+v, %v", got, err)
	}
}
