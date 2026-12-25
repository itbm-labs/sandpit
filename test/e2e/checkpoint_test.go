//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of checkpoints and forks. They run on each backend: the gVisor
// helper copies the writable layer of a sandbox on the host, and a microVM
// backend copies the disk image.

// newGitWorkspace makes a workspace that is a Git repository with the
// commit of the file a.txt.
func newGitWorkspace(t testing.TB) (ws string, git *hostGit) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("the test needs git on the host")
	}
	ws = NewWorkspace(t)
	git = &hostGit{t: t, repo: ws, env: append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")}
	git.must("init", "-q", "-b", "main")
	writeFile(t, filepath.Join(ws, "a.txt"), "one\n")
	writeFile(t, filepath.Join(ws, ".gitignore"), "build/\n")
	git.must("add", ".")
	git.must("-c", "user.name=Host", "-c", "user.email=host@example.com", "commit", "-q", "-m", "first")
	return ws, git
}

// checkpoints returns the checkpoints of a sandbox.
func checkpoints(t testing.TB, d *Daemon, name string) []api.Checkpoint {
	t.Helper()
	var list []api.Checkpoint
	r := d.MustRun(t, "--format", "json", "checkpoint", "ls", name)
	if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
		t.Fatalf("read the checkpoints: %v\n%s", err, r)
	}
	return list
}

// checkpointDiff returns the lines of sandpit checkpoint diff.
func checkpointDiff(t testing.TB, d *Daemon, args ...string) []string {
	t.Helper()
	return strings.Split(strings.TrimSpace(d.MustRun(t, append([]string{"checkpoint", "diff"}, args...)...).Stdout), "\n")
}

// hasLine tells if a line of list starts with prefix.
func hasLine(list []string, prefix string) bool {
	return slices.ContainsFunc(list, func(l string) bool { return strings.HasPrefix(l, prefix) })
}

// TestCheckpoint checks a checkpoint of a running sandbox in direct mode:
// the disk and the workspace go back, the restore can be undone, and the Git
// repository of the user does not change.
func TestCheckpoint(t *testing.T) {
	d := Shared(t)
	ws, git := newGitWorkspace(t)
	guest := GuestPath(t, ws)
	writeFile(t, filepath.Join(ws, "new.txt"), "not in a commit\n")
	mkdir(t, filepath.Join(ws, "build"))
	writeFile(t, filepath.Join(ws, "build", "out"), "first build\n")
	sb := d.CreateShell(t, ws)
	name := sb.Name
	refs, index := git.must("for-each-ref"), readFile(t, filepath.Join(ws, ".git", "index"))

	d.Sh(t, name, "echo first > ~/state && mkdir -p ~/pkg/deep && echo lib > ~/pkg/deep/lib && ln -s deep/lib ~/pkg/link")
	d.MustRun(t, "checkpoint", "create", name, "good")
	list := checkpoints(t, d, name)
	if len(list) != 1 || list[0].Name == nil || *list[0].Name != "good" || list[0].Disk == nil || list[0].Workspace == nil || list[0].Workspace.Files != 3 {
		t.Fatalf("checkpoints = %+v", list)
	}
	if list[0].Disk.PausedMs == nil {
		t.Error("the checkpoint of a running sandbox did not pause the writes")
	}

	d.Sh(t, name, "echo second > ~/state && rm -r ~/pkg && echo more > ~/later && cd "+guest+" && echo two > a.txt && rm new.txt && echo x > extra.txt")
	writeFile(t, filepath.Join(ws, "build", "out"), "second build\n")
	// The shell of a template with no agent user can run as root.
	home := strings.TrimSpace(d.Sh(t, name, "cd && pwd"))
	diff := checkpointDiff(t, d, name, "good")
	for _, want := range []string{"M " + home + "/state", "D " + home + "/pkg/", "A " + home + "/later", "M a.txt", "D new.txt", "A extra.txt"} {
		if !hasLine(diff, want) {
			t.Errorf("the diff has no %q:\n%s", want, strings.Join(diff, "\n"))
		}
	}
	if patch := d.MustRun(t, "checkpoint", "diff", name, "good", "--patch").Stdout; !strings.Contains(patch, "-one\n+two\n") {
		t.Errorf("patch:\n%s", patch)
	}

	d.MustRun(t, "checkpoint", "restore", name, "good")
	state := "cat ~/state; cat ~/pkg/link; ls ~/later 2>/dev/null; cat " + guest + "/a.txt"
	if got := d.Sh(t, name, state+"; true"); got != "first\nlib\none\n" {
		t.Errorf("after the restore: %q", got)
	}
	for f, want := range map[string]string{"a.txt": "one\n", "new.txt": "not in a commit\n", "build/out": "second build\n"} {
		if got := readFile(t, filepath.Join(ws, f)); got != want {
			t.Errorf("%s after the restore = %q, want %q", f, got, want)
		}
	}
	if err := mustNotExist(filepath.Join(ws, "extra.txt")); err != nil {
		t.Error(err)
	}
	if got := git.must("for-each-ref"); got != refs {
		t.Errorf("the refs changed:\n%s\nwant\n%s", got, refs)
	}
	if got := readFile(t, filepath.Join(ws, ".git", "index")); got != index {
		t.Error("the Git index changed")
	}

	// Undo the restore with the checkpoint that it made.
	list = checkpoints(t, d, name)
	if len(list) != 2 || list[1].Reason != api.CheckpointReasonRestore {
		t.Fatalf("checkpoints after the restore = %+v", list)
	}
	d.MustRun(t, "checkpoint", "restore", name, "latest")
	if got := d.Sh(t, name, state+"; true"); !strings.HasPrefix(got, "second\n") || !strings.HasSuffix(got, "/later\ntwo\n") {
		t.Errorf("after the undo: %q", got)
	}

	d.MustRun(t, "checkpoint", "rm", name, "good")
	if r := d.Run(t, "checkpoint", "restore", name, "good"); r.Code != 125 || !strings.Contains(r.Stderr, `has no checkpoint "good"`) {
		t.Errorf("restore of a removed checkpoint: %s", r)
	}
	// The remove of the sandbox also removes its checkpoints.
	d.MustRun(t, "rm", "-f", name)
	if err := mustNotExist(d.Paths.SandboxCheckpointsDir(sb.Id)); err != nil {
		t.Error(err)
	}
}

// TestCheckpointApply checks the checkpoint before an apply in review mode:
// its restore undoes the apply, and the changes wait for a review again.
func TestCheckpointApply(t *testing.T) {
	d := Shared(t)
	ws, _ := newGitWorkspace(t)
	guest := GuestPath(t, ws)
	mkdir(t, filepath.Join(ws, "gone"))
	writeFile(t, filepath.Join(ws, "gone", "x"), "x\n")
	name := d.CreateShell(t, ws, "--mode", "review").Name
	d.Sh(t, name, "cd "+guest+" && echo agent > a.txt && echo n > new.txt && rm -r gone")
	d.MustRun(t, "checkpoint", "create", name, "work")
	d.MustRun(t, "apply", name, "-f")
	if got := readFile(t, filepath.Join(ws, "a.txt")); got != "agent\n" {
		t.Fatalf("a.txt after the apply = %q", got)
	}
	list := checkpoints(t, d, name)
	if len(list) != 2 || list[1].Reason != api.CheckpointReasonApply || list[1].Workspace == nil || list[1].Disk != nil {
		t.Fatalf("checkpoints = %+v", list)
	}
	d.MustRun(t, "checkpoint", "restore", name, list[1].Id)
	if got := readFile(t, filepath.Join(ws, "a.txt")); got != "one\n" {
		t.Errorf("a.txt after the restore = %q", got)
	}
	if err := mustNotExist(filepath.Join(ws, "new.txt")); err != nil {
		t.Error(err)
	}
	if r := d.MustRun(t, "diff", name, "--name-only"); r.Stdout != "a.txt\ngone\ngone/x\nnew.txt\n" || strings.Contains(r.Stderr, "conflict") {
		t.Errorf("changes after the restore: %s", r)
	}

	// The files that a fork with a folder of its own gets are not in conflict
	// with the changes of the sandbox.
	copied := filepath.Join(filepath.Dir(ws), filepath.Base(ws)+"-fork")
	fork := name + "-fork"
	t.Cleanup(func() { d.Run(t, "rm", "-f", fork) })
	d.MustRun(t, "fork", name, fork, "--workspace", copied, "--start")
	d.MustRun(t, "apply", fork, "-f")
	if err := mustNotExist(filepath.Join(copied, "gone")); err != nil {
		t.Error(err)
	}
	if got := readFile(t, filepath.Join(copied, "a.txt")); got != "agent\n" {
		t.Errorf("a.txt of the fork = %q", got)
	}

	// A restore of the disk brings back the changes of the sandbox.
	d.Sh(t, name, "cd "+guest+" && rm new.txt && echo later > a.txt")
	d.MustRun(t, "checkpoint", "restore", name, "work")
	if got := d.Sh(t, name, "cat "+guest+"/a.txt "+guest+"/new.txt"); got != "agent\nn\n" {
		t.Errorf("the files in the sandbox = %q", got)
	}
	if got := readFile(t, filepath.Join(ws, "a.txt")); got != "one\n" {
		t.Errorf("the restore of the disk changed the workspace: %q", got)
	}
}

// TestFork checks a fork of a running sandbox to a Git worktree: the two
// sandboxes are independent.
func TestFork(t *testing.T) {
	d := Shared(t)
	ws, git := newGitWorkspace(t)
	writeFile(t, filepath.Join(ws, "new.txt"), "not in a commit\n")
	src := d.CreateShell(t, ws, "--env", "TEAM=blue")
	d.Sh(t, src.Name, "echo first > ~/state")
	d.MustRun(t, "checkpoint", "create", src.Name, "good")
	d.Sh(t, src.Name, "echo second > ~/state")

	name := UniqueName("fork")
	t.Cleanup(func() { _ = removeTree(ws + ".worktrees") })
	d.MustRun(t, "fork", src.Name, name, "--worktree", "try", "--start")
	d.CleanupSandbox(t, name)
	sb := d.Inspect(t, name)
	tree := filepath.Join(ws+".worktrees", "try")
	if sb.State != api.SandboxStateRunning || sb.Workspace == nil || *sb.Workspace != tree || sb.ForkedFrom == nil || sb.ForkedFrom.Id != src.Id {
		t.Fatalf("fork = %+v", sb)
	}
	if got := d.Sh(t, name, "cat ~/state; echo $TEAM; cat "+GuestPath(t, tree)+"/new.txt"); got != "second\nblue\nnot in a commit\n" {
		t.Errorf("the fork has %q", got)
	}
	if got := git.must("worktree", "list", "--porcelain"); !strings.Contains(got, "branch refs/heads/try") {
		t.Errorf("worktrees:\n%s", got)
	}
	d.Sh(t, name, "echo fork > ~/state; echo fork > "+GuestPath(t, tree)+"/a.txt")
	if got := d.Sh(t, src.Name, "cat ~/state"); got != "second\n" {
		t.Errorf("the fork changed the disk of the source: %q", got)
	}
	if got := readFile(t, filepath.Join(ws, "a.txt")); got != "one\n" {
		t.Errorf("the fork changed the workspace of the source: %q", got)
	}

	// A fork of a checkpoint, with a plain folder.
	old := UniqueName("fork")
	dir := filepath.Join(NewWorkspace(t), "copy")
	d.MustRun(t, "fork", src.Name, old, "--checkpoint", "good", "--workspace", dir)
	d.CleanupSandbox(t, old)
	if sb := d.Inspect(t, old); sb.State != api.SandboxStateStopped {
		t.Errorf("a fork with no --start is %s", sb.State)
	}
	d.MustRun(t, "start", old)
	if got := d.Sh(t, old, "cat ~/state; cat "+GuestPath(t, dir)+"/a.txt"); got != "first\none\n" {
		t.Errorf("the fork of the checkpoint has %q", got)
	}

	// The remove of the source does not change the forks.
	d.MustRun(t, "rm", "-f", src.Name)
	if got := d.Sh(t, name, "cat ~/state"); got != "fork\n" {
		t.Errorf("after the remove of the source, the fork has %q", got)
	}
}

// TestForkClone checks a fork and a restore of a sandbox in clone mode. The
// clone is on the disk of the sandbox.
func TestForkClone(t *testing.T) {
	d := Shared(t)
	tpl := GitTemplate()
	d.PullTemplateRef(t, tpl)
	ws := newCloneWorkspace(t)
	git := newHostGit(t, d, ws)
	git.must("init", "-q", "-b", "main")
	writeFile(t, filepath.Join(ws, "a.txt"), "hello\n")
	git.must("add", "a.txt")
	git.must("-c", "user.name=Host", "-c", "user.email=host@example.com", "commit", "-q", "-m", "first")
	name := UniqueName("cl")
	d.Create(t, "shell", ws, "--name", name, "--mode", "clone", "--template", tpl)
	commit := func(sb, text string) string {
		return strings.TrimSpace(d.Sh(t, sb, "cd "+ws+" && echo "+text+" >> a.txt && git -c user.name=Agent -c user.email=agent@example.com commit -q -am "+text+" && git rev-parse HEAD"))
	}
	second := commit(name, "second")
	d.MustRun(t, "checkpoint", "create", name, "good")
	third := commit(name, "third")

	fork := UniqueName("cl")
	d.MustRun(t, "fork", name, fork, "--checkpoint", "good", "--start")
	d.CleanupSandbox(t, fork)
	if got := strings.TrimSpace(d.Sh(t, fork, "cd "+ws+" && git rev-parse HEAD")); got != second {
		t.Errorf("HEAD of the fork is %s, want %s", got, second)
	}
	other := commit(fork, "other")
	// The fork has its own remote in the host repository.
	git.must("fetch", "-q", "sandpit-"+fork)
	git.must("fetch", "-q", "sandpit-"+name)
	if got := git.must("rev-parse", "refs/remotes/sandpit-"+fork+"/main"); got != other {
		t.Errorf("fetched %s from the fork, want %s", got, other)
	}
	if got := git.must("rev-parse", "refs/remotes/sandpit-"+name+"/main"); got != third {
		t.Errorf("fetched %s from the source, want %s", got, third)
	}

	d.MustRun(t, "checkpoint", "restore", name, "good")
	if got := strings.TrimSpace(d.Sh(t, name, "cd "+ws+" && git rev-parse HEAD")); got != second {
		t.Errorf("HEAD after the restore is %s, want %s", got, second)
	}
}

// TestCheckpointDaemonKill checks that a sandbox can write again after the
// daemon dies during a checkpoint.
func TestCheckpointDaemonKill(t *testing.T) {
	d := NewDaemon(t)
	name := d.CreateShell(t, "").Name
	d.Sh(t, name, "for i in $(seq 1 20); do mkdir -p ~/many/$i; for f in $(seq 1 50); do echo $f > ~/many/$i/$f; done; done")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := d.Client().CreateCheckpoint(ctx, name, api.CheckpointCreate{}); err != nil {
		t.Fatal(err)
	}
	d.Kill(t)
	d.Start(t)
	if got := d.Sh(t, name, "echo after > ~/after && sync && cat ~/after"); got != "after\n" {
		t.Errorf("the write gave %q", got)
	}
	// What is there is a complete checkpoint, or nothing.
	for _, cp := range checkpoints(t, d, name) {
		d.MustRun(t, "checkpoint", "restore", name, cp.Id)
	}
	d.MustRun(t, "checkpoint", "create", name, "next")
	d.MustRun(t, "checkpoint", "diff", name, client.CheckpointLatest)
}
