package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/docker/sandbox-kit-spec/v3/resolve"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/gitsnap"
	"github.com/itbm-labs/sandpit/internal/modelserver"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Forks.
//
// A fork is a new sandbox that starts from the disk of another sandbox: the
// state of now, or the state of a checkpoint. It has the settings of its
// source: the agent, the mode, the backend, the template, the limits, the
// mounts, the environment, the model server, the kits, the policy rules, the
// restart policy and the idle timeout. It gets its own credential
// placeholders, and no published port, no kit volume, no secret of the scope of
// its source, no conversations in the history (history.go), no usage counters
// and no AutoRemove. The conversations on the disk are a part of the copy, so
// the agent of the fork can go on with them.
//
// The steps:
//
//  1. Copy the disk to .fork-<id> in paths.CheckpointsDir, and the workspace
//     to the Git repository of the source when the fork gets a folder of its
//     own. A running source runs on, as with a checkpoint.
//  2. Make the sandbox with createWith, as an import does, and fill its
//     folder.
//  3. Run the create (runCreate). It moves the copy of the disk to its place
//     before it records the template, so that a sandbox with no error always
//     has its disk.
//
// A stop of the daemon in step 1 leaves a staging folder, which the next
// start removes. In the steps 2 and 3, it leaves a sandbox in the error
// state, as with each create. The source never changes.

const (
	// forkStagePrefix starts the names of the staging folders of forks in
	// paths.CheckpointsDir.
	forkStagePrefix = ".fork-"
	// forkSuffix is the end of the default name of a fork.
	forkSuffix = "-fork"
	// maxPackedRefs limits the part of the file packed-refs that the
	// manager reads.
	maxPackedRefs = 64 << 20
)

// ForkRequest is the request of Fork.
type ForkRequest struct {
	// Sandbox is the name or the ID of the source.
	Sandbox string
	// Name is the name of the new sandbox. Empty means "<source>-fork",
	// with a short suffix if the name is taken.
	Name string
	// Checkpoint is the ID or the name of a checkpoint of the source, or
	// CheckpointLatest. Empty or CheckpointCurrent means the state of now.
	Checkpoint string
	// Workspace gives the fork a folder of its own on the host: an absolute
	// path that does not exist, or an empty folder. The fork copies the
	// files of the workspace to it. Only for a source in direct or review
	// mode.
	Workspace string
	// Worktree gives the fork a new Git worktree with this new branch, next
	// to the repository of the workspace, and copies the files of the
	// workspace to it. Only for a source in direct or review mode.
	Worktree string
	// WorktreeAllowed is as in CreateRequest.
	WorktreeAllowed func(workspace.Info) bool
	// MCPServers are the names of the MCP servers that only the source has.
	// The fork does not get them, and a warning names them.
	MCPServers []string
	// Start starts the new sandbox.
	Start bool
}

// ForkSource tells from which sandbox a fork comes. The source can be gone.
type ForkSource struct {
	// ID and Name are the ID and the name of the source.
	ID   string `json:"id"`
	Name string `json:"name"`
	// Checkpoint is the ID of the checkpoint of the source, or "" for the
	// state at the time of the fork.
	Checkpoint string `json:"checkpoint,omitempty"`
}

// forkCreate is what a fork adds to moveCreate.
type forkCreate struct {
	// docker is the Docker Engine setting of the source.
	docker bool
	// def is the definition of the agent of the source, or nil for a
	// built-in agent. The agent file can have changed since then.
	def *agentdef.Definition
	// place moves the copy of the disk to its place. runCreate calls it.
	place func(context.Context) error
}

// Fork starts an operation of the kind OpFork, which makes a new sandbox
// from the disk of another one. Operation.Target is the name of the new
// sandbox. The source stays as it is. When the source runs, it cannot write
// for the last step of the copy.
//
// The error codes before the operation starts: CodeInvalid for a bad name,
// a checkpoint with no disk, and a workspace that does not fit the mode,
// CodeNotFound for an unknown sandbox or checkpoint, CodeConflict for a name
// in use, for a source that is being created or removed, and for a folder or
// a branch that exists, CodeNotImplemented for a backend that cannot copy a
// disk, and CodeUnavailable when the backend or the template of the source
// is not available.
func (m *Manager) Fork(ctx context.Context, req ForkRequest) (*Operation, error) {
	return m.impl.fork(ctx, req)
}

// forkPlan is a checked fork request.
type forkPlan struct {
	req ForkRequest
	src *entry
	// file is the checkpoint, or nil for the state of now.
	file *checkpointFile
	name string
	// release gives a reserved default name free.
	release func()
}

func errForkName(name string) *Error {
	return newError(CodeConflict, "Give another name: sandpit fork SANDBOX NAME.", "the name %s is taken", name)
}

func (m *manager) fork(_ context.Context, req ForkRequest) (*Operation, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	src, xerr := m.lookup(req.Sandbox)
	if xerr != nil {
		return nil, xerr
	}
	p := &forkPlan{req: req, src: src, name: req.Name, release: func() {}}
	if req.Checkpoint != "" && req.Checkpoint != CheckpointCurrent {
		if p.file, xerr = m.findCheckpoint(src, req.Checkpoint); xerr != nil {
			return nil, xerr
		}
	}
	sb, _ := m.snapshot(src)
	if xerr := m.checkFork(sb, p); xerr != nil {
		return nil, xerr
	}
	if p.name != "" {
		if err := validateName(p.name); err != nil {
			return nil, errInvalid("Use 2 to 63 letters, digits, hyphens and periods.", "%v", err)
		}
		m.mu.Lock()
		taken := m.byName[p.name] != nil
		m.mu.Unlock()
		if taken {
			return nil, errForkName(p.name)
		}
	} else if p.name, p.release, xerr = m.reserveForkName(sb.Name); xerr != nil {
		return nil, xerr
	}
	op, err := m.runOp(OpFork, p.name, p.name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		defer p.release()
		return m.runFork(ctx, opID, p)
	})
	if err != nil {
		p.release()
	}
	return op, err
}

// reserveForkName returns the default name of a fork of the sandbox source.
// No other default name is the same until release runs.
func (m *manager) reserveForkName(source string) (name string, release func(), xerr *Error) {
	base := strings.TrimSuffix(source, forkSuffix)
	if n := maxNameLen - len(forkSuffix) - 5; len(base) > n { // 5: withSuffix
		base = strings.TrimRight(base[:n], "-.")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	name, xerr = m.allocNameLocked(base + forkSuffix)
	if xerr != nil {
		return "", nil, errForkName(base + forkSuffix)
	}
	m.reserved[name] = true
	return name, func() {
		m.mu.Lock()
		delete(m.reserved, name)
		m.mu.Unlock()
	}, nil
}

// checkFork refuses a fork that cannot work.
func (m *manager) checkFork(sb *Sandbox, p *forkPlan) *Error {
	if sb.Helper != nil {
		return newError(CodeConflict, "Fork its parent sandbox. The fork makes a helper at the first use of its MCP server.",
			"sandbox %s is an MCP helper sandbox, which cannot have a fork", sb.Name)
	}
	if xerr := checkCheckpointState(sb); xerr != nil {
		return xerr
	}
	if _, xerr := m.snapshotter(sb); xerr != nil {
		return xerr
	}
	if f := p.file; f != nil {
		if f.Checkpoint.Disk == nil {
			return errInvalid("Use a checkpoint with a disk, or leave the checkpoint out to fork the state of now.",
				"checkpoint %s has no disk, so it cannot make a fork", checkpointLabel(f.Checkpoint))
		}
		if xerr := checkDiskFits(sb, f); xerr != nil {
			return xerr
		}
	}
	if _, err := m.tpl.Get(sb.Template.Digest); err != nil {
		return newError(CodeUnavailable, "Start the sandbox, then try again: sandpit start "+sb.Name,
			"the template of sandbox %s is not on this host", sb.Name)
	}
	return m.checkForkWorkspace(sb, p.req)
}

// checkForkWorkspace checks the folder that a fork request asks for.
func (m *manager) checkForkWorkspace(sb *Sandbox, req ForkRequest) *Error {
	if req.Workspace == "" && req.Worktree == "" {
		return nil
	}
	if req.Workspace != "" && req.Worktree != "" {
		return errInvalid("Give one of them.", "a fork cannot have a new folder and a new worktree")
	}
	if !hostWorkspace(sb) {
		hint := ""
		if sb.Mode == ModeClone {
			hint = "The fork has its own copy of the clone. Leave --workspace and --worktree out."
		}
		return errInvalid(hint, "sandbox %s is in %s mode, so its fork has no workspace on the host", sb.Name, sb.Mode)
	}
	src, xerr := m.workspaceFolder(sb)
	if xerr != nil {
		return xerr
	}
	if req.Worktree != "" {
		return m.checkForkWorktree(src, req.Worktree)
	}
	dir, _, xerr := m.forkFolder(src, req.Workspace)
	if xerr != nil {
		return xerr
	}
	if xerr := m.checkSensitive(CreateRequest{}, dir, nil); xerr != nil {
		xerr.Hint = "Give another folder."
		return xerr
	}
	return nil
}

// checkForkWorktree checks the branch of a new worktree for a fork. The fork
// writes files to the worktree, so the branch and the worktree must be new.
func (m *manager) checkForkWorktree(src, branch string) *Error {
	if !plausibleBranch(branch) {
		return errInvalid("Check the branch name.", "invalid branch name %q", cleanText(branch, 128))
	}
	ws, xerr := m.inspectWorkspace(src)
	if xerr != nil {
		return xerr
	}
	if xerr := checkWorktreeRepo(ws); xerr != nil {
		return xerr
	}
	if top, err := realpath.Eval(ws.WorkTree); err != nil || top != ws.RealPath {
		return errInvalid("Give the fork a new folder with --workspace.",
			"the workspace %s is a part of the Git work tree %s, so its fork cannot have a worktree", ws.Path, ws.WorkTree)
	}
	const hint = "Use the name of a new branch."
	if hasBranch(ws, branch) {
		return newError(CodeConflict, hint, "the branch %q exists already", branch)
	}
	if _, err := os.Lstat(predictWorktree(ws, branch)); !errors.Is(err, fs.ErrNotExist) {
		return newError(CodeConflict, hint, "the worktree folder of the branch %q exists already", branch)
	}
	return nil
}

// hasBranch tells if the repository of ws has the branch. It reads the
// Git files and runs no git command. A repository in another format than
// "files" gives false: the fork then warns about the commit of the branch.
func hasBranch(ws workspace.Info, branch string) bool {
	common := ws.CommonDir
	if common == "" {
		common = ws.GitDir
	}
	if fi, err := os.Lstat(filepath.Join(common, "refs", "heads", filepath.FromSlash(branch))); err == nil && !fi.IsDir() {
		return true
	}
	f, err := os.Open(filepath.Join(common, "packed-refs"))
	if err != nil {
		return false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > maxPackedRefs {
		return false
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 64<<10)
	for sc.Scan() {
		if _, ref, ok := strings.Cut(sc.Text(), " "); ok && ref == "refs/heads/"+branch {
			return true
		}
	}
	return false
}

// forkFolder checks the new folder dir of a fork of a sandbox with the
// workspace src, and returns its path. exists tells that the folder is there
// and is empty.
func (m *manager) forkFolder(src, dir string) (path string, exists bool, xerr *Error) {
	if !isHostAbsClean(dir) || filepath.Dir(dir) == dir {
		return "", false, errInvalid("Give an absolute path.", "the folder %q for the fork is not a clean absolute path", cleanText(dir, 256))
	}
	parent, err := realpath.Eval(filepath.Dir(dir))
	if err != nil {
		return "", false, errInvalid("Make it first.", "the folder %s does not exist", filepath.Dir(dir))
	}
	path = filepath.Join(parent, filepath.Base(dir))
	if within(path, src) {
		return "", false, errInvalid("Give a folder outside the workspace.", "the folder %s for the fork is in the workspace %s of its source", dir, src)
	}
	if xerr := m.checkProtected(path); xerr != nil {
		return "", false, xerr
	}
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return path, false, nil
	case err != nil:
		return "", false, errInvalid("", "cannot read the folder %s: %s", dir, cleanText(err.Error(), maxErrText))
	}
	if fi.IsDir() {
		var ents []string
		if d, err := os.Open(path); err == nil {
			ents, _ = d.Readdirnames(1)
			d.Close()
		} else {
			return "", false, errInvalid("", "cannot read the folder %s: %s", dir, cleanText(err.Error(), maxErrText))
		}
		if len(ents) == 0 {
			return path, true, nil
		}
	}
	return "", false, newError(CodeConflict, "Give a new folder or an empty folder.", "the folder %s for the fork is not empty", dir)
}

// forkRun is one fork.
type forkRun struct {
	m        *manager
	p        *forkPlan
	sb       *Sandbox // the source
	id       string   // of the new sandbox
	stage    string
	progress func(string)
	warnings []string

	// The state that belongs to the disk.
	review     *review.State
	cloneReady bool
	kits       *moveKitSpec

	// copyOf is the name of the copy of the workspace in the repository of
	// the source, and store is that repository. They are for a fork with a
	// folder of its own.
	store  *gitsnap.Store
	copyOf string
	files  *WorkspaceCopy
	temp   []string
	// made is the folder that the fork made, or "".
	made string
}

// runFork does the work of a fork.
func (m *manager) runFork(ctx context.Context, opID string, p *forkPlan) (*Sandbox, *templates.Template, error) {
	r := &forkRun{m: m, p: p, progress: m.progress(opID, p.name)}
	sb, _ := m.snapshot(p.src)
	// The template stays in the store, also when the source goes away.
	_, release, err := m.tpl.Acquire(ctx, sb.Template.Digest)
	if err != nil {
		return nil, nil, newError(CodeUnavailable, "Start the sandbox, then try again: sandpit start "+sb.Name,
			"the template of sandbox %s is not on this host", sb.Name)
	}
	defer release()
	m.mu.Lock()
	r.id = m.allocIDLocked()
	m.mu.Unlock()
	r.stage = filepath.Join(m.paths.CheckpointsDir(), forkStagePrefix+r.id)
	defer func() { m.removeCheckpointDir(context.WithoutCancel(m.ctx), sb.Backend, r.stage) }()

	mv, err := r.make(ctx, opID)
	if err != nil {
		return nil, nil, err
	}
	// From here on, runCreate removes the new sandbox when it fails, and
	// releases its operation lock.
	out, _, err := m.runCreate(ctx, mv.e, mv.plan, opID)
	if err != nil && out == nil {
		r.removeFolder()
		return nil, nil, err
	}
	m.log.Info("sandbox forked", "sandbox", p.name, "id", r.id, "source", r.sb.Name, "checkpoint", r.checkpoint())
	return out, nil, err
}

func (r *forkRun) checkpoint() string {
	if r.p.file != nil {
		return r.p.file.Checkpoint.ID
	}
	return ""
}

// make copies the state of the source and makes the new sandbox. On
// success, the caller holds the operation lock of the new sandbox.
func (r *forkRun) make(ctx context.Context, opID string) (mv *moveCreate, err error) {
	m, src := r.m, r.p.src
	opctx := ctx
	unlock := func() {}
	if r.p.file == nil {
		// The state of now: no start, stop or apply changes the disk during
		// the copy.
		if err := lockEntry(ctx, src); err != nil {
			return nil, asError(err, CodeUnavailable)
		}
		unlock = sync.OnceFunc(func() { unlockEntry(src) })
		defer unlock()
		if xerr := m.checkGone(src); xerr != nil {
			return nil, xerr
		}
	}
	ctx, release, err := m.sharedCheckpoints(ctx, src)
	if err != nil {
		return nil, err
	}
	defer release()
	r.sb, _ = m.snapshot(src)
	cctx, done := ctx, func() {}
	defer func() {
		removed := errors.Is(context.Cause(ctx), errPullRemoved) || errors.Is(context.Cause(cctx), errPullRemoved)
		if err != nil && removed && opctx.Err() == nil {
			err = newError(CodeConflict, "", "the fork stopped, because sandbox %s is being removed", r.sb.Name)
		}
	}()
	if r.p.file == nil {
		// A forced remove of the source waits for the operation lock, so it
		// ends the copy in another way than sharedCheckpoints.
		c, d, ok := m.stopOnRemove(ctx, src)
		if !ok {
			return nil, newError(CodeConflict, "", "sandbox %s is being removed", r.sb.Name)
		}
		cctx, done = c, sync.OnceFunc(d)
		defer done()
		if err := m.resumeRestore(cctx, src); err != nil {
			return nil, err
		}
		r.sb, _ = m.snapshot(src)
	} else if r.p.file, err = r.sameCheckpoint(); err != nil {
		return nil, err
	}
	if xerr := m.checkFork(r.sb, r.p); xerr != nil {
		return nil, xerr
	}
	defer r.dropTemp()
	if err := r.copy(cctx); err != nil {
		return nil, err
	}
	// The source can start, stop and change now. Its checkpoint lock guards
	// the copy of its workspace.
	done()
	cctx = ctx
	unlock()
	m.step("fork-staged")
	if mv, err = r.create(ctx, opctx); err != nil {
		r.removeFolder()
		return nil, err
	}
	return mv, nil
}

// sameCheckpoint returns the checkpoint of the request again, after the fork
// took the checkpoint lock.
func (r *forkRun) sameCheckpoint() (*checkpointFile, error) {
	f, xerr := r.m.findCheckpoint(r.p.src, r.p.file.Checkpoint.ID)
	if xerr != nil {
		return nil, xerr
	}
	return f, nil
}

// copy copies the disk and, when the fork gets a folder of its own, the
// workspace. The caller holds the checkpoint lock of the source, and also
// its operation lock when the fork is of the state of now.
func (r *forkRun) copy(ctx context.Context) error {
	m, sb, src := r.m, r.sb, r.p.src
	snap, xerr := m.snapshotter(sb)
	if xerr != nil {
		return xerr
	}
	if err := os.MkdirAll(m.paths.CheckpointsDir(), 0o700); err != nil {
		return newError(CodeInternal, "", "cannot make the folder of the fork: %s", cleanText(err.Error(), maxErrText))
	}
	if err := os.Mkdir(r.stage, 0o700); err != nil {
		return newError(CodeInternal, "", "cannot make the folder of the fork: %s", cleanText(err.Error(), maxErrText))
	}
	own := r.p.req.Workspace != "" || r.p.req.Worktree != ""
	disk := filepath.Join(r.stage, checkpointDiskDir)
	f := r.p.file
	phase := ""
	if f != nil {
		dir := filepath.Join(m.paths.SandboxCheckpointsDir(sb.ID), f.Checkpoint.ID)
		r.cloneReady, phase = f.CloneReady, f.KitPhase
		if sb.Mode == ModeReview {
			r.review = m.readCopiedReview(dir, sb.Name)
			m.copyBase(dir, r.stage, r.review)
		}
		if xerr := m.checkpointSpace(sb, r.stage, func() int64 { return f.Checkpoint.Disk.Bytes }); xerr != nil {
			return xerr
		}
		r.progress("copying the disk of the checkpoint")
		if _, err := snap.CopySnapshot(ctx, filepath.Join(dir, checkpointDiskDir), disk,
			backend.SnapshotOptions{Progress: copyProgress(r.progress, f.Checkpoint.Disk.Bytes)}); err != nil {
			return diskCopyError(ctx, sb.Name, err)
		}
	} else {
		r.cloneReady = sb.Clone != nil && sb.Clone.Ready
		m.mu.Lock()
		if src.kit != nil {
			phase = src.kit.Phase
		}
		m.mu.Unlock()
		if sb.Mode == ModeReview {
			// Before the copy, as in newCheckpoint.
			st, err := m.copyReview(ctx, src, r.stage)
			if err != nil {
				return newError(CodeInternal, "", "cannot copy the review state of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
			}
			r.review = st
		}
		if xerr := m.checkpointSpace(sb, r.stage, func() int64 { return m.diskEstimate(ctx, src, sb) }); xerr != nil {
			return xerr
		}
		if _, err := m.copyDisk(ctx, src, sb, snap, disk, false, r.progress); err != nil {
			return err
		}
	}
	if own {
		if err := r.copyWorkspace(ctx); err != nil {
			return err
		}
	} else if sb.Mode == ModeDirect {
		w := fmt.Sprintf("Sandboxes %s and %s work on the same folder: %s. Each one sees and can overwrite the changes of the other. "+
			"To give a fork its own files, use --worktree BRANCH or --workspace FOLDER.", sb.Name, r.p.name, sb.Workspace)
		if f != nil && f.Checkpoint.Workspace != nil {
			w += " The folder has the files of now, not the files of the checkpoint."
		}
		r.warnings = append(r.warnings, w)
	}
	if sb.Kit != nil {
		return r.planKits(ctx, phase)
	}
	return nil
}

// copyWorkspace finds or makes the copy of the workspace of the source from
// which the fork fills its folder.
func (r *forkRun) copyWorkspace(ctx context.Context) error {
	m, sb := r.m, r.sb
	if f := r.p.file; f != nil {
		if f.Checkpoint.Workspace != nil {
			store, err := m.workspaceStore(ctx, sb)
			if err != nil {
				return workspaceCopyError(ctx, sb.Workspace, err)
			}
			r.store, r.copyOf, r.files = store, f.Checkpoint.ID, f.Checkpoint.Workspace
			return nil
		}
		r.warnings = append(r.warnings, fmt.Sprintf("Checkpoint %s has no copy of the workspace, so the fork has the files of now.", checkpointLabel(f.Checkpoint)))
	}
	name := "fork-" + r.id
	r.temp = append(r.temp, name)
	saved, snap, err := m.saveWorkspace(ctx, sb, name, workspaceOptions{progress: r.progress})
	if err != nil {
		return err
	}
	if n := len(snap.Skipped); n > 0 {
		r.warnings = append(r.warnings, "The fork does not have "+countPaths(n)+" of the workspace: "+pathList(snap.Skipped)+".")
	}
	if r.review != nil {
		root, err := os.OpenRoot(saved.dir)
		if err != nil {
			return workspaceCopyError(ctx, saved.dir, err)
		}
		r.review.CheckHidden(ctx, root)
		root.Close()
	}
	r.store, r.copyOf, r.files = saved.store, name, saved.copy
	return nil
}

// dropTemp removes the copies of the workspace that only the fork used. The
// caller holds the checkpoint lock of the source.
func (r *forkRun) dropTemp() {
	if len(r.temp) == 0 {
		return
	}
	if r.store != nil {
		if err := r.store.Delete(context.WithoutCancel(r.m.ctx), r.temp...); err != nil {
			r.m.log.Warn("cannot remove the workspace copy of a fork", "sandbox", r.sb.Name, "err", cleanText(err.Error(), maxErrText))
		}
	}
	// It waits for the checkpoint lock.
	r.m.goBackground(func() { r.m.cleanWorkspaceStore(r.p.src, r.sb, false) })
}

// planKits checks the kits of the source for the fork.
func (r *forkRun) planKits(ctx context.Context, phase string) error {
	m, sb := r.m, r.sb
	ext, xerr := m.kitExtension(r.p.src, sb)
	if xerr != nil {
		return xerr
	}
	ext.Phase = phase
	plan := &ImportPlan{}
	ks, err := m.planKits(ctx, &planner{p: plan}, ext, r.p.name, "")
	if err != nil {
		xerr := asError(err, CodeInternal)
		return newError(xerr.Code, kitRecreateHint(sb.Name), "the fork cannot use the kits of sandbox %s: %s", sb.Name, xerr.Message)
	}
	if xerr := planError(plan); xerr != nil {
		return xerr
	}
	m.mu.Lock()
	st := r.p.src.kit
	m.mu.Unlock()
	ks.fork, ks.opts = true, sb.Kit.Options.clone()
	if st != nil {
		surface := st.Surface
		ks.approved = &surface
	}
	r.kits = ks
	if lock, err := resolve.ParseLock([]byte(ext.Lock)); err == nil {
		if volumes, _ := kitStoragePaths(lock); len(volumes) > 0 {
			r.warnings = append(r.warnings, fmt.Sprintf("A fork has no copy of the kit volumes: %s.", pathsText(volumes, ks.private)))
		}
	}
	return nil
}

// create makes the new sandbox and gives it the state of the copy. opctx is
// the context of the operation. On success, the caller holds the operation
// lock of the new sandbox.
func (r *forkRun) create(ctx, opctx context.Context) (*moveCreate, error) {
	m, sb := r.m, r.sb
	req, rules, err := r.request()
	if err != nil {
		return nil, err
	}
	fc := &forkCreate{docker: sb.Docker != nil && *sb.Docker, def: sb.Definition}
	mv := &moveCreate{id: r.id, tplRef: sb.Template.Ref, digest: sb.Template.Digest, kits: r.kits != nil, fork: fc, shadowDirs: r.shadowDirs()}
	if sb.Mode == ModeMountless {
		mv.workdir = sb.Workdir
	}
	if _, err := m.createWith(ctx, req, mv); err != nil {
		return nil, err
	}
	e := mv.e
	if e == nil {
		return nil, newError(CodeInternal, "", "the fork of sandbox %s made no sandbox", sb.Name)
	}
	fail := func(err error) (*moveCreate, error) {
		m.rollback(e, mv.plan.drv, err)
		unlockEntry(e)
		return nil, err
	}
	m.publishState(r.id, r.p.name, string(StateCreating), "")
	snap, xerr := m.snapshotter(sb)
	if xerr != nil {
		return fail(xerr)
	}
	fc.place = func(ctx context.Context) error {
		return snap.PlaceSnapshot(context.WithoutCancel(ctx), r.id, filepath.Join(r.stage, checkpointDiskDir), "")
	}
	m.mu.Lock()
	e.sb.ForkedFrom = &ForkSource{ID: sb.ID, Name: sb.Name, Checkpoint: r.checkpoint()}
	if e.sb.Clone != nil {
		e.sb.Clone.Ready = r.cloneReady
		if sb.Clone != nil && r.cloneReady {
			e.sb.Clone.Start, e.sb.Clone.Origin, e.sb.Clone.Unchecked = sb.Clone.Start, sb.Clone.Origin, true
			e.sb.CopiedFiles = r.src().CopiedFiles
		}
	}
	if r.review != nil {
		e.review = r.review
		e.sb.Review = reviewSummary(r.review)
	}
	m.mu.Unlock()
	err = m.save(e) // makes the data folder
	if err == nil && r.review != nil {
		m.copyBase(r.stage, m.paths.SandboxDataDir(r.id), r.review)
		err = m.saveReview(r.id, r.review)
	}
	if err != nil {
		return fail(newError(CodeInternal, "", "cannot write the state of sandbox %s: %s", r.p.name, cleanText(err.Error(), maxErrText)))
	}
	m.step("fork-created")
	// A forced remove of the new sandbox stops the long steps.
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return fail(newError(CodeConflict, "", "sandbox %s is being removed", r.p.name))
	}
	defer done()
	if r.store != nil {
		if err := r.fillWorkspace(cctx, e); err != nil {
			return fail(err)
		}
		m.step("fork-workspace")
		if err := r.setStartDir(e); err != nil {
			return fail(newError(CodeInternal, "", "cannot write the state of sandbox %s: %s", r.p.name, cleanText(err.Error(), maxErrText)))
		}
	}
	warnings, err := m.addMovedRules(r.p.name, rules)
	if err != nil {
		xerr := *asError(err, CodeInternal)
		xerr.Hint = "Correct the rules of sandbox " + sb.Name + ", then try again."
		return fail(&xerr)
	}
	r.warnings = append(r.warnings, warnings...)
	if r.kits != nil {
		cp, err := m.composeMovedKits(cctx, e, r.kits, r.progress)
		if err != nil {
			return fail(err)
		}
		if err := m.createMovedKits(opctx, e, r.kits, cp); err != nil {
			return fail(err)
		}
	}
	m.mu.Lock()
	e.sb.Warnings = append(e.sb.Warnings, r.warnings...)
	m.mu.Unlock()
	return mv, nil
}

// request returns the create request of the fork, and the rules of its
// scope. It makes the new folder of the workspace.
func (r *forkRun) request() (CreateRequest, []policy.Rule, error) {
	m, sb := r.m, r.src()
	own := r.p.req.Workspace != "" || r.p.req.Worktree != ""
	req := CreateRequest{
		Agent:     sb.Agent,
		Name:      r.p.name,
		Workspace: sb.Workspace,
		Mode:      sb.Mode,
		Backend:   sb.Backend,
		Resources: sb.Resources,
		Env:       maps.Clone(sb.Env),
		AgentArgs: slices.Clone(sb.AgentArgs),
		Start:     r.p.req.Start,
		Display:   sb.Display,
		NoMCP:     sb.NoMCP,
		Accounts:  maps.Clone(sb.Accounts),

		NoCredentials: sb.NoCredentials,
		NoPersonal:    sb.NoPersonal,
		AgentConfig:   copyBool(sb.AgentConfig),
		RestartPolicy: sb.RestartPolicy,
		IdleTimeout:   sb.IdleTimeout,
		Ask:           &sb.Ask,
		Model:         &ModelRequest{Provider: modelserver.None},
		// The user accepted the folders for the source, and checkFork checked
		// the new folder.
		AllowSensitive: true,
	}
	if c := sb.Model; c != nil {
		req.Model = &ModelRequest{Provider: c.Provider, Name: c.Name, BaseURL: c.BaseURL, Context: c.Context}
	}
	if sb.Mode == ModeMountless {
		req.Workspace = ""
	}
	if _, ok := r.startDir(); !own || !ok {
		req.Workdir = sb.StartDir
	}
	if c := sb.Clone; c != nil {
		origin := !c.NoOrigin
		req.CloneOrigin = &origin
		if !r.cloneReady {
			req.Include, req.IncludeUncommitted = slices.Clone(c.Include), c.IncludeUncommitted
		}
	}
	if sb.SSHAgent != nil {
		c := *sb.SSHAgent
		c.Keys = slices.Clone(c.Keys)
		req.SSHAgent = &c
	}
	for k, v := range sb.Labels {
		if !strings.HasPrefix(k, envLabelPrefix) && !strings.HasPrefix(k, taskLabelPrefix) {
			if req.Labels == nil {
				req.Labels = map[string]string{}
			}
			req.Labels[k] = v
		}
	}
	if sb.Caches != nil {
		req.Caches, req.CacheScope = slices.Clone(sb.Caches.Names), sb.Caches.Scope
	}
	if hostWorkspace(sb) {
		for _, s := range sb.Shadows {
			name := strings.TrimPrefix(s, sb.Workdir+"/")
			if sb.isShadowFile(s) {
				name += shadowFileSuffix
			}
			req.Shadows = append(req.Shadows, name)
		}
	}
	for _, mt := range extraMounts(sb) {
		req.Mounts = append(req.Mounts, backend.Mount{Source: mt.Source, Destination: mt.Destination, ReadOnly: mt.ReadOnly, Review: mt.Review})
	}
	if n := len(sb.Ports); n > 0 {
		var ports []string
		for _, p := range sb.Ports {
			ports = append(ports, p.HostAddr().String())
		}
		r.warnings = append(r.warnings, fmt.Sprintf("The fork does not publish the ports of sandbox %s: %s. Publish a port with: sandpit port publish %s PORT",
			sb.Name, listNames(ports), r.p.name))
	}
	if _, _, own, xerr := m.secretNames(sb); xerr != nil {
		r.warnings = append(r.warnings, xerr.Message+".")
	} else if len(own) > 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("The fork does not have the secrets that only sandbox %s has: %s. Set a secret with: sandpit secret set NAME --sandbox %s",
			sb.Name, listNames(own), r.p.name))
	}
	if names := r.p.req.MCPServers; len(names) > 0 {
		r.warnings = append(r.warnings, fmt.Sprintf("The fork does not have the MCP servers that only sandbox %s has: %s. Add a server with: sandpit mcp add NAME --sandbox %s",
			sb.Name, listNames(names), r.p.name))
	}
	rules, _ := moveRules(m.scopeRules(sb.Name), r.p.name)
	switch {
	case r.p.req.Worktree != "":
		req.Worktree, req.WorktreeAllowed = r.p.req.Worktree, r.p.req.WorktreeAllowed
	case r.p.req.Workspace != "":
		src, xerr := m.workspaceFolder(sb)
		if xerr != nil {
			return req, nil, xerr
		}
		dir, exists, xerr := m.forkFolder(src, r.p.req.Workspace)
		if xerr != nil {
			return req, nil, xerr
		}
		if !exists {
			if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // A workspace is a folder of the user.
				return req, nil, newError(CodeInternal, "", "cannot make the folder %s: %s", dir, cleanText(err.Error(), maxErrText))
			}
			r.made = dir
		}
		req.Workspace = dir
	}
	return req, rules, nil
}

// src returns the source with the settings that wait for its next start: the
// fork gets them at its first start.
func (r *forkRun) src() *Sandbox {
	sb := cloneSandbox(r.sb)
	sb.applyPending()
	return sb
}

// shadowDirs returns moveCreate.shadowDirs: the copy of the disk has the
// folders and files shadow/<n> of the source.
func (r *forkRun) shadowDirs() []string {
	sb := r.src()
	if !hostWorkspace(sb) {
		return nil
	}
	dirs := exportShadowDirs(sb)
	if dirs == nil {
		dirs = slices.Clone(sb.Shadows)
	}
	for i, d := range dirs {
		dirs[i] = strings.TrimPrefix(d, sb.Workdir+"/")
	}
	return dirs
}

// startDir returns the start folder of the source relative to its workspace. ok
// is false when it is not in the workspace.
func (r *forkRun) startDir() (rel string, ok bool) {
	if r.sb.StartDir == r.sb.Workdir {
		return "", true
	}
	return strings.CutPrefix(r.sb.StartDir, r.sb.Workdir+"/")
}

// setStartDir gives the new sandbox e, which has a folder of its own, the start
// folder of the source. The folder is there only after fillWorkspace.
func (r *forkRun) setStartDir(e *entry) error {
	rel, ok := r.startDir()
	if !ok || rel == "" || r.sb.StartDir == "" {
		return nil
	}
	nsb, _ := r.m.snapshot(e)
	guest := path.Join(nsb.Workdir, rel)
	shadow := slices.ContainsFunc(nsb.Shadows, func(s string) bool { return !nsb.isShadowFile(s) && guestWithin(guest, s) })
	if !shadow && !isHostFolder(nsb.Mounts[0].Source, rel) {
		r.warnings = append(r.warnings, fmt.Sprintf("The fork does not have the folder %s, so the agent starts in the workspace.", cleanText(rel, 256)))
		return nil
	}
	r.m.mu.Lock()
	e.sb.StartDir = guest
	r.m.mu.Unlock()
	return r.m.save(e)
}

// removeFolder removes the folder that a fork made before it failed. A
// worktree stays, as with a create that fails: it has a branch.
func (r *forkRun) removeFolder() {
	if r.made == "" {
		return
	}
	if err := os.RemoveAll(r.made); err != nil {
		r.m.log.Warn("cannot remove the folder of a fork that failed", "dir", r.made, "err", cleanText(err.Error(), maxErrText))
	}
	r.made = ""
}

// fillWorkspace copies the files of the source to the workspace of the new
// sandbox e. The caller holds the checkpoint lock of the source.
func (r *forkRun) fillWorkspace(ctx context.Context, e *entry) error {
	nsb, _ := r.m.snapshot(e)
	dir, xerr := r.m.workspaceFolder(nsb)
	if xerr != nil {
		return xerr
	}
	fail := func(err error) error {
		xerr := *asError(workspaceCopyError(ctx, dir, err), CodeInternal)
		if r.made == "" {
			xerr.Hint = strings.TrimSpace("The folder " + dir + " keeps the files that the fork copied. Remove it before you try again. " + xerr.Hint)
		}
		return &xerr
	}
	r.progress("copying the workspace to " + dir)
	name := "fork-" + r.id + "-new"
	r.temp = append(r.temp, name)
	now, err := r.store.Save(ctx, name, dir, gitsnap.SaveOptions{Exclude: workspaceExclude(nsb)})
	if err != nil {
		return fail(err)
	}
	next := 1000
	res, err := r.store.Restore(ctx, dir, now, r.copyOf, gitsnap.RestoreOptions{NewFolder: true, Progress: func(done, total int) {
		if done >= next {
			next = done + 1000
			r.progress(fmt.Sprintf("copying the workspace: %d of %d files", done, total))
		}
	}})
	if err != nil {
		return fail(err)
	}
	if n := len(res.Kept); n > 0 {
		r.warnings = append(r.warnings, "The fork does not have "+countPaths(n)+" of the workspace: "+pathList(res.Kept)+".")
	}
	if r.review != nil {
		if err := r.rehostReview(ctx, e, dir); err != nil {
			return fail(err)
		}
	}
	if r.p.req.Worktree != "" && r.files.Head != "" && now.Head != r.files.Head {
		r.warnings = append(r.warnings, fmt.Sprintf("The files of the fork are from the commit %s, and its branch starts at another commit. "+
			"So git status in %s also shows the difference between these commits.", r.files.Head[:min(len(r.files.Head), 12)], dir))
	}
	return nil
}

// rehostReview fits the review state of the new sandbox e to its new workspace
// folder dir. The files in it are the files that the source started from, but
// with new times.
func (r *forkRun) rehostReview(ctx context.Context, e *entry, dir string) error {
	files, err := r.store.Load(ctx, r.copyOf)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	st := r.review.Clone()
	st.Rehost(ctx, root, func(p string) bool { return files.Missing(p) != "" })
	if err := ctx.Err(); err != nil {
		return err
	}
	r.m.updateReview(e, r.review, st)
	r.review = st
	return nil
}
