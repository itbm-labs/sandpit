package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/gitsnap"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// The restore of a checkpoint.
//
// A restore first makes everything that it needs, and only then changes the
// sandbox, so that an error or a stop of the daemon leaves a state that the
// user can use:
//
//  1. It copies the disk of the checkpoint to .restore/disk. The sandbox can
//     run on, and the checkpoint stays as it is.
//  2. It stops the sandbox, when the restore has a disk part.
//  3. It starts a safety checkpoint with the state of now: a copy of the
//     workspace, and an empty place for the disk.
//  4. It writes the journal (restore.json). Before this step, nothing of the
//     sandbox changed, and the user can cancel the restore.
//  5. It moves the disk of the sandbox to the safety checkpoint, and the copy
//     to its place (backend.Snapshotter.PlaceSnapshot). It sets the review
//     state, the clone and the kit phase of the checkpoint, and completes the
//     safety checkpoint.
//  6. It restores the workspace. It changes only the files that differ, and
//     no file that changed after step 3.
//  7. It removes the journal, and starts the sandbox again if it ran.
//
// Each move of step 5 is a rename, and the step has the same result when it
// runs again. So a daemon that finds a journal in step 5 at its start
// completes the step, and so do the next start and the next checkpoint
// operation of the sandbox. A stop in step 6 leaves files of the two states
// in the workspace. The user can have changed files since then, so the
// daemon does not go on: the error of the sandbox names the commands that
// complete the restore or go back.

const (
	restoreDir     = ".restore"
	journalName    = "restore.json"
	journalVersion = 1
	// maxJournal limits the size of a journal that the manager reads.
	maxJournal = 2 << 20

	// restoreStopped starts the error of a sandbox whose workspace can have
	// files of two states.
	restoreStopped = "The daemon stopped during the restore of the workspace."

	stageDisk      = "disk"
	stageWorkspace = "workspace"
)

// restoreJournal is the format of restore.json.
type restoreJournal struct {
	Version int `json:"version"`
	// Checkpoint is the ID of the checkpoint that the restore puts back.
	Checkpoint string `json:"checkpoint"`
	// Stage is stageDisk or stageWorkspace.
	Stage string `json:"stage"`
	// Workspace tells that the restore has a workspace part.
	Workspace bool `json:"workspace"`
	// Safety is the record of the safety checkpoint.
	Safety *checkpointFile `json:"safety"`
	// CloneReady and KitPhase are the values of the checkpoint.
	CloneReady bool   `json:"clone_ready,omitempty"`
	KitPhase   string `json:"kit_phase,omitempty"`
}

// readJournal reads the journal in the checkpoint folder dir of a sandbox.
// The error wraps fs.ErrNotExist when there is none.
func readJournal(dir string) (*restoreJournal, error) {
	data, err := readLimited(filepath.Join(dir, journalName), maxJournal)
	if err != nil {
		return nil, err
	}
	return parseJournal(data, filepath.Base(dir))
}

func parseJournal(data []byte, sandboxID string) (*restoreJournal, error) {
	var j restoreJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("bad restore journal: %w", err)
	}
	switch {
	case j.Version != journalVersion:
		return nil, fmt.Errorf("restore journal version %d is not supported", j.Version)
	case !validCheckpointID(j.Checkpoint):
		return nil, errors.New("the restore journal has a bad checkpoint")
	case j.Stage != stageDisk && j.Stage != stageWorkspace:
		return nil, errors.New("the restore journal has an unknown stage")
	case j.Safety == nil:
		return nil, errors.New("the restore journal has no safety checkpoint")
	}
	if err := j.Safety.check(sandboxID); err != nil {
		return nil, err
	}
	return &j, nil
}

func writeJournal(dir string, j *restoreJournal) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, journalName), append(data, '\n'))
}

func removeJournal(dir string) error {
	if err := os.Remove(filepath.Join(dir, journalName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	syncFolder(dir)
	return nil
}

// RestoreRequest is the request of RestoreCheckpoint.
type RestoreRequest struct {
	// Sandbox is the name or the ID of the sandbox.
	Sandbox string
	// Checkpoint is the ID or the name of the checkpoint, or
	// CheckpointLatest.
	Checkpoint string
	// Parts are the parts to restore. Empty means the parts that the
	// checkpoint has. But a checkpoint in review mode with a disk part then
	// restores only the disk: the workspace has the files of the user.
	Parts []CheckpointPart
}

// RestoreCheckpoint starts an operation of the kind OpCheckpointRestore,
// which puts the state of a checkpoint back. A restore of the disk stops a
// running sandbox and starts it again. The state of before goes to a new
// checkpoint with the reason CheckpointRestore, and Operation.Checkpoint is
// that checkpoint. The warnings of Operation.Sandbox name the files of the
// workspace that the restore did not change.
//
// The error codes before the operation starts: CodeInvalid for a part that
// the checkpoint does not have, CodeNotFound for an unknown sandbox or
// checkpoint, CodeConflict for a sandbox that is being created or removed,
// and for a disk of another template or backend, and CodeNotImplemented for
// a backend that cannot place a disk.
func (m *Manager) RestoreCheckpoint(ctx context.Context, req RestoreRequest) (*Operation, error) {
	return m.impl.restoreCheckpoint(ctx, req)
}

// restoreParts returns the parts that a restore of cp puts back.
func restoreParts(sb *Sandbox, cp *Checkpoint, parts []CheckpointPart) (disk, ws bool, xerr *Error) {
	if len(parts) == 0 {
		disk, ws = cp.Disk != nil, cp.Workspace != nil
		return disk, ws && !(disk && sb.Mode == ModeReview), nil
	}
	if disk, ws, _, xerr = checkpointParts(sb, parts); xerr != nil {
		return false, false, xerr
	}
	missing := ""
	switch {
	case disk && cp.Disk == nil:
		missing = "disk"
	case ws && cp.Workspace == nil:
		missing = "workspace"
	}
	if missing != "" {
		return false, false, errInvalid("See the parts with: sandpit checkpoint ls "+sb.Name, "checkpoint %s does not have the %s", checkpointLabel(cp), missing)
	}
	return disk, ws, nil
}

// checkpointLabel returns the name of a checkpoint for a message.
func checkpointLabel(cp *Checkpoint) string {
	if cp.Name != "" {
		return cp.Name
	}
	return cp.ID
}

// checkDiskFits refuses a copy of a disk that does not fit the backend and
// the template of a sandbox.
func checkDiskFits(sb *Sandbox, f *checkpointFile) *Error {
	const hint = "Make a new checkpoint. The old checkpoint still has its workspace part, if it has one."
	switch {
	case f.Backend != sb.Backend:
		return newError(CodeConflict, hint, "checkpoint %s has a disk of the %s backend, and sandbox %s uses the %s backend",
			checkpointLabel(f.Checkpoint), cleanText(f.Backend, 40), sb.Name, sb.Backend)
	case f.TemplateDigest != sb.Template.Digest:
		return newError(CodeConflict, hint, "checkpoint %s has a disk of another template, because sandbox %s got a new template after it",
			checkpointLabel(f.Checkpoint), sb.Name)
	}
	return nil
}

func (m *manager) restoreCheckpoint(_ context.Context, req RestoreRequest) (*Operation, error) {
	e, xerr := m.lookup(req.Sandbox)
	if xerr != nil {
		return nil, xerr
	}
	f, xerr := m.findCheckpoint(e, req.Checkpoint)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	disk, ws, xerr := restoreParts(sb, f.Checkpoint, req.Parts)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := m.checkRestore(sb, f, disk); xerr != nil {
		return nil, xerr
	}
	return m.runOp(OpCheckpointRestore, sb.ID, sb.Name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		if err := lockEntry(ctx, e); err != nil {
			return nil, nil, err
		}
		defer unlockEntry(e)
		if xerr := m.checkGone(e); xerr != nil {
			return nil, nil, xerr
		}
		r := &restore{m: m, e: e, opID: opID, id: f.Checkpoint.ID, disk: disk, ws: ws, progress: m.progress(opID, sb.Name)}
		err := r.run(ctx)
		if r.safety != nil {
			m.setOp(opID, sb.Name, func(o *Operation) { o.Checkpoint = r.safety })
		}
		out, _ := m.snapshot(e)
		out.PortStatus = m.portStatus(e)
		out.Warnings = append(out.Warnings, r.warnings...)
		if err != nil && r.changing {
			err = &pastCancelError{err}
		}
		return out, nil, err
	})
}

// checkRestore refuses a restore that cannot work.
func (m *manager) checkRestore(sb *Sandbox, f *checkpointFile, disk bool) *Error {
	if xerr := checkCheckpointState(sb); xerr != nil {
		return xerr
	}
	if !disk {
		return nil
	}
	if xerr := checkDiskFits(sb, f); xerr != nil {
		return xerr
	}
	_, xerr := m.snapshotter(sb)
	return xerr
}

// restore is one restore of a checkpoint.
type restore struct {
	m        *manager
	e        *entry
	opID     string
	id       string // of the checkpoint
	disk, ws bool
	progress func(string)

	stopped bool
	// changing tells that the restore changes the sandbox (step 5). A
	// cancel has no effect any more.
	changing bool
	safety   *Checkpoint
	warnings []string
}

// run does the restore. The caller holds the operation lock.
func (r *restore) run(ctx context.Context) error {
	m, e := r.m, r.e
	err := r.locked(ctx)
	defer m.dropStartAgain(e)
	m.mu.Lock()
	removing := e.removeWanted
	m.mu.Unlock()
	if r.stopped && !removing {
		// As after a template save (runSave), the sandbox starts again
		// also after an error and during a stop of the daemon.
		r.progress("starting the sandbox again")
		sctx, cancel := context.WithTimeout(context.WithoutCancel(m.ctx), defaultStartTimeout)
		serr := m.doStart(sctx, e, r.opID)
		cancel()
		if serr != nil {
			msg := asError(serr, CodeInternal).Message
			r.warnings = append(r.warnings, "The sandbox did not start again after the restore: "+msg)
			m.log.Warn("sandbox did not start again after a restore", "sandbox", m.entryName(e), "err", msg)
		}
	}
	return err
}

// locked does the work of a restore under the checkpoint lock.
func (r *restore) locked(ctx context.Context) error {
	m, e := r.m, r.e
	ctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return newError(CodeConflict, "", "sandbox %s is being removed", m.entryName(e))
	}
	defer done()
	if err := lockCheckpoints(ctx, e); err != nil {
		return asError(err, CodeUnavailable)
	}
	defer unlockCheckpoints(e)
	if err := m.resumeRestore(ctx, e); err != nil {
		return err
	}
	f, xerr := m.findCheckpoint(e, r.id)
	if xerr != nil {
		return xerr
	}
	sb, _ := m.snapshot(e)
	if xerr := m.checkRestore(sb, f, r.disk); xerr != nil {
		return xerr
	}
	dir := m.paths.SandboxCheckpointsDir(sb.ID)
	journal := false
	defer func() {
		if !journal {
			m.removeCheckpointDir(context.WithoutCancel(m.ctx), sb.Backend, filepath.Join(dir, restoreDir))
		}
	}()
	if r.disk {
		if err := r.stage(ctx, sb, f, dir); err != nil {
			return err
		}
		m.step("restore-staged")
		if m.saveRunning(ctx, e, sb) {
			r.progress("stopping the sandbox")
			// The context of the daemon: a cancel during the stop does not
			// leave the sandbox half stopped. When the daemon stops before
			// the end of the restore, the next one starts the sandbox again.
			m.update(e, func(s *Sandbox) { s.StartAgain = true })
			m.checkAtStop(m.ctx, e, defaultStopTimeout, cloneStopTimeout, r.progress)
			if err := m.doStop(m.ctx, e, defaultStopTimeout); err != nil {
				return err
			}
			r.stopped = true
			sb, _ = m.snapshot(e)
		}
	}
	safety, stage, err := m.newCheckpoint(ctx, e, sb, "", CheckpointRestore)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !journal && !committed {
			m.dropCheckpoint(sb, safety.Checkpoint, stage)
		}
	}()
	var saved *workspaceSave
	var now *gitsnap.Snapshot
	if r.ws {
		if saved, now, err = m.saveWorkspace(ctx, sb, safety.Checkpoint.ID, workspaceOptions{with: r.id, progress: r.progress}); err != nil {
			return err
		}
		m.checkCopiedReview(ctx, sb, stage, saved.dir)
		safety.Checkpoint.Workspace, safety.Checkpoint.Warnings = saved.copy, saved.warnings
	}
	if err := ctx.Err(); err != nil {
		return asError(err, CodeUnavailable)
	}
	if r.disk {
		if xerr := checkStaged(sb, dir); xerr != nil {
			return xerr
		}
	}
	j := &restoreJournal{
		Version: journalVersion, Checkpoint: r.id, Stage: stageDisk, Workspace: r.ws, Safety: safety,
		CloneReady: f.CloneReady, KitPhase: f.KitPhase,
	}
	if !r.disk {
		if err := m.commitCheckpoint(e, safety, stage); err != nil {
			return err
		}
		committed = true
		r.safety = safety.Checkpoint.clone()
		j.Stage = stageWorkspace
	}
	m.step("restore-before")
	if err := writeJournal(dir, j); err != nil {
		return newError(CodeInternal, "", "cannot write the journal of the restore: %s", cleanText(err.Error(), maxErrText))
	}
	journal = true
	m.step("restore-journal")
	// From here on, a cancel has no effect: the restore runs to its end.
	r.changing = true
	ctx = context.WithoutCancel(ctx)
	if r.disk {
		r.progress("changing the disk of the sandbox")
		if err := m.placeRestore(ctx, e, sb, dir, j); err != nil {
			// The journal stays: the next start tries again.
			m.setState(e, StateError, asError(err, CodeInternal).Message)
			r.stopped = false
			return err
		}
		committed = true
		r.safety = j.Safety.Checkpoint.clone()
	}
	var werr error
	if r.ws {
		werr = r.workspace(ctx, sb, f, saved, now)
	}
	m.step("restore-workspace")
	if err := removeJournal(dir); err != nil {
		return newError(CodeInternal, "", "cannot remove the journal of the restore: %s", cleanText(err.Error(), maxErrText))
	}
	journal = false
	if werr == nil && r.ws {
		m.update(e, func(s *Sandbox) {
			if isRestoreNote(s.Error) {
				s.Error = ""
			}
			s.Warnings = slices.DeleteFunc(s.Warnings, isRestoreNote)
		})
	}
	m.log.Info("checkpoint restored", "sandbox", sb.Name, "checkpoint", r.id, "disk", r.disk, "workspace", r.ws, "safety", safety.Checkpoint.ID)
	m.pruneCheckpoints(e, sb)
	return werr
}

// stage copies the disk of the checkpoint f to the restore folder.
func (r *restore) stage(ctx context.Context, sb *Sandbox, f *checkpointFile, dir string) error {
	m := r.m
	snap, xerr := m.snapshotter(sb)
	if xerr != nil {
		return xerr
	}
	stage := filepath.Join(dir, restoreDir)
	m.removeCheckpointDir(ctx, sb.Backend, stage)
	if err := os.Mkdir(stage, 0o700); err != nil {
		return newError(CodeInternal, "", "cannot make the folder of the restore: %s", cleanText(err.Error(), maxErrText))
	}
	if xerr := m.checkpointSpace(sb, stage, func() int64 { return f.Checkpoint.Disk.Bytes }); xerr != nil {
		return xerr
	}
	r.progress("copying the disk of the checkpoint")
	src := filepath.Join(dir, r.id)
	if _, err := snap.CopySnapshot(ctx, filepath.Join(src, checkpointDiskDir), filepath.Join(stage, checkpointDiskDir),
		backend.SnapshotOptions{Progress: copyProgress(r.progress, f.Checkpoint.Disk.Bytes)}); err != nil {
		return diskCopyError(ctx, sb.Name, err)
	}
	if sb.Mode != ModeReview {
		return nil
	}
	st := m.readCopiedReview(src, sb.Name)
	if err := writeReviewState(stage, st); err != nil {
		return newError(CodeInternal, "", "cannot write the review state of the checkpoint: %s", cleanText(err.Error(), maxErrText))
	}
	m.copyBase(src, stage, st)
	return nil
}

// checkStaged checks that the restore folder still has the copy of the disk.
// PlaceSnapshot reads an empty folder as the work of an earlier call, so a
// restore with no copy would change nothing and report no error.
func checkStaged(sb *Sandbox, dir string) *Error {
	ents, err := os.ReadDir(filepath.Join(dir, restoreDir, checkpointDiskDir))
	if err == nil && len(ents) > 0 {
		return nil
	}
	if err == nil {
		err = errors.New("the folder is empty")
	}
	return newError(CodeInternal, "Try the restore again. The sandbox did not change.",
		"the copy of the disk for the restore of sandbox %s went away: %s", sb.Name, cleanText(err.Error(), maxErrText))
}

// workspace restores the files of the workspace.
func (r *restore) workspace(ctx context.Context, sb *Sandbox, f *checkpointFile, saved *workspaceSave, now *gitsnap.Snapshot) error {
	m := r.m
	r.progress("restoring the workspace")
	if sb.Mode == ModeReview {
		// Until undoApplied, no scan may send the older files to a running
		// sandbox as new host versions (reviewsync.go).
		if err := lockReview(ctx, r.e); err != nil {
			return asError(err, CodeUnavailable)
		}
		defer unlockReview(r.e)
	}
	next := 1000
	res, err := saved.store.Restore(ctx, saved.dir, now, r.id, gitsnap.RestoreOptions{Progress: func(done, total int) {
		if done >= next {
			next = done + 1000
			r.progress(fmt.Sprintf("restoring the workspace: %d of %d files", done, total))
		}
	}})
	if n := len(res.Kept); n > 0 {
		r.warnings = append(r.warnings, "The restore did not change "+countPaths(n)+" of the workspace: "+pathList(res.Kept)+".")
	}
	if want := f.Checkpoint.Workspace; want.Head != "" && want.Head != saved.copy.Head {
		r.warnings = append(r.warnings, fmt.Sprintf("The checkpoint is from the commit %s, and the workspace is now on another commit. "+
			"The restore changed only files. It did not change your branches or the Git index.", want.Head[:min(len(want.Head), 12)]))
	}
	lost := 0
	if f.Checkpoint.Reason == CheckpointApply && sb.Mode == ModeReview {
		lost = lostChanges(m.reviewState(r.e), f.Checkpoint.CreatedAt, res.Changed)
	}
	m.undoApplied(ctx, r.e, sb, filepath.Join(m.paths.SandboxCheckpointsDir(sb.ID), r.id), res.Changed)
	if err != nil {
		back := "sandpit checkpoint restore " + sb.Name + " " + r.safety.ID + " --only workspace"
		return newError(CodeInternal, "Try again, or go back to the files of before with: "+back,
			"the restore of the workspace stopped after %s: %s", countFiles(res.Written+res.Deleted), cleanText(err.Error(), maxErrText))
	}
	if lost > 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("Sandbox %[1]s does not have the changes of %[2]s that this restore undid, so sandpit diff does not show them. "+
			"A start after the apply removed them from the sandbox, or the files changed on the host after the apply. Only checkpoint %[3]s has them now. "+
			"To get them back, run: sandpit checkpoint restore %[1]s %[3]s", sb.Name, countFiles(lost), r.safety.ID))
	}
	return nil
}

// lostChanges gives the number of the paths changed whose changes the sandbox
// does not have, so undoApplied cannot make them wait for an apply again. st
// is the review state before undoApplied, and since is the time of the
// checkpoint. The start of a sandbox removes the applied changes from its
// upper layer, and the next scan removes their records. The sandbox also does
// not have the files that the user changed on the host.
func lostChanges(st *review.State, since time.Time, changed []string) int {
	if st == nil || st.Boot.After(since) {
		// No scan used the list of the last start yet.
		return len(changed)
	}
	n := 0
	for _, p := range changed {
		// A base record tells that the upper layer has an entry at the path.
		if _, ok := st.Base[p]; !ok && st.Applied[p].Type == "" && !folderHides(st, p) {
			n++
		}
	}
	return n
}

// folderHides tells if the upper layer has the change of p in a folder above
// it: the sandbox removed or replaced a folder of the host. A folder that the
// sandbox made, or that has only changed entries, tells nothing about p.
func folderHides(st *review.State, p string) bool {
	for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
		if b := st.Base[d]; b.Hides && !b.Made && b.Digest != review.DigestAbsent {
			return true
		}
		if r := st.Applied[d]; r.Type != "" && r.Type != guestproto.ReviewDirectory {
			return true
		}
	}
	return false
}

func countFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return fmt.Sprintf("%d files", n)
}

// undoApplied makes the changes of review mode that an apply copied to the
// workspace wait for an apply again, after a restore of the workspace put
// older files back at the paths changed. The files that the sandbox hides are
// not in conflict because of their new time. dir is the folder of the
// checkpoint, whose review state has the base records of these files. The
// caller holds the review lock.
func (m *manager) undoApplied(ctx context.Context, e *entry, sb *Sandbox, dir string, changed []string) {
	mt, ok := reviewMount(sb)
	if !ok || len(changed) == 0 {
		return
	}
	root, err := os.OpenRoot(mt.Source)
	if err != nil {
		m.log.Warn("cannot read the workspace after a restore", "sandbox", sb.Name, "err", err)
		return
	}
	defer root.Close()
	was, err := readReviewState(dir)
	if err != nil {
		m.log.Info("cannot read the review state of a checkpoint; the undone changes start from the files of now", "sandbox", sb.Name, "err", err)
		was = nil
	}
	st, n, err := m.reviewState(e).Undo(ctx, root, changed, was)
	if err != nil {
		m.log.Warn("cannot find the changes that a restore of the workspace undid", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
		return
	}
	if n > 0 {
		m.copyBase(dir, m.paths.SandboxDataDir(sb.ID), st)
		m.updateReview(e, nil, st)
	}
}

// placeRestore does step 5 of a restore. A second call completes a call that
// a stop of the daemon interrupted. The caller holds the operation lock and
// the checkpoint lock, and the sandbox does not run.
func (m *manager) placeRestore(ctx context.Context, e *entry, sb *Sandbox, dir string, j *restoreJournal) error {
	snap, xerr := m.snapshotter(sb)
	if xerr != nil {
		return xerr
	}
	staged := filepath.Join(dir, restoreDir)
	id := j.Safety.Checkpoint.ID
	stage := filepath.Join(dir, checkpointNewPref+id)
	fail := func(err error) error {
		hint := "Try again with: sandpit start " + sb.Name
		if j.Workspace {
			hint += ". Then restore the workspace with: " + workspaceRestoreCommand(sb, j)
		}
		return newError(CodeInternal, hint, "cannot change the disk of sandbox %s to checkpoint %s: %s", sb.Name, j.Checkpoint, cleanText(err.Error(), maxErrText))
	}
	if _, err := os.Lstat(filepath.Join(dir, id)); errors.Is(err, fs.ErrNotExist) {
		old := filepath.Join(stage, checkpointDiskDir)
		if err := snap.PlaceSnapshot(ctx, sb.ID, filepath.Join(staged, checkpointDiskDir), old); err != nil {
			return fail(err)
		}
		m.step("restore-placed")
		if err := m.setRestored(ctx, e, sb, staged, j); err != nil {
			return fail(err)
		}
		m.step("restore-state")
		if _, err := os.Lstat(old); err == nil {
			j.Safety.Checkpoint.Disk = &DiskCopy{Shared: m.canClone(stage), Bytes: m.snapshotBytes(ctx, snap, old, 0)}
		}
		if err := m.commitCheckpoint(e, j.Safety, stage); err != nil {
			return err
		}
	} else if err != nil {
		return fail(err)
	}
	m.step("restore-safety")
	// The sandbox has the state of the checkpoint now.
	m.mu.Lock()
	e.usageAt = time.Time{}
	m.mu.Unlock()
	if j.Workspace {
		w := *j
		w.Stage = stageWorkspace
		if err := writeJournal(dir, &w); err != nil {
			return fail(err)
		}
	} else if err := removeJournal(dir); err != nil {
		return fail(err)
	}
	m.removeCheckpointDir(ctx, sb.Backend, staged)
	return nil
}

// workspaceRestoreCommand returns the command that completes the workspace
// part of a restore.
func workspaceRestoreCommand(sb *Sandbox, j *restoreJournal) string {
	return "sandpit checkpoint restore " + sb.Name + " " + j.Checkpoint + " --only workspace"
}

// setRestored gives the sandbox the state that belongs to the disk of the
// checkpoint: the review state, the clone and the kit phase.
func (m *manager) setRestored(ctx context.Context, e *entry, sb *Sandbox, staged string, j *restoreJournal) error {
	if sb.Mode == ModeReview {
		st, err := readReviewState(staged)
		if err != nil {
			return err
		}
		if err := lockReview(ctx, e); err != nil {
			return err
		}
		m.copyBase(staged, m.paths.SandboxDataDir(sb.ID), st)
		m.updateReview(e, nil, st)
		unlockReview(e)
	}
	m.mu.Lock()
	kit := e.kit != nil && e.kit.Phase != j.KitPhase
	clone := e.sb.Clone != nil
	if clone {
		// The numbers of the last check are for the clone of before.
		c := *e.sb.Clone
		c.Ready, c.Unchecked, c.Note = j.CloneReady, j.CloneReady, ""
		e.sb.Clone = &c
	}
	m.mu.Unlock()
	if clone {
		if err := m.save(e); err != nil {
			return err
		}
	}
	if kit {
		return m.setKitPhase(e, j.KitPhase)
	}
	return nil
}

// resumeRestore completes step 5 of a restore that a stop of the daemon or
// an error interrupted. It does not restore the workspace: the user can have
// changed it since then, and the error of the restore names the command for
// it. The caller holds the operation lock and the checkpoint lock.
func (m *manager) resumeRestore(ctx context.Context, e *entry) error {
	sb, _ := m.snapshot(e)
	dir := m.paths.SandboxCheckpointsDir(sb.ID)
	j, err := readJournal(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return newError(CodeConflict, "Look at the file "+filepath.Join(dir, journalName)+". A newer version of Sandpit can have made it.",
			"the restore of a checkpoint of sandbox %s did not finish: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	if j.Stage == stageDisk {
		m.log.Info("completing the restore of a checkpoint", "sandbox", sb.Name, "checkpoint", j.Checkpoint)
		if err := m.placeRestore(context.WithoutCancel(ctx), e, sb, dir, j); err != nil {
			return err
		}
	}
	if err := removeJournal(dir); err != nil {
		return newError(CodeInternal, "", "cannot remove the journal of the restore: %s", cleanText(err.Error(), maxErrText))
	}
	return nil
}

// isRestoreNote tells if s is a text of restoreNote.
func isRestoreNote(s string) bool { return strings.HasPrefix(s, restoreStopped) }

// restoreNote tells that the workspace can have files of two states, and
// names the commands that complete the restore or go back.
func restoreNote(sb *Sandbox, j *restoreJournal) string {
	return fmt.Sprintf("%s To complete the restore: %s. To go back: sandpit checkpoint restore %s %s",
		restoreStopped, workspaceRestoreCommand(sb, j), sb.Name, j.Safety.Checkpoint.ID)
}

// finishRestoreBefore runs resumeRestore before the start of a sandbox. The
// start clears the error of the sandbox, so the text of restoreNote becomes a
// warning. It stays until a restore of the workspace ends. The caller holds
// the operation lock.
func (m *manager) finishRestoreBefore(ctx context.Context, e *entry) error {
	sb, _ := m.snapshot(e)
	note := sb.Error
	if j, err := readJournal(m.paths.SandboxCheckpointsDir(sb.ID)); !errors.Is(err, fs.ErrNotExist) {
		if err := lockCheckpoints(ctx, e); err != nil {
			return asError(err, CodeUnavailable)
		}
		defer unlockCheckpoints(e)
		if err := m.resumeRestore(ctx, e); err != nil {
			return err
		}
		if err == nil && j.Workspace {
			note = restoreNote(sb, j)
		}
	}
	if isRestoreNote(note) {
		m.update(e, func(s *Sandbox) {
			s.Warnings = append(slices.DeleteFunc(s.Warnings, isRestoreNote), note)
		})
	}
	return nil
}

// recoverRestore completes a restore that the last daemon did not finish.
// It returns the text for Sandbox.Error when the restore of the workspace
// did not finish, or "". The caller is recover; no operation runs.
func (m *manager) recoverRestore(ctx context.Context, e *entry, running bool) string {
	sb, _ := m.snapshot(e)
	dir := m.paths.SandboxCheckpointsDir(sb.ID)
	j, err := readJournal(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err == nil {
		if running && j.Stage == stageDisk {
			// Not possible: the restore stops the sandbox first.
			return ""
		}
		if err = m.resumeRestore(ctx, e); err == nil && !j.Workspace {
			return ""
		}
	}
	if err != nil {
		m.log.Warn("cannot complete the restore of a checkpoint; the next start tries again", "sandbox", sb.Name, "err", asError(err, CodeInternal).Message)
		return "The restore of a checkpoint did not finish: " + asError(err, CodeInternal).Message
	}
	m.log.Warn("the last daemon stopped during the restore of a workspace", "sandbox", sb.Name, "checkpoint", j.Checkpoint, "safety", j.Safety.Checkpoint.ID)
	return restoreNote(sb, j)
}

// checkRestoring refuses a sandbox whose disk can have files of two states,
// because a restore did not finish. Only a start, a checkpoint operation or a
// remove can use such a sandbox. The caller holds the operation lock.
func (m *manager) checkRestoring(sb *Sandbox) *Error {
	j, err := readJournal(m.paths.SandboxCheckpointsDir(sb.ID))
	if errors.Is(err, fs.ErrNotExist) || err == nil && j.Stage != stageDisk {
		return nil
	}
	return newError(CodeConflict, "Start the sandbox first: sandpit start "+sb.Name, "the restore of a checkpoint of sandbox %s did not finish", sb.Name)
}

// checkpointAtStart makes the checkpoint of checkpoints.before_run before a
// start of a sandbox. It returns a warning when it cannot. The caller holds
// the operation lock.
func (m *manager) checkpointAtStart(ctx context.Context, e *entry, opID string) string {
	if IsWithoutAgent(ctx) {
		// The agent starts later, and checkpointAtAgent makes the checkpoint.
		return ""
	}
	sb, _ := m.snapshot(e)
	if !slices.Contains([]State{StateStopped, StateError}, sb.State) || !m.settings().Checkpoints.BeforeRun || m.saveRunning(ctx, e, sb) {
		return ""
	}
	return m.checkpointBeforeRun(ctx, e, m.progress(opID, sb.Name))
}

// checkpointAtAgent makes the checkpoint of checkpoints.before_run before
// the agent of a running sandbox starts again.
func (m *manager) checkpointAtAgent(ctx context.Context, e *entry) {
	if !m.settings().Checkpoints.BeforeRun {
		return
	}
	sb, _ := m.snapshot(e)
	if s := m.agentStatus(ctx, e, sb); s == nil || s.Running {
		return
	}
	if lockEntry(ctx, e) != nil {
		return
	}
	defer unlockEntry(e)
	m.checkpointBeforeRun(ctx, e, func(string) {})
}
