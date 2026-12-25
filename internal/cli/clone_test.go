package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// cloneSandbox returns a stopped sandbox in clone mode after a check with no
// work left.
func cloneSandbox(name string, change func(c *api.CloneInfo)) api.Sandbox {
	at := time.Now()
	c := &api.CloneInfo{Source: "/src/repo", Remote: "sandpit-" + name, Path: "/src/repo", Ready: true, CheckedAt: &at, Unchecked: ptr(false),
		UnfetchedCommits: ptr(0), UnmergedCommits: ptr(0), UncommittedFiles: ptr(0), Stashes: ptr(0),
		Branches: &[]api.CloneBranch{{Name: "main", Commit: strings.Repeat("a", 40)}}}
	if change != nil {
		change(c)
	}
	return api.Sandbox{Name: name, Agent: "shell", Mode: api.Clone, State: api.SandboxStateStopped, Workspace: ptr("/src/repo"), Clone: c}
}

func TestRmCloneQuestion(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(c *api.CloneInfo)
		want   string
	}{
		{"clean", nil, ""},
		// The commits are on the host, so nothing is lost.
		{"unmerged", func(c *api.CloneInfo) { c.UnmergedCommits = ptr(3) }, ""},
		{"never-made", func(c *api.CloneInfo) { *c = api.CloneInfo{Remote: c.Remote} }, ""},
		{"older-daemon", func(c *api.CloneInfo) { *c = api.CloneInfo{Remote: c.Remote, Ready: true} }, ""},
		{"commits", func(c *api.CloneInfo) { c.UnfetchedCommits = ptr(2) }, "Sandbox commits has 2 commits that are not on the host. Remove the sandbox and lose this work?"},
		{"files", func(c *api.CloneInfo) { c.UncommittedFiles, c.Stashes = ptr(1), ptr(2) }, "Sandbox files has 1 file that is not committed and 2 Git stash entries. Remove the sandbox and lose this work?"},
		{"unchecked", func(c *api.CloneInfo) { c.Unchecked = ptr(true) }, "Sandpit could not check the clone of sandbox unchecked at its stop, so it can have commits that are not on the host. Remove the sandbox and lose this work?"},
		{"more", func(c *api.CloneInfo) { c.Unchecked, c.UncommittedFiles = ptr(true), ptr(1) }, "Sandbox more had 1 file that is not committed at the last check, and it can have more. Remove the sandbox and lose this work?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.srv.AddSandbox(cloneSandbox(tc.name, tc.change))
			if tc.want == "" {
				h.mustRun(0, "rm", tc.name)
				return
			}
			// With no terminal: the error tells the work and names the flag.
			if code := h.run("rm", tc.name); code == 0 || !strings.Contains(h.errs(), "sandpit rm -f "+tc.name) || !strings.Contains(h.errs(), tc.want) {
				t.Errorf("exit %d, stderr %q", code, h.errs())
			}
			h.term.isTerm = true
			h.stdin = strings.NewReader("n\n")
			if code := h.run("rm", tc.name); code == 0 || !strings.Contains(h.errs(), tc.want) {
				t.Errorf("exit %d, stderr %q, want %q", code, h.errs(), tc.want)
			}
			if n := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/"+tc.name)); n != 0 {
				t.Fatalf("%d remove requests after the answer no", n)
			}
			h.stdin = strings.NewReader("y\n")
			h.mustRun(0, "rm", tc.name)
			if n := len(h.srv.RequestsTo("DELETE", "/v1/sandboxes/"+tc.name)); n != 1 {
				t.Errorf("%d remove requests, want 1", n)
			}
		})
	}
}

func TestPruneClone(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(cloneSandbox("aa", nil))
	h.srv.AddSandbox(cloneSandbox("bb", func(c *api.CloneInfo) { c.UnfetchedCommits = ptr(1) }))
	h.srv.AddSandbox(cloneSandbox("cc", func(c *api.CloneInfo) { c.Unchecked = ptr(true) }))
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	want := "These sandboxes in clone mode have work that is lost with their disks (bb: 1 commit that is not on the host; cc: not checked). Remove 3 stopped sandboxes"
	if code := h.run("prune"); code == 0 || !strings.Contains(h.errs(), want) {
		t.Errorf("exit %d, stderr %q", code, h.errs())
	}
}

func TestInspectCloneWork(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(cloneSandbox("cl", func(c *api.CloneInfo) {
		c.UnmergedCommits, c.UncommittedFiles, c.Unchecked = ptr(2), ptr(1), ptr(true)
		c.Note = ptr("The automatic fetch did not work: \x1b[2Jx")
	}))
	h.mustRun(0, "inspect", "cl")
	for _, want := range []string{
		"2 commits to merge in sandpit-cl/* (checked ", "1 file that is not committed (checked ", "; there can be more now)",
		"The automatic fetch did not work: ",
	} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("inspect has no %q:\n%s", want, h.out())
		}
	}
	noControl(t, "inspect", h.out())
}

// TestCloneHint checks the text after an agent session in clone mode.
func TestCloneHint(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(sb *api.Sandbox) string
		want  []string
		not   string
	}{
		{"nothing", func(*api.Sandbox) string { return "" }, nil, "Sandbox cl has"},
		{"commits", func(sb *api.Sandbox) string {
			sb.Clone.UnmergedCommits, sb.Clone.UncommittedFiles = ptr(2), ptr(1)
			return ""
		}, []string{
			"Sandbox cl has 2 commits that you did not merge. The branches sandpit-cl/* of /src/repo have them. Merge them with: git -C /src/repo merge sandpit-cl/main",
			"Sandbox cl has 1 file that is not committed. A remove of the sandbox deletes this work. To see it, run: sandpit exec cl -- git status",
		}, "To get"},
		{"more branches", func(sb *api.Sandbox) string {
			sb.Clone.UnmergedCommits = ptr(1)
			sb.Clone.Branches = &[]api.CloneBranch{{Name: "a", Commit: "x"}, {Name: "b", Commit: "x"}}
			return ""
		}, []string{"See them with: git -C /src/repo log --oneline --remotes=sandpit-cl --not --branches"}, "merge sandpit"},
		{"no fetch", func(sb *api.Sandbox) string { sb.Clone.UnfetchedCommits = ptr(1); return "" },
			[]string{"Sandbox cl has 1 commit that is not on the host. To get it, run: git -C /src/repo fetch sandpit-cl"}, ""},
		{"failure", func(*api.Sandbox) string { return "git cannot read the clone" },
			[]string{"cannot check the commits of sandbox cl: git cannot read the clone. To get them, run: git -C /src/repo fetch sandpit-cl"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			sb := cloneSandbox("cl", nil)
			sb.State = api.SandboxStateRunning
			h.srv.AddSandbox(sb)
			h.srv.Lock()
			h.srv.CloneCheck = tc.check
			h.srv.Unlock()
			h.mustRun(0, "attach", "cl")
			if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/cl/clone/check")); n != 1 {
				t.Errorf("%d checks, want 1", n)
			}
			for _, w := range tc.want {
				if !strings.Contains(h.errs(), w) {
					t.Errorf("stderr has no %q:\n%s", w, h.errs())
				}
			}
			if tc.not != "" && strings.Contains(h.errs(), tc.not) {
				t.Errorf("stderr has %q:\n%s", tc.not, h.errs())
			}
		})
	}
}

// TestDiffClone checks the output of diff for a sandbox in clone mode.
func TestDiffClone(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(cloneSandbox("cl", nil))
	h.srv.CloneCheck = func(sb *api.Sandbox) string {
		sb.Clone.UnmergedCommits, sb.Clone.UncommittedFiles = ptr(2), ptr(1)
		return ""
	}
	base := strings.Repeat("ab", 20)
	d := api.ReviewDiff{
		Clone: &api.CloneDiff{Base: base, Head: strings.Repeat("cd", 20), Branch: ptr("main"), Commits: 2, Uncommitted: true},
		Changes: []api.ReviewChange{
			{Path: "a.txt", Kind: api.ReviewChangeKindAdded, New: &api.ReviewSide{Type: api.ReviewSideTypeFile}, LinesAdded: ptr(2), LinesDeleted: ptr(0)},
			{Path: "b.bin", Kind: api.ReviewChangeKindModified, Binary: ptr(true), New: &api.ReviewSide{Type: api.ReviewSideTypeFile}},
		},
	}
	h.srv.SetReview("cl", d, "diff --git a/a.txt b/a.txt\nnew file mode 100644\n--- /dev/null\n+++ b/a.txt\n@@ -0,0 +1 @@\n+x\n")
	h.mustRun(0, "diff", "cl")
	for _, want := range []string{
		"The clone has 2 commits of the branch main, after the commit abababababab.",
		"The clone also has 1 file that is not committed. To merge it with Git, commit it in the sandbox first.",
		"The branches sandpit-cl/* of /src/repo have the commits. Merge them with: git -C /src/repo merge sandpit-cl/main",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("stderr has no %q:\n%s", want, h.errs())
		}
	}
	if !strings.HasPrefix(h.out(), "diff --git a/a.txt") || strings.Contains(h.errs(), "ignored paths") {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
	h.mustRun(0, "diff", "cl", "--stat")
	if !strings.Contains(h.out(), "b.bin | Bin\n") {
		t.Errorf("stat %q", h.out())
	}

	// The check does not work: the diff is still good.
	h.srv.CloneCheck = func(*api.Sandbox) string { return "no check" }
	h.mustRun(0, "diff", "cl", "--name-only")
	if h.out() != "a.txt\nb.bin\n" || strings.Contains(h.errs(), "no check") {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}

	d.Clone.Commits = 0
	h.srv.SetReview("cl", d, "")
	h.mustRun(0, "diff", "cl", "--name-only")
	if want := "These changes are not committed. To merge them with Git, commit them in the sandbox first."; !strings.Contains(h.errs(), want) {
		t.Errorf("stderr %q", h.errs())
	}
	h.srv.SetReview("cl", api.ReviewDiff{Clone: &api.CloneDiff{Uncommitted: true}}, "")
	h.mustRun(0, "diff", "cl")
	if h.out() != "" || strings.TrimSpace(h.errs()) != "Sandbox cl has no changes." {
		t.Errorf("stdout %q, stderr %q", h.out(), h.errs())
	}
}

// TestApplyClone checks that apply asks nothing for a sandbox in clone mode,
// because it can never work there.
func TestApplyClone(t *testing.T) {
	h := newHarness(t)
	h.term.isTerm = true
	sb := cloneSandbox("cl", nil)
	sb.State = api.SandboxStateRunning
	h.srv.AddSandbox(sb)
	for _, changes := range [][]api.ReviewChange{
		{{Path: "a.txt", Kind: api.ReviewChangeKindAdded, New: &api.ReviewSide{Type: api.ReviewSideTypeFile}}},
		{},
	} {
		h.srv.SetReview("cl", api.ReviewDiff{Clone: &api.CloneDiff{Commits: 1}, Changes: changes}, "")
		for _, args := range [][]string{{"apply", "cl"}, {"apply", "cl", "-i"}, {"apply", "cl", "--discard"}} {
			h.stdin = strings.NewReader("y\ny\n")
			h.mustRun(125, args...)
			if !strings.Contains(h.errs(), "sandbox cl is not in review mode") || strings.Contains(h.errs(), "[y/N]") {
				t.Errorf("%q: stderr %q", args, h.errs())
			}
		}
	}
	for _, r := range h.srv.RequestsTo("POST", "/v1/sandboxes/cl/apply") {
		if !strings.Contains(string(r.Body), `"dry_run":true`) {
			t.Errorf("an apply with the body %s", r.Body)
		}
	}
}

// The agent chooses the names of the branches, and Git accepts names with
// characters of a shell. A user who copies a command must run only Git.
func TestCloneCommandsQuoted(t *testing.T) {
	const src = "/my src/repo"
	for _, branch := range []string{"main;touch${IFS}x", "a$(touch${IFS}x)", "a`touch${IFS}x`", "it's&x"} {
		h := newHarness(t)
		merge := "Merge them with: " + shellquote.Command("git", "-C", src, "merge", "sandpit-cl/"+branch)
		fetch := shellquote.Command("git", "-C", src, "fetch", "sandpit-cl")
		sb := cloneSandbox("cl", func(c *api.CloneInfo) { c.Source = src })
		sb.State = api.SandboxStateRunning
		h.srv.AddSandbox(sb)
		h.srv.Lock()
		h.srv.CloneCheck = func(sb *api.Sandbox) string {
			sb.Clone.UnmergedCommits, sb.Clone.UnfetchedCommits = ptr(1), ptr(0)
			sb.Clone.Branches = &[]api.CloneBranch{{Name: branch, Commit: "x"}}
			return ""
		}
		h.srv.Unlock()
		check := func(what, out, want string) {
			t.Helper()
			if !strings.Contains(out, want) || strings.Contains(out, "merge sandpit-cl/"+branch) || strings.Contains(out, "-C "+src) {
				t.Errorf("%s: no %q in:\n%s", what, want, out)
			}
		}
		h.mustRun(0, "attach", "cl")
		check("attach", h.errs(), merge)
		h.srv.SetReview("cl", api.ReviewDiff{Clone: &api.CloneDiff{Base: "ab", Head: "cd", Branch: &branch, Commits: 1},
			Changes: []api.ReviewChange{{Path: "a", Kind: api.ReviewChangeKindAdded, New: &api.ReviewSide{Type: api.ReviewSideTypeFile}}}}, "diff --git a/a b/a\n")
		h.mustRun(0, "diff", "cl")
		check("diff", h.errs(), merge)
		h.srv.Lock()
		h.srv.CloneCheck = func(sb *api.Sandbox) string { sb.Clone.UnfetchedCommits = ptr(1); return "" }
		h.srv.Unlock()
		h.mustRun(0, "attach", "cl")
		check("attach with no fetch", h.errs(), fetch)
		h.mustRun(0, "diff", "cl")
		check("diff with no fetch", h.errs(), fetch)
		h.mustRun(0, "inspect", "cl")
		check("inspect", h.out(), fetch)
	}
	wt := &api.Sandbox{Workspace: ptr("/my src/wt"), Worktree: &api.WorktreeInfo{Repository: src, Branch: "x;y", NewBranch: true}}
	want := shellquote.Command("git", "-C", src, "worktree", "remove", "/my src/wt") + " && " + shellquote.Command("git", "-C", src, "branch", "-d", "x;y")
	if got := removeCommand(wt); got != want {
		t.Errorf("removeCommand = %s, want %s", got, want)
	}
}
