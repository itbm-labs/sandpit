package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/diskcopy"
	"github.com/itbm-labs/sandpit/internal/gitsnap"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// Checkpoints.
//
// A checkpoint is a copy of the state of a sandbox that a restore can put
// back and that a fork can start from. It has one or two parts:
//
//   - CheckpointDisk: what the sandbox wrote to its own disk. That is the
//     changes to the root file system, the changes of review mode, the
//     clone of clone mode, the Docker data and the shadow folders. It has no
//     memory state, no kit volume and no file of the host. The driver makes
//     the copy (backend.Snapshotter). The state is as after a power cut at
//     that moment: the guest agent stops the writes of a running sandbox and
//     writes its data to the disk for the last step of the copy
//     (guestproto.OpDiskFreeze).
//   - CheckpointWorkspace: the files of the host workspace of a sandbox in
//     direct or review mode, in a private Git repository of the daemon
//     (package gitsnap). It never touches the branches, the index or the
//     config of the user, and it leaves out the files that Git ignores.
//
// The files of the checkpoints of a sandbox are in
// paths.SandboxCheckpointsDir:
//
//	cp-<8 hex digits>/     one checkpoint
//	  checkpoint.json      its description, written last
//	  disk/                the copy of the disk (private to the driver)
//	  review-state.json    the review state of review mode
//	workspace.git/         the copies of the workspace
//	.new-<id>/             a checkpoint that is not complete
//	.del-<id>-<random>/    a checkpoint that goes away
//	.restore/              the files of a restore (checkpoint_restore.go)
//	restore.json           the journal of a restore
//
// The locks: a create, a restore and a fork hold the operation lock of the
// sandbox, so that no start, stop, apply or remove changes the disk. Then
// they take the checkpoint lock (entry.cpLock), which guards the folder and
// the Git repository. A removal and a comparison take only the checkpoint
// lock. The list of the checkpoints (entry.cps) is guarded by manager.mu.
//
// The daemon makes checkpoints itself before a run of the agent and before
// an apply (config.Checkpoints), and before each restore. It keeps the
// newest ones of them, and never removes a checkpoint of the user.

// CheckpointPart is a part of the state of a sandbox in a checkpoint.
type CheckpointPart string

// Parts of a checkpoint.
const (
	// CheckpointDisk is the disk of the sandbox.
	CheckpointDisk CheckpointPart = "disk"
	// CheckpointWorkspace is the workspace folder on the host.
	CheckpointWorkspace CheckpointPart = "workspace"
)

// CheckpointReason tells why a checkpoint exists.
type CheckpointReason string

// Reasons of a checkpoint. The daemon removes old checkpoints with a reason
// other than CheckpointManual.
const (
	// CheckpointManual is a checkpoint of the user.
	CheckpointManual CheckpointReason = "manual"
	// CheckpointRun is a checkpoint before a run of the agent.
	CheckpointRun CheckpointReason = "run"
	// CheckpointApply is a checkpoint before an apply in review mode.
	CheckpointApply CheckpointReason = "apply"
	// CheckpointRestore is the state that a restore replaced.
	CheckpointRestore CheckpointReason = "restore"
)

// CheckpointLatest is a checkpoint key that means the newest checkpoint of
// the sandbox. CheckpointCurrent is the state of the sandbox now, for
// DiffCheckpoint.
const (
	CheckpointLatest  = "latest"
	CheckpointCurrent = "current"
)

// Checkpoint is a copy of the state of a sandbox.
type Checkpoint struct {
	// ID is "cp-" and 8 hex digits.
	ID string `json:"id"`
	// Name is the name that the user gave, or "". It is unique in the
	// sandbox.
	Name string `json:"name,omitempty"`
	// SandboxID and Sandbox are the ID and the name of the sandbox.
	SandboxID string           `json:"sandbox_id"`
	Sandbox   string           `json:"sandbox"`
	CreatedAt time.Time        `json:"created_at"`
	Reason    CheckpointReason `json:"reason"`
	// Disk and Workspace describe the parts. A part that the checkpoint
	// does not have is nil.
	Disk      *DiskCopy      `json:"disk,omitempty"`
	Workspace *WorkspaceCopy `json:"workspace,omitempty"`
	// Warnings tell what the checkpoint does not have.
	Warnings []string `json:"warnings,omitempty"`
}

// DiskCopy describes the disk part of a checkpoint.
type DiskCopy struct {
	// Bytes is the size of the copy on the host disk.
	Bytes int64 `json:"bytes"`
	// Shared tells that the file system of the host shares the blocks of
	// the copy with the sandbox. Such a copy uses new disk space only for
	// what changes later.
	Shared bool `json:"shared,omitempty"`
	// PausedMS is the time in milliseconds for which the sandbox could not
	// write.
	PausedMS int64 `json:"paused_ms,omitempty"`
}

// WorkspaceCopy describes the workspace part of a checkpoint.
type WorkspaceCopy struct {
	// Path is the workspace folder on the host.
	Path string `json:"path"`
	// Files and Bytes are the number and the size of the files.
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
	// Head and Branch are the commit and the branch of the user at that
	// time, or "".
	Head   string `json:"head,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Skipped is the number of paths that the copy does not have because
	// it cannot hold them. The files that Git ignores do not count.
	Skipped int `json:"skipped,omitempty"`
}

// Auto tells if the daemon made the checkpoint itself.
func (c *Checkpoint) Auto() bool { return c.Reason != CheckpointManual }

func (c *Checkpoint) clone() *Checkpoint {
	if c == nil {
		return nil
	}
	out := *c
	if c.Disk != nil {
		d := *c.Disk
		out.Disk = &d
	}
	if c.Workspace != nil {
		w := *c.Workspace
		out.Workspace = &w
	}
	out.Warnings = slices.Clone(c.Warnings)
	return &out
}

const (
	checkpointFileName    = "checkpoint.json"
	checkpointFileVersion = 1
	// maxCheckpointFile limits the size of a checkpoint file that the
	// manager reads.
	maxCheckpointFile = 1 << 20

	checkpointDiskDir  = "disk"
	checkpointGitDir   = "workspace.git"
	checkpointNewPref  = ".new-"
	checkpointDelPref  = ".del-"
	checkpointIDPrefix = "cp-"

	// maxManualCheckpoints is the largest number of checkpoints of the
	// user in one sandbox.
	maxManualCheckpoints = 100
	// maxCheckpointSkipped is the number of the skipped paths that a
	// warning names.
	maxCheckpointSkipped = 5
	// checkpointLockWait is the time that a removal waits for another
	// checkpoint operation of the sandbox.
	checkpointLockWait = 10 * time.Second
	// pauseLimit is the longest time for which a running sandbox does not
	// write. The guest agent ends the pause then.
	pauseLimit = 5 * time.Minute
	// pauseStartWait and pauseEndWait limit the calls that start and end a
	// pause.
	pauseStartWait = 2 * time.Minute
	pauseEndWait   = 10 * time.Second
	// checkpointPacks is the number of packs in the Git repository of the
	// workspace copies at which the daemon makes one pack of them.
	checkpointPacks = 25
)

// checkpointFile is the format of checkpoint.json: the checkpoint, and the
// state of the sandbox that belongs to its disk. Nobody changes a
// checkpointFile of entry.cps.
type checkpointFile struct {
	Version    int         `json:"version"`
	Checkpoint *Checkpoint `json:"checkpoint"`
	// Backend and TemplateDigest are of the sandbox. A copy of a disk fits
	// only the same backend and the same template.
	Backend        string `json:"backend"`
	TemplateDigest string `json:"template_digest,omitempty"`
	// CloneReady is CloneState.Ready, and KitPhase is the kit phase.
	CloneReady bool   `json:"clone_ready,omitempty"`
	KitPhase   string `json:"kit_phase,omitempty"`
}

// CheckpointRequest is the request of CreateCheckpoint.
type CheckpointRequest struct {
	// Sandbox is the name or the ID of the sandbox.
	Sandbox string
	// Name is the name of the checkpoint, or "".
	Name string
	// Parts are the parts to copy. Empty means the disk, and also the
	// workspace of a sandbox in direct or review mode. A workspace that the
	// daemon cannot copy is then only a warning.
	Parts []CheckpointPart
}

// CreateCheckpoint starts an operation of the kind OpCheckpointCreate, which
// makes a checkpoint of a sandbox. A running sandbox runs on. For the last
// step of the copy of the disk, it cannot write for a short time. When the
// operation succeeds, Operation.Checkpoint is the new checkpoint.
//
// The error codes before the operation starts: CodeInvalid for a bad name
// or part, CodeNotFound for an unknown sandbox, CodeConflict for a name in
// use, for too many checkpoints and for a sandbox that is being created or
// removed, CodeNotImplemented for a backend that cannot copy a disk, and
// CodeUnavailable when the backend is not available. The operation fails
// with CodeUnavailable when the disk of the host has too little free space
// or when the guest agent cannot stop its writes.
func (m *Manager) CreateCheckpoint(ctx context.Context, req CheckpointRequest) (*Operation, error) {
	return m.impl.createCheckpoint(ctx, req)
}

// Checkpoints returns the checkpoints of a sandbox, the oldest first. key is
// an ID or a name.
func (m *Manager) Checkpoints(key string) ([]*Checkpoint, error) { return m.impl.checkpoints(key) }

// Checkpoint returns a checkpoint of a sandbox. cp is the ID or the name of
// the checkpoint, or CheckpointLatest.
func (m *Manager) Checkpoint(key, cp string) (*Checkpoint, error) {
	e, xerr := m.impl.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	f, xerr := m.impl.findCheckpoint(e, cp)
	if xerr != nil {
		return nil, xerr
	}
	return f.Checkpoint.clone(), nil
}

// RemoveCheckpoint removes a checkpoint of a sandbox, and returns it. The
// disk space gets free in the background. While another checkpoint operation
// of the sandbox runs, it waits for a short time, and then gives
// CodeConflict.
func (m *Manager) RemoveCheckpoint(ctx context.Context, key, cp string) (*Checkpoint, error) {
	return m.impl.removeCheckpoint(ctx, key, cp)
}

// checkCheckpointName checks the name of a new checkpoint.
func checkCheckpointName(name string) *Error {
	const hint = "Use 2 to 63 letters, digits, hyphens and periods, for example before-refactor."
	if name == "" {
		return nil
	}
	if validateName(name) != nil {
		return errInvalid(hint, "the checkpoint name %q is not valid", cleanText(name, 80))
	}
	switch l := strings.ToLower(name); {
	case l == CheckpointLatest, l == CheckpointCurrent, l == "none", strings.HasPrefix(l, checkpointIDPrefix):
		return errInvalid(hint, "the checkpoint name %q has a special meaning", name)
	}
	return nil
}

// validCheckpointID tells if s is the ID of a checkpoint.
func validCheckpointID(s string) bool {
	h, ok := strings.CutPrefix(s, checkpointIDPrefix)
	return ok && len(h) == 8 && strings.Trim(h, "0123456789abcdef") == ""
}

// checkpointParts returns which parts a request wants. explicit tells that
// the request names them.
func checkpointParts(sb *Sandbox, parts []CheckpointPart) (disk, ws, explicit bool, xerr *Error) {
	if len(parts) == 0 {
		return true, hostWorkspace(sb), false, nil
	}
	for _, p := range parts {
		switch p {
		case CheckpointDisk:
			disk = true
		case CheckpointWorkspace:
			ws = true
		default:
			return false, false, false, errInvalid("Use disk or workspace.", "unknown checkpoint part %q", cleanText(string(p), 40))
		}
	}
	if ws && !hostWorkspace(sb) {
		return false, false, false, errInvalid("The files of the sandbox are on its disk. Use only the disk part, which is the default.",
			"sandbox %s is in %s mode, so it has no workspace on the host", sb.Name, sb.Mode)
	}
	return disk, ws, true, nil
}

// hostWorkspace tells if a checkpoint can have a copy of the host workspace:
// the files that the agent works on are on the host, or go to the host.
func hostWorkspace(sb *Sandbox) bool {
	return (sb.Mode == ModeDirect || sb.Mode == ModeReview) && sb.Helper == nil && len(sb.Mounts) > 0
}

// checkCheckpointState refuses a sandbox that has no complete disk.
func checkCheckpointState(sb *Sandbox) *Error {
	switch {
	case sb.State == StateCreating || sb.Template.Digest == "":
		return newError(CodeConflict, "Wait for the create, then try again.", "sandbox %s is not created yet", sb.Name)
	case sb.State == StateRemoving:
		return newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	case sb.Repair != "":
		return checkRepair(sb)
	case sb.Builder != nil:
		return newError(CodeConflict, "", "sandbox %s keeps the build cache, so it has no checkpoints and no forks", sb.Name)
	case sb.Setup != nil:
		return newError(CodeConflict, "", "sandbox %s makes the image of your personal setup, so it has no checkpoints and no forks", sb.Name)
	case isRunningState(sb.State) && needsClone(sb):
		return newError(CodeConflict, "Wait for the first start, then try again.", "the clone of sandbox %s is not complete", sb.Name)
	}
	return nil
}

// snapshotter returns the driver of a sandbox as a backend.Snapshotter.
func (m *manager) snapshotter(sb *Sandbox) (backend.Snapshotter, *Error) {
	drv := m.drivers[sb.Backend]
	if drv == nil {
		return nil, newError(CodeUnavailable, "Run: sandpit doctor", "the backend %s of sandbox %s is not available", sb.Backend, sb.Name)
	}
	if s, ok := drv.(backend.Snapshotter); ok {
		return s, nil
	}
	hint := ""
	if hostWorkspace(sb) {
		hint = "Copy only the workspace: sandpit checkpoint create --only workspace " + sb.Name
	}
	return nil, newError(CodeNotImplemented, hint, "the %s backend cannot copy the disk of a sandbox", sb.Backend)
}

func (m *manager) createCheckpoint(_ context.Context, req CheckpointRequest) (*Operation, error) {
	e, xerr := m.lookup(req.Sandbox)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := checkCheckpointName(req.Name); xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	disk, ws, explicit, xerr := checkpointParts(sb, req.Parts)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := checkCheckpointState(sb); xerr != nil {
		return nil, xerr
	}
	if disk {
		if _, xerr := m.snapshotter(sb); xerr != nil {
			return nil, xerr
		}
	}
	if xerr := m.checkNewCheckpoint(e, sb.Name, req.Name); xerr != nil {
		return nil, xerr
	}
	return m.runOp(OpCheckpointCreate, sb.ID, sb.Name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		if err := lockEntry(ctx, e); err != nil {
			return nil, nil, err
		}
		defer unlockEntry(e)
		if xerr := m.checkGone(e); xerr != nil {
			return nil, nil, xerr
		}
		if xerr := m.checkNewCheckpoint(e, sb.Name, req.Name); xerr != nil {
			return nil, nil, xerr
		}
		cp, err := m.makeCheckpoint(ctx, e, checkpointPlan{
			name: req.Name, reason: CheckpointManual, disk: disk, workspace: ws, optional: !explicit,
			progress: m.progress(opID, sb.Name),
		})
		out, _ := m.snapshot(e)
		if err != nil {
			return out, nil, err
		}
		m.setOp(opID, sb.Name, func(o *Operation) { o.Checkpoint = cp })
		return out, nil, nil
	})
}

// checkNewCheckpoint refuses a name in use and a checkpoint above the limit.
func (m *manager) checkNewCheckpoint(e *entry, sandbox, name string) *Error {
	m.mu.Lock()
	defer m.mu.Unlock()
	manual := 0
	for _, f := range e.cps {
		if name != "" && f.Checkpoint.Name == name {
			return newError(CodeConflict, "Use another name, or remove it: sandpit checkpoint rm "+sandbox+" "+name,
				"sandbox %s has a checkpoint with the name %s", sandbox, name)
		}
		if !f.Checkpoint.Auto() {
			manual++
		}
	}
	if manual >= maxManualCheckpoints {
		return newError(CodeConflict, "Remove the checkpoints that you do not need: sandpit checkpoint rm "+sandbox+" CHECKPOINT",
			"sandbox %s has %d checkpoints, the largest number", sandbox, manual)
	}
	return nil
}

// checkpointPlan tells makeCheckpoint what to copy.
type checkpointPlan struct {
	name            string
	reason          CheckpointReason
	disk, workspace bool
	// optional tells that a workspace that the daemon cannot copy is only
	// a warning when the checkpoint has a disk part.
	optional bool
	// noPrune keeps the old checkpoints of the daemon.
	noPrune  bool
	progress func(string)
	// include are the paths that the copy of the workspace has also when
	// Git ignores them (gitsnap.SaveOptions.Include), and copied gets the
	// description of that copy.
	include []string
	copied  **gitsnap.Snapshot
}

// makeCheckpoint makes a checkpoint of the sandbox e. The caller holds the
// operation lock.
func (m *manager) makeCheckpoint(ctx context.Context, e *entry, p checkpointPlan) (*Checkpoint, error) {
	ctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return nil, newError(CodeConflict, "", "sandbox %s is being removed", m.entryName(e))
	}
	defer done()
	if err := lockCheckpoints(ctx, e); err != nil {
		return nil, asError(err, CodeUnavailable)
	}
	defer unlockCheckpoints(e)
	if err := m.resumeRestore(ctx, e); err != nil {
		return nil, err
	}
	sb, _ := m.snapshot(e)
	if xerr := checkCheckpointState(sb); xerr != nil {
		return nil, xerr
	}
	f, stage, err := m.newCheckpoint(ctx, e, sb, p.name, p.reason)
	if err != nil {
		return nil, err
	}
	committed := false
	defer func() {
		if !committed {
			m.dropCheckpoint(sb, f.Checkpoint, stage)
		}
	}()
	if p.workspace {
		ws, snap, err := m.saveWorkspace(ctx, sb, f.Checkpoint.ID, workspaceOptions{include: p.include, progress: p.progress})
		switch {
		case err == nil:
			if p.copied != nil {
				*p.copied = snap
			}
			m.checkCopiedReview(ctx, sb, stage, ws.dir)
			f.Checkpoint.Workspace = ws.copy
			f.Checkpoint.Warnings = append(f.Checkpoint.Warnings, ws.warnings...)
		case p.optional && p.disk && ctx.Err() == nil:
			f.Checkpoint.Warnings = append(f.Checkpoint.Warnings, "The checkpoint does not have the workspace: "+asError(err, CodeInternal).Message+".")
		default:
			return nil, err
		}
	}
	m.step("checkpoint-workspace")
	if p.disk {
		snap, xerr := m.snapshotter(sb)
		if xerr != nil {
			return nil, xerr
		}
		dir := filepath.Join(stage, checkpointDiskDir)
		if xerr := m.checkpointSpace(sb, stage, func() int64 { return m.diskEstimate(ctx, e, sb) }); xerr != nil {
			return nil, xerr
		}
		st, err := m.copyDisk(ctx, e, sb, snap, dir, false, p.progress)
		if err != nil {
			return nil, err
		}
		f.Checkpoint.Disk = &DiskCopy{Shared: st.Cloned, PausedMS: st.Paused.Milliseconds(), Bytes: m.snapshotBytes(ctx, snap, dir, st.Bytes)}
	}
	m.step("checkpoint-disk")
	if err := m.commitCheckpoint(e, f, stage); err != nil {
		return nil, err
	}
	committed = true
	cp := f.Checkpoint.clone()
	m.log.Info("checkpoint made", "sandbox", sb.Name, "checkpoint", cp.ID, "reason", string(cp.Reason))
	if cp.Auto() && !p.noPrune {
		m.pruneCheckpoints(e, sb)
	}
	return cp, nil
}

// step runs the hook of the tests.
func (m *manager) step(name string) {
	if m.cpHook != nil {
		m.cpHook(name)
	}
}

// lockCheckpoints takes the checkpoint lock of a sandbox.
func lockCheckpoints(ctx context.Context, e *entry) error {
	select {
	case e.cpLock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func unlockCheckpoints(e *entry) { <-e.cpLock }

// sharedCheckpoints takes the checkpoint lock for work that reads the
// checkpoints of a sandbox and does not hold its operation lock: a
// comparison, or a fork from a checkpoint. A remove of the sandbox ends the
// context that it returns, with the cause errPullRemoved. The caller calls
// release at the end.
func (m *manager) sharedCheckpoints(ctx context.Context, e *entry) (_ context.Context, release func(), err error) {
	if err := lockCheckpoints(ctx, e); err != nil {
		return nil, nil, asError(err, CodeUnavailable)
	}
	cctx, cancel := context.WithCancelCause(ctx)
	m.mu.Lock()
	name, removing := e.sb.Name, e.gone || e.cpClosing || e.removeWanted
	if !removing {
		e.cpCancel = cancel
	}
	m.mu.Unlock()
	if removing {
		cancel(nil)
		unlockCheckpoints(e)
		return nil, nil, newError(CodeConflict, "", "sandbox %s is being removed", name)
	}
	return cctx, sync.OnceFunc(func() {
		m.mu.Lock()
		e.cpCancel = nil
		m.mu.Unlock()
		cancel(nil)
		unlockCheckpoints(e)
	}), nil
}

// newCheckpoint makes the record and the folder of a new checkpoint. The
// caller holds the checkpoint lock.
func (m *manager) newCheckpoint(ctx context.Context, e *entry, sb *Sandbox, name string, reason CheckpointReason) (*checkpointFile, string, error) {
	dir := m.paths.SandboxCheckpointsDir(sb.ID)
	fail := func(err error) (*checkpointFile, string, error) {
		return nil, "", newError(CodeInternal, "", "cannot make the folder of a checkpoint of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fail(err)
	}
	var id string
	for {
		id = checkpointIDPrefix + randHex(4)
		if _, err := os.Lstat(filepath.Join(dir, id)); errors.Is(err, fs.ErrNotExist) {
			break
		} else if err != nil {
			return fail(err)
		}
	}
	stage := filepath.Join(dir, checkpointNewPref+id)
	if err := os.Mkdir(stage, 0o700); err != nil {
		return fail(err)
	}
	f := &checkpointFile{
		Version:        checkpointFileVersion,
		Checkpoint:     &Checkpoint{ID: id, Name: name, SandboxID: sb.ID, Sandbox: sb.Name, CreatedAt: time.Now().UTC(), Reason: reason},
		Backend:        sb.Backend,
		TemplateDigest: sb.Template.Digest,
		CloneReady:     sb.Clone != nil && sb.Clone.Ready,
	}
	m.mu.Lock()
	if e.kit != nil {
		f.KitPhase = e.kit.Phase
	}
	m.mu.Unlock()
	if sb.Mode == ModeReview {
		// Before the copy of the disk: a record of an entry that changes
		// later does no harm, because a prune compares the content.
		if _, err := m.copyReview(ctx, e, stage); err != nil {
			m.dropCheckpoint(sb, f.Checkpoint, stage)
			return fail(err)
		}
	}
	return f, stage, nil
}

// commitCheckpoint writes the record of a checkpoint and gives its folder
// the last name. The caller holds the checkpoint lock.
func (m *manager) commitCheckpoint(e *entry, f *checkpointFile, stage string) error {
	fail := func(err error) error {
		return newError(CodeInternal, "", "cannot write the checkpoint: %s", cleanText(err.Error(), maxErrText))
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return fail(err)
	}
	if err := writeFileAtomic(filepath.Join(stage, checkpointFileName), append(data, '\n')); err != nil {
		return fail(err)
	}
	m.step("checkpoint-record")
	dir := filepath.Dir(stage)
	if err := os.Rename(stage, filepath.Join(dir, f.Checkpoint.ID)); err != nil {
		return fail(err)
	}
	syncFolder(dir)
	m.addCheckpoint(e, f)
	return nil
}

func (m *manager) addCheckpoint(e *entry, f *checkpointFile) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e.cps = append(slices.Clone(e.cps), f)
	sortCheckpoints(e.cps)
}

func sortCheckpoints(l []*checkpointFile) {
	sort.SliceStable(l, func(i, j int) bool {
		a, b := l[i].Checkpoint, l[j].Checkpoint
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})
}

// syncFolder writes the names of a folder to the disk.
func syncFolder(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// dropCheckpoint removes the files of a checkpoint that is not complete.
// The caller holds the checkpoint lock.
func (m *manager) dropCheckpoint(sb *Sandbox, cp *Checkpoint, stage string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.ctx), time.Minute)
	defer cancel()
	m.removeCheckpointDir(ctx, sb.Backend, stage)
	git := filepath.Join(filepath.Dir(stage), checkpointGitDir)
	if _, err := os.Lstat(git); err != nil {
		return
	}
	store, err := gitsnap.Open(ctx, git)
	if err == nil {
		err = store.Delete(ctx, cp.ID)
	}
	if err != nil {
		m.log.Warn("cannot remove the workspace copy of a checkpoint that failed", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
	}
}

// removeCheckpointDir removes a folder of paths.CheckpointsDir. The files in
// it can belong to user IDs that the daemon cannot remove, so the driver
// does the work when it can.
func (m *manager) removeCheckpointDir(ctx context.Context, backendName, dir string) {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return
	}
	var err error
	if s, ok := m.drivers[backendName].(backend.Snapshotter); ok {
		if err = s.RemoveSnapshot(ctx, dir); err == nil {
			return
		}
	}
	if terr := m.removeStorageTree(ctx, dir); terr != nil {
		m.log.Warn("cannot remove a checkpoint folder; the next start of the daemon tries again",
			"dir", dir, "err", cleanText(errors.Join(err, terr).Error(), maxErrText))
	}
}

// diskEstimate returns the bytes of the disk of a sandbox.
func (m *manager) diskEstimate(ctx context.Context, e *entry, sb *Sandbox) int64 {
	if drv := m.drivers[sb.Backend]; drv != nil {
		return max(m.measure(ctx, e, drv, sb.ID), 0)
	}
	return 0
}

// checkpointSpace checks that the file system of dir has room for a copy of
// size bytes. A copy that shares the blocks of its source needs no room.
// When the free space is not known, the copy goes on.
func (m *manager) checkpointSpace(sb *Sandbox, dir string, size func() int64) *Error {
	if diskcopy.CanClone(dir) {
		return nil
	}
	free, err := m.diskFree(dir)
	if err != nil {
		m.log.Info("free disk space is not known; the copy goes on", "dir", dir, "err", cleanText(err.Error(), maxErrText))
		return nil
	}
	need := size() + saveFreeMargin
	if free < need {
		return newError(CodeUnavailable, "Free some disk space, or remove checkpoints: sandpit checkpoint rm "+sb.Name+" CHECKPOINT",
			"not enough free disk space to copy the disk of sandbox %s: %s free in %s, %s needed (the size of the disk and 1 GiB)",
			sb.Name, formatSize(free), m.paths.CheckpointsDir(), formatSize(need))
	}
	return nil
}

// snapshotBytes returns the size of a copy on the disk, or def when the
// driver cannot tell.
func (m *manager) snapshotBytes(ctx context.Context, snap backend.Snapshotter, dir string, def int64) int64 {
	ctx, cancel := context.WithTimeout(ctx, measureTimeout)
	defer cancel()
	n, err := snap.SnapshotUsage(ctx, dir)
	if err != nil {
		m.log.Info("cannot measure the size of a checkpoint", "dir", dir, "err", cleanText(err.Error(), maxErrText))
		return def
	}
	return n
}

// copyDisk copies the disk of the sandbox e to the new folder dir. A
// running sandbox cannot write for the last step. The caller holds the
// operation lock.
func (m *manager) copyDisk(ctx context.Context, e *entry, sb *Sandbox, snap backend.Snapshotter, dir string, layersOnly bool, progress func(string)) (backend.SnapshotStats, error) {
	o := backend.SnapshotOptions{LayersOnly: layersOnly, Progress: copyProgress(progress, m.usageFor(ctx, e, true))}
	var pause *guestPause
	if m.saveRunning(ctx, e, sb) {
		rt, xerr := m.guestRuntime(e)
		if xerr != nil {
			return backend.SnapshotStats{}, xerr
		}
		if xerr := checkPause(ctx, rt, sb.Name); xerr != nil {
			return backend.SnapshotStats{}, xerr
		}
		pause = &guestPause{rt: rt, name: sb.Name}
		o.Pause = pause.start
	}
	progress("copying the disk")
	st, err := snap.SnapshotDisk(ctx, sb.ID, dir, o)
	if pause != nil && pause.err != nil {
		return st, pause.err
	}
	if err != nil {
		return st, diskCopyError(ctx, sb.Name, err)
	}
	return st, nil
}

// diskCopyError maps an error of a copy of a disk.
func diskCopyError(ctx context.Context, name string, err error) error {
	if ctx.Err() != nil {
		return asError(ctx.Err(), CodeUnavailable)
	}
	if isDiskFull(err) {
		return newError(CodeUnavailable, "Free some disk space, then try again.", "the disk of the host is full, so the disk of sandbox %s cannot be copied", name)
	}
	return newError(CodeInternal, "", "cannot copy the disk of sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
}

// copyProgress returns a function that shows the progress of a copy of
// about total bytes.
func copyProgress(progress func(string), total int64) func(int64) {
	next := int64(saveProgressStep)
	return func(done int64) {
		if done < next {
			return
		}
		next = done + saveProgressStep
		s := "copying the disk: " + formatSize(done)
		if total >= done {
			s += " of about " + formatSize(total)
		}
		progress(s)
	}
}

// guestPause stops the writes of the guest of a running sandbox
// (guestproto.OpDiskFreeze). err is the error of the pause.
type guestPause struct {
	rt   *runtime
	name string
	err  error
}

// checkPause checks that the guest agent can stop the writes.
func checkPause(ctx context.Context, rt *runtime, name string) *Error {
	features, err := rt.guestFeatures(ctx)
	if errors.Is(err, errGuestChanged) {
		features, err = rt.guestFeatures(ctx)
	}
	if err != nil {
		return guestError(name, err)
	}
	if !slices.Contains(features, guestproto.FeatureDiskFreeze) {
		return newError(CodeUnavailable, "Stop the sandbox (sandpit stop "+name+"), then try again. After its next start, it has the current guest agent.",
			"the guest agent of sandbox %s cannot pause its disk while it runs", name)
	}
	return nil
}

func (p *guestPause) start(ctx context.Context) (func(), error) {
	sctx, cancel := context.WithTimeout(ctx, pauseStartWait)
	defer cancel()
	st, resp, err := p.rt.stream(sctx, guestproto.Request{Op: guestproto.OpDiskFreeze, TimeoutMS: int(pauseLimit.Milliseconds())})
	if err != nil {
		p.err = newError(CodeUnavailable, "Try again, or stop the sandbox first: sandpit stop "+p.name,
			"cannot pause the disk of a sandbox: %s", guestCallError(p.name, resp, err).Message)
		return nil, p.err
	}
	return func() {
		if err := endPause(st); err != nil {
			p.err = newError(CodeUnavailable, "Try again, or stop the sandbox first: sandpit stop "+p.name,
				"sandbox %s did not keep its disk still during the copy: %s", p.name, cleanText(err.Error(), maxErrText))
		}
	}, nil
}

// endPause lets the guest write again. An error means that the guest can
// have written during the pause.
func endPause(st net.Conn) error {
	defer st.Close()
	_ = st.SetDeadline(time.Now().Add(pauseEndWait))
	if _, err := st.Write([]byte{1}); err != nil {
		return err
	}
	var resp guestproto.Response
	if err := guestproto.ReadJSON(st, &resp); err != nil {
		return err
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return nil
}

// The workspace part.

// workspaceSave is the result of saveWorkspace.
type workspaceSave struct {
	copy     *WorkspaceCopy
	warnings []string
	store    *gitsnap.Store
	dir      string
}

// workspaceFolder returns the workspace folder of a sandbox on the host.
// As checkSources does at a start, it refuses a folder that is not the same
// real path as at create, or that is now in a Sandpit folder.
func (m *manager) workspaceFolder(sb *Sandbox) (string, *Error) {
	src := sb.Mounts[0].Source
	real, err := realpath.Eval(src)
	if err != nil {
		return "", newError(CodeConflict, "", "the workspace %s of sandbox %s does not exist any more", src, sb.Name)
	}
	if real != src {
		return "", newError(CodeForbidden, "", "the workspace %s of sandbox %s is now a symbolic link to %s", src, sb.Name, real)
	}
	if xerr := m.checkProtected(real); xerr != nil {
		return "", xerr
	}
	return real, nil
}

// workspaceStore opens the repository of the workspace copies of a sandbox.
// The caller holds the checkpoint lock.
func (m *manager) workspaceStore(ctx context.Context, sb *Sandbox) (*gitsnap.Store, error) {
	dir := m.paths.SandboxCheckpointsDir(sb.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return gitsnap.Open(ctx, filepath.Join(dir, checkpointGitDir))
}

// workspaceExclude returns the paths that a copy of the workspace leaves
// out, relative to the workspace: the shadow folders. The sandbox does not
// see the host files at these paths.
func workspaceExclude(sb *Sandbox) []string {
	var out []string
	prefix := sb.Mounts[0].Destination + "/"
	for _, s := range sb.Shadows {
		if rel, ok := strings.CutPrefix(s, prefix); ok && rel != "" {
			out = append(out, rel)
		}
	}
	return out
}

// workspaceOptions are the options of saveWorkspace. include and with are
// SaveOptions.Include and SaveOptions.With of package gitsnap.
type workspaceOptions struct {
	include  []string
	with     string
	progress func(string)
}

// saveWorkspace copies the workspace of a sandbox under name. The caller
// holds the checkpoint lock.
func (m *manager) saveWorkspace(ctx context.Context, sb *Sandbox, name string, o workspaceOptions) (*workspaceSave, *gitsnap.Snapshot, error) {
	dir, xerr := m.workspaceFolder(sb)
	if xerr != nil {
		return nil, nil, xerr
	}
	progress := o.progress
	progress("copying the workspace")
	store, err := m.workspaceStore(ctx, sb)
	if err != nil {
		return nil, nil, workspaceCopyError(ctx, dir, err)
	}
	next := 5000
	snap, err := store.Save(ctx, name, dir, gitsnap.SaveOptions{
		Exclude: workspaceExclude(sb),
		Include: o.include,
		With:    o.with,
		Progress: func(files int, bytes int64) {
			if files >= next {
				next = files + 5000
				progress(fmt.Sprintf("copying the workspace: %d files, %s", files, formatSize(bytes)))
			}
		},
	})
	if err != nil {
		return nil, nil, workspaceCopyError(ctx, dir, err)
	}
	ws := &workspaceSave{store: store, dir: dir, copy: &WorkspaceCopy{
		Path: dir, Files: snap.Files, Bytes: snap.Bytes, Skipped: len(snap.Skipped),
		Head: cleanText(snap.Head, 80), Branch: cleanText(snap.Branch, 200),
	}}
	ws.warnings = skippedWarnings(snap)
	return ws, snap, nil
}

// skippedWarnings returns the warnings for the paths that a copy of a
// workspace does not have.
func skippedWarnings(snap *gitsnap.Snapshot) []string {
	var out []string
	if n := len(snap.Skipped); n > 0 {
		out = append(out, "The checkpoint does not have "+countPaths(n)+" of the workspace: "+pathList(snap.Skipped)+".")
	}
	if snap.NoIndex {
		out = append(out, "The daemon cannot read the Git index of the workspace, so the checkpoint does not have the files that Git tracks and also ignores.")
	}
	return out
}

func countPaths(n int) string {
	if n == 1 {
		return "1 path"
	}
	return fmt.Sprintf("%d paths", n)
}

// pathList names some paths and the reasons. The names come from the
// sandbox, so they are cleaned.
func pathList(l []gitsnap.Skipped) string {
	var parts []string
	for i, s := range l {
		if i == maxCheckpointSkipped {
			parts = append(parts, fmt.Sprintf("and %d more", len(l)-i))
			break
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", cleanText(s.Path, 120), s.Reason))
	}
	return strings.Join(parts, ", ")
}

// workspaceCopyError maps an error of the workspace part.
func workspaceCopyError(ctx context.Context, dir string, err error) error {
	switch {
	case ctx.Err() != nil:
		return asError(ctx.Err(), CodeUnavailable)
	case errors.Is(err, gitsnap.ErrNoGit):
		return newError(CodeUnavailable, "Install Git on this computer, then try again.", "the copy of the workspace needs Git, and the daemon does not find it")
	case errors.Is(err, gitsnap.ErrTooLarge):
		return newError(CodeInvalid, "Add large folders to .gitignore, or copy only the disk (--only disk).",
			"the workspace %s is too large for a copy: %s", dir, cleanText(err.Error(), maxErrText))
	case isDiskFull(err):
		return newError(CodeUnavailable, "Free some disk space, then try again.", "the disk of the host is full, so the workspace %s cannot be copied", dir)
	}
	return newError(CodeInternal, "", "cannot copy the workspace %s: %s", dir, cleanText(err.Error(), maxErrText))
}

// The list.

func (m *manager) checkpoints(key string) ([]*Checkpoint, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*Checkpoint, 0, len(e.cps))
	for _, f := range e.cps {
		out = append(out, f.Checkpoint.clone())
	}
	return out, nil
}

// findCheckpoint returns the checkpoint of a sandbox with the ID or the name
// key.
func (m *manager) findCheckpoint(e *entry, key string) (*checkpointFile, *Error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if key == "" {
		return nil, errInvalid("See the checkpoints with: sandpit checkpoint ls "+e.sb.Name, "no checkpoint name or ID")
	}
	if key == CheckpointLatest && len(e.cps) > 0 {
		return e.cps[len(e.cps)-1], nil
	}
	for _, f := range e.cps {
		if f.Checkpoint.ID == key || f.Checkpoint.Name == key {
			return f, nil
		}
	}
	return nil, newError(CodeNotFound, "See the checkpoints with: sandpit checkpoint ls "+e.sb.Name,
		"sandbox %s has no checkpoint %s", e.sb.Name, quoteKey(key))
}

func (m *manager) removeCheckpoint(ctx context.Context, key, cp string) (*Checkpoint, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	if _, xerr := m.findCheckpoint(e, cp); xerr != nil {
		return nil, xerr
	}
	lctx, cancel := context.WithTimeout(ctx, m.cpLockWait)
	defer cancel()
	if err := lockCheckpoints(lctx, e); err != nil {
		if ctx.Err() != nil {
			return nil, asError(ctx.Err(), CodeUnavailable)
		}
		return nil, newError(CodeConflict, "Wait for it, then try again.", "another checkpoint operation of sandbox %s runs", m.entryName(e))
	}
	defer unlockCheckpoints(e)
	if xerr := m.checkGone(e); xerr != nil {
		return nil, xerr
	}
	f, xerr := m.findCheckpoint(e, cp)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if j, err := readJournal(m.paths.SandboxCheckpointsDir(sb.ID)); err == nil && j.Checkpoint == f.Checkpoint.ID {
		return nil, newError(CodeConflict, "Restore it again first: sandpit checkpoint restore "+sb.Name+" "+f.Checkpoint.ID,
			"a restore of checkpoint %s of sandbox %s did not finish", f.Checkpoint.ID, sb.Name)
	}
	if err := m.removeCheckpoints(e, sb, true, f); err != nil {
		return nil, err
	}
	m.log.Info("checkpoint removed", "sandbox", sb.Name, "checkpoint", f.Checkpoint.ID)
	return f.Checkpoint.clone(), nil
}

// removeCheckpoints takes checkpoints out of the list, and removes their
// files in the background. compact also makes the space of their workspace
// copies free. The caller holds the checkpoint lock.
func (m *manager) removeCheckpoints(e *entry, sb *Sandbox, compact bool, list ...*checkpointFile) error {
	dir := m.paths.SandboxCheckpointsDir(sb.ID)
	var trash, copies []string
	var first error
	for _, f := range list {
		id := f.Checkpoint.ID
		t := filepath.Join(dir, checkpointDelPref+id+"-"+randHex(4))
		if err := os.Rename(filepath.Join(dir, id), t); err != nil && !errors.Is(err, fs.ErrNotExist) {
			if first == nil {
				first = newError(CodeInternal, "", "cannot remove checkpoint %s of sandbox %s: %s", id, sb.Name, cleanText(err.Error(), maxErrText))
			}
			continue
		}
		trash = append(trash, t)
		if f.Checkpoint.Workspace != nil {
			copies = append(copies, id)
		}
		m.mu.Lock()
		e.cps = slices.DeleteFunc(slices.Clone(e.cps), func(x *checkpointFile) bool { return x == f })
		m.mu.Unlock()
	}
	m.goBackground(func() {
		for _, t := range trash {
			m.removeCheckpointDir(m.ctx, sb.Backend, t)
		}
		if len(copies) > 0 {
			m.cleanWorkspaceStore(e, sb, compact)
		}
	})
	return first
}

// cleanWorkspaceStore removes the workspace copies of checkpoints that do
// not exist. It makes the disk space free when compact is true or when the
// store has many packs. It removes a store with no copies.
func (m *manager) cleanWorkspaceStore(e *entry, sb *Sandbox, compact bool) {
	ctx := m.ctx
	if lockCheckpoints(ctx, e) != nil {
		return
	}
	defer unlockCheckpoints(e)
	dir := m.paths.SandboxCheckpointsDir(sb.ID)
	git := filepath.Join(dir, checkpointGitDir)
	if _, err := os.Lstat(git); err != nil || m.checkGone(e) != nil {
		return
	}
	keep := map[string]bool{}
	m.mu.Lock()
	for _, f := range e.cps {
		if f.Checkpoint.Workspace != nil {
			keep[f.Checkpoint.ID] = true
		}
	}
	m.mu.Unlock()
	// A checkpoint whose record the manager cannot read, for example the
	// record of a newer daemon, keeps its copy too.
	unread, err := m.unreadCheckpoints(e, dir)
	if err != nil {
		m.log.Warn("cannot read the checkpoints of a sandbox; all workspace copies stay", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
		return
	}
	for _, id := range unread {
		keep[id] = true
	}
	// The checkpoint of a restore that did not finish.
	if j, err := readJournal(dir); err == nil {
		keep[j.Safety.Checkpoint.ID], keep[j.Checkpoint] = true, true
	}
	if len(keep) == 0 {
		if err := os.RemoveAll(git); err != nil {
			m.log.Warn("cannot remove the workspace copies of a sandbox", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
		}
		return
	}
	err = func() error {
		store, err := gitsnap.Open(ctx, git)
		if err != nil {
			return err
		}
		names, err := store.Names(ctx)
		if err != nil {
			return err
		}
		names = slices.DeleteFunc(names, func(n string) bool { return keep[n] })
		if err := store.Delete(ctx, names...); err != nil {
			return err
		}
		packs, _ := filepath.Glob(filepath.Join(git, "objects", "pack", "*.pack"))
		if compact || len(packs) >= checkpointPacks {
			return store.Compact(ctx)
		}
		return nil
	}()
	if err != nil && ctx.Err() == nil {
		m.log.Warn("cannot clean the workspace copies of a sandbox", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
	}
}

// unreadCheckpoints returns the IDs of the checkpoints in the folder dir that
// the list of the sandbox does not have. The caller holds the checkpoint
// lock.
func (m *manager) unreadCheckpoints(e *entry, dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, en := range ents {
		id := en.Name()
		if validCheckpointID(id) && !slices.ContainsFunc(e.cps, func(f *checkpointFile) bool { return f.Checkpoint.ID == id }) {
			out = append(out, id)
		}
	}
	return out, nil
}

// pruneCheckpoints removes the oldest checkpoints of the daemon above
// checkpoints.keep. The caller holds the checkpoint lock.
func (m *manager) pruneCheckpoints(e *entry, sb *Sandbox) {
	keep := m.settings().KeepCheckpoints()
	m.mu.Lock()
	var auto []*checkpointFile
	for _, f := range e.cps {
		if f.Checkpoint.Auto() {
			auto = append(auto, f)
		}
	}
	m.mu.Unlock()
	if len(auto) <= keep {
		return
	}
	old := auto[:len(auto)-keep]
	if err := m.removeCheckpoints(e, sb, false, old...); err != nil {
		m.log.Warn("cannot remove old checkpoints", "sandbox", sb.Name, "err", asError(err, CodeInternal).Message)
	}
	m.log.Info("removed old checkpoints", "sandbox", sb.Name, "count", len(old))
}

// removeSandboxCheckpoints removes all checkpoints of a sandbox that goes
// away. The files go in the background.
func (m *manager) removeSandboxCheckpoints(id, backendName string) error {
	dir := m.paths.SandboxCheckpointsDir(id)
	trash := filepath.Join(m.paths.CheckpointsDir(), checkpointDelPref+id+"-"+randHex(4))
	if err := os.Rename(dir, trash); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	m.goBackground(func() { m.removeCheckpointDir(m.ctx, backendName, trash) })
	return nil
}

// checkpointCount returns the number of the checkpoints of a sandbox.
func (m *manager) checkpointCount(e *entry) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(e.cps)
}

// checkpointUsage returns the bytes of the checkpoints of a sandbox on the
// disk of the host.
func (m *manager) checkpointUsage(e *entry) int64 {
	m.mu.Lock()
	id, cps := e.sb.ID, e.cps
	m.mu.Unlock()
	var n int64
	ws := false
	for _, f := range cps {
		if d := f.Checkpoint.Disk; d != nil {
			n += d.Bytes
		}
		ws = ws || f.Checkpoint.Workspace != nil
	}
	if ws {
		n += gitsnap.DirUsage(filepath.Join(m.paths.SandboxCheckpointsDir(id), checkpointGitDir))
	}
	return n
}

// loadCheckpoints reads the checkpoints of a loaded sandbox into e.cps. The
// caller is load, before other goroutines see e.
func (m *manager) loadCheckpoints(e *entry) {
	dir := m.paths.SandboxCheckpointsDir(e.sb.ID)
	ents, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			m.log.Warn("cannot read the checkpoints of a sandbox", "sandbox", e.sb.Name, "err", err)
		}
		return
	}
	for _, en := range ents {
		if !en.IsDir() || !validCheckpointID(en.Name()) {
			continue
		}
		f, err := readCheckpoint(filepath.Join(dir, en.Name()), en.Name(), e.sb.ID)
		if err != nil {
			m.log.Warn("cannot read a checkpoint; the manager ignores it", "sandbox", e.sb.Name, "checkpoint", en.Name(), "err", err)
			continue
		}
		e.cps = append(e.cps, f)
	}
	sortCheckpoints(e.cps)
}

// readCheckpoint reads and checks the record of the checkpoint id in dir.
func readCheckpoint(dir, id, sandboxID string) (*checkpointFile, error) {
	data, err := readLimited(filepath.Join(dir, checkpointFileName), maxCheckpointFile)
	if err != nil {
		return nil, err
	}
	var f checkpointFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("bad checkpoint file: %w", err)
	}
	if err := f.check(sandboxID); err != nil {
		return nil, err
	}
	if f.Checkpoint.ID != id {
		return nil, fmt.Errorf("the checkpoint file has the ID %q, not %q", cleanText(f.Checkpoint.ID, 40), id)
	}
	return &f, nil
}

func (f *checkpointFile) check(sandboxID string) error {
	if f.Version != checkpointFileVersion {
		return fmt.Errorf("checkpoint file version %d is not supported", f.Version)
	}
	c := f.Checkpoint
	switch {
	case c == nil:
		return errors.New("the checkpoint file has no checkpoint")
	case !validCheckpointID(c.ID):
		return fmt.Errorf("the checkpoint file has the bad ID %q", cleanText(c.ID, 40))
	case c.SandboxID != sandboxID:
		return errors.New("the checkpoint is of another sandbox")
	case checkCheckpointName(c.Name) != nil:
		return errors.New("the checkpoint has a bad name")
	case c.Disk != nil && c.Disk.Bytes < 0, c.Workspace != nil && (c.Workspace.Files < 0 || c.Workspace.Bytes < 0):
		return errors.New("the checkpoint has a negative size")
	case c.Reason != CheckpointManual && c.Reason != CheckpointRun && c.Reason != CheckpointApply && c.Reason != CheckpointRestore:
		return errors.New("the checkpoint has an unknown reason")
	}
	return nil
}

// readLimited reads a file of at most limit bytes.
func readLimited(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("the file %s is too large", filepath.Base(name))
	}
	return data, nil
}

// staleCheckpoints returns the folders that a stopped daemon left in
// paths.CheckpointsDir: the parts of an operation that did not finish, and
// the checkpoints of sandboxes that do not exist. The caller is load, before
// an operation can make a new folder.
//
// A new operation can use the name of such a folder again, for example
// restoreDir, before the background job removes the folder. So each folder
// first gets a name that no operation uses. A folder that keeps its name
// after an error waits for the next start of the daemon.
func (m *manager) staleCheckpoints() []staleDir {
	var out []staleDir
	for _, s := range m.findStale() {
		dir, name := filepath.Split(s.dir)
		if !strings.HasPrefix(name, checkpointDelPref) {
			trash := filepath.Join(dir, checkpointDelPref+strings.TrimPrefix(name, ".")+"-"+randHex(4))
			if err := os.Rename(s.dir, trash); err != nil {
				m.log.Warn("cannot rename a folder of a checkpoint operation that did not finish; the next start of the daemon tries again",
					"dir", s.dir, "err", cleanText(err.Error(), maxErrText))
				continue
			}
			s.dir = trash
		}
		out = append(out, s)
	}
	return out
}

// findStale finds the folders of staleCheckpoints.
func (m *manager) findStale() []staleDir {
	root := m.paths.CheckpointsDir()
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []staleDir
	for _, en := range ents {
		name := en.Name()
		p := filepath.Join(root, name)
		if strings.HasPrefix(name, checkpointDelPref) || strings.HasPrefix(name, forkStagePrefix) {
			out = append(out, staleDir{dir: p})
			continue
		}
		if !en.IsDir() || !validID(name) {
			continue
		}
		e := m.byID[name]
		if e == nil {
			// A sandbox whose state file the manager cannot read keeps its
			// checkpoints.
			if _, err := os.Lstat(m.paths.SandboxDataDir(name)); errors.Is(err, fs.ErrNotExist) {
				out = append(out, staleDir{dir: p})
			}
			continue
		}
		out = append(out, m.staleParts(e, p)...)
	}
	return out
}

// staleDir is a folder that a stopped daemon left. e is the sandbox of the
// folder, or nil.
type staleDir struct {
	e            *entry
	backend, dir string
}

// staleParts returns the folders of operations that did not finish in the
// checkpoint folder dir of e. The folders of a restore with a journal stay:
// recover needs them.
func (m *manager) staleParts(e *entry, dir string) []staleDir {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	keep := map[string]bool{}
	if j, err := readJournal(dir); err == nil {
		keep[restoreDir] = true
		keep[checkpointNewPref+j.Safety.Checkpoint.ID] = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		// The journal is written with a rename, so it is complete. A
		// journal that is not valid can come from a newer daemon.
		m.log.Warn("cannot read the journal of a restore; its files stay", "sandbox", e.sb.Name, "err", err)
		return nil
	}
	var out []staleDir
	for _, en := range ents {
		n := en.Name()
		if (strings.HasPrefix(n, checkpointNewPref) || strings.HasPrefix(n, checkpointDelPref) || n == restoreDir) && !keep[n] {
			out = append(out, staleDir{e, e.sb.Backend, filepath.Join(dir, n)})
		}
	}
	return out
}

// cleanCheckpoints removes the folders of staleCheckpoints. It takes no lock
// for them, because no operation uses their names.
func (m *manager) cleanCheckpoints(list []staleDir) {
	seen := map[*entry]bool{nil: true}
	for _, s := range list {
		m.removeCheckpointDir(m.ctx, s.backend, s.dir)
	}
	for _, s := range list {
		if !seen[s.e] {
			seen[s.e] = true
			sb, _ := m.snapshot(s.e)
			m.cleanWorkspaceStore(s.e, sb, false)
		}
	}
	m.log.Info("removed the files of checkpoint operations that did not finish", "count", len(list))
}

// Checkpoints of the daemon.

// checkpointBeforeRun makes a checkpoint of a sandbox before its agent
// starts, when checkpoints.before_run is on. It returns a warning when it
// cannot. The caller holds the operation lock.
func (m *manager) checkpointBeforeRun(ctx context.Context, e *entry, progress func(string)) string {
	if !m.settings().Checkpoints.BeforeRun {
		return ""
	}
	sb, _ := m.snapshot(e)
	if sb.Helper != nil || checkCheckpointState(sb) != nil || needsClone(sb) {
		return ""
	}
	_, xerr := m.snapshotter(sb)
	plan := checkpointPlan{reason: CheckpointRun, disk: xerr == nil, workspace: hostWorkspace(sb), optional: true, progress: progress}
	if !plan.disk && !plan.workspace {
		return ""
	}
	if _, err := m.makeCheckpoint(ctx, e, plan); err != nil {
		if ctx.Err() != nil {
			return ""
		}
		msg := asError(err, CodeInternal).Message
		m.log.Warn("cannot make a checkpoint before a run", "sandbox", sb.Name, "err", msg)
		return "There is no checkpoint of the state before this run: " + msg + "."
	}
	return ""
}

// applyCheckpointTimeout limits the checkpoint before an apply.
const applyCheckpointTimeout = 30 * time.Second

// applyCheckpoint is the checkpoint before an apply.
type applyCheckpoint struct {
	// cp is the checkpoint, or nil when there is none.
	cp *Checkpoint
	// copied is the description of the copy of the workspace in cp.
	copied *gitsnap.Snapshot
	// failed tells why the daemon could not make the checkpoint, or "".
	failed string
}

// checkpointBeforeApply makes a checkpoint of the host workspace of a
// sandbox in review mode before an apply (checkpoints.before_apply). The
// checkpoint also has the files at the paths, which the apply can change,
// when Git ignores them. An apply goes on when there is no checkpoint. The
// caller holds the operation lock.
func (m *manager) checkpointBeforeApply(ctx context.Context, e *entry, paths []string) applyCheckpoint {
	var ac applyCheckpoint
	sb, _ := m.snapshot(e)
	if !hostWorkspace(sb) {
		return ac
	}
	ctx, cancel := context.WithTimeout(ctx, applyCheckpointTimeout)
	defer cancel()
	cp, err := m.makeCheckpoint(ctx, e, checkpointPlan{
		reason: CheckpointApply, workspace: true, noPrune: true, include: paths, copied: &ac.copied, progress: func(string) {},
	})
	if err != nil {
		ac.failed = asError(err, CodeInternal).Message
		m.log.Warn("cannot make a checkpoint before an apply; the apply goes on", "sandbox", sb.Name, "err", ac.failed)
		return ac
	}
	ac.cp = cp
	return ac
}

// warning tells which of the paths that an apply changed a restore of the
// checkpoint does not bring back, or that there is no checkpoint. It is
// empty when a restore undoes the complete apply.
func (ac *applyCheckpoint) warning(applied []string) string {
	if ac.failed != "" {
		return "There is no checkpoint of the workspace from before the apply: " + ac.failed + "."
	}
	if ac.copied == nil {
		return ""
	}
	var missing []gitsnap.Skipped
	for _, p := range applied {
		if why := ac.copied.Missing(p); why != "" {
			missing = append(missing, gitsnap.Skipped{Path: p, Reason: why})
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return "A restore of the checkpoint does not undo the change of " + countPaths(len(missing)) + ": " + pathList(missing) + "."
}

// settleApplyCheckpoint removes the checkpoint cp of an apply that changed
// nothing, and else removes the old checkpoints above the limit. The caller
// holds the operation lock.
func (m *manager) settleApplyCheckpoint(e *entry, cp *Checkpoint, applied int) {
	if cp == nil || lockCheckpoints(m.ctx, e) != nil {
		return
	}
	defer unlockCheckpoints(e)
	sb, _ := m.snapshot(e)
	if applied > 0 {
		m.pruneCheckpoints(e, sb)
		return
	}
	f, xerr := m.findCheckpoint(e, cp.ID)
	if xerr != nil {
		return
	}
	if err := m.removeCheckpoints(e, sb, false, f); err != nil {
		m.log.Warn("cannot remove the checkpoint of an apply that changed nothing", "sandbox", sb.Name, "err", asError(err, CodeInternal).Message)
	}
}
