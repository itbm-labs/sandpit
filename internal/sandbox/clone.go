package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Clone mode: the read-only source, the remote of the host repository and
// the clone at the first start. See the package documentation.

const (
	// cloneSourceParent is the guest folder of cloneSourceDir. No mount
	// can cover it.
	cloneSourceParent = "/run/sandbox"
	// cloneSourceDir is the guest path of the read-only host repository.
	cloneSourceDir = cloneSourceParent + "/source"
	// cloneRemotePrefix starts the name of the remote in the host
	// repository.
	cloneRemotePrefix = "sandpit-"
	// cloneURLPrefix starts the URL of that remote. Git runs
	// git-remote-sandpit for it.
	cloneURLPrefix = "sandpit::"
	// cloneOrigin is the name of the remote of the clone in the guest for
	// the host repository. The remote origin is in cloneorigin.go.
	cloneOrigin = "source"
	// cloneTimeout limits the clone at the first start.
	cloneTimeout = 10 * time.Minute
	// cloneStopWait is the time that git clone gets after SIGTERM. Git
	// removes the files of a clone that it did not finish.
	cloneStopWait = 10 * time.Second
	// remoteTimeout limits a change of the remote of the host repository.
	remoteTimeout = time.Minute
	// cloneExecID is the guest exec of git clone. The ID stays the same,
	// so that a manager finds the clone of an earlier daemon in the same
	// boot of the guest. The exec API cannot give it, because a daemon
	// exec ID ends with 12 hex digits or "agent".
	cloneExecID = "sandpit-clone"
	// cloneCheckExecID is the guest exec that looks for a clone of an
	// earlier boot.
	cloneCheckExecID = "sandpit-clone-check"
	// maxCloneOutput is the number of bytes at the end of the output of
	// git that the manager keeps.
	maxCloneOutput = 8 << 10
	// maxCloneLines is the number of lines at the end of the output of
	// git that an error message shows.
	maxCloneLines = 3
)

// cloneVolatileDirs are guest folders with a tmpfs: gVisor mounts a tmpfs
// on an empty /tmp, and the microVM guest mounts one on /run. A clone in
// them would be lost at each stop, so clone mode refuses a workspace there.
// Tests change it.
var cloneVolatileDirs = []string{"/tmp", "/run"}

// cloneRemote returns the name of the remote of the sandbox name in the
// host repository.
func cloneRemote(name string) string { return cloneRemotePrefix + name }

// cloneURL returns the URL of the remote of the sandbox name.
func cloneURL(name string) string { return cloneURLPrefix + name }

// needsClone tells if the next start of sb must make its clone.
func needsClone(sb *Sandbox) bool { return sb.Mode == ModeClone && sb.Clone != nil && !sb.Clone.Ready }

// checkCloneState checks the clone state of a state file.
func checkCloneState(sb *Sandbox) error {
	if sb.Mode != ModeClone {
		if sb.Clone != nil {
			return errors.New("a sandbox that is not in clone mode has a clone state")
		}
		return nil
	}
	c := sb.Clone
	switch {
	case !isHostAbsClean(sb.Workspace):
		return errors.New("a sandbox in clone mode needs an absolute workspace path")
	case c == nil:
		return errors.New("a sandbox in clone mode has no clone state")
	case c.Source != sb.Workspace:
		return errors.New("the clone source is not the workspace")
	case !isAbsClean(c.Path) || c.Path != sb.Workdir:
		return errors.New("the clone path is not the working folder")
	case c.Remote != cloneRemote(sb.Name):
		return errors.New("the clone remote does not have the name of the sandbox")
	case c.Start != "" && !workspace.ValidObjectID(c.Start):
		return errors.New("the first commit of the clone is not valid")
	}
	return checkCloneCounts(c)
}

// checkCloneWorkspace checks that the workspace is the top folder of a Git
// repository that a clone in the guest can read: a normal repository with
// a ".git" folder, or a linked worktree whose ".git" file gives an
// absolute path. It returns the main Git directory of a linked worktree,
// or "" for a normal repository.
//
// A submodule, a ".git" link and a separate Git folder are refused: the
// guest sees the workspace at another path, so a relative path or a link
// in it names another folder. A workspace in cloneVolatileDirs is refused
// too.
func checkCloneWorkspace(ws workspace.Info) (string, *Error) {
	const other = "Give the top folder of a Git repository, or use the mode direct."
	for _, d := range cloneVolatileDirs {
		if within(guestPath(ws.Path), d) {
			return "", errInvalid("Move the repository to a folder that is not in "+d+", for example in your home folder. Or use the mode direct.",
				"the clone of the workspace %s would be in %s, which is a tmpfs in the sandbox, so each stop would remove the clone", ws.Path, d)
		}
	}
	switch {
	case ws.GitDir == "" || ws.WorkTree == "":
		return "", errInvalid(other, "the workspace %s is not in a Git work tree, so clone mode cannot use it", ws.Path)
	case ws.WorkTree != ws.RealPath:
		return "", errInvalid("Use "+ws.WorkTree+" as the workspace, or use the mode direct.",
			"the workspace %s is a subfolder of the Git work tree %s, and clone mode needs the top folder", ws.Path, ws.WorkTree)
	}
	dotGit := filepath.Join(ws.RealPath, ".git")
	fi, err := os.Lstat(dotGit)
	if err != nil {
		return "", errInvalid(other, "cannot read %s: %s", dotGit, cleanText(err.Error(), maxErrText))
	}
	switch {
	case fi.IsDir() && ws.CommonDir == "":
		return "", nil
	case fi.Mode().IsRegular() && ws.CommonDir != "":
		common, ok := trustedCommonDir(ws)
		if !ok || common == "" {
			return "", newError(CodeForbidden, "Examine "+dotGit+".",
				"the Git files of the workspace name the main Git directory %s, but the workspace is not a linked worktree of it", ws.CommonDir)
		}
		b, err := readGitSmall(dotGit)
		if err != nil {
			return "", errInvalid(other, "cannot read %s: %s", dotGit, cleanText(err.Error(), maxErrText))
		}
		if p, _ := strings.CutPrefix(firstLine(b), "gitdir: "); !filepath.IsAbs(p) {
			return "", errInvalid("Make the worktree again with absolute paths (git worktree repair, with worktree.useRelativePaths off), or use the mode direct.",
				"the file %s gives a relative path, and the guest sees the workspace at another path", dotGit)
		}
		return common, nil
	}
	return "", errInvalid("Give the top folder of a normal repository or of a linked worktree, or use the mode direct.",
		"the Git folder of the workspace %s is a link, a separate Git folder or the Git folder of a submodule, and clone mode cannot use it", ws.Path)
}

// cloneMounts returns the mounts of a sandbox in clone mode, before the
// extra mounts: the workspace read-only at cloneSourceDir, and the main Git
// directory of a linked worktree read-only at its own path. The clone is
// on the sandbox disk at the workspace path, so an extra mount must not be
// at that path, in it or over it.
func (m *manager) cloneMounts(ws workspace.Info, extra []backend.Mount) ([]backend.Mount, *Error) {
	common, xerr := checkCloneWorkspace(ws)
	if xerr != nil {
		return nil, xerr
	}
	gws := guestPath(ws.Path)
	mounts := []backend.Mount{{Source: ws.RealPath, Destination: cloneSourceDir, ReadOnly: true}}
	if common != "" {
		real, err := realpath.Eval(common)
		if err != nil {
			return nil, errInvalid("Examine the linked worktree.", "cannot read the main Git directory %s: %s", common, cleanText(err.Error(), maxErrText))
		}
		if xerr := m.checkProtected(real); xerr != nil {
			return nil, xerr
		}
		dst := guestPath(common)
		if checkDestination(dst) != nil {
			return nil, errInvalid("Use the mode direct.", "the main Git directory %s of the workspace would cover a system folder of the sandbox", filepath.Clean(common))
		}
		if within(dst, gws) || within(gws, dst) {
			return nil, errInvalid("Use the mode direct.", "the main Git directory %s would cover the clone at %s", dst, gws)
		}
		mounts = append(mounts, backend.Mount{Source: real, Destination: dst, ReadOnly: true})
	}
	for i, mt := range extra {
		if within(mt.Destination, gws) || within(gws, mt.Destination) {
			return nil, errInvalid("Give the mount another guest path.",
				"mount %d: the guest path %s would cover the clone at %s", i+1, mt.Destination, gws)
		}
	}
	return mounts, nil
}

// mainGitDir returns the real path of the Git directory that has the
// config of the repository repo: the main Git directory of a linked
// worktree, or the Git directory. It returns "" when it cannot find it.
func mainGitDir(repo string) string {
	info, err := workspace.Inspect(repo)
	if err != nil {
		return ""
	}
	d := info.CommonDir
	if d == "" {
		d = info.GitDir
	}
	if d == "" {
		return ""
	}
	real, err := realpath.Eval(d)
	if err != nil {
		return ""
	}
	return real
}

// changeRepoConfig runs change, which changes the config of the host
// repository repo. Then it takes the config sums of the Git guards again
// (retakeConfigBaselines). One change runs at a time, so that two creates
// in clone mode for one repository do not fail on the lock file of its
// config, and each change sees the config of before.
func (m *manager) changeRepoConfig(repo string, change func(ctx context.Context) error) error {
	m.repoMu.Lock()
	defer m.repoMu.Unlock()
	dir := mainGitDir(repo)
	var before map[string]configSnap
	if dir != "" {
		before = snapshotConfigs(dir)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.ctx), remoteTimeout)
	err := change(ctx)
	cancel()
	if dir != "" {
		m.retakeConfigBaselines(dir, before)
	}
	return err
}

// addCloneRemote adds the remote of a sandbox in clone mode to the host
// repository: "git remote add --no-tags sandpit-<name> sandpit::<name>".
// A remote with that name and URL is used as it is.
//
// The repository can have branches of an earlier sandbox with the name, which
// removeCloneRemote kept. A fetch from the new sandbox would overwrite them,
// so they first get the name of another remote. addCloneRemote then returns a
// warning.
func (m *manager) addCloneRemote(ctx context.Context, sb *Sandbox) (string, *Error) {
	c := sb.Clone
	if c == nil {
		return "", nil
	}
	if strings.HasSuffix(c.Remote, ".lock") {
		return "", errInvalid("Give the sandbox another name with --name.", "the sandbox name %s cannot be part of the name of a Git remote", sb.Name)
	}
	if err := ctx.Err(); err != nil {
		return "", asError(err, CodeUnavailable)
	}
	// The change does not stop with the create: a rollback after it
	// removes the remote.
	warning := ""
	err := m.changeRepoConfig(c.Source, func(rctx context.Context) error {
		if err := workspace.AddRemote(rctx, c.Source, c.Remote, cloneURL(sb.Name)); err != nil {
			return err
		}
		name, moved, err := workspace.KeepRemoteRefs(rctx, c.Source, c.Remote)
		if err == nil && len(moved) > 0 {
			warning = fmt.Sprintf("The Git repository %s has commits of an earlier sandbox with the name %s that no branch of yours has. They are now in %s. %s",
				c.Source, sb.Name, branchList(name, moved), keptBranchHelp(c.Source, name, moved))
		}
		return err
	})
	var conflict *workspace.RemoteConflictError
	switch {
	case errors.As(err, &conflict):
		return "", newError(CodeConflict,
			fmt.Sprintf("Give the sandbox another name with --name. Or, if you do not use the remote, remove it: %s", gitCommand(c.Source, "remote", "remove", c.Remote)),
			"the Git repository %s has a remote %s with another URL", c.Source, c.Remote)
	case err != nil:
		return "", newError(CodeInternal, "Check the repository with: "+gitCommand(c.Source, "remote", "-v"),
			"cannot add the Git remote %s to %s: %s", c.Remote, c.Source, cleanText(err.Error(), maxErrText))
	}
	m.log.Info("added the Git remote of a sandbox in clone mode", "sandbox", sb.Name, "repo", c.Source, "remote", c.Remote)
	return warning, nil
}

// maxNamedBranches is the number of branches that branchList names.
const maxNamedBranches = 5

// branchList names the branches of a remote, for example "sandpit-x/main (2
// commits) and sandpit-x/fix (1 commit)".
func branchList(remote string, refs []workspace.RemoteRef) string {
	var parts []string
	for _, r := range refs[:min(len(refs), maxNamedBranches)] {
		parts = append(parts, fmt.Sprintf("%s/%s (%s)", remote, cleanText(r.Branch, 100), cloneinfo.Count(r.Commits, "commit", "commits")))
	}
	if n := len(refs) - len(parts); n > 0 {
		parts = append(parts, cloneinfo.Count(n, "more branch", "more branches"))
	}
	return cloneinfo.List(parts)
}

// keptBranchHelp tells how to use and how to delete the branches refs of
// remote, whose remote is gone.
func keptBranchHelp(repo, remote string, refs []workspace.RemoteRef) string {
	b := remote + "/" + refs[0].Branch
	return fmt.Sprintf("To merge a branch, run: %s. To delete it, run: %s", gitCommand(repo, "merge", b), gitCommand(repo, "branch", "-D", "-r", b))
}

// gitCommand returns a Git command in the repository repo for a message. The
// agent chooses the names of the branches, so each argument has quotes when it
// needs them.
func gitCommand(repo string, args ...string) string {
	return shellquote.Command(append([]string{"git", "-C", repo}, args...)...)
}

// removeCloneRemote removes the remote of a sandbox in clone mode from the
// host repository, but only when the remote still has the URL of the
// sandbox. It returns a warning when the remote stays, or "". It keeps the
// branches of the remote with commits that no other ref of the repository
// has, and kept tells it.
func (m *manager) removeCloneRemote(sb *Sandbox) (warning, kept string) {
	c := sb.Clone
	if c == nil {
		return "", ""
	}
	removed := false
	var refs []workspace.RemoteRef
	err := m.changeRepoConfig(c.Source, func(ctx context.Context) error {
		var err error
		removed, refs, err = workspace.RemoveRemote(ctx, c.Source, c.Remote, cloneURL(sb.Name))
		return err
	})
	if err == nil && len(refs) > 0 {
		kept = fmt.Sprintf("The commits of sandbox %s that you did not merge stay in %s, in %s. %s",
			sb.Name, c.Source, branchList(c.Remote, refs), keptBranchHelp(c.Source, c.Remote, refs))
	}
	var conflict *workspace.RemoteConflictError
	switch {
	case errors.As(err, &conflict):
		return fmt.Sprintf("The Git remote %s of %s stays, because its URL is not %s now. If you do not use it, remove it: %s",
			c.Remote, c.Source, cloneURL(sb.Name), gitCommand(c.Source, "remote", "remove", c.Remote)), ""
	case err != nil:
		return fmt.Sprintf("Sandpit cannot remove the Git remote %s of %s: %s. Remove it yourself: %s",
			c.Remote, c.Source, cleanText(err.Error(), maxErrText), gitCommand(c.Source, "remote", "remove", c.Remote)), ""
	}
	if removed {
		m.log.Info("removed the Git remote of a sandbox in clone mode", "sandbox", sb.Name, "repo", c.Source, "remote", c.Remote, "kept", len(refs))
	}
	return "", kept
}

// removeRemoteWarnings removes the remote of a sandbox in clone mode for
// Remove. It returns the warning of a remote that stays, and sends it as
// an alert. It also returns the texts of the work that the remove kept, and
// of the work that it deletes (cloneRemoveWarning).
func (m *manager) removeRemoteWarnings(sb *Sandbox) []string {
	var out []string
	if w := cloneRemoveWarning(sb); w != "" {
		out = append(out, w)
	}
	w, kept := m.removeCloneRemote(sb)
	if kept != "" {
		out = append(out, kept)
	}
	if w == "" {
		return out
	}
	m.log.Warn("the Git remote of a removed sandbox stays", "sandbox", sb.Name, "repo", sb.Clone.Source, "remote", sb.Clone.Remote)
	m.alert(sb.Name, events.AlertGitConfig, w, map[string]string{
		"sandbox": sb.Name, "repo": sb.Clone.Source, "remote": sb.Clone.Remote, "change": "remote-kept",
	})
	return append(out, w)
}

// cloneCommand returns the argv of the clone in the guest.
func cloneCommand(dst string) []string {
	return []string{"git", "-c", "safe.directory=" + cloneSourceDir, "clone", "--no-hardlinks", "--origin", cloneOrigin, "--", cloneSourceDir, dst}
}

// cloneCheckCommand returns the argv that tells if dst has a complete
// clone with a commit. It looks for no repository in the parent folders.
func cloneCheckCommand(dst string) []string {
	return []string{"git", "--git-dir=" + path.Join(dst, ".git"), "rev-parse", "--verify", "--quiet", "HEAD^{commit}"}
}

// cloneEnv is the environment of the git commands of the clone.
var cloneEnv = map[string]string{"LC_ALL": "C", "GIT_TERMINAL_PROMPT": "0"}

// errBootStopped is the cause of a start that a stop of the sandbox
// stopped while its kits started or its clone was made.
var errBootStopped = errors.New("the sandbox is being stopped")

// bootContext returns the context of the part of a start after the guest
// boots: the kit phases and the clone. They can take a long time, and the
// start holds the operation lock of e. So a stop and a forced remove, which
// wait for the lock, end the context, with the cause errBootStopped or
// errPullRemoved. The caller calls done at the end.
func (m *manager) bootContext(ctx context.Context, e *entry) (bctx context.Context, done func()) {
	bctx, cancel := context.WithCancelCause(ctx)
	m.mu.Lock()
	defer m.mu.Unlock()
	e.cancelBoot = cancel
	switch {
	case e.removeWanted:
		cancel(errPullRemoved)
	case e.stopWaits > 0:
		// A stop came before this part of the start.
		cancel(errBootStopped)
	}
	return bctx, func() {
		m.mu.Lock()
		e.cancelBoot = nil
		m.mu.Unlock()
		cancel(nil)
	}
}

// finishClone makes the clone of a sandbox that starts, then marks the
// clone as ready, gives the sandbox the state running and starts the agent
// session. The sandbox has the state starting and a runtime. The caller
// holds the operation lock.
//
// When the clone fails, finishClone stops the sandbox, which then has the
// state error. A stop during the clone, or a stop that waits for the
// operation lock, stops git, then the sandbox, which then has the state
// stopped. A forced remove stops the sandbox at once.
// When the manager closes during the clone, the sandbox keeps running: the
// next manager finds the clone again (resumeStart).
func (m *manager) finishClone(ctx context.Context, e *entry, progress func(string)) error {
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	sb, _ := m.snapshot(e)
	if rt == nil {
		if m.ctx.Err() != nil {
			return errClosed()
		}
		xerr := newError(CodeUnavailable, "Start the sandbox again: sandpit start "+sb.Name, "sandbox %s stopped before its clone was made", sb.Name)
		m.setState(e, StateError, xerr.Message)
		return xerr
	}
	cctx, done := m.bootContext(ctx, e)
	defer done()
	progress("cloning the repository")
	var finish func(*Sandbox)
	xerr := m.makeClone(cctx, rt, sb)
	if xerr == nil {
		finish, xerr = m.setupClone(cctx, rt, sb, progress)
	}
	if xerr != nil {
		if m.ctx.Err() != nil {
			return xerr
		}
		state := StateError
		switch cause := context.Cause(cctx); {
		case errors.Is(cause, errBootStopped):
			state = StateStopped
			xerr = newError(CodeConflict, "Start it again: sandpit start "+sb.Name, "the clone of sandbox %s did not finish: %v", sb.Name, cause)
		case errors.Is(cause, errPullRemoved):
			xerr = newError(CodeUnavailable, "", "the clone of sandbox %s did not finish: %v", sb.Name, cause)
		default:
			m.log.Warn("the clone of a sandbox failed; the manager stops the sandbox", "sandbox", sb.Name, "err", xerr.Message)
		}
		m.stopAfterClone(ctx, e, rt)
		msg := xerr.Message
		if state == StateStopped {
			msg = ""
		}
		m.update(e, func(s *Sandbox) {
			s.State, s.Error, s.StartedAt = state, msg, time.Time{}
		})
		return xerr
	}
	// The clone has this commit, or an older one when the user made a commit
	// in between. workBase looks for a commit in common, so both are good.
	start, _, err := workspace.HeadOf(ctx, sb.Clone.Source)
	if err != nil {
		m.log.Warn("cannot read the commit that a clone starts from", "sandbox", sb.Name, "repo", sb.Clone.Source, "err", err)
	}
	m.update(e, func(s *Sandbox) {
		if s.Clone != nil {
			c := *s.Clone
			c.Ready, c.Start, c.Unchecked = true, start, true
			// A copy, so that a snapshot of before does not change.
			s.Clone = &c
			finish(s)
		}
		s.State, s.Error = StateRunning, ""
	})
	m.log.Info("made the clone of a sandbox", "sandbox", sb.Name, "path", sb.Clone.Path)
	if IsWithoutAgent(ctx) {
		return nil
	}
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpExecStart, ExecID: guestproto.AgentExecID, TTY: true, Stdin: true})
	if err != nil {
		m.log.Warn("cannot start the agent session after the clone", "sandbox", sb.Name, "err", guestCallError(sb.Name, resp, err).Message)
	}
	return nil
}

// makeClone makes the clone of sb in the guest of rt. It waits for a
// clone of an earlier manager in the same boot of the guest, and it uses
// a complete clone of an earlier boot.
func (m *manager) makeClone(ctx context.Context, rt *runtime, sb *Sandbox) *Error {
	cctx, cancel := context.WithTimeout(ctx, cloneTimeout)
	defer cancel()
	dst := sb.Clone.Path
	resp, err := rt.call(cctx, guestproto.Request{Op: guestproto.OpExecStatus, ExecID: cloneExecID})
	switch {
	case err == nil && resp.Running:
		m.log.Info("the clone of an earlier daemon runs; the manager waits for it", "sandbox", sb.Name)
		code, out, xerr := m.waitGuestExec(cctx, rt, sb.Name, cloneExecID)
		return cloneResult(sb, code, out, xerr)
	case err == nil && resp.ExitCode != nil && *resp.ExitCode == 0:
		return nil
	}
	// A check that cannot run (no git, or no guest) tells why the clone
	// would fail too.
	switch code, _, xerr := m.runGuestExec(cctx, rt, sb.Name, cloneCheckExecID, cloneCheckCommand(dst)); {
	case xerr != nil:
		return xerr
	case code == 126 || code == 127:
		return noGitError(sb, fmt.Sprintf("exit code %d", code))
	case code == 0:
		m.log.Info("the sandbox has a clone of an earlier start", "sandbox", sb.Name)
		return nil
	}
	code, out, xerr := m.runGuestExec(cctx, rt, sb.Name, cloneExecID, cloneCommand(dst))
	return cloneResult(sb, code, out, xerr)
}

// cloneResult maps the result of git clone to an error, or nil.
func cloneResult(sb *Sandbox, code int, out []byte, xerr *Error) *Error {
	name := sb.Name
	retry := "Correct the problem, then start the sandbox again: sandpit start " + name
	switch {
	case xerr != nil:
		return xerr
	case code == 0:
		return nil
	case bytes.Contains(out, []byte("already exists and is not an empty directory")):
		return newError(CodeConflict, "Remove the sandbox (sandpit rm "+name+") and make it again.",
			"the folder %s of sandbox %s has files of a clone that did not finish", sb.Clone.Path, name)
	case code == 126 || code == 127:
		return noGitError(sb, fmt.Sprintf("exit code %d", code))
	}
	msg := lastLines(out, maxCloneLines)
	if msg == "" {
		msg = "no output"
	}
	return newError(CodeInternal, retry, "git clone in sandbox %s failed with exit code %d: %s", name, code, msg)
}

// noGitError is the error for a template that cannot run git.
func noGitError(sb *Sandbox, detail string) *Error {
	return newError(CodeInvalid, "Clone mode runs git in the sandbox. Use a template with git, and make the sandbox again.",
		"the template %s of sandbox %s cannot run git: %s", cleanText(sb.Template.Ref, 256), sb.Name, cleanText(detail, maxErrText))
}

// lastLines returns the last n lines of the output of a guest command
// that are not empty, cleaned and joined with spaces.
func lastLines(out []byte, n int) string {
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(string(out), "\r", "\n"), "\n") {
		if l = cleanText(l, maxErrText); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return cleanText(strings.Join(lines, " "), maxErrText)
}

// runGuestExec runs a command as the agent user in the guest of rt, with
// the guest exec ID id, no terminal and no input. It returns the exit code
// and the end of the output. The command must not need a shell.
func (m *manager) runGuestExec(ctx context.Context, rt *runtime, name, id string, argv []string) (int, []byte, *Error) {
	req := guestproto.Request{Op: guestproto.OpExecStart, ExecID: id, Argv: argv, Env: cloneEnv, Cwd: "/"}
	resp, err := rt.call(ctx, req)
	if err != nil {
		if ctx.Err() != nil {
			return -1, nil, guestError(name, ctx.Err())
		}
		msg := cleanText(resp.Error, maxErrText)
		if msg != "" && (strings.Contains(msg, "not found") || strings.Contains(msg, "no such file")) {
			sb := &Sandbox{Name: name}
			if snap, lerr := m.lookupCopy(name); lerr == nil {
				sb = snap
			}
			return -1, nil, noGitError(sb, msg)
		}
		return -1, nil, guestCallError(name, resp, err)
	}
	return m.waitGuestExec(ctx, rt, name, id)
}

// waitGuestExec attaches to the guest exec id and waits for its exit. When
// ctx ends, it stops the command (stopGuestExec).
func (m *manager) waitGuestExec(ctx context.Context, rt *runtime, name, id string) (int, []byte, *Error) {
	st, resp, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpExecAttach, ExecID: id})
	if err != nil {
		if ctx.Err() != nil {
			m.stopGuestExec(ctx, rt, id, nil)
			return -1, nil, waitError(ctx, name)
		}
		return -1, nil, guestCallError(name, resp, err)
	}
	type result struct {
		code int
		out  []byte
		err  error
	}
	done := make(chan result, 1)
	exited := make(chan struct{})
	go func() {
		code, out, err := readExecOutput(st, maxCloneOutput)
		done <- result{code, out, err}
		close(exited)
	}()
	select {
	case r := <-done:
		st.Close()
		if r.err != nil {
			return -1, r.out, newError(CodeUnavailable, "Check the sandbox: sandpit inspect "+name,
				"the connection to git in sandbox %s ended before git ended: %s", name, cleanText(r.err.Error(), maxErrText))
		}
		return r.code, r.out, nil
	case <-ctx.Done():
	}
	m.stopGuestExec(ctx, rt, id, exited)
	st.Close()
	return -1, nil, waitError(ctx, name)
}

// stopGuestExec stops the guest exec id after its context ctx ended: it
// sends SIGTERM, and SIGKILL when the exec did not exit after
// cloneStopWait. git removes the files of a clone that it did not finish
// when it gets SIGTERM. exited closes when the exec exits; when it is nil,
// stopGuestExec asks the guest. A forced remove removes the disk, so it
// sends no signal. When the manager closes, the command keeps running, so
// that the next manager finds it (resumeStart).
func (m *manager) stopGuestExec(ctx context.Context, rt *runtime, id string, exited <-chan struct{}) {
	if m.ctx.Err() != nil || errors.Is(context.Cause(ctx), errPullRemoved) {
		return
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cloneStopWait+5*time.Second)
	defer cancel()
	signal := func(sig string) {
		_, _ = rt.call(sctx, guestproto.Request{Op: guestproto.OpExecSignal, ExecID: id, Signal: sig})
	}
	signal("SIGTERM")
	deadline := time.NewTimer(cloneStopWait)
	defer deadline.Stop()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-exited:
			return
		case <-deadline.C:
			signal("SIGKILL")
			return
		case <-tick.C:
			if exited != nil {
				continue
			}
			resp, err := rt.call(sctx, guestproto.Request{Op: guestproto.OpExecStatus, ExecID: id})
			if err != nil || !resp.Running {
				return
			}
		}
	}
}

// waitError is the error of a wait for a guest exec whose context ctx
// ended.
func waitError(ctx context.Context, name string) *Error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return newError(CodeUnavailable, "A large repository can take a long time. Try again with: sandpit start "+name,
			"git clone in sandbox %s did not finish in %s", name, cloneTimeout)
	}
	return guestError(name, ctx.Err())
}

// readExecOutput reads the typed frames of a guest attach stream until the
// exit frame. It keeps the last limit bytes of stdout and stderr. The
// stream is untrusted guest data.
func readExecOutput(r io.Reader, limit int) (int, []byte, error) {
	var out []byte
	for {
		typ, data, err := guestproto.ReadTyped(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return -1, out, err
		}
		switch typ {
		case guestproto.FrameStdout, guestproto.FrameStderr:
			out = append(out, data...)
			if len(out) > limit {
				out = append(out[:0], out[len(out)-limit:]...)
			}
		case guestproto.FrameExit:
			var x guestproto.Exit
			if err := json.Unmarshal(data, &x); err != nil {
				return -1, out, fmt.Errorf("bad exit frame: %w", err)
			}
			return x.ExitCode, out, nil
		}
	}
}

// stopAfterClone stops a sandbox whose clone failed. The caller holds the
// operation lock.
func (m *manager) stopAfterClone(ctx context.Context, e *entry, rt *runtime) {
	sb, _ := m.snapshot(e)
	rt.stopSessions()
	if drv := m.drivers[sb.Backend]; drv != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		if err := drv.Stop(cctx, sb.ID, 0); err != nil {
			m.log.Warn("cannot stop a sandbox whose clone failed", "sandbox", sb.Name, "err", err)
		}
		cancel()
	}
	rt.stop()
	m.mu.Lock()
	if e.rt == rt {
		e.rt = nil
	}
	clear(e.execs)
	m.mu.Unlock()
	m.logBook(e).endRun()
	m.consumeBaseline(sb.ID, rt)
	m.endHostFiles(e)
}

// resumeStart finishes the start of a sandbox that runs after a restart of
// the manager and has the state starting: the last manager stopped during
// its kit phases or its clone. It runs in the background, as an operation.
func (m *manager) resumeStart(e *entry) {
	sb, _ := m.snapshot(e)
	if sb.State != StateStarting {
		return
	}
	m.log.Info("the start of a sandbox did not finish; the manager finishes it", "sandbox", sb.Name)
	_, err := m.runOp(OpStart, sb.ID, sb.Name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		if err := lockEntry(ctx, e); err != nil {
			return nil, nil, err
		}
		defer unlockEntry(e)
		if xerr := m.checkGone(e); xerr != nil {
			return nil, nil, xerr
		}
		sb, _ := m.snapshot(e)
		if sb.State != StateStarting {
			// Another operation finished or stopped the start.
			return sb, nil, nil
		}
		m.mu.Lock()
		kr := e.kitRun
		m.mu.Unlock()
		err := m.finishStart(ctx, e, kr, m.progress(opID, sb.Name))
		sb, _ = m.snapshot(e)
		return sb, nil, err
	})
	if err != nil {
		m.log.Warn("cannot finish the start of a sandbox", "sandbox", sb.Name, "err", err)
	}
}

// finishStart is the last part of a start: the kit phases of kr, which is
// nil for a sandbox with no kits, then the clone in clone mode. The sandbox
// then runs, and the start hooks run. The caller holds the operation lock.
func (m *manager) finishStart(ctx context.Context, e *entry, kr *kitRun, progress func(string)) error {
	if kr != nil {
		if err := m.runKitPhases(ctx, e, kr, progress); err != nil {
			return err
		}
	}
	if sb, _ := m.snapshot(e); needsClone(sb) {
		if err := m.finishClone(ctx, e, progress); err != nil {
			return err
		}
	}
	m.runHooks(hookStart, e)
	return nil
}
