package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/gitsnap"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
)

func TestCheckpointRestore(t *testing.T) {
	te := newSnapEnv(t)
	ws := gitRepo(t, "proj")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	te.snapGuest(sb.ID)
	te.mustOp(te.m.Start(bg, sb.Name))
	te.writeDisk(sb.ID, "notes", "old")
	writeText(t, filepath.Join(ws, "code.txt"), "old")
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "good"})

	te.writeDisk(sb.ID, "notes", "new")
	te.writeDisk(sb.ID, "more", "new")
	writeText(t, filepath.Join(ws, "code.txt"), "new")
	writeText(t, filepath.Join(ws, "more.txt"), "new")
	head := runGitT(t, ws, "rev-parse", "HEAD")

	starts := te.drv.startCount(sb.ID)
	o := te.restore(sb.Name, "good")
	if o.Kind != OpCheckpointRestore || o.Checkpoint == nil || o.Checkpoint.Reason != CheckpointRestore {
		t.Fatalf("operation = %+v", o)
	}
	if te.readDisk(sb.ID, "notes") != "old" || te.readDisk(sb.ID, "more") != "" {
		t.Error("the disk does not have the state of the checkpoint")
	}
	if readOr(filepath.Join(ws, "code.txt")) != "old" || readOr(filepath.Join(ws, "more.txt")) != "" {
		t.Error("the workspace does not have the state of the checkpoint")
	}
	if got := te.get(sb.Name); got.State != StateRunning || got.Error != "" || te.drv.startCount(sb.ID) != starts+1 {
		t.Errorf("the sandbox did not start again: %+v", got)
	}
	if runGitT(t, ws, "rev-parse", "HEAD") != head {
		t.Error("the commit of the user changed")
	}
	te.noLeftovers(sb.ID)
	l := te.checkpoints(sb.Name)
	if len(l) != 2 || l[0].ID != cp.ID || l[1].ID != o.Checkpoint.ID || l[1].Disk == nil || l[1].Disk.Bytes != 6 || l[1].Workspace == nil {
		t.Fatalf("checkpoints = %+v", l)
	}

	// The state of before the restore is a checkpoint too.
	te.restore(sb.Name, o.Checkpoint.ID)
	if te.readDisk(sb.ID, "notes") != "new" || te.readDisk(sb.ID, "more") != "new" ||
		readOr(filepath.Join(ws, "code.txt")) != "new" || readOr(filepath.Join(ws, "more.txt")) != "new" {
		t.Error("the restore of the safety checkpoint does not go back")
	}

	// One part. A restore of the workspace does not stop the sandbox.
	starts = te.drv.startCount(sb.ID)
	te.restore(sb.Name, "good", CheckpointWorkspace)
	if te.readDisk(sb.ID, "notes") != "new" || readOr(filepath.Join(ws, "code.txt")) != "old" || te.drv.startCount(sb.ID) != starts {
		t.Error("a restore of the workspace changed the disk or stopped the sandbox")
	}
	te.restore(sb.Name, CheckpointLatest, CheckpointWorkspace)
	te.restore(sb.Name, "good", CheckpointDisk)
	if te.readDisk(sb.ID, "notes") != "old" || readOr(filepath.Join(ws, "code.txt")) != "new" {
		t.Error("a restore of the disk changed the workspace")
	}
	te.noLeftovers(sb.ID)
}

func TestCheckpointRestoreRequests(t *testing.T) {
	te := newSnapEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "ws", Parts: []CheckpointPart{CheckpointWorkspace}})
	te.checkpoint(CheckpointRequest{Sandbox: sb.Name, Name: "disk", Parts: []CheckpointPart{CheckpointDisk}})
	for _, tc := range []struct {
		req  RestoreRequest
		code string
		text string
	}{
		{RestoreRequest{Sandbox: sb.Name, Checkpoint: "none\x1b[2J"}, CodeNotFound, "no checkpoint"},
		{RestoreRequest{Sandbox: sb.Name}, CodeInvalid, "no checkpoint name"},
		{RestoreRequest{Sandbox: sb.Name, Checkpoint: "ws", Parts: []CheckpointPart{CheckpointDisk}}, CodeInvalid, "does not have the disk"},
		{RestoreRequest{Sandbox: sb.Name, Checkpoint: "disk", Parts: []CheckpointPart{CheckpointWorkspace}}, CodeInvalid, "does not have the workspace"},
		{RestoreRequest{Sandbox: sb.Name, Checkpoint: "disk", Parts: []CheckpointPart{"x"}}, CodeInvalid, "unknown checkpoint part"},
	} {
		_, err := te.m.RestoreCheckpoint(bg, tc.req)
		if e := wantCode(t, err, tc.code); !strings.Contains(e.Message, tc.text) || strings.Contains(e.Message, "\x1b") {
			t.Errorf("%+v: message %q", tc.req, e.Message)
		}
	}
	// The sandbox got another template after the checkpoint.
	te.mi.mu.Lock()
	te.mi.byID[sb.ID].sb.Template.Digest = "sha256:" + strings.Repeat("0", 64)
	te.mi.mu.Unlock()
	_, err := te.m.RestoreCheckpoint(bg, RestoreRequest{Sandbox: sb.Name, Checkpoint: "disk"})
	if e := wantCode(t, err, CodeConflict); !strings.Contains(e.Message, "template") {
		t.Errorf("message = %q", e.Message)
	}
	_, err = te.m.Fork(bg, ForkRequest{Sandbox: sb.Name, Checkpoint: "disk"})
	wantCode(t, err, CodeConflict)
	_, err = te.m.DiffCheckpoint(bg, CheckpointDiffRequest{Sandbox: sb.Name, From: "disk"})
	wantCode(t, err, CodeConflict)
}

// TestCheckpointRestoreFails checks the errors of a restore: each one leaves
// the sandbox as it was, and the next try works.
func TestCheckpointRestoreFails(t *testing.T) {
	te := newSnapEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	te.snapGuest(sb.ID)
	te.writeDisk(sb.ID, "notes", "old")
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	te.writeDisk(sb.ID, "notes", "new")
	te.mustOp(te.m.Start(bg, sb.Name))
	restore := func(code string) *Error {
		t.Helper()
		op, err := te.m.RestoreCheckpoint(bg, RestoreRequest{Sandbox: sb.Name, Checkpoint: cp.ID})
		return te.failedOp(op, err, code)
	}

	te.mi.diskFree = func(string) (int64, error) { return 5, nil }
	restore(CodeUnavailable)
	te.snapSpace()
	if te.get(sb.Name).State != StateRunning || te.readDisk(sb.ID, "notes") != "new" || len(te.checkpoints(sb.Name)) != 1 {
		t.Error("a restore with no disk space changed the sandbox")
	}
	te.noLeftovers(sb.ID)

	// The disk moves half: the sandbox has no usable disk, and the next
	// start completes the restore.
	te.snap.set(func() { te.snap.placeErrs = 2 })
	if e := restore(CodeInternal); strings.Contains(e.Message, "\x1b") || !strings.Contains(e.Hint, "sandpit start") {
		t.Errorf("error = %q, hint = %q", e.Message, e.Hint)
	}
	if got := te.get(sb.Name); got.State != StateError || got.Error == "" {
		t.Errorf("sandbox = %+v", got)
	}
	// Nothing reads the disk in this state, and no removal takes the
	// checkpoint away.
	if _, err := te.m.DiffCheckpoint(bg, CheckpointDiffRequest{Sandbox: sb.Name, From: cp.ID}); err == nil {
		t.Error("a comparison reads a half disk")
	}
	_, err := te.m.RemoveCheckpoint(bg, sb.Name, cp.ID)
	wantCode(t, err, CodeConflict)
	te.failedOp(orErr(te.m.Start(bg, sb.Name))(t), nil, CodeInternal)
	te.mustOp(te.m.Start(bg, sb.Name))
	if te.readDisk(sb.ID, "notes") != "old" {
		t.Error("the start did not complete the restore")
	}
	l := te.checkpoints(sb.Name)
	if len(l) != 2 || l[1].Reason != CheckpointRestore || l[1].Disk == nil {
		t.Fatalf("checkpoints = %+v", l)
	}
	te.noLeftovers(sb.ID)
	te.restore(sb.Name, l[1].ID, CheckpointDisk)
	if te.readDisk(sb.ID, "notes") != "new" {
		t.Error("the safety checkpoint does not have the disk of before")
	}
}

// orErr returns an operation that started, for failedOp.
func orErr(op *Operation, err error) func(t *testing.T) *Operation {
	return func(t *testing.T) *Operation {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
}

// crashAt runs f, and then gives a new manager the files that the sandboxes,
// their checkpoints and the folders more had at the step step: the state
// after a stop of the daemon at that step.
func (te *testEnv) crashAt(step string, more []string, f func()) {
	te.t.Helper()
	dirs := append([]string{te.paths.SandboxesDir(), te.paths.CheckpointsDir()}, more...)
	saved := te.t.TempDir()
	name := func(i int) string { return filepath.Join(saved, string(rune('a'+i))) }
	var once sync.Once
	reached := false
	te.mi.cpHook = func(s string) {
		if s != step {
			return
		}
		once.Do(func() {
			reached = true
			for i, d := range dirs {
				if _, err := os.Lstat(d); err == nil {
					copyAll(te.t, d, name(i))
				}
			}
		})
	}
	f()
	if err := te.m.Close(); err != nil {
		te.t.Fatal(err)
	}
	if !reached {
		te.t.Fatalf("no step %s", step)
	}
	for i, d := range dirs {
		if err := os.RemoveAll(d); err != nil {
			te.t.Fatal(err)
		}
		if _, err := os.Lstat(name(i)); err == nil {
			copyAll(te.t, name(i), d)
		}
	}
	te.open(te.options())
	te.snapSpace()
}

// copyAll copies a folder with its times to the new folder dst.
func copyAll(t *testing.T, src, dst string) {
	if out, err := exec.Command("cp", "-Rp", src, dst).CombinedOutput(); err != nil {
		t.Errorf("cp: %v: %s", err, out)
	}
}

func TestCheckpointCreateCrash(t *testing.T) {
	for _, step := range []string{"checkpoint-workspace", "checkpoint-disk", "checkpoint-record"} {
		t.Run(step, func(t *testing.T) {
			te := newSnapEnv(t)
			ws := workspaceDir(t, "proj")
			writeText(t, filepath.Join(ws, "code.txt"), "one")
			sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
			te.writeDisk(sb.ID, "notes", "one")
			first := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
			te.crashAt(step, []string{ws}, func() { te.checkpoint(CheckpointRequest{Sandbox: sb.Name}) })
			if l := te.checkpoints(sb.Name); len(l) != 1 || l[0].ID != first.ID {
				t.Errorf("checkpoints = %+v", l)
			}
			te.noLeftovers(sb.ID)
			if te.readDisk(sb.ID, "notes") != "one" || te.get(sb.Name).State != StateStopped {
				t.Error("the sandbox changed")
			}
			te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
		})
	}
}

func TestCheckpointRestoreCrash(t *testing.T) {
	for _, tc := range []struct {
		step string
		done bool // the next daemon completes the restore of the disk
	}{
		{"restore-staged", false},
		{"restore-before", false},
		{"restore-journal", true},
		{"restore-placed", true},
		{"restore-state", true},
		{"restore-safety", true},
		{"restore-workspace", true},
	} {
		for _, both := range []bool{true, false} {
			name := tc.step + "/disk"
			if both {
				name = tc.step + "/both"
			} else if tc.step == "restore-workspace" {
				continue
			}
			t.Run(name, func(t *testing.T) {
				te := newSnapEnv(t)
				ws := workspaceDir(t, "proj")
				code := filepath.Join(ws, "code.txt")
				writeText(t, code, "old")
				sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
				te.writeDisk(sb.ID, "notes", "old")
				cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
				te.writeDisk(sb.ID, "notes", "new")
				writeText(t, code, "new")
				parts := []CheckpointPart{CheckpointDisk}
				if both {
					parts = append(parts, CheckpointWorkspace)
				}
				te.crashAt(tc.step, []string{ws}, func() { te.restore(sb.Name, cp.ID, parts...) })
				te.noLeftovers(sb.ID)
				got, l := te.get(sb.Name), te.checkpoints(sb.Name)
				if !tc.done {
					if te.readDisk(sb.ID, "notes") != "new" || readOr(code) != "new" || len(l) != 1 || got.Error != "" || got.State != StateStopped {
						t.Fatalf("the restore changed the sandbox before its journal: %+v, checkpoints %+v", got, l)
					}
					te.restore(sb.Name, cp.ID, parts...)
				} else {
					if te.readDisk(sb.ID, "notes") != "old" || len(l) != 2 || l[1].Reason != CheckpointRestore || l[1].Disk == nil {
						t.Fatalf("the daemon did not complete the restore: checkpoints %+v", l)
					}
					again := "sandpit checkpoint restore " + sb.Name + " " + cp.ID + " --only workspace"
					if hint := strings.Contains(got.Error, again) && strings.Contains(got.Error, l[1].ID); hint != both {
						t.Errorf("the error of the sandbox = %q", got.Error)
					}
					if both {
						// A start clears the error, but not the commands.
						te.mustOp(te.m.Start(bg, sb.Name))
						if s := te.get(sb.Name); s.Error != "" || !slices.Contains(s.Warnings, got.Error) {
							t.Errorf("after a start: error %q, warnings %q", s.Error, s.Warnings)
						}
						te.stopped(sb.Name)
						te.restore(sb.Name, cp.ID, CheckpointWorkspace)
						if s := te.get(sb.Name); s.Error != "" || slices.ContainsFunc(s.Warnings, isRestoreNote) {
							t.Errorf("after the restore: error %q, warnings %q", s.Error, s.Warnings)
						}
					}
				}
				want := "new"
				if both {
					want = "old"
				}
				if te.readDisk(sb.ID, "notes") != "old" || readOr(code) != want {
					t.Errorf("disk %q, workspace %q", te.readDisk(sb.ID, "notes"), readOr(code))
				}
				te.mustOp(te.m.Start(bg, sb.Name))
				// The state of before is still there.
				l = te.checkpoints(sb.Name)
				i := slices.IndexFunc(l, func(c *Checkpoint) bool { return c.Reason == CheckpointRestore })
				te.stopped(sb.Name)
				te.restore(sb.Name, l[i].ID)
				if te.readDisk(sb.ID, "notes") != "new" || readOr(code) != "new" {
					t.Errorf("the safety checkpoint gives disk %q, workspace %q", te.readDisk(sb.ID, "notes"), readOr(code))
				}
			})
		}
	}
}

// TestCheckpointRestoreStale restores a checkpoint while the daemon still
// removes the files of a restore that the last daemon did not finish.
func TestCheckpointRestoreStale(t *testing.T) {
	te := newSnapEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	te.writeDisk(sb.ID, "notes", "old")
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	te.writeDisk(sb.ID, "notes", "new")
	dir := te.paths.SandboxCheckpointsDir(sb.ID)
	for _, n := range []string{checkpointNewPref + "cp-00000000", restoreDir} {
		writeText(t, filepath.Join(dir, n, checkpointDiskDir, fakeDisk, "notes"), "stale")
	}
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	te.snap.set(func() {
		te.snap.removeHook = func(string) {
			first := false
			once.Do(func() { first = true })
			if first {
				close(held)
				<-release
			}
		}
	})
	te.reopen()
	te.snapSpace()
	<-held
	// The disk of the restore is ready when the cleaner goes on.
	te.mi.cpHook = func(s string) {
		if s == "restore-staged" {
			close(release)
			stale := func(n string) bool { return strings.HasPrefix(n, checkpointDelPref) }
			for i := 0; slices.ContainsFunc(te.checkpointDir(sb.ID), stale); i++ {
				if i == 500 {
					t.Error("the stale folders stay")
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
	}
	te.restore(sb.Name, cp.ID, CheckpointDisk)
	if got := te.readDisk(sb.ID, "notes"); got != "old" {
		t.Errorf("the disk after the restore = %q", got)
	}
	te.noLeftovers(sb.ID)
}

// TestCheckpointRestoreNoCopy checks that a restore whose copy of the disk
// goes away fails, and that the sandbox does not change.
func TestCheckpointRestoreNoCopy(t *testing.T) {
	for name, gone := range map[string]string{"folder": checkpointDiskDir, "parts": filepath.Join(checkpointDiskDir, fakeDisk)} {
		t.Run(name, func(t *testing.T) {
			te := newSnapEnv(t)
			sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
			te.writeDisk(sb.ID, "notes", "old")
			cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
			te.writeDisk(sb.ID, "notes", "new")
			te.mi.cpHook = func(s string) {
				if s == "restore-staged" {
					if err := os.RemoveAll(filepath.Join(te.paths.SandboxCheckpointsDir(sb.ID), restoreDir, gone)); err != nil {
						t.Error(err)
					}
				}
			}
			op, err := te.m.RestoreCheckpoint(bg, RestoreRequest{Sandbox: sb.Name, Checkpoint: cp.ID})
			te.failedOp(op, err, CodeInternal)
			te.mi.cpHook = nil
			if te.readDisk(sb.ID, "notes") != "new" || len(te.checkpoints(sb.Name)) != 1 || te.get(sb.Name).State != StateStopped {
				t.Error("the restore changed the sandbox")
			}
			te.noLeftovers(sb.ID)
			te.restore(sb.Name, cp.ID, CheckpointDisk)
			if te.readDisk(sb.ID, "notes") != "old" {
				t.Error("the next restore did not work")
			}
		})
	}
}

func TestCheckpointRestoreCancel(t *testing.T) {
	te := newSnapEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "proj")})
	te.writeDisk(sb.ID, "notes", "old")
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	te.writeDisk(sb.ID, "notes", "new")
	// A cancel after the journal has no effect: the restore runs to its end.
	for step, want := range map[string]string{"restore-staged": "new", "restore-journal": "old"} {
		started, release := make(chan struct{}), make(chan struct{})
		te.mi.cpHook = func(s string) {
			if s == step {
				close(started)
				<-release
			}
		}
		op, err := te.m.RestoreCheckpoint(bg, RestoreRequest{Sandbox: sb.Name, Checkpoint: cp.ID})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		if _, err := te.m.CancelOperation(op.ID); err != nil {
			t.Fatal(err)
		}
		close(release)
		o := te.wait(op)
		if (o.State == OpSucceeded) != (want == "old") || te.readDisk(sb.ID, "notes") != want {
			t.Errorf("%s: operation %s, disk %q", step, o.State, te.readDisk(sb.ID, "notes"))
		}
		te.noLeftovers(sb.ID)
		te.writeDisk(sb.ID, "notes", "new")
	}

	// An error after the journal is not the end of a cancel: the user must
	// know that the sandbox changed.
	te.snap.set(func() { te.snap.placeErrs = 1 })
	var id string
	started, release := make(chan struct{}), make(chan struct{})
	te.mi.cpHook = func(s string) {
		if s == "restore-journal" {
			close(started)
			<-release
			if _, err := te.m.CancelOperation(id); err != nil {
				t.Error(err)
			}
		}
	}
	op, err := te.m.RestoreCheckpoint(bg, RestoreRequest{Sandbox: sb.Name, Checkpoint: cp.ID})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	id = op.ID
	close(release)
	if e := te.failedOp(op, nil, CodeInternal); !strings.Contains(e.Hint, "sandpit start") {
		t.Errorf("error = %q, hint = %q", e.Message, e.Hint)
	}
}

func TestCheckpointClone(t *testing.T) {
	allowTempClones(t)
	te := newSnapEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: gitRepo(t, "proj"), Mode: ModeClone})
	ready := func(v bool) {
		te.mi.mu.Lock()
		defer te.mi.mu.Unlock()
		te.mi.byID[sb.ID].sb.Clone.Ready = v
	}
	fresh := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	if fresh.Workspace != nil {
		t.Errorf("the checkpoint of a clone has a workspace: %+v", fresh)
	}
	ready(true)
	cloned := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	// The next start must clone again after a restore of a disk with no
	// clone.
	te.restore(sb.Name, fresh.ID)
	if te.get(sb.Name).Clone.Ready {
		t.Error("the clone is ready after the restore of a disk with no clone")
	}
	te.restore(sb.Name, cloned.ID)
	if !te.get(sb.Name).Clone.Ready {
		t.Error("the clone is not ready after the restore of a disk with a clone")
	}
	te.reopen()
	if !te.get(sb.Name).Clone.Ready {
		t.Error("the state file does not have the clone")
	}
}

func TestCheckpointReview(t *testing.T) {
	te := newSnapEnv(t)
	sb, ws, u := reviewBox(te, "proj", guestproto.FeaturePortForward, guestproto.FeatureDiskFreeze, guestproto.FeatureReview)
	u.file("a.txt", "hello\nworld\n")
	u.file("c.txt", "new\n")
	before := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	if before.Workspace == nil || before.Disk == nil {
		t.Fatalf("checkpoint = %+v", before)
	}

	// The daemon makes a checkpoint of the workspace before an apply.
	res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"a.txt"}})
	if err != nil || res.Applied != 1 {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	l := te.checkpoints(sb.Name)
	if len(l) != 2 || l[1].ID != res.Checkpoint || l[1].Reason != CheckpointApply || l[1].Disk != nil || l[1].Workspace == nil {
		t.Fatalf("checkpoints = %+v", l)
	}
	// Not before a dry run and a discard, and not for an apply that changes
	// nothing.
	for _, req := range []review.ApplyRequest{
		{Paths: []string{"c.txt"}, DryRun: true}, {Paths: []string{"c.txt"}, Discard: true}, {Paths: []string{"a.txt"}},
	} {
		res, err := te.m.Apply(bg, sb.Name, req)
		if req.Paths[0] == "c.txt" && (err != nil || res.Checkpoint != "") {
			t.Errorf("%+v: result %+v, %v", req, res, err)
		} else if req.Paths[0] == "a.txt" && err == nil {
			t.Errorf("an apply of no change = %+v", res)
		}
		if n := len(te.checkpoints(sb.Name)); n != 2 {
			t.Errorf("%+v: %d checkpoints", req, n)
		}
	}

	// The restore undoes the apply on the host, and the change waits again.
	pending := func() []string {
		t.Helper()
		d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return changePaths(d)
	}
	if p := pending(); len(p) != 0 {
		t.Fatalf("changes after the apply = %v", p)
	}
	te.restore(sb.Name, l[1].ID)
	if s := readText(t, filepath.Join(ws, "a.txt")); s != "hello\n" {
		t.Errorf("a.txt = %q", s)
	}
	if p := pending(); !slices.Equal(p, []string{"a.txt"}) {
		t.Errorf("changes after the undo = %v", p)
	}
	d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil || findChange(d, "a.txt").Conflict != "" {
		t.Errorf("the change is in conflict: %+v, %v", d, err)
	}

	// A restore of a checkpoint with the two parts restores only the disk,
	// and the records of that time come back.
	writeText(t, filepath.Join(ws, "mine.txt"), "mine")
	te.restore(sb.Name, before.ID)
	if readOr(filepath.Join(ws, "mine.txt")) != "mine" {
		t.Error("the restore changed the workspace of the user")
	}
	if st := te.reviewRecords(sb.ID); len(st.Discarded) != 0 || len(st.Applied) != 0 {
		t.Errorf("records = %+v", st)
	}

	te.setSettings(func(s *config.Settings) { off := false; s.Checkpoints.BeforeApply = &off })
	n := len(te.checkpoints(sb.Name))
	res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"a.txt"}})
	if err != nil || res.Applied != 1 || res.Checkpoint != "" || len(te.checkpoints(sb.Name)) != n {
		t.Errorf("an apply with the setting off = %+v, %v", res, err)
	}
}

// TestCheckpointReviewBase checks that a checkpoint, a restore and a fork have
// the host versions that the sandbox started from.
func TestCheckpointReviewBase(t *testing.T) {
	te := newSnapEnv(t)
	sb, ws, u := reviewBox(te, "proj", append(slices.Clone(reviewFeatures), guestproto.FeatureDiskFreeze)...)
	u.file("a.txt", "agent\n")
	te.waitBase(sb.ID, "a.txt")
	check := func(what, dir string) {
		t.Helper()
		st, err := readReviewState(dir)
		if err != nil || st.Base["a.txt"].Digest != "sha256:"+hexSum("hello\n") {
			t.Errorf("%s: review state %+v, %v", what, st, err)
		}
		if got := readOr(filepath.Join(dir, reviewBaseDir, hexSum("hello\n"))); got != "hello\n" {
			t.Errorf("%s: the saved host file = %q", what, got)
		}
	}
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	check("checkpoint", filepath.Join(te.paths.SandboxCheckpointsDir(sb.ID), cp.ID))
	if _, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := readOr(filepath.Join(te.paths.SandboxDataDir(sb.ID), reviewBaseDir, hexSum("hello\n"))); got != "" {
		t.Fatal("the apply kept the old host version")
	}

	f := te.fork(ForkRequest{Sandbox: sb.Name, Checkpoint: cp.ID, Workspace: filepath.Join(realTempDir(t), "copy")})
	check("fork", te.paths.SandboxDataDir(f.ID))
	if got := readOr(filepath.Join(f.Workspace, "a.txt")); got != "hello\n" {
		t.Errorf("the file of the fork = %q", got)
	}

	te.restore(sb.Name, cp.ID)
	check("restore", te.paths.SandboxDataDir(sb.ID))
	// The sandbox did not see this version.
	writeText(t, filepath.Join(ws, "a.txt"), "user\n")
	d, err := te.m.Diff(bg, sb.Name, DiffOptions{})
	if err != nil || findChange(d, "a.txt").Conflict == "" {
		t.Errorf("the change after the restore = %+v, %v; want a conflict", d, err)
	}
}

// TestCheckpointUndoIgnored applies changes to files that Git ignores. The
// checkpoint before the apply has them, so a restore undoes all changes.
func TestCheckpointUndoIgnored(t *testing.T) {
	te := newSnapEnv(t)
	sb, ws, u := reviewBox(te, "proj", guestproto.FeaturePortForward, guestproto.FeatureDiskFreeze, guestproto.FeatureReview)
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(ws, name)
		writeText(t, p, text)
		past := time.Now().Add(-time.Hour)
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", ".env\n.cache/\n*.img\n")
	write(".env", "DB_PASSWORD=original")
	write(".cache/keep", "keep")
	u.file("a.txt", "hello\nworld\n")
	u.file(".env", "DB_PASSWORD=agent")
	u.file(".cache/new", "new")
	u.file("fresh.txt", "fresh")

	res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Overwrite: true, Ignored: true})
	if err != nil || res.Applied != 4 || res.Checkpoint == "" || res.CheckpointWarning != "" {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	if got := readOr(filepath.Join(ws, ".env")); got != "DB_PASSWORD=agent" {
		t.Fatalf(".env = %q", got)
	}
	// A comparison with the state of now shows the ignored files too.
	d, err := te.m.DiffCheckpoint(bg, CheckpointDiffRequest{Sandbox: sb.Name, From: res.Checkpoint, Parts: []CheckpointPart{CheckpointWorkspace}})
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, c := range d.Workspace.Changes {
		paths = append(paths, c.Path)
	}
	if want := []string{".cache/new", ".env", "a.txt", "fresh.txt"}; !slices.Equal(paths, want) {
		t.Errorf("the comparison has %q, want %q", paths, want)
	}

	undo := te.restore(sb.Name, res.Checkpoint)
	if len(undo.Sandbox.Warnings) != 0 {
		t.Errorf("warnings = %q", undo.Sandbox.Warnings)
	}
	for name, want := range map[string]string{"a.txt": "hello\n", ".env": "DB_PASSWORD=original", ".cache/new": "", ".cache/keep": "keep", "fresh.txt": ""} {
		if got := readOr(filepath.Join(ws, name)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	diff, err := te.m.Diff(bg, sb.Name, DiffOptions{Ignored: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := changePaths(diff); !slices.Equal(got, []string{".cache/new", ".env", "a.txt", "fresh.txt"}) {
		t.Errorf("changes after the undo = %q", got)
	}
	// The restore of the state before the undo brings the apply back.
	te.restore(sb.Name, undo.Checkpoint.ID)
	if a, b := readOr(filepath.Join(ws, ".env")), readOr(filepath.Join(ws, ".cache/new")); a != "DB_PASSWORD=agent" || b != "new" {
		t.Errorf("after the way back: .env %q, .cache/new %q", a, b)
	}
}

// TestCheckpointUndoAfterStart undoes an apply after a new start, which
// removed the applied changes from the sandbox. The restore tells that only
// its checkpoint has them, and the command of the warning brings them back.
func TestCheckpointUndoAfterStart(t *testing.T) {
	te := newSnapEnv(t)
	sb, ws, u := reviewBox(te, "proj", guestproto.FeaturePortForward, guestproto.FeatureDiskFreeze, guestproto.FeatureReview)
	u.file("a.txt", "agent\n")
	u.file("d/new.txt", "new\n")
	res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{})
	if err != nil || res.Checkpoint == "" {
		t.Fatalf("apply = %+v, %v", res, err)
	}
	te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
	u.prune(te.mi.reviewPrune(sb))
	te.mustOp(te.m.Start(bg, sb.Name))
	for _, step := range []string{"before a scan", "after a scan"} {
		if step == "after a scan" {
			if d, err := te.m.Diff(bg, sb.Name, DiffOptions{}); err != nil || len(d.Changes) != 0 {
				t.Fatalf("%s: diff %+v, %v", step, d, err)
			}
			eventually(t, "a scan", func() bool {
				st := te.reviewRecords(sb.ID)
				return st.Boot.IsZero() && len(st.Applied) == 0
			})
		}
		op := te.restore(sb.Name, res.Checkpoint)
		if got := readOr(filepath.Join(ws, "a.txt")); got != "hello\n" {
			t.Fatalf("%s: a.txt = %q", step, got)
		}
		w := strings.Join(op.Sandbox.Warnings, "\n")
		if !strings.Contains(w, "does not have the changes of 2 files that this restore undid") ||
			!strings.HasSuffix(w, "To get them back, run: sandpit checkpoint restore "+sb.Name+" "+op.Checkpoint.ID) {
			t.Errorf("%s: warnings = %q", step, op.Sandbox.Warnings)
		}
		te.restore(sb.Name, op.Checkpoint.ID)
		if a, b := readOr(filepath.Join(ws, "a.txt")), readOr(filepath.Join(ws, "d/new.txt")); a != "agent\n" || b != "new\n" {
			t.Errorf("%s: after the way back: %q, %q", step, a, b)
		}
	}
}

// TestCheckpointUndoLost checks which files count as changes that the sandbox
// does not have after the undo of an apply.
func TestCheckpointUndoLost(t *testing.T) {
	folder := func(u *fakeUpper, p string) {
		u.put(guestproto.ReviewEntry{Path: p, Type: guestproto.ReviewDirectory, Mode: 0o755, Opaque: true}, nil)
	}
	for _, tc := range []struct {
		name  string
		agent func(u *fakeUpper)
		paths []string
		// start tells to start the sandbox again after the apply, and after
		// changes the host or the sandbox after that.
		start bool
		after func(ws string, u *fakeUpper)
		want  string
	}{
		{"removed and replaced folders", func(u *fakeUpper) { u.whiteout("gone"); folder(u, "kept"); u.file("kept/new", "new\n") }, nil, false, nil, ""},
		{"a host file after the apply", func(u *fakeUpper) { u.file("a.txt", "agent\n") }, nil, false,
			func(ws string, _ *fakeUpper) { writeText(t, filepath.Join(ws, "user.txt"), "user\n") }, "the changes of 1 file "},
		{"a new change of the same file", func(u *fakeUpper) { u.file("a.txt", "agent\n"); u.file("b.txt", "agent\n") }, nil, true,
			func(_ string, u *fakeUpper) { u.file("a.txt", "agent\nmore\n") }, "the changes of 1 file "},
		{"a part of a new folder", func(u *fakeUpper) { u.file("d/x", "x\n"); u.file("d/y", "y\n") }, []string{"d/x"}, true, nil, "the changes of 1 file "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			te := newSnapEnv(t)
			sb, ws, u := reviewBox(te, "proj", guestproto.FeaturePortForward, guestproto.FeatureDiskFreeze, guestproto.FeatureReview)
			for _, p := range []string{"gone/a", "kept/old"} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(ws, p)), 0o755); err != nil {
					t.Fatal(err)
				}
				writeText(t, filepath.Join(ws, p), "old\n")
			}
			tc.agent(u)
			// The host files are newer than the sandbox.
			res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: tc.paths, Overwrite: true})
			if err != nil || res.Checkpoint == "" || res.Conflicts != 0 {
				t.Fatalf("apply = %+v, %v", res, err)
			}
			if tc.start {
				te.mustOp(te.m.Stop(bg, sb.Name, time.Second))
				u.prune(te.mi.reviewPrune(sb))
				te.mustOp(te.m.Start(bg, sb.Name))
			}
			if tc.after != nil {
				tc.after(ws, u)
			}
			if _, err := te.m.Diff(bg, sb.Name, DiffOptions{}); err != nil {
				t.Fatal(err)
			}
			eventually(t, "a scan", func() bool { return te.reviewRecords(sb.ID).Boot.IsZero() })
			op := te.restore(sb.Name, res.Checkpoint)
			w := strings.Join(op.Sandbox.Warnings, "\n")
			if (tc.want == "") != (w == "") || !strings.Contains(w, tc.want) {
				t.Errorf("warnings = %q, want %q", w, tc.want)
			}
		})
	}
}

// TestCheckpointApplyWarning checks the warnings of an apply whose
// checkpoint is not complete or does not exist.
func TestCheckpointApplyWarning(t *testing.T) {
	te := newSnapEnv(t)
	sb, ws, u := reviewBox(te, "proj", guestproto.FeaturePortForward, guestproto.FeatureDiskFreeze, guestproto.FeatureReview)
	writeText(t, filepath.Join(ws, ".gitignore"), "*.img\n")
	large := filepath.Join(ws, "disk.img")
	writeText(t, large, "")
	if err := os.Truncate(large, gitsnap.DefaultMaxFileBytes+1); err != nil {
		t.Fatal(err)
	}
	u.file("disk.img", "agent")
	res, err := te.m.Apply(bg, sb.Name, review.ApplyRequest{Overwrite: true, Ignored: true})
	if err != nil || res.Applied != 1 || res.Checkpoint == "" || !strings.Contains(res.CheckpointWarning, "1 path: disk.img (a file that is too large)") {
		t.Fatalf("apply = %+v, %v", res, err)
	}

	// A file in the place of the store: the checkpoint fails.
	for _, c := range te.checkpoints(sb.Name) {
		if _, err := te.m.RemoveCheckpoint(bg, sb.Name, c.ID); err != nil {
			t.Fatal(err)
		}
	}
	dir := te.paths.SandboxCheckpointsDir(sb.ID)
	eventually(t, "an empty folder", func() bool { return len(te.checkpointDir(sb.ID)) == 0 })
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	writeText(t, dir, "a file")
	u.file("b.txt", "new")
	res, err = te.m.Apply(bg, sb.Name, review.ApplyRequest{Paths: []string{"b.txt"}})
	if err != nil || res.Applied != 1 || res.Checkpoint != "" || !strings.HasPrefix(res.CheckpointWarning, "There is no checkpoint of the workspace from before the apply: ") {
		t.Fatalf("apply = %+v, %v", res, err)
	}
}

// TestCheckpointRestoreUnignored restores a workspace after the agent
// removed the rules for ignored files.
func TestCheckpointRestoreUnignored(t *testing.T) {
	te := newSnapEnv(t)
	ws := gitRepo(t, "proj")
	files := map[string]string{".gitignore": ".env\ndata/\n", ".env": "secret", "data/big.db": "db"}
	for n, text := range files {
		writeText(t, filepath.Join(ws, n), text)
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws})
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	writeText(t, filepath.Join(ws, ".gitignore"), "")
	writeText(t, filepath.Join(ws, "new.txt"), "new")
	op := te.restore(sb.Name, cp.ID, CheckpointWorkspace)
	for n, text := range files {
		if got := readOr(filepath.Join(ws, n)); got != text {
			t.Errorf("%s = %q, want %q", n, got, text)
		}
	}
	if readOr(filepath.Join(ws, "new.txt")) != "" || len(op.Sandbox.Warnings) != 0 {
		t.Errorf("the new file stays, or there are warnings: %q", op.Sandbox.Warnings)
	}
	// The restore of the state before it does not delete them too.
	te.restore(sb.Name, op.Checkpoint.ID)
	if readOr(filepath.Join(ws, ".env")) != "secret" || readOr(filepath.Join(ws, "data/big.db")) != "db" || readOr(filepath.Join(ws, "new.txt")) != "new" {
		t.Error("the second restore changed the ignored files")
	}
}

func TestCheckpointShadows(t *testing.T) {
	te := newSnapEnv(t)
	ws := workspaceDir(t, "proj")
	writeText(t, filepath.Join(ws, "code.txt"), "one")
	writeText(t, filepath.Join(ws, "node_modules", "x.js"), "host")
	sb := te.create(CreateRequest{Agent: "claude", Workspace: ws, Shadows: []string{"node_modules"}})
	cp := te.checkpoint(CheckpointRequest{Sandbox: sb.Name})
	if cp.Workspace.Files != 1 {
		t.Errorf("the copy has %d files, want no file of a shadow folder", cp.Workspace.Files)
	}
	writeText(t, filepath.Join(ws, "node_modules", "x.js"), "changed")
	te.restore(sb.Name, cp.ID)
	if s := readText(t, filepath.Join(ws, "node_modules", "x.js")); s != "changed" {
		t.Errorf("the restore changed a shadow folder on the host: %q", s)
	}
}
