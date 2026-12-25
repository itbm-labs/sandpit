package sandbox

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/review"
)

func changeList(d *review.Diff) []string {
	var out []string
	for _, c := range d.Changes {
		out = append(out, fmt.Sprintf("%s %s +%d -%d", c.Path, c.Kind, c.LinesAdded, c.LinesDeleted))
	}
	return out
}

func clonePatchText(t *testing.T, te *testEnv, name string, o PatchOptions) string {
	t.Helper()
	rc, err := te.m.Patch(context.Background(), name, o)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCloneDiff(t *testing.T) {
	ctx := context.Background()
	te, gd := newGitEnv(t)
	base := commit(t, gd.repo, "base.txt")
	clone := startClone(te, gd, "cl")
	diff := func(paths ...string) *review.Diff {
		t.Helper()
		d, err := te.m.Diff(ctx, "cl", DiffOptions{Paths: paths, Stat: true})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := diff(); len(d.Changes) != 0 || d.Clone == nil || *d.Clone != (review.CloneRange{Base: base, Head: base, Branch: "main", Uncommitted: true}) {
		t.Errorf("a new clone: %q, %+v", changeList(d), d.Clone)
	}
	put(t, clone, "sub/agent.txt", "one\ntwo\n")
	runGitT(t, clone, "add", ".")
	runGitT(t, clone, "commit", "-q", "-m", "agent")
	head := strings.TrimSpace(runGitT(t, clone, "rev-parse", "HEAD"))
	put(t, clone, "base.txt", "changed\n")
	put(t, clone, "new file.txt", "n\n")
	put(t, clone, ".gitignore", "*.log\n")
	put(t, clone, "x.log", "ignored")
	status := runGitT(t, clone, "status", "--porcelain")
	want := []string{".gitignore added +1 -0", "base.txt modified +1 -1", "new file.txt added +1 -0", "sub/agent.txt added +2 -0"}
	d := diff()
	if !slices.Equal(changeList(d), want) || *d.Clone != (review.CloneRange{Base: base, Head: head, Branch: "main", Commits: 1, Uncommitted: true}) {
		t.Errorf("changes %q, %+v", changeList(d), d.Clone)
	}
	if got := changeList(diff("sub", gd.repo+"/base.txt")); !slices.Equal(got, []string{want[1], want[3]}) {
		t.Errorf("changes of two paths %q", got)
	}
	if got := changeList(diff(".")); len(got) != 4 {
		t.Errorf("changes of . %q", got)
	}
	p := clonePatchText(t, te, "cl", PatchOptions{Context: 3})
	if !strings.Contains(p, "+++ b/sub/agent.txt") || !strings.Contains(p, "-base.txt\n+changed\n") || !strings.Contains(p, "+++ b/new file.txt") {
		t.Errorf("patch %q", p)
	}
	// The diff changes nothing in the clone, and leaves no file.
	if got := runGitT(t, clone, "status", "--porcelain"); got != status {
		t.Errorf("status after the diff %q, before %q", got, status)
	}
	if left, _ := filepath.Glob(filepath.Join(clone, ".git", "sandpit-diff-*")); len(left) != 0 {
		t.Errorf("files stay in the clone: %q", left)
	}
	// The host can apply the patch.
	file := filepath.Join(t.TempDir(), "p")
	if err := os.WriteFile(file, []byte(p), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, gd.repo, "apply", "--check", file)

	// A fetch changes nothing: the refs of the sandbox are not the host.
	if _, err := te.m.CheckClone(ctx, "cl"); err != nil {
		t.Fatal(err)
	}
	if got := diff(); len(got.Changes) != 4 || got.Clone.Base != base {
		t.Errorf("after a fetch: %q, %+v", changeList(got), got.Clone)
	}
	// A new commit on the host that the clone does not have does not count.
	commit(t, gd.repo, "host.txt")
	if got := diff(); len(got.Changes) != 4 || got.Clone.Base != base {
		t.Errorf("after a commit on the host: %q, %+v", changeList(got), got.Clone)
	}

	// Stopped: the commits, and a warning about the files.
	te.mustOp(te.m.Stop(ctx, "cl", 10*time.Second))
	d = diff()
	if got := changeList(d); !slices.Equal(got, want[3:]) || *d.Clone != (review.CloneRange{Base: base, Head: head, Branch: "main", Commits: 1}) {
		t.Errorf("stopped: %q, %+v", got, d.Clone)
	}
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0], "do not have its 3 files that are not committed") {
		t.Errorf("warnings %q", d.Warnings)
	}
	if p := clonePatchText(t, te, "cl", PatchOptions{Context: 3}); !strings.Contains(p, "+++ b/sub/agent.txt") || strings.Contains(p, "changed") {
		t.Errorf("patch of the stopped sandbox %q", p)
	}
	// After a merge on the host, nothing is left, also for the running
	// sandbox, which does not have the merge commit.
	runGitT(t, gd.repo, "merge", "-q", "--no-ff", "-m", "merge", "sandpit-cl/main")
	if d := diff(); len(d.Changes) != 0 || d.Clone.Commits != 0 || d.Clone.Base != head {
		t.Errorf("after the merge: %q, %+v", changeList(d), d.Clone)
	}
	te.mustOp(te.m.Start(ctx, "cl"))
	if d := diff(); d.Clone.Commits != 0 || d.Clone.Base != head || len(d.Changes) != 3 {
		t.Errorf("after the merge, running: %q, %+v", changeList(d), d.Clone)
	}
}

// TestCloneDiffSameTime changes a file in the same second as the index of the
// clone, with the same size. Git then sees the change only from the time of
// the index. An old diff goes, with its index, and a new one stays.
func TestCloneDiffSameTime(t *testing.T) {
	ctx := context.Background()
	te, gd := newGitEnv(t)
	autoFetchOff(te)
	if err := os.WriteFile(filepath.Join(gd.repo, "same.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitT(t, gd.repo, "add", "same.txt")
	runGitT(t, gd.repo, "commit", "-q", "-m", "same")
	te.create(CreateRequest{Agent: "claude", Workspace: gd.repo, Mode: ModeClone, Name: "cl", Start: true})
	clone := gd.clone(te.get("cl").ID)
	file, index := filepath.Join(clone, "same.txt"), filepath.Join(clone, ".git", "index")
	at := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	set := func(names ...string) {
		t.Helper()
		for _, p := range names {
			if err := os.Chtimes(p, at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	set(file)
	runGitT(t, clone, "update-index", "--refresh")
	old, fresh, lost := filepath.Join(clone, ".git", cloneDiffFile+"old"), filepath.Join(clone, ".git", cloneDiffFile+"new"), filepath.Join(clone, ".git", cloneDiffFile+"lost")
	for p, text := range map[string]string{file: "two\n", old: "", old + ".index": "", fresh: "", fresh + ".index": "", lost + ".index": "", lost + ".index.lock": ""} {
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	set(file, index, old, old+".index", fresh+".index", lost+".index", lost+".index.lock")
	d, err := te.m.Diff(ctx, "cl", DiffOptions{})
	if err != nil || len(d.Changes) != 1 || d.Changes[0].Path != "same.txt" {
		t.Errorf("diff %+v, %v, want the change of same.txt", d, err)
	}
	for p, want := range map[string]bool{old: false, old + ".index": false, fresh: true, fresh + ".index": true, lost + ".index": false, lost + ".index.lock": false} {
		if fileExists(p) != want {
			t.Errorf("%s exists: %v, want %v", filepath.Base(p), !want, want)
		}
	}
	// The clean-up after a cancelled diff removes the index too.
	for _, p := range []string{fresh, fresh + ".index.lock"} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", "-c", cloneCleanScript, "sh", clone, filepath.Base(fresh))
	cmd.Stdin = strings.NewReader("\n")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the clean-up: %v: %s", err, out)
	}
	if left, _ := filepath.Glob(filepath.Join(clone, ".git", cloneDiffFile+"*")); len(left) != 0 {
		t.Errorf("files stay in the clone: %q", left)
	}
}

func TestCloneDiffErrors(t *testing.T) {
	ctx := context.Background()
	te, gd := newGitEnv(t)
	autoFetchOff(te)
	te.create(CreateRequest{Agent: "claude", Workspace: gd.repo, Mode: ModeClone, Name: "cl"})
	refused := func(what string, o DiffOptions, code, want string) {
		t.Helper()
		_, err := te.m.Diff(ctx, "cl", o)
		if err == nil {
			t.Fatalf("%s: no error", what)
		}
		if e := wantCode(t, err, code); !strings.Contains(e.Message+" "+e.Hint, want) {
			t.Errorf("%s: %s (%s), want %q", what, e.Message, e.Hint, want)
		}
	}
	refused("no clone", DiffOptions{}, CodeConflict, "sandbox cl has no clone yet")
	te.mustOp(te.m.Start(ctx, "cl"))
	clone := gd.clone(te.get("cl").ID)
	refused("--git", DiffOptions{Git: true}, CodeInvalid, "only for review mode")
	refused("a path out of the workspace", DiffOptions{Paths: []string{"/etc/passwd"}}, CodeInvalid, "is not in the workspace")
	refused("many paths", DiffOptions{Paths: slices.Repeat([]string{strings.Repeat("a", 200)}, 2000)}, CodeInvalid, "too long together")
	if _, err := te.m.Patch(ctx, "cl", PatchOptions{Expect: []review.Expect{{Path: "a"}}}); err == nil {
		t.Error("expect gives no error")
	}
	// The output of the guest is not trusted.
	for _, out := range []string{"", "x", "zz\x00\x00\x000\x00", "\x00\x00\x00-1\x00", strings.Repeat("a", maxCloneField+1)} {
		gd.set(func(_ string, argv []string) ([]byte, int) {
			if len(argv) > 5 && strings.HasPrefix(argv[5], cloneDiffFile) && len(argv) > 6 {
				return []byte(out + "\x00")[:len(out)+1], 0
			}
			return nil, 0
		})
		refused(fmt.Sprintf("the answer %.20q", out), DiffOptions{}, CodeInternal, "gave an answer that is not valid")
	}
	gd.set(nil)
	// With no fetch, a stopped sandbox cannot show its commits.
	commit(t, clone, "agent.txt")
	te.mustOp(te.m.Stop(ctx, "cl", 10*time.Second))
	refused("not on the host", DiffOptions{}, CodeConflict, "does not have its commits")
	if e := wantCode(t, func() error { _, err := te.m.Apply(ctx, "cl", review.ApplyRequest{}); return err }(), CodeInvalid); !strings.Contains(e.Hint, "git -C "+gd.repo+" merge sandpit-cl/main") {
		t.Errorf("apply: %s (%s)", e.Message, e.Hint)
	}
	// The user moved the repository.
	if err := os.Rename(gd.repo, gd.repo+"-moved"); err != nil {
		t.Fatal(err)
	}
	refused("no repository", DiffOptions{}, CodeConflict, "the workspace "+gd.repo+" of sandbox cl does not exist any more Put the folder back")
}

// The error for a sandbox in another mode tells where its changes are.
func TestDiffOtherModes(t *testing.T) {
	ctx := context.Background()
	te, gd := newGitEnv(t)
	te.create(CreateRequest{Agent: "claude", Workspace: gd.repo, Name: "direct"})
	te.create(CreateRequest{Agent: "claude", Workspace: gd.base, Name: "nogit"})
	te.create(CreateRequest{Agent: "claude", Name: "none"})
	for name, want := range map[string]string{
		"direct": "git -C " + gd.repo + " diff",
		"nogit":  "Look at the files in " + gd.base,
		"none":   "sandpit cp none:PATH .",
	} {
		_, err := te.m.Diff(ctx, name, DiffOptions{})
		if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Hint, want) || !strings.Contains(e.Hint, "--mode review") || !strings.Contains(e.Message, "not in review mode") {
			t.Errorf("%s: %s (%s)", name, e.Message, e.Hint)
		}
	}
}

func FuzzParseCloneRange(f *testing.F) {
	f.Add("\x00\x00\x000\x00")
	f.Add(strings.Repeat("a", 40) + "\x00" + strings.Repeat("b", 40) + "\x00refs/heads/x\x003\x00")
	f.Fuzz(func(t *testing.T, s string) {
		cr, err := parseCloneRange(s)
		if (err == nil) != (cr != nil) || cr != nil && (cr.Commits < 0 || strings.ContainsAny(cr.Base+cr.Head+cr.Branch, "\x00\n\x1b")) {
			t.Errorf("%q: %+v %v", s, cr, err)
		}
	})
}
