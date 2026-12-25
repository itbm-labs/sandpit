package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The Git worktree of a sandbox: its state, and its removal with the sandbox.
// makeWorktree (create.go) makes it.

// WorktreeState is the Git worktree that CreateRequest.Worktree gave to a
// sandbox. The folder is Sandbox.Workspace.
type WorktreeState struct {
	// Repo is the folder of the main work tree of the repository.
	Repo string `json:"repo"`
	// Branch is the branch of the create. The agent can change to another
	// branch.
	Branch string `json:"branch"`
	// NewBranch tells that Sandpit made the branch.
	NewBranch bool `json:"new_branch,omitempty"`
}

// check checks the value of a state file.
func (w *WorktreeState) check() error {
	if w != nil && (!isHostAbsClean(w.Repo) || !plausibleBranch(w.Branch)) {
		return errors.New("the worktree of the sandbox has a bad repository or branch")
	}
	return nil
}

// newWorktreeState returns the state for a worktree of CreateWorktree. A
// worktree that was there before can be the workspace of another sandbox,
// whose create made the branch. The caller holds m.mu.
func (m *manager) newWorktreeStateLocked(wt *workspace.Worktree, ws workspace.Info) *WorktreeState {
	if wt == nil {
		return nil
	}
	s := &WorktreeState{Repo: wt.Repo, Branch: wt.Branch, NewBranch: wt.NewBranch}
	for _, e := range m.byID {
		if o := e.sb.Worktree; !e.gone && o != nil && o.Branch == s.Branch && sameWorkspace(e.sb, ws.Path, ws.RealPath) {
			s.NewBranch = s.NewBranch || o.NewBranch
		}
	}
	return s
}

// worktreeUsers returns the names of the other sandboxes with a mount in the
// folder of the worktree of sb, or over it.
func (m *manager) worktreeUsers(sb *Sandbox, real string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for _, e := range m.byID {
		if e.gone || e.sb.ID == sb.ID {
			continue
		}
		if slices.ContainsFunc(e.sb.Mounts, func(mt backend.Mount) bool { return within(mt.Source, real) }) {
			names = append(names, e.sb.Name)
		}
	}
	slices.Sort(names)
	return names
}

// checkWorktreeRemove reads the worktree that is the workspace of sb, and
// refuses it when its removal deletes work. It returns nil for a worktree that
// is gone.
func (m *manager) checkWorktreeRemove(ctx context.Context, sb *Sandbox) (*workspace.WorktreeStatus, *Error) {
	rm := "sandpit rm " + sb.Name
	if checkRemoveState(sb, false) != nil {
		rm = "sandpit rm -f " + sb.Name
	}
	only := "Or remove only the sandbox: " + rm
	if !hasWorkspace(sb.Mode) || sb.Workspace == "" {
		return nil, errInvalid("Remove it without --worktree: "+rm, "sandbox %s has no worktree, because it has no workspace", sb.Name)
	}
	if _, err := os.Lstat(sb.Workspace); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	ws, xerr := m.inspectWorkspace(sb.Workspace)
	if xerr != nil {
		return nil, xerr
	}
	if common, ok := trustedCommonDir(ws); !ok || common == "" || ws.WorkTree != ws.RealPath {
		return nil, errInvalid("Remove it without --worktree: "+rm, "the workspace %s of sandbox %s is not a linked Git worktree", ws.Path, sb.Name)
	}
	if users := m.worktreeUsers(sb, ws.RealPath); len(users) > 0 {
		return nil, newError(CodeConflict, "Remove "+cloneinfo.List(users)+" first. "+only,
			"the worktree %s is also a folder of %s", ws.Path, cloneinfo.List(users))
	}
	drop := ""
	if sb.Worktree != nil && sb.Worktree.NewBranch {
		drop = sb.Worktree.Branch
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeLimit)
	defer cancel()
	var places []string
	for _, p := range sb.ShadowFiles {
		if rel, ok := strings.CutPrefix(p, sb.Workdir+"/"); ok {
			places = append(places, rel)
		}
	}
	s, err := workspace.InspectWorktree(ctx, ws.Path, drop, places...)
	if err != nil {
		return nil, newError(CodeInternal, "Check it with: "+gitCommand(ws.Path, "status")+". "+only,
			"cannot check the worktree %s: %s", ws.Path, cleanText(err.Error(), maxErrText))
	}
	force := "To delete the worktree with this work, remove the sandbox, then run: " + gitCommand(s.Repo, "worktree", "remove", "--force", s.Path)
	switch {
	case s.Locked:
		return nil, newError(CodeConflict, "Unlock it: "+gitCommand(s.Repo, "worktree", "unlock", s.Path)+". "+only, "the worktree %s is locked", s.Path)
	case len(s.Files) > 0:
		return nil, newError(CodeConflict, "Commit the files. "+only+". "+force,
			"the worktree %s has %s: %s", s.Path, cloneinfo.Lost(0, len(s.Files), 0), fileList(s.Files))
	case s.Submodules:
		return nil, newError(CodeConflict, only+". "+force, "the worktree %s has submodules, and their repositories can have commits that are nowhere else", s.Path)
	case len(s.Repos) > 0:
		return nil, newError(CodeConflict, "Push the commits of these repositories, or move them. "+only+". "+force,
			"the worktree %s has ignored folders with Git repositories that can have commits that are nowhere else: %s", s.Path, fileList(s.Repos))
	case s.Unsearched:
		return nil, newError(CodeConflict, only+". "+force, "the worktree %s has too many folders to look for Git repositories with commits that are nowhere else", s.Path)
	case s.Commits > 0:
		branch := s.Branch
		if s.Branch == "" {
			return nil, newError(CodeConflict, "Make a branch for them: "+gitCommand(s.Path, "switch", "-c", "NAME")+". "+only,
				"the worktree %s has %s that no branch has", s.Path, cloneinfo.Count(s.Commits, "commit", "commits"))
		}
		if drop != s.Branch {
			branch = drop
		}
		ref := branch
		if strings.HasPrefix(ref, "-") {
			// Not an option of git merge.
			ref = "refs/heads/" + ref
		}
		return nil, newError(CodeConflict, "Merge the branch: "+gitCommand(s.Repo, "merge", ref)+". "+only,
			"the branch %s has %s that no other branch has", cleanText(branch, 128), cloneinfo.Count(s.Commits, "commit", "commits"))
	}
	return s, nil
}

// removeWithWorktree is RemoveWithWorktree.
func (m *manager) removeWithWorktree(ctx context.Context, key string, force bool) (*Operation, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if xerr := checkRemoveState(sb, force); xerr != nil {
		return nil, xerr
	}
	// Before the remove, so that a refusal keeps the sandbox.
	if _, xerr := m.checkWorktreeRemove(ctx, sb); xerr != nil {
		return nil, xerr
	}
	return m.removeThen(e, force, m.removeWorktree)
}

// removeWorktree removes the worktree of the sandbox sb, which is gone. It
// checks the worktree again, because the sandbox could change it until its
// stop. It returns the warnings.
func (m *manager) removeWorktree(ctx context.Context, sb *Sandbox) []string {
	stays := func(why string) []string {
		return []string{fmt.Sprintf("The sandbox %s is gone, but its worktree %s stays: %s.", sb.Name, sb.Workspace, strings.TrimSuffix(why, "."))}
	}
	s, xerr := m.checkWorktreeRemove(ctx, sb)
	if xerr != nil {
		return stays(xerr.Message)
	}
	if s == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeLimit)
	defer cancel()
	m.giveBackTree(ctx, sb.Backend, s.Path)
	branch, err := s.Remove(ctx)
	if err != nil {
		return []string{fmt.Sprintf("Sandpit cannot remove the worktree %s of sandbox %s completely: %s. Remove it yourself: %s",
			s.Path, sb.Name, cleanText(err.Error(), maxErrText), gitCommand(s.Repo, "worktree", "remove", "--force", s.Path))}
	}
	m.log.Info("removed the worktree of a sandbox", "sandbox", sb.Name, "path", s.Path, "branch", branch)
	return nil
}

// sharedWith returns the names of the other running sandboxes that can write
// files in the workspace of sb, sorted. It returns nil for a sandbox that does
// not write the workspace itself. The main Git directory of worktrees does not
// count: Git expects more than one writer there.
func (m *manager) sharedWith(sb *Sandbox) []string {
	if sb.Mode != ModeDirect || len(sb.Mounts) == 0 {
		return nil
	}
	real := sb.Mounts[0].Source
	m.mu.Lock()
	defer m.mu.Unlock()
	var names []string
	for _, e := range m.byID {
		o := e.sb
		if e.gone || o.ID == sb.ID || o.Helper != nil || o.State != StateRunning && o.State != StateStarting {
			continue
		}
		for _, mt := range o.Mounts {
			if !mt.ReadOnly && (within(mt.Source, real) || within(real, mt.Source)) && !slices.Contains(o.GitDirs, mt.Source) {
				names = append(names, o.Name)
				break
			}
		}
	}
	slices.Sort(names)
	return names
}
