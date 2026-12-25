package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestHostFileFlags(t *testing.T) {
	h := newHarness(t)
	var got api.SandboxCreate
	h.srv.OnCreate = func(req api.SandboxCreate, _ *api.Sandbox) { got = req }
	repo := t.TempDir()
	h.mustRun(0, "create", "shell", repo, "--name", "a1", "--mode", "clone", "--include", ".env", "--include", "conf/*.local", "--include-uncommitted", "--no-origin")
	if !slices.Equal(deref(got.Include), []string{".env", "conf/*.local"}) || !isTrue(got.IncludeUncommitted) || got.CloneOrigin == nil || *got.CloneOrigin || got.WorktreeFrom != nil {
		t.Errorf("clone request %+v", got)
	}
	h.mustRun(0, "create", "shell", repo, "--name", "b1", "--worktree", "feat/a", "--from", "v1")
	if str(got.Worktree) != "feat/a" || str(got.WorktreeFrom) != "v1" || got.Include != nil || got.IncludeUncommitted != nil || got.CloneOrigin != nil {
		t.Errorf("worktree request %+v", got)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--from", "v1"}, "--from needs --worktree BRANCH"},
		{[]string{"--include", ".env"}, "--include needs --mode clone or --worktree BRANCH"},
		{[]string{"--include-uncommitted", "--mode", "review"}, "--include-uncommitted needs --mode clone or --worktree BRANCH"},
		{[]string{"--no-origin", "--worktree", "x"}, "--no-origin needs --mode clone"},
	} {
		h.mustRun(125, append([]string{"create", "shell", repo, "--name", "c1"}, tc.args...)...)
		if !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%v: stderr %q", tc.args, h.errs())
		}
	}
}

func TestCreateNotes(t *testing.T) {
	h := newHarness(t)
	repo := t.TempDir()
	h.srv.OnCreate = func(_ api.SandboxCreate, sb *api.Sandbox) {
		sb.CopiedFiles = &api.CopiedFiles{Count: 3, Names: []string{".env", "a\x1b[2J"}}
		sb.SharedWith = &[]string{"one"}
	}
	h.mustRun(0, "create", "shell", repo, "--name", "a1")
	want := "Sandbox one also writes to the folder " + repo + ". For parallel agents, give each sandbox its own copy: use --mode clone or --worktree BRANCH."
	if !strings.Contains(h.errs(), want) || !strings.Contains(h.errs(), "Sandpit copied 3 host files into the worktree: .env, a") || !strings.Contains(h.errs(), " and 1 more.") {
		t.Errorf("stderr %q", h.errs())
	}
	noControl(t, "create", h.errs())
	h.mustRun(0, "inspect", "a1")
	if !strings.Contains(h.out(), "Shared with:") || !strings.Contains(h.out(), "one (writes to the same folder)") || !strings.Contains(h.out(), "3 host files: .env") {
		t.Errorf("inspect %q", h.out())
	}
	h.srv.Lock()
	h.srv.Sandboxes = map[string]*api.Sandbox{}
	h.srv.Unlock()
	h.srv.AddSandbox(api.Sandbox{Name: "s", Agent: "shell", State: api.SandboxStateStopped, Workspace: &repo, SharedWith: &[]string{"one", "two"}})
	h.mustRun(0, "start", "s")
	if !strings.Contains(h.errs(), "Sandboxes one and two also write to the folder "+repo) {
		t.Errorf("start: stderr %q", h.errs())
	}
}

func TestLsChanges(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "plain", Agent: "shell"})
	h.srv.AddSandbox(api.Sandbox{Name: "clean", Agent: "shell", Mode: api.Review, Review: &api.ReviewInfo{}})
	h.mustRun(0, "ls")
	if strings.Contains(h.out(), "CHANGES") || strings.Contains(h.errs(), "ls -a") {
		t.Errorf("table with no change: %q, stderr %q", h.out(), h.errs())
	}
	h.srv.AddSandbox(api.Sandbox{Name: "rev", Agent: "shell", Mode: api.Review, State: api.SandboxStateStopped, Review: &api.ReviewInfo{Pending: 5}})
	h.mustRun(0, "ls")
	if strings.Contains(h.out(), "CHANGES") || !strings.Contains(h.errs(), "1 stopped sandbox is not in this list. To show all sandboxes, run: sandpit ls -a") {
		t.Errorf("table %q, stderr %q", h.out(), h.errs())
	}
	h.srv.AddSandbox(cloneSandbox("work", func(c *api.CloneInfo) {
		c.UnmergedCommits, c.UnfetchedCommits, c.UncommittedFiles = ptr(1), ptr(1), ptr(1)
	}))
	h.srv.AddSandbox(cloneSandbox("unknown", func(c *api.CloneInfo) { c.Unchecked = ptr(true) }))
	h.srv.AddSandbox(cloneSandbox("done", nil))
	h.mustRun(0, "ls")
	if !strings.Contains(h.errs(), "4 stopped sandboxes are not in this list. To show all sandboxes, run: sandpit ls -a") {
		t.Errorf("stderr %q", h.errs())
	}
	h.mustRun(0, "ls", "-q")
	if h.errs() != "" {
		t.Errorf("ls -q: stderr %q", h.errs())
	}
	h.mustRun(0, "ls", "-a")
	if h.errs() != "" {
		t.Errorf("ls -a: stderr %q", h.errs())
	}
	rows := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(h.out()), "\n") {
		f := strings.Split(strings.TrimRight(line, " "), "   ")
		rows[strings.TrimSpace(f[0])] = strings.TrimSpace(f[len(f)-1])
	}
	for name, want := range map[string]string{"NAME": "CHANGES", "plain": "-", "clean": "-", "rev": "5 changes", "work": "2 commits, 1 file", "unknown": "not checked", "done": "-"} {
		if rows[name] != want {
			t.Errorf("%s: the last column is %q, want %q\n%s", name, rows[name], want, h.out())
		}
	}
}

// worktreeSandbox returns a stopped sandbox with a worktree in the folder dir.
func worktreeSandbox(name, repo, dir string) api.Sandbox {
	return api.Sandbox{Name: name, Agent: "shell", Mode: api.Direct, State: api.SandboxStateStopped, Workspace: &dir,
		Worktree: &api.WorktreeInfo{Repository: repo, Branch: "feat/x", NewBranch: true}}
}

func TestRmWorktreeNote(t *testing.T) {
	h := newHarness(t)
	repo, dir := t.TempDir(), t.TempDir()
	h.srv.AddSandbox(worktreeSandbox("a", repo, dir))
	h.srv.AddSandbox(worktreeSandbox("b", repo, dir))
	h.mustRun(0, "rm", "a")
	if strings.Contains(h.errs(), "worktree") {
		t.Errorf("another sandbox uses the worktree: stderr %q", h.errs())
	}
	h.mustRun(0, "rm", "-f", "b")
	want := "The worktree " + dir + " and the branch feat/x stay. When you do not need them, run: git -C " + shellquote.Word(repo) + " worktree remove " + shellquote.Word(dir) +
		" && git -C " + shellquote.Word(repo) + " branch -d feat/x"
	if !strings.Contains(h.errs(), want) || h.out() != "b\n" {
		t.Errorf("stderr %q, want %q", h.errs(), want)
	}
	h.mustRun(0, "inspect", h.addWorktree(repo, dir))
	if !strings.Contains(h.out(), repo+", branch feat/x") {
		t.Errorf("inspect %q", h.out())
	}
	// Prune tells it too, and a folder that is gone needs no command.
	h.mustRun(0, "prune", "-f")
	if !strings.Contains(h.errs(), want) {
		t.Errorf("prune: stderr %q", h.errs())
	}
	h.srv.AddSandbox(worktreeSandbox("gone", repo, filepath.Join(dir, "gone")))
	h.mustRun(0, "rm", "gone")
	if strings.Contains(h.errs(), "worktree") {
		t.Errorf("stderr %q", h.errs())
	}
}

// addWorktree adds a sandbox with a worktree and returns its name.
func (h *harness) addWorktree(repo, dir string) string {
	h.srv.AddSandbox(worktreeSandbox("wt", repo, dir))
	return "wt"
}

func TestRmWithWorktree(t *testing.T) {
	h := newHarness(t)
	repo, dir := t.TempDir(), filepath.Join(t.TempDir(), "wt")
	name := h.addWorktree(repo, dir)
	h.srv.WorktreeRefusal = "the worktree has 1 file that is not committed: a.txt"
	h.mustRun(125, "rm", "--worktree", name)
	if !strings.Contains(h.errs(), h.srv.WorktreeRefusal) || h.out() != "" {
		t.Errorf("stderr %q, stdout %q", h.errs(), h.out())
	}
	h.srv.WorktreeRefusal = ""
	h.mustRun(0, "rm", "--worktree", name)
	if !slices.Equal(h.srv.RemovedWorktrees, []string{dir}) || !strings.Contains(h.errs(), "Removed the worktree "+dir+".") {
		t.Errorf("worktrees %v, stderr %q", h.srv.RemovedWorktrees, h.errs())
	}
	// A daemon that ignores the option leaves the folder.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	h.mustRun(0, "rm", "-f", "--worktree", h.addWorktree(repo, dir))
	if !strings.Contains(h.errs(), "Warning: the worktree "+dir+" is still there.") {
		t.Errorf("stderr %q", h.errs())
	}
}

// TestRmForceSlow checks that rm --force does not depend on the get of the
// sandbox, and that a sandbox that does not exist gives an error.
func TestRmForceSlow(t *testing.T) {
	h := newHarness(t)
	h.mustRun(125, "rm", "-f", "none")
	a := newApp(h.deps())
	c, err := a.client()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.beforeRemove(ctx, c, "none", true); err == nil {
		t.Error("no error for a cancelled context")
	}
}
