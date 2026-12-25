package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// checkpointOps returns the operations of the fake with the kind.
func checkpointOps(h *harness, kind api.OperationKind) []api.Operation {
	h.srv.Lock()
	defer h.srv.Unlock()
	var out []api.Operation
	for _, op := range h.srv.Operations {
		if op.Kind == kind {
			out = append(out, *op)
		}
	}
	return out
}

// wantTexts checks that got has each of the texts.
func wantTexts(t *testing.T, what, got string, texts ...string) {
	t.Helper()
	for _, w := range texts {
		if !strings.Contains(got, w) {
			t.Errorf("%s has no %q:\n%s", what, w, got)
		}
	}
}

func TestCheckpointCreate(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("proj")
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Mode: api.Direct, Workspace: &ws})
	h.mustRun(0, "checkpoint", "create", "box", "before-refactor")
	if want := "Checkpoint before-refactor of sandbox box created (disk 1.0 MiB, workspace 3 files).\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	wantTexts(t, "stderr", h.errs(), "Making a checkpoint of sandbox box...\n",
		"To go back to it, run: sandpit checkpoint restore box before-refactor\n")
	var req api.CheckpointCreate
	h.body("POST", "/v1/sandboxes/box/checkpoints", &req)
	if str(req.Name) != "before-refactor" || req.Parts != nil {
		t.Errorf("request = %+v", req)
	}

	// One part, no name, and only the ID on stdout.
	h.mustRun(0, "-q", "checkpoint", "create", "box", "--only", "workspace")
	list := h.srv.CheckpointList("box")
	if len(list) != 2 || list[1].Disk != nil || list[1].Workspace == nil || h.out() != list[1].Id+"\n" || h.errs() != "" {
		t.Errorf("checkpoints = %+v, stdout %q, stderr %q", list, h.out(), h.errs())
	}

	h.mustRun(0, "--format", "json", "checkpoint", "create", "box")
	var cp api.Checkpoint
	if err := json.Unmarshal([]byte(h.out()), &cp); err != nil || cp.Sandbox != "box" || cp.Disk == nil {
		t.Errorf("json = %q, %v", h.out(), err)
	}

	for _, args := range [][]string{
		{"checkpoint", "create"},
		{"checkpoint", "create", "box", "a", "b"},
		{"checkpoint", "create", "box", " "},
		{"checkpoint", "create", "box", "--only", "memory"},
		{"checkpoint", "create", "box", "--only", ""},
		{"checkpoint", "make", "box"},
	} {
		if code := h.run(args...); code != 125 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	h.mustRun(125, "checkpoint", "create", "box", "before-refactor")
	wantTexts(t, "stderr", h.errs(), "Error: sandbox box has a checkpoint with the name before-refactor")
	h.mustRun(125, "checkpoint", "create", "nope")
	if n := len(h.srv.CheckpointList("box")); n != 3 {
		t.Errorf("%d checkpoints", n)
	}
}

// The warnings of a checkpoint can have a path of the workspace, which an
// agent chooses.
func TestCheckpointCreateWarnings(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	op := &api.Operation{Checkpoint: &api.Checkpoint{Id: "cp-00000001", Sandbox: "box",
		Warnings: &[]string{"The checkpoint does not have 1 path: a\x1b[2J\nb."}}}
	if err := a.printCheckpoint(op, "box"); err != nil {
		t.Fatal(err)
	}
	wantTexts(t, "stderr", h.errs(), `Warning: The checkpoint does not have 1 path: a\x1b[2J\nb.`+"\n")
	wantTexts(t, "stdout", h.out(), "(no parts)")
}

func TestCheckpointLs(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.mustRun(0, "checkpoint", "ls", "box")
	if h.out() != "" || !strings.Contains(h.errs(), "Sandbox box has no checkpoints. Make one with: sandpit checkpoint create box") {
		t.Errorf("no checkpoints: stdout %q, stderr %q", h.out(), h.errs())
	}
	h.mustRun(0, "--format", "json", "checkpoint", "ls", "box")
	if strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("no checkpoints: json %q", h.out())
	}

	h.srv.SetCheckpoints("box",
		api.Checkpoint{Id: "cp-00000001", Name: ptr("first"), CreatedAt: time.Now().Add(-3 * time.Hour), Disk: &api.CheckpointDisk{Bytes: 3 << 20, Shared: ptr(true)}},
		api.Checkpoint{Id: "cp-00000002", Reason: api.CheckpointReasonApply, Workspace: &api.CheckpointWorkspace{Files: 1}})
	h.mustRun(0, "checkpoint", "ls", "box")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 3 {
		t.Fatalf("stdout = %q", h.out())
	}
	for i, want := range []string{
		"ID NAME REASON DISK WORKSPACE CREATED",
		"cp-00000001 first manual 3.0 MiB (shared) - 3 hours ago",
		"cp-00000002 - apply - 1 file just now",
	} {
		if got := strings.Join(strings.Fields(lines[i]), " "); got != want {
			t.Errorf("line %d = %q, want %q", i, got, want)
		}
	}
	h.mustRun(0, "-q", "checkpoint", "ls", "box")
	if h.out() != "cp-00000001\ncp-00000002\n" {
		t.Errorf("-q = %q", h.out())
	}
	h.mustRun(0, "inspect", "box")
	wantTexts(t, "inspect", h.out(), "2 (see them with: sandpit checkpoint ls box)")
	h.mustRun(0, "df")
	wantTexts(t, "df", h.out(), "checkpoints   box    2.0 MiB")
}

func TestCheckpointRestore(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("proj")
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Mode: api.Direct, Workspace: &ws, Warnings: &[]string{"an old warning"}})
	h.srv.SetCheckpoints("box", api.Checkpoint{Id: "cp-00000001", Name: ptr("first"), Disk: &api.CheckpointDisk{Bytes: 1}, Workspace: &api.CheckpointWorkspace{Files: 1}})
	h.mustRun(0, "checkpoint", "restore", "box", "latest")
	list := h.srv.CheckpointList("box")
	if len(list) != 2 {
		t.Fatalf("checkpoints = %+v", list)
	}
	if want := "Sandbox box is back to checkpoint first (running).\n"; h.out() != want {
		t.Errorf("stdout = %q, want %q", h.out(), want)
	}
	wantTexts(t, "stderr", h.errs(), "Restoring sandbox box to checkpoint first...\n",
		"The state from before the restore is checkpoint "+list[1].Id+". To undo the restore, run: sandpit checkpoint restore box "+list[1].Id+"\n")
	if strings.Contains(h.errs(), "an old warning") {
		t.Errorf("the restore shows an old warning: %q", h.errs())
	}
	// "latest" is the checkpoint that the CLI found before the restore.
	if r := h.srv.RequestsTo("POST", "/v1/sandboxes/box/checkpoints/cp-00000001/restore"); len(r) != 1 {
		t.Errorf("%d restore requests", len(r))
	}

	h.mustRun(0, "--format", "json", "checkpoint", "restore", "box", "first", "--only", "workspace")
	var op api.Operation
	if err := json.Unmarshal([]byte(h.out()), &op); err != nil || op.Checkpoint == nil || op.Checkpoint.Disk != nil || op.Checkpoint.Workspace == nil {
		t.Errorf("json = %q, %v", h.out(), err)
	}

	h.mustRun(125, "checkpoint", "restore", "box", "nope")
	wantTexts(t, "stderr", h.errs(), `Error: sandbox box has no checkpoint "nope"`, "Hint: sandpit checkpoint ls box")
	h.mustRun(125, "checkpoint", "restore", "box")

	h.srv.SetFailCheckpoint(&api.Error{Code: "unavailable", Message: "the disk of the host is full", Hint: ptr("Free some space.")})
	h.mustRun(125, "checkpoint", "restore", "box", "first")
	wantTexts(t, "stderr", h.errs(), "Error: the disk of the host is full", "Hint: Free some space.")
	if h.out() != "" {
		t.Errorf("stdout = %q", h.out())
	}
}

func TestCheckpointRm(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.srv.SetCheckpoints("box", api.Checkpoint{Id: "cp-00000001", Name: ptr("a")}, api.Checkpoint{Id: "cp-00000002"}, api.Checkpoint{Id: "cp-00000003"})
	h.mustRun(0, "checkpoint", "rm", "box", "a", "cp-00000003")
	if h.out() != "cp-00000001\ncp-00000003\n" {
		t.Errorf("stdout = %q", h.out())
	}
	// One that is gone does not stop the other ones.
	h.mustRun(125, "--format", "json", "checkpoint", "rm", "box", "a", "latest")
	var gone []api.Checkpoint
	if err := json.Unmarshal([]byte(h.out()), &gone); err != nil || len(gone) != 1 || gone[0].Id != "cp-00000002" {
		t.Errorf("json = %q, %v", h.out(), err)
	}
	wantTexts(t, "stderr", h.errs(), `Error: a: sandbox box has no checkpoint "a"`)
	if l := h.srv.CheckpointList("box"); len(l) != 0 {
		t.Errorf("checkpoints = %+v", l)
	}
	h.mustRun(125, "checkpoint", "rm", "box")
}

func TestCheckpointDiff(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("proj")
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Mode: api.Review, Workspace: &ws})
	h.srv.SetCheckpoints("box", api.Checkpoint{Id: "cp-00000001", Name: ptr("a")}, api.Checkpoint{Id: "cp-00000002", Name: ptr("b")})
	const patch = "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-old\n+new\x1b[2J\n"
	h.srv.SetCheckpointDiff(api.CheckpointDiff{
		Disk: &api.CheckpointChanges{Changes: []api.CheckpointChange{
			{Path: "/usr/lib/new", Kind: api.CheckpointChangeKindAdded, Dir: ptr(true)},
			{Path: "/etc/passwd", Kind: api.CheckpointChangeKindModified, OldSize: ptr(int64(1024)), NewSize: ptr(int64(2048))},
			{Path: "/root/\x1b]0;x\x07", Kind: api.CheckpointChangeKindDeleted, OldSize: ptr(int64(5))},
		}, Truncated: ptr(true)},
		Review: &api.CheckpointChanges{Changes: []api.CheckpointChange{}},
		Workspace: &api.CheckpointChanges{Changes: []api.CheckpointChange{
			{Path: "a.txt", Kind: api.CheckpointChangeKindModified, LinesAdded: ptr(1), LinesDeleted: ptr(1)},
			{Path: "run.sh", Kind: api.CheckpointChangeKindModified, OldMode: ptr(0o644), NewMode: ptr(0o755)},
			{Path: "test.sh", Kind: api.CheckpointChangeKindModified, LinesAdded: ptr(2), OldMode: ptr(0o755), NewMode: ptr(0o644)},
		}},
		Patch: ptr(patch),
		Notes: &[]string{"The daemon did not compare X\x1b[2J."},
	})
	h.mustRun(0, "checkpoint", "diff", "box", "a")
	want := `Disk (3 changes):
A /usr/lib/new/
M /etc/passwd (1.0 KiB -> 2.0 KiB)
D "/root/\033]0;x\a"

Workspace (3 changes):
M a.txt (+1 -1)
M run.sh (mode 0644 -> 0755)
M test.sh (+2 -0, mode 0755 -> 0644)
`
	if h.out() != want {
		t.Errorf("stdout = %s\nwant %s", h.out(), want)
	}
	wantTexts(t, "stderr", h.errs(), `Note: The daemon did not compare X\x1b[2J.`, `Warning: the list of the part "Disk" is not complete`)
	if r := rawControls(h.out() + h.errs()); len(r) > 0 {
		t.Errorf("control characters %q", r)
	}

	h.mustRun(0, "-q", "checkpoint", "diff", "box", "a", "b", "--only", "workspace")
	if h.out() != "a.txt\nrun.sh\ntest.sh\n" {
		t.Errorf("-q = %q", h.out())
	}
	q := queryOf(t, h, "GET", "/v1/sandboxes/box/checkpoints/a/diff")
	if q.Get("to") != "b" || q.Get("parts") != "workspace" || q.Has("patch") {
		t.Errorf("query = %v", q)
	}

	// The patch to a pipe is the patch of the daemon with no change.
	h.mustRun(0, "checkpoint", "diff", "box", "a", "--patch")
	if h.out() != patch {
		t.Errorf("patch = %q", h.out())
	}
	if q := queryOf(t, h, "GET", "/v1/sandboxes/box/checkpoints/a/diff"); q.Get("parts") != "workspace" || q.Get("patch") != "true" {
		t.Errorf("query = %v", q)
	}
	h.term.isTerm = true
	h.mustRun(0, "checkpoint", "diff", "box", "a", "-p")
	if r := rawControls(h.out()); len(r) > 0 || !strings.Contains(h.out(), colorNew+`+new\x1b[2J`+colorReset) {
		t.Errorf("patch on a terminal = %q", h.out())
	}
	h.term.isTerm = false

	h.mustRun(0, "--format", "json", "checkpoint", "diff", "box", "a", "--patch")
	var d api.CheckpointDiff
	if err := json.Unmarshal([]byte(h.out()), &d); err != nil || d.Disk == nil || str(d.Patch) != patch || d.To != client.CheckpointCurrent {
		t.Errorf("json = %q, %v", h.out(), err)
	}

	h.srv.SetCheckpointDiff(api.CheckpointDiff{Workspace: &api.CheckpointChanges{}, Patch: ptr(patch), PatchTruncated: ptr(true)})
	h.mustRun(125, "checkpoint", "diff", "box", "a", "--patch")
	wantTexts(t, "stderr", h.errs(), "Error: the patch is not complete")
	h.mustRun(0, "checkpoint", "diff", "box", "a", "b")
	if h.out() != "" || !strings.Contains(h.errs(), "Sandbox box has no changes between checkpoint a and checkpoint b.") {
		t.Errorf("no changes: stdout %q, stderr %q", h.out(), h.errs())
	}

	for _, args := range [][]string{
		{"checkpoint", "diff", "box"},
		{"checkpoint", "diff", "box", "a", "b", "c"},
		{"checkpoint", "diff", "box", "a", "--patch", "--only", "disk"},
		{"checkpoint", "diff", "box", "a", "--color", "red"},
	} {
		if code := h.run(args...); code != 125 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestForkCommand(t *testing.T) {
	h := newHarness(t)
	ws := h.workspace("proj")
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Mode: api.Direct, Workspace: &ws})
	h.srv.SetCheckpoints("box", api.Checkpoint{Id: "cp-00000001", Name: ptr("good"), Disk: &api.CheckpointDisk{}})
	h.mustRun(0, "fork", "box")
	if h.out() != "Sandbox box-fork created (stopped).\n" {
		t.Errorf("stdout = %q", h.out())
	}
	wantTexts(t, "stderr", h.errs(), "Making a fork of sandbox box...\n", "Warning: Sandboxes box and box-fork work on the same folder",
		"To work in it, run: sandpit attach box-fork\n")

	h.mustRun(0, "fork", "box", "try", "--worktree", "try-sqlite", "--checkpoint", "good", "--start")
	var req api.SandboxFork
	h.body("POST", "/v1/sandboxes/box/fork", &req)
	if str(req.Name) != "try" || str(req.Worktree) != "try-sqlite" || str(req.Checkpoint) != "good" || req.Start == nil || !*req.Start || req.Workspace != nil {
		t.Errorf("request = %+v", req)
	}
	if h.out() != "Sandbox try created (running).\n" {
		t.Errorf("stdout = %q", h.out())
	}
	wantTexts(t, "stderr", h.errs(), "Its workspace is the Git worktree "+ws+".worktrees/try-sqlite with the branch try-sqlite.\n")
	h.mustRun(0, "inspect", "try")
	wantTexts(t, "inspect", h.out(), "Forked from:", "checkpoint cp-00000001")

	// The CLI makes a relative folder absolute. The folder does not exist.
	h.mustRun(0, "-q", "fork", "box", "copy", "--workspace", "new/copy")
	h.body("POST", "/v1/sandboxes/box/fork", &req)
	if want := filepath.Join(h.wd, "new", "copy"); str(req.Workspace) != want || h.out() != "copy\n" {
		t.Errorf("workspace = %q, want %q; stdout %q", str(req.Workspace), want, h.out())
	}

	n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/fork"))
	for _, args := range [][]string{
		{"fork"},
		{"fork", "box", "a", "b"},
		{"fork", "box", ""},
		{"fork", "box", "my_fork"},
		{"fork", "box", "system"},
		{"fork", "box", "0123456789ab"},
		{"fork", "box", "--worktree", ""},
		{"fork", "box", "--workspace", ""},
		{"fork", "box", "--checkpoint", " "},
		{"fork", "box", "--worktree", "a", "--workspace", "b"},
	} {
		if code := h.run(args...); code != 125 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	if got := len(h.srv.RequestsTo("POST", "/v1/sandboxes/box/fork")); got != n {
		t.Errorf("a bad command line sent a request")
	}
	h.mustRun(125, "fork", "box", "try")
	wantTexts(t, "stderr", h.errs(), "Error: the name try is taken")
}

// On a remote host, the workspace of a fork is a path on the server.
func TestForkRemoteWorkspace(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	a.host = "tcp://192.0.2.1:7443"
	cmd := a.forkCmd()
	if err := a.forkSandbox(cmd, "box", "", forkOpts{workspace: "src/copy"}); err == nil || !strings.Contains(err.Error(), "not an absolute path on the server") {
		t.Errorf("error = %v", err)
	}
}

// Ctrl-C cancels a checkpoint, a restore and a fork on the daemon.
func TestCheckpointCancel(t *testing.T) {
	for _, tc := range []struct {
		what string
		kind api.OperationKind
		args []string
	}{
		{"checkpoint", api.OperationKindCheckpointCreate, []string{"checkpoint", "create", "box"}},
		{"restore", api.OperationKindCheckpointRestore, []string{"checkpoint", "restore", "box", "good"}},
		{"fork", api.OperationKindSandboxFork, []string{"fork", "box"}},
	} {
		t.Run(tc.what, func(t *testing.T) {
			h := newHarness(t)
			h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell", State: api.SandboxStateStopped})
			h.srv.SetCheckpoints("box", api.Checkpoint{Name: ptr("good"), Disk: &api.CheckpointDisk{}})
			h.srv.Lock()
			h.srv.OpPolls = 1 << 30
			h.srv.Unlock()
			done := make(chan int, 1)
			go func() { done <- h.run(tc.args...) }()
			waitUntil(t, "the wait for the operation", func() bool {
				ops := checkpointOps(h, tc.kind)
				return len(ops) == 1 && ops[0].State == api.OperationStateRunning
			})
			waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
			if code := <-done; code != 130 {
				t.Errorf("exit %d", code)
			}
			wantTexts(t, "stderr", h.errs(), "Cancelling the "+tc.what+"...", "Error: the "+tc.what+" was cancelled")
			ops := checkpointOps(h, tc.kind)
			if len(ops) != 1 || !isCancelled(&ops[0]) || cancels(h, ops[0].Id) != 1 {
				t.Errorf("operations = %+v", ops)
			}
			if h.out() != "" || len(h.srv.CheckpointList("box")) != 1 {
				t.Errorf("stdout = %q, checkpoints %+v", h.out(), h.srv.CheckpointList("box"))
			}
		})
	}
}

// An apply tells how to undo it when the daemon made a checkpoint.
func TestApplyTellsCheckpoint(t *testing.T) {
	h, _ := newReviewHarness(t)
	setChanges(h, reviewChanges()[len(reviewChanges())-1])
	h.srv.SetApplyCheckpoints(true)
	h.mustRun(0, "apply", "box", "--dry-run")
	if strings.Contains(h.errs(), "To undo") {
		t.Errorf("dry run: %q", h.errs())
	}
	h.mustRun(0, "apply", "box", "src/main.go")
	list := h.srv.CheckpointList("box")
	if len(list) != 1 || list[0].Reason != api.CheckpointReasonApply {
		t.Fatalf("checkpoints = %+v", list)
	}
	wantTexts(t, "stderr", h.errs(), "To undo the apply, run: sandpit checkpoint restore box "+list[0].Id+"\n")
}

func TestCheckpointOldDaemon(t *testing.T) {
	h := newHarness(t)
	a := newApp(h.deps())
	old := &client.Error{Status: http.StatusNotFound, Code: client.CodeNotFound, Message: "no API endpoint GET /v1/sandboxes/box/checkpoints"}
	_, msg, hint := classify(a.checkpointErr(old))
	if msg != "the daemon is older than this CLI and cannot make checkpoints and forks" || !strings.Contains(hint, "sandpit daemon restart") {
		t.Errorf("message %q, hint %q", msg, hint)
	}
	gone := &client.Error{Status: http.StatusNotFound, Code: client.CodeNotFound, Message: `sandbox "box" not found`}
	if err := a.checkpointErr(gone); err != error(gone) {
		t.Errorf("error = %v", err)
	}
}

func TestCheckpointCompletion(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "shell"})
	h.srv.SetCheckpoints("box", api.Checkpoint{Id: "cp-00000001", Name: ptr("good")}, api.Checkpoint{Id: "cp-00000002"})
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"checkpoint", "restore", ""}, "box"},
		{[]string{"checkpoint", "restore", "box", ""}, "latest good cp-00000002"},
		{[]string{"checkpoint", "restore", "box", "good", ""}, ""},
		{[]string{"checkpoint", "rm", "box", "good", ""}, "latest cp-00000002"},
		{[]string{"checkpoint", "diff", "box", "good", ""}, "latest cp-00000002"},
		{[]string{"checkpoint", "create", "box", "--only", ""}, "disk workspace"},
		{[]string{"fork", "box", "--checkpoint", ""}, "latest good cp-00000002"},
	} {
		h.mustRun(0, append([]string{"__complete"}, tc.args...)...)
		got, _, _ := strings.Cut(h.out(), ":")
		if strings.Join(strings.Fields(got), " ") != tc.want {
			t.Errorf("%v = %q, want %q", tc.args, h.out(), tc.want)
		}
	}
}
