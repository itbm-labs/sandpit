package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The work of a sandbox as commits, and a branch of the host repository with
// them.
//
// CollectWork reads the work of a sandbox into a store of its own
// (workspace.OpenScratch), which has a folder of its own for new objects.
// Nothing goes to the host repository until all objects are checked.
//
//   - Clone mode: git in the guest writes a pack with the commits that the
//     host does not have. The files that are not in a commit become one more
//     commit. Git in the guest makes it with a private index, so the branch
//     and the index of the agent do not change.
//   - Review mode: the changes that wait for a review become one commit on
//     top of HEAD of the host repository. The changes in .git folders, the
//     refused changes and the ignored files are not in it.
//   - Direct mode: HEAD of the host repository, and one commit with the files
//     that are not in a commit.
//
// A commit cannot have the files of submodules and of other repositories in
// the workspace, and it has only a pointer to the content of a file of Git
// LFS. Work.Warnings names them, also when there is no other work.
//
// MakeBranch then adds the objects to the host repository and makes or moves
// a branch. It never changes a branch that a work tree has checked out, and
// it moves a branch only forward.
//
// All that the guest sends is untrusted: the manager checks the format and
// the limits, and Git checks each object of a pack.

const (
	// maxWorkPack is the largest pack that the manager gets from a guest.
	maxWorkPack = 1 << 30
	// maxWorkBytes is the largest size of the changed files of review mode
	// and direct mode.
	maxWorkBytes = 2 << 30
	// maxWorkCommits is the largest number of commits in Work.Commits.
	maxWorkCommits = 100
	// maxWorkMessage is the longest WorkRequest.Message.
	maxWorkMessage = 64 << 10
	// workTimeout limits the git commands of one CollectWork in the guest.
	workTimeout = 10 * time.Minute
	// workStopTimeout is the time that the processes get when MakeBranch
	// stops a sandbox that it started.
	workStopTimeout = 10 * time.Second
	// workExecID starts the ID of the guest exec of the script. The ID ends
	// with 8 hex digits, so the exec API cannot give it (see cloneExecID).
	workExecID = "sandpit-work-"
	// workBranchPrefix starts the default name of a branch.
	workBranchPrefix = "sandpit/"
	// workBranchesFile has the branches that MakeBranch made for a sandbox.
	workBranchesFile = "branches.json"
	// maxWorkBranches is the largest number of branches in that file.
	maxWorkBranches = 200
	// maxWorkRepos is the largest number of submodules that workScript names.
	maxWorkRepos = 20
)

// WorkRequest selects the work of a sandbox.
type WorkRequest struct {
	// Committed leaves out the files that are not in a commit. Review mode
	// has no commits, so it refuses this.
	Committed bool
	// Message is the message of the commit that Sandpit makes from these
	// files. Empty means a message with the name of the sandbox.
	Message string
}

// Work is the work of a sandbox. The commits and the paths come from the
// guest, so they are untrusted.
type Work struct {
	// Repository is the folder of the host repository.
	Repository string `json:"repository"`
	// Base is the commit that the work starts from, and Commit the newest
	// commit of the work. They are the same when there is no work.
	Base   string `json:"base"`
	Commit string `json:"commit"`
	// CommitCount is the number of commits from Base to Commit, and Commits
	// are the newest ones, at most maxWorkCommits.
	CommitCount int                `json:"commit_count"`
	Commits     []workspace.Commit `json:"commits,omitempty"`
	// Uncommitted is the number of files that were not in a commit.
	Uncommitted int `json:"uncommitted"`
	// Diff has the changes from Base to Commit.
	Diff *review.Diff `json:"-"`
	// Warnings are messages for the user.
	Warnings []string `json:"warnings,omitempty"`
}

// Empty tells that there is no work.
func (w *Work) Empty() bool { return w.Base == w.Commit }

// BranchRequest is the request of MakeBranch.
type BranchRequest struct {
	WorkRequest
	// Sandbox is the name or the ID of the sandbox.
	Sandbox string
	// Branch is the name of the branch. Empty means the branch of the linked
	// worktree for a sandbox in direct mode, and else "sandpit/<name>".
	Branch string
}

// BranchResult is the result of MakeBranch.
type BranchResult struct {
	Work
	// Branch is the name of the branch, or "" when there is no work. Its
	// commit is Work.Commit.
	Branch string `json:"branch"`
	// Created tells that the branch is new, and Moved that it moved forward.
	Created bool `json:"created"`
	Moved   bool `json:"moved"`
}

func (r *BranchResult) clone() *BranchResult {
	if r == nil {
		return nil
	}
	c := *r
	c.Commits, c.Warnings = slices.Clone(r.Commits), slices.Clone(r.Warnings)
	return &c
}

// MakeBranch starts an operation of the kind OpBranch, which makes a branch of
// the host repository from the work of a sandbox (Operation.Branch). A
// stopped sandbox in clone mode starts for this with no agent session, and
// stops again.
//
// The error codes before the operation starts: CodeInvalid for a bad branch
// name and for a sandbox with no host repository, and CodeNotFound for an
// unknown sandbox. The operation fails with CodeConflict when the branch
// exists and has commits that the work does not have, or when a work tree
// has it checked out.
func (m *Manager) MakeBranch(ctx context.Context, req BranchRequest) (*Operation, error) {
	return m.impl.makeBranch(ctx, req)
}

// CollectWork reads the work of a sandbox, and calls fn with it. A sandbox in
// clone mode must run. With pack, fn gets the objects that the host does not
// have as a Git pack, for ImportWork. patch writes the changes in the format
// of "git diff --binary".
func (m *Manager) CollectWork(ctx context.Context, key string, req WorkRequest, fn func(w *Work, pack, patch func(context.Context, io.Writer) error) error) error {
	e, xerr := m.impl.lookup(key)
	if xerr != nil {
		return xerr
	}
	r, err := m.impl.collectWork(ctx, e, req, func(string) {})
	if err != nil {
		return err
	}
	defer r.close()
	return fn(r.work, r.writePack, func(ctx context.Context, w io.Writer) error {
		if r.work.Empty() {
			return nil
		}
		return r.store.Diff(ctx, w, workspace.CloneDiffOptions{Context: review.DefaultContext, Binary: true}, r.work.Base, r.work.Commit, nil)
	})
}

// ImportWork makes a branch from the pack of an earlier CollectWork. pack
// can be nil when the host repository has the commit. sandbox is the ID of
// the sandbox of the work. The sandbox can be gone. A branch that has newer
// work of this sandbox stays as it is, with a warning.
func (m *Manager) ImportWork(ctx context.Context, sandbox string, w Work, pack io.Reader, branch string) (*BranchResult, error) {
	res, err := m.impl.placeWork(ctx, sandbox, w, branch, true, func(ctx context.Context, store *workspace.ObjectStore) error {
		if pack == nil {
			return errors.New("there is no pack")
		}
		return store.ImportPack(ctx, pack, maxWorkPack)
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// ForgetWork deletes the branches refs/remotes/sandpit-<name>/* of a removed
// sandbox in clone mode that have only commits of its work w. Remove keeps
// them, because they can be the only copy of the work. The caller has another
// copy, or the user does not want the work.
func (m *Manager) ForgetWork(name string, w Work) error {
	commits := []string{w.Commit}
	for _, c := range w.Commits {
		commits = append(commits, c.ID)
	}
	return m.impl.changeRepoConfig(w.Repository, func(ctx context.Context) error {
		n, err := workspace.DropRemoteRefs(ctx, w.Repository, cloneRemote(name), commits)
		if n > 0 {
			m.impl.log.Info("deleted the branches of a removed sandbox", "sandbox", name, "repo", w.Repository, "branches", n)
		}
		return err
	})
}

// WorkPack is the work of an earlier CollectWork with its pack. Pack is nil
// when the host repository has the commit.
type WorkPack struct {
	Work Work
	Pack io.Reader
}

// DiffWork writes the changes from the files of a to the files of b, in the
// format of "git diff". Both are work of the same host repository. It does not
// change the repository.
func (m *Manager) DiffWork(ctx context.Context, w io.Writer, a, b WorkPack) error {
	repo := a.Work.Repository
	if repo != b.Work.Repository {
		return errInvalid("", "the results are from two repositories")
	}
	store, err := workspace.OpenScratch(ctx, repo)
	if err != nil {
		return errWork(ctx, "read the commits", repo, err)
	}
	defer store.Close()
	for _, p := range []WorkPack{a, b} {
		if p.Pack != nil {
			if err := store.ImportPack(ctx, p.Pack, maxWorkPack); err != nil {
				return errWork(ctx, "read the commits", repo, err)
			}
		}
	}
	if err := store.Diff(ctx, w, workspace.CloneDiffOptions{Context: review.DefaultContext, Binary: true}, a.Work.Commit, b.Work.Commit, nil); err != nil {
		return errWork(ctx, "compare the commits", repo, err)
	}
	return nil
}

// checkWorkRequest checks a request for the sandbox sb.
func checkWorkRequest(sb *Sandbox, req WorkRequest) *Error {
	switch {
	case sb.Mode == ModeMountless || !hasWorkspace(sb.Mode) && sb.Mode != ModeClone:
		return errInvalid("Copy the files with: sandpit cp "+sb.Name+":PATH DIR", "sandbox %s has no host repository, because its mode is %s", sb.Name, sb.Mode)
	case sb.Mode == ModeReview && req.Committed:
		return errInvalid("Leave this option out.", "sandbox %s is in review mode, so its changes are not in commits", sb.Name)
	case len(req.Message) > maxWorkMessage || strings.IndexByte(req.Message, 0) >= 0:
		return errInvalid("", "the commit message is longer than %d bytes or has a NUL byte", maxWorkMessage)
	}
	return nil
}

func (m *manager) makeBranch(_ context.Context, req BranchRequest) (*Operation, error) {
	e, xerr := m.lookup(req.Sandbox)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if xerr := checkWorkRequest(sb, req.WorkRequest); xerr != nil {
		return nil, xerr
	}
	if req.Branch != "" && !workspace.ValidBranch(req.Branch) {
		return nil, errInvalid("Use a name such as sandpit/fix-login.", "%q is not a valid name for a Git branch", cleanText(req.Branch, 200))
	}
	return m.runOp(OpBranch, sb.ID, sb.Name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		progress := m.progress(opID, sb.Name)
		stop, err := m.runForWork(ctx, e, progress)
		if err != nil {
			return nil, nil, err
		}
		defer stop()
		r, err := m.collectWork(ctx, e, req.WorkRequest, progress)
		if err != nil {
			return nil, nil, err
		}
		defer r.close()
		res := &BranchResult{Work: *r.work}
		if !r.work.Empty() {
			branch := req.Branch
			if branch == "" {
				branch = r.branch
			}
			progress("making the branch " + branch)
			if res, err = m.placeWork(ctx, sb.ID, *r.work, branch, false, func(ctx context.Context, store *workspace.ObjectStore) error {
				return copyPack(ctx, r, store)
			}); err != nil {
				return nil, nil, err
			}
		}
		m.setOp(opID, sb.Name, func(o *Operation) { o.Branch = res })
		now, _ := m.snapshot(e)
		return now, nil, nil
	})
}

// runForWork starts a stopped sandbox in clone mode with no agent session,
// because only its guest can read the clone. The returned function stops the
// sandbox again, unless somebody uses it now.
func (m *manager) runForWork(ctx context.Context, e *entry, progress func(string)) (stop func(), err error) {
	none := func() {}
	sb, _ := m.snapshot(e)
	if sb.Mode != ModeClone || sb.State != StateStopped && sb.State != StateError {
		return none, nil
	}
	if sb.Clone == nil || !sb.Clone.Ready {
		return none, newError(CodeConflict, "Start it with: sandpit start "+sb.Name, "sandbox %s has no clone, because it did not start yet", sb.Name)
	}
	progress("starting the sandbox")
	op, err := m.start(WithoutAgent(ctx), sb.ID)
	if err != nil {
		return none, err
	}
	// Also after a cancel of the operation, so that the sandbox can stop
	// again.
	if err := m.waitOp(context.WithoutCancel(ctx), op.ID); err != nil {
		return none, err
	}
	began, _ := m.snapshot(e)
	stop = func() {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		now, _ := m.snapshot(e)
		m.mu.Lock()
		used := len(e.execs) > 0
		m.mu.Unlock()
		if now.State != StateRunning || !now.StartedAt.Equal(began.StartedAt) || used {
			return
		}
		if x := m.agentStatus(sctx, e, now); x != nil && x.Running {
			return
		}
		op, err := m.stop(sctx, now.ID, workStopTimeout)
		if err == nil {
			err = m.waitOp(sctx, op.ID)
		}
		if err != nil && m.ctx.Err() == nil {
			m.log.Warn("cannot stop a sandbox after the read of its clone", "sandbox", now.Name, "err", err)
		}
	}
	return stop, nil
}

// workRun is the work of a sandbox in a store of its own.
type workRun struct {
	store *workspace.ObjectStore
	work  *Work
	// branch is the default name for the branch.
	branch string
	// refs are the refs of the host repository, and tips their commits.
	refs []workspace.Ref
	tips []string
}

func (r *workRun) close() { _ = r.store.Close() }

// writePack writes the objects of the work that the host does not have.
func (r *workRun) writePack(ctx context.Context, w io.Writer) error {
	if r.work.Empty() {
		return nil
	}
	return r.store.WritePack(ctx, w, []string{r.work.Commit}, r.tips)
}

// copyPack copies the objects of the work to the host repository.
func copyPack(ctx context.Context, r *workRun, to *workspace.ObjectStore) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := r.writePack(ctx, pw)
		pw.CloseWithError(err)
		done <- err
	}()
	err := to.ImportPack(ctx, pr, maxWorkPack)
	pr.CloseWithError(io.ErrClosedPipe)
	if werr := <-done; werr != nil && !errors.Is(werr, io.ErrClosedPipe) && err != nil {
		return werr
	}
	return err
}

// errWork maps an error of a Git command on the host repository.
func errWork(ctx context.Context, what, repo string, err error) *Error {
	if ctx.Err() != nil {
		return asError(ctx.Err(), CodeUnavailable)
	}
	var xerr *Error
	if errors.As(err, &xerr) {
		return xerr
	}
	return newError(CodeInternal, "Check the repository with: git -C "+quoteKey(repo)+" status",
		"cannot %s of the repository %s: %s", what, cleanText(repo, 400), cleanText(err.Error(), maxErrText))
}

// collectWork reads the work of the sandbox e.
func (m *manager) collectWork(ctx context.Context, e *entry, req WorkRequest, progress func(string)) (*workRun, error) {
	sb, _ := m.snapshot(e)
	if xerr := checkWorkRequest(sb, req); xerr != nil {
		return nil, xerr
	}
	repo := ""
	if sb.Mode == ModeClone {
		repo = sb.Clone.Source
	} else {
		dir, xerr := m.workspaceFolder(sb)
		if xerr != nil {
			return nil, xerr
		}
		info, err := workspace.Inspect(dir)
		if err != nil {
			return nil, newError(CodeConflict, "", "%s", cleanText(err.Error(), maxErrText))
		}
		if info.WorkTree == "" {
			return nil, newError(CodeInvalid, "Make a repository with: git init. Then commit the files.",
				"the workspace %s of sandbox %s is not in a Git repository", cleanText(dir, 400), sb.Name)
		}
		repo = info.WorkTree
	}
	refs, err := workspace.Refs(ctx, repo)
	if err != nil {
		return nil, errWork(ctx, "read the branches", repo, err)
	}
	store, err := workspace.OpenScratch(ctx, repo)
	if err != nil {
		return nil, errWork(ctx, "read the commits", repo, err)
	}
	r := &workRun{store: store, work: &Work{Repository: repo}, branch: workBranchPrefix + sb.Name, refs: refs}
	ok := false
	defer func() {
		if !ok {
			r.close()
		}
	}()
	// A ref can name another object, for example a tag of a file, and its
	// object can be missing.
	have, err := store.HasCommits(ctx, workspace.Objects(refs))
	if err != nil {
		return nil, errWork(ctx, "read the commits", repo, err)
	}
	r.tips = slices.Sorted(maps.Keys(have))
	message := strings.TrimSpace(req.Message)
	switch sb.Mode {
	case ModeClone:
		if message == "" {
			message = "Add the files that the agent did not commit"
		}
		err = m.cloneWork(ctx, e, sb, r, req.Committed, message, progress)
	default:
		if message == "" {
			message = "Changes of sandbox " + sb.Name
		}
		err = m.fileWork(ctx, e, sb, r, req.Committed, message, progress)
	}
	if err != nil {
		return nil, err
	}
	if err := r.describe(ctx); err != nil {
		return nil, errWork(ctx, "compare the work with the commits", repo, err)
	}
	ok = true
	return r, nil
}

// describe fills the commits and the changes of the work.
func (r *workRun) describe(ctx context.Context) error {
	w := r.work
	w.Diff = &review.Diff{}
	if w.Empty() {
		return nil
	}
	err := w.list(ctx, r.store)
	if err != nil {
		return err
	}
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		pw.CloseWithError(r.store.Diff(ctx, pw, workspace.CloneDiffOptions{List: true}, w.Base, w.Commit, nil))
	}()
	w.Diff, err = review.ParseGitDiff(pr)
	pr.CloseWithError(io.ErrClosedPipe)
	<-done
	if err != nil {
		return err
	}
	w.Warnings = append(w.Warnings, w.Diff.Warnings...)
	out, err := r.store.Outside(ctx, w.Base, w.Commit)
	if err != nil {
		return err
	}
	if len(out.Repos) > 0 {
		w.Warnings = append(w.Warnings, "The branch has only the commit IDs of "+namePaths(out.Repos)+", and not the files, because these folders are submodules or other Git repositories. Push these commits to their own remotes.")
	}
	if len(out.LFSMissing) > 0 {
		w.Warnings = append(w.Warnings, "The branch has only the Git LFS pointers of "+namePaths(out.LFSMissing)+". The repository does not have the content. Copy these files from the sandbox with sandpit cp, and commit them again.")
	}
	if len(out.LFS) > 0 {
		w.Warnings = append(w.Warnings, "The content of "+namePaths(out.LFS)+" is in Git LFS, and Sandpit does not push it. Before you push the branch, run: git lfs push REMOTE BRANCH")
	}
	var ci []string
	for _, c := range w.Diff.Changes {
		if review.RunsInCI(c.Path) && c.New != nil {
			ci = append(ci, c.Path)
		}
	}
	if len(ci) > 0 {
		w.Warnings = append(w.Warnings, "A CI service can run "+namePaths(ci)+" after a push. Read the changes of these files first.")
	}
	return nil
}

// list fills the list of the commits.
func (w *Work) list(ctx context.Context, store *workspace.ObjectStore) (err error) {
	if w.CommitCount, err = store.CountCommits(ctx, []string{w.Commit}, []string{w.Base}); err != nil {
		return err
	}
	w.Commits, err = store.Log(ctx, w.Commit, []string{w.Base}, maxWorkCommits)
	return err
}

// namePaths names the first paths of a list for a message.
func namePaths(paths []string) string {
	const most = 3
	var out []string
	for _, p := range paths[:min(len(paths), most)] {
		out = append(out, strconv.QuoteToGraphic(cleanText(p, 120)))
	}
	s := strings.Join(out, ", ")
	if n := len(paths) - len(out); n > 0 {
		s += fmt.Sprintf(" and %d more", n)
	}
	return s
}

// Clone mode.

// workScript gives the work of the clone $1. It writes the pack to the file
// $2 of the Git folder. $3 is "all" to add the files that are not in a commit
// as a commit with the message $4. The refs of the remote $5 are commits that
// the host has. The exit codes from 90 to 95 tell which step failed. The lines
// "repo" name the submodules with files that are not in a commit, at most
// maxWorkRepos. The copy of the index keeps its time (see cloneDiffScript).
const workScript = `cd "$1" || exit 90
g() { git -c core.fsmonitor=false -c core.hooksPath=/dev/null "$@"; }
dir=$(g rev-parse --absolute-git-dir) || exit 91
head=$(g rev-parse --verify --quiet 'HEAD^{commit}') || exit 92
branch=$(g symbolic-ref --quiet --short HEAD) || branch=
work=$head
files=$(g status --porcelain --untracked-files=all --ignore-submodules=dirty --no-renames | wc -l) || exit 93
if [ "$files" -gt 0 ] && [ "$3" = all ]; then
  index=$dir/sandpit-index.$$
  cp -p "$(g rev-parse --git-path index)" "$index" 2>/dev/null
  export GIT_INDEX_FILE="$index"
  tree=$(g add -A >&2 && g write-tree)
  code=$?
  unset GIT_INDEX_FILE
  rm -f "$index" "$index.lock"
  [ "$code" = 0 ] || exit 94
  if [ "$tree" != "$(g rev-parse "$head^{tree}")" ]; then
    work=$(printf '%s\n' "$4" | g commit-tree "$tree" -p "$head") || exit 94
  fi
fi
g -c core.quotePath=true status --porcelain=v2 --no-renames --ignore-submodules=none |
  while read -r kind x sub x x x x x name; do
    case "$kind $sub" in "1 S"*M*|"1 S"*U) printf 'repo %s\n' "$name" ;; esac
  done | head -n 20
{ echo "$work"; g for-each-ref --format='^%(objectname)' "refs/remotes/$5"; } |
  g pack-objects --revs --thin --stdout --delta-base-offset -q >"$dir/$2" || exit 95
printf 'work %s\nfiles %s\npack %s\nbranch %s\n' "$work" $files "$dir/$2" "$branch"
`

// workAnswer is the checked answer of workScript.
type workAnswer struct {
	commit string
	files  int
	pack   string
	// repos are the submodules with files that are not in a commit.
	repos []string
}

// parseWorkAnswer reads the last lines of the output of workScript, which is
// untrusted. name is the file name of the pack.
func parseWorkAnswer(out []byte, name string) (workAnswer, error) {
	var a workAnswer
	bad := errors.New("the answer of git in the sandbox is not valid")
	seen := map[string]bool{}
	for line := range strings.Lines(string(out)) {
		k, v, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		switch k {
		case "work":
			a.commit = v
		case "files":
			n, err := strconv.ParseUint(v, 10, 31)
			if err != nil {
				return a, bad
			}
			a.files = int(n)
		case "pack":
			a.pack = v
		case "repo":
			if len(a.repos) < maxWorkRepos {
				// Git puts a path with special characters in quotes.
				if p, err := strconv.Unquote(v); err == nil {
					v = p
				}
				a.repos = append(a.repos, v)
			}
			continue
		default:
			// The messages of git come before the answer.
			continue
		}
		seen[k] = true
	}
	if len(seen) != 3 || !workspace.ValidObjectID(a.commit) {
		return a, bad
	}
	if p, xerr := checkGuestPath(a.pack); xerr != nil || p != a.pack || path.Base(p) != name {
		return a, bad
	}
	return a, nil
}

// workExitError is the error for an exit code of workScript.
func workExitError(sb *Sandbox, code int, out []byte) *Error {
	detail := lastLines(out, 3)
	if detail != "" {
		detail = ": " + detail
	}
	open := "Look at the clone with: sandpit exec " + sb.Name + " -- git status"
	switch code {
	case 90, 91:
		return newError(CodeConflict, open, "sandbox %s has no Git repository at %s", sb.Name, sb.Clone.Path)
	case 92:
		return newError(CodeConflict, open, "the clone of sandbox %s has no commit", sb.Name)
	case 94:
		return newError(CodeConflict, "Let the agent commit its work, or leave out these files with --committed.",
			"git in sandbox %s cannot commit the files that are not in a commit%s", sb.Name, detail)
	}
	return newError(CodeUnavailable, open, "git in sandbox %s cannot give the commits of its clone%s", sb.Name, detail)
}

// cloneWork gets the commits of a clone from the guest.
func (m *manager) cloneWork(ctx context.Context, e *entry, sb *Sandbox, r *workRun, committed bool, message string, progress func(string)) error {
	if sb.Clone == nil || !sb.Clone.Ready {
		return newError(CodeConflict, "Start it with: sandpit start "+sb.Name, "the clone of sandbox %s is not ready", sb.Name)
	}
	rt, xerr := m.guestRuntime(e)
	if xerr != nil {
		return xerr
	}
	progress("getting the commits of the sandbox")
	gctx, cancel := context.WithTimeout(ctx, workTimeout)
	defer cancel()
	name := "sandpit-work-" + randHex(4) + ".pack"
	what := "all"
	if committed {
		what = "committed"
	}
	env := maps.Clone(cloneEnv)
	for _, kv := range m.workIdentity(ctx).Env() {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	argv := []string{"sh", "-c", workScript, "sh", sb.Clone.Path, name, what, message, cloneOrigin}
	code, out, xerr := m.runGuestScript(gctx, rt, sb.Name, workExecID+randHex(4), argv, env)
	if xerr != nil {
		return xerr
	}
	if code != 0 {
		return workExitError(sb, code, out)
	}
	a, err := parseWorkAnswer(out, name)
	if err != nil {
		return newError(CodeUnavailable, "Try again.", "sandbox %s: %v", sb.Name, err)
	}
	defer func() {
		// The file is in the Git folder of the clone, on the sandbox disk.
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _, _ = m.runGuestScript(cctx, rt, sb.Name, workExecID+randHex(4), []string{"rm", "-f", a.pack}, cloneEnv)
	}()
	have, err := r.store.HasCommits(ctx, []string{a.commit})
	if err != nil {
		return errWork(ctx, "read the commits", r.work.Repository, err)
	}
	if !have[a.commit] {
		if err := m.fetchPack(gctx, rt, a.pack, r.store); err != nil {
			if ctx.Err() != nil {
				return asError(ctx.Err(), CodeUnavailable)
			}
			return newError(CodeUnavailable, "Get the commits with: git fetch "+cloneRemote(sb.Name),
				"cannot get the commits of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		}
	}
	if err := r.store.CheckConnected(ctx, []string{a.commit}, r.tips); err != nil {
		if ctx.Err() != nil {
			return asError(ctx.Err(), CodeUnavailable)
		}
		return newError(CodeConflict, "Get the commits with: git fetch "+cloneRemote(sb.Name),
			"the commits of sandbox %s start from a commit that the repository %s does not have any more", sb.Name, cleanText(r.work.Repository, 400))
	}
	base, err := m.workBase(ctx, sb, r, a.commit, "")
	if err == nil && base == "" {
		base, err = r.store.MergeBase(ctx, a.commit, r.tips)
	}
	if err != nil {
		return errWork(ctx, "compare the commits", r.work.Repository, err)
	}
	if base == "" {
		return newError(CodeConflict, "Merge the commits by hand. Get them with: git fetch "+cloneRemote(sb.Name),
			"the branch of sandbox %s has no commit in common with the repository %s", sb.Name, cleanText(r.work.Repository, 400))
	}
	r.work.Base, r.work.Commit, r.work.Uncommitted = base, a.commit, a.files
	if len(a.repos) > 0 {
		r.work.Warnings = append(r.work.Warnings, "The branch does not have the files of "+namePaths(a.repos)+" that are not in a commit, because submodules have their own commits. Copy these files with: sandpit cp "+sb.Name+":PATH DIR")
	}
	if committed && a.files > 0 {
		r.work.Warnings = append(r.work.Warnings, countWorkFiles(a.files, "The clone has 1 file that is not in a commit. The branch does not have it.",
			"The clone has %d files that are not in a commit. The branch does not have them."))
	}
	return nil
}

func countWorkFiles(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return fmt.Sprintf(many, n)
}

// workIdentity is the author of the commits that the manager makes.
func (m *manager) workIdentity(ctx context.Context) workspace.Identity {
	if m.gitIdentity == nil {
		return workspace.Identity{}
	}
	name, email := m.gitIdentity(ctx)
	return workspace.Identity{Name: name, Email: email}
}

// runGuestScript is runGuestExec with an environment.
func (m *manager) runGuestScript(ctx context.Context, rt *runtime, name, id string, argv []string, env map[string]string) (int, []byte, *Error) {
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpExecStart, ExecID: id, Argv: argv, Env: env, Cwd: "/"})
	if err != nil {
		return -1, nil, guestCallError(name, resp, err)
	}
	code, out, xerr := m.waitGuestExec(ctx, rt, name, id)
	if xerr != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		xerr = newError(CodeUnavailable, "Try again.", "git in sandbox %s did not end in %s", name, workTimeout)
	}
	return code, out, xerr
}

// fetchPack reads the pack file p of the guest into store. It reads the file
// and not the output of a command, because the guest drops an output that the
// host reads too slowly.
func (m *manager) fetchPack(ctx context.Context, rt *runtime, p string, store *workspace.ObjectStore) error {
	st, resp, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpFilesGet, Path: p})
	if err != nil {
		return guestCallError(rt.name, resp, err)
	}
	c := newCtxStream(ctx, st)
	defer c.Close()
	tr := tar.NewReader(c)
	h, err := tr.Next()
	if err != nil {
		return fmt.Errorf("read the pack: %w", err)
	}
	if h.Typeflag != tar.TypeReg || h.Size > maxWorkPack {
		return fmt.Errorf("the pack is not a file or is larger than %d MiB", maxWorkPack>>20)
	}
	return store.ImportPack(ctx, tr, maxWorkPack)
}

// Review mode and direct mode.

// workFile is a changed file for the commit of fileWork.
type workFile struct {
	path    string
	deleted bool
	exec    bool
	link    string
	isLink  bool
	change  *review.Change
}

// fileWork makes a commit from the changed files of a sandbox in review mode
// or direct mode.
func (m *manager) fileWork(ctx context.Context, e *entry, sb *Sandbox, r *workRun, committed bool, message string, progress func(string)) error {
	w := r.work
	head, branch, err := workspace.HeadOf(ctx, w.Repository)
	if err != nil {
		return errWork(ctx, "read the HEAD", w.Repository, err)
	}
	if head == "" {
		return newError(CodeConflict, "Make the first commit, then try again.", "the repository %s has no commit", cleanText(w.Repository, 400))
	}
	info, err := workspace.Inspect(w.Repository)
	if err != nil {
		return errWork(ctx, "find the Git directory", w.Repository, err)
	}
	folder, xerr := m.workspaceFolder(sb)
	if xerr != nil {
		return xerr
	}
	sub, err := filepath.Rel(w.Repository, folder)
	if err != nil {
		return errWork(ctx, "find the workspace", w.Repository, err)
	}
	if sub = filepath.ToSlash(sub); sub == "." {
		sub = ""
	}
	w.Base, w.Commit = head, head
	if sb.Mode == ModeDirect {
		base, err := m.workBase(ctx, sb, r, head, branch)
		if err != nil {
			return errWork(ctx, "compare the commits", w.Repository, err)
		}
		if base != "" {
			w.Base = base
		}
		if info.CommonDir != "" && branch != "" {
			r.branch = branch
		}
	}
	tree, err := r.store.NewTree(ctx, head)
	if err != nil {
		return errWork(ctx, "read the files", w.Repository, err)
	}
	defer tree.Close()
	progress("reading the changed files")
	if sb.Mode == ModeReview {
		err = m.reviewFiles(ctx, e, sb, r, tree, sub)
	} else {
		err = m.directFiles(ctx, r, tree, info.GitDir, sub, committed)
	}
	if err != nil {
		return err
	}
	if committed {
		return nil
	}
	commit, err := tree.Commit(ctx, m.workIdentity(ctx), message)
	var fe *workspace.FilterError
	if errors.As(err, &fe) {
		return newError(CodeConflict, "Make the commit yourself. In review mode, first run: sandpit apply "+sb.Name,
			"the Git filter %s, which Sandpit does not run, must change %s", quoteKey(cleanText(fe.Filter, 60)), namePaths(fe.Paths))
	}
	if err != nil {
		return errWork(ctx, "make a commit", w.Repository, err)
	}
	w.Commit = commit
	return nil
}

// workBase returns the commit that the work with the newest commit commit
// starts from. own is the branch of the work, or "". It returns "" when there
// is no common commit.
//
// The user can make a branch with a part of the work or with all of it, for
// example with git fetch and git branch. So the base comes from commits that
// this cannot change: the commit that the clone started from, and the default
// branches of the remotes. A second MakeBranch then gives the same commits.
func (m *manager) workBase(ctx context.Context, sb *Sandbox, r *workRun, commit, own string) (string, error) {
	fixed := defaultBranches(r.refs, own)
	if sb.Clone != nil && sb.Clone.Start != "" {
		fixed = append(fixed, sb.Clone.Start)
	}
	// The repository can lose a commit, for example after a rebase.
	have, err := r.store.HasCommits(ctx, fixed)
	if err != nil {
		return "", err
	}
	base, err := r.store.MergeBase(ctx, commit, slices.Sorted(maps.Keys(have)))
	if err != nil || base != "" {
		return base, err
	}
	return m.otherBase(ctx, sb, r, commit, own)
}

// defaultBranches returns the commits of the default branches: the ones of the
// remotes, or else the local one when it is not own.
func defaultBranches(refs []workspace.Ref, own string) []string {
	var remote, local []string
	for _, ref := range refs {
		if b, ok := strings.CutPrefix(ref.Name, "refs/heads/"); ok && (b == "main" || b == "master") && b != own {
			local = append(local, ref.Object)
		}
		p, ok := strings.CutPrefix(ref.Name, "refs/remotes/")
		if !ok || strings.HasPrefix(p, cloneRemotePrefix) {
			continue
		}
		if _, b, _ := strings.Cut(p, "/"); b == "main" || b == "master" || b == "HEAD" && ref.Symbolic {
			remote = append(remote, ref.Object)
		}
	}
	if len(remote) > 0 {
		return remote
	}
	return local
}

// otherBase is workBase for a repository with no default branch: the newest
// commit that another branch has. It leaves out the branches that have the
// work itself: own, the branches that MakeBranch made, and the remote of the
// clone.
func (m *manager) otherBase(ctx context.Context, sb *Sandbox, r *workRun, commit, own string) (string, error) {
	made := m.workBranches(sb.ID)
	// The main branch of a remote is never the work.
	main := own == "main" || own == "master"
	has := func(branch string) bool {
		_, ok := made[branch]
		return ok || branch != "" && branch == own || strings.HasPrefix(branch, workBranchPrefix)
	}
	var others []string
	for _, ref := range r.refs {
		if ref.Symbolic || ref.Name == "HEAD" || !slices.Contains(r.tips, ref.Object) {
			continue
		}
		if b, ok := strings.CutPrefix(ref.Name, "refs/heads/"); ok && has(b) {
			continue
		}
		if p, ok := strings.CutPrefix(ref.Name, "refs/remotes/"); ok {
			remote, b, _ := strings.Cut(p, "/")
			if remote == cloneRemote(sb.Name) || has(b) && !(main && b == own) {
				continue
			}
		}
		others = append(others, ref.Object)
	}
	return r.store.MergeBase(ctx, commit, others)
}

// reviewFiles writes the changes that wait for a review to tree.
func (m *manager) reviewFiles(ctx context.Context, e *entry, sb *Sandbox, r *workRun, tree *workspace.Tree, sub string) error {
	run, xerr := m.openReview(ctx, e, false, false)
	if xerr != nil {
		return xerr
	}
	defer run.close()
	d, xerr := run.compare(ctx, compareOptions{})
	if xerr != nil {
		return xerr
	}
	run.observeDiff(ctx, d)
	if d.Truncated {
		return newError(CodeConflict, "Remove the files that you do not need in the sandbox, or keep them out with --shadow.",
			"sandbox %s has too many changes for a commit", sb.Name)
	}
	var files []workFile
	var refused []string
	for i := range d.Changes {
		c := &d.Changes[i]
		p := path.Join(sub, c.Path)
		f := workFile{path: p, change: c}
		switch {
		case review.IsGitPath(c.Path):
			continue
		case c.New != nil && c.New.Type == review.TypeDir && (c.Old == nil || c.Old.Type == review.TypeDir):
			// Git has no folders.
			continue
		case c.Refused != "":
			refused = append(refused, p)
			continue
		case c.New == nil && c.Old != nil && c.Old.Type == review.TypeDir:
			continue
		case c.New == nil || c.New.Type == review.TypeDir:
			f.deleted = true
		case c.New.Type == review.TypeSymlink:
			f.isLink, f.link = true, c.New.Link
		default:
			f.exec = c.New.Mode&0o100 != 0
		}
		files = append(files, f)
	}
	if len(refused) > 0 {
		r.work.Warnings = append(r.work.Warnings, "The branch does not have "+namePaths(refused)+", because apply refuses these changes. See the reasons with: sandpit diff "+sb.Name+" --stat")
	}
	if err := review.CountCommits(ctx, d, run.src); err != nil {
		return run.fail(ctx, "count the commits", err)
	}
	if d.Git.Commits > 0 || d.Git.CommitsUnknown {
		r.work.Warnings = append(r.work.Warnings, "The commits that the agent made in review mode are not in the branch. The branch has the files. To get the commits of an agent, use clone mode.")
	}
	n, xerr := m.writeWork(ctx, r, tree, files, func(list []*workFile, write func(f *workFile, data io.Reader) error) error {
		at := map[*review.Change]*workFile{}
		var changes []*review.Change
		for _, f := range list {
			at[f.change] = f
			changes = append(changes, f.change)
		}
		if err := review.Contents(ctx, changes, run.src, maxWorkBytes, func(c *review.Change, data io.Reader) error { return write(at[c], data) }); err != nil {
			return run.fail(ctx, "read the files", err)
		}
		return nil
	})
	if xerr != nil {
		return xerr
	}
	r.work.Uncommitted = n
	return nil
}

// directFiles writes the files of the host workspace that are not in a commit
// to tree. With committed, it only counts them.
func (m *manager) directFiles(ctx context.Context, r *workRun, tree *workspace.Tree, gitDir, sub string, committed bool) error {
	repo := r.work.Repository
	list, repos, err := tree.WorkFiles(ctx, repo, gitDir, sub)
	if err != nil {
		return errWork(ctx, "find the changed files", repo, err)
	}
	if len(repos) > 0 {
		r.work.Warnings = append(r.work.Warnings, "The branch does not have "+namePaths(repos)+", because these folders are other Git repositories.")
	}
	subs, err := tree.ChangedRepos(ctx, repo, sub)
	if err != nil {
		return errWork(ctx, "compare the submodules", repo, err)
	}
	if len(subs) > 0 {
		r.work.Warnings = append(r.work.Warnings, "The branch does not have the changes in "+namePaths(subs)+", because submodules have their own commits. Commit and push the changes in these folders.")
	}
	r.work.Uncommitted = len(list)
	if committed {
		if len(list) > 0 {
			r.work.Warnings = append(r.work.Warnings, countWorkFiles(len(list), "The workspace has 1 file that is not in a commit. The branch does not have it.",
				"The workspace has %d files that are not in a commit. The branch does not have them."))
		}
		return nil
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return errWork(ctx, "open the folder", repo, err)
	}
	defer root.Close()
	var files []workFile
	for _, lf := range list {
		f := workFile{path: lf.Path, deleted: lf.Deleted}
		if !lf.Deleted {
			fi, err := root.Lstat(filepath.FromSlash(lf.Path))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				f.deleted = true
			case err != nil:
				return errWork(ctx, "read a file", repo, err)
			case fi.Mode()&fs.ModeSymlink != 0:
				f.isLink = true
				if f.link, err = root.Readlink(filepath.FromSlash(lf.Path)); err != nil {
					return errWork(ctx, "read a symbolic link", repo, err)
				}
			case !fi.Mode().IsRegular():
				continue
			default:
				f.exec = fi.Mode()&0o100 != 0
			}
		}
		files = append(files, f)
	}
	_, xerr := m.writeWork(ctx, r, tree, files, func(list []*workFile, write func(f *workFile, data io.Reader) error) error {
		for _, f := range list {
			if err := copyWorkFile(root, f, write); err != nil {
				return errWork(ctx, "read a file", repo, err)
			}
		}
		return nil
	})
	if xerr != nil {
		return xerr
	}
	return nil
}

// copyWorkFile gives the content of a file of the workspace to write. An
// agent can change the file at any time (see workspace.OpenRegular).
func copyWorkFile(root *os.Root, f *workFile, write func(f *workFile, data io.Reader) error) error {
	file, err := workspace.OpenRegular(root, f.path)
	if err != nil {
		return err
	}
	defer file.Close()
	return write(f, file)
}

// writeWork writes files to tree. It leaves out the files that Git ignores
// and the files in a submodule. read gives the content of the files of a
// list. The files with the rules of Git come first, because they tell which
// other files Git ignores. writeWork returns the number of files that it
// wrote.
func (m *manager) writeWork(ctx context.Context, r *workRun, tree *workspace.Tree, files []workFile, read func(list []*workFile, write func(f *workFile, data io.Reader) error) error) (int, *Error) {
	repo := r.work.Repository
	fail := func(err error) *Error { return errWork(ctx, "copy the changed files", repo, err) }
	left := int64(maxWorkBytes)
	n := 0
	put := func(list []*workFile) *Error {
		var content []*workFile
		// The removed files first: a file can become a folder.
		for _, f := range list {
			if f.deleted {
				if err := tree.Remove(f.path); err != nil {
					return fail(err)
				}
				n++
			}
		}
		for _, f := range list {
			switch {
			case f.deleted:
			case f.isLink:
				if err := tree.Symlink(f.path, f.link); err != nil {
					return fail(err)
				}
				n++
			default:
				content = append(content, f)
			}
		}
		if len(content) == 0 {
			return nil
		}
		err := read(content, func(f *workFile, data io.Reader) error {
			lr := &io.LimitedReader{R: data, N: left + 1}
			if err := tree.Write(f.path, f.exec, lr); err != nil {
				return err
			}
			n++
			if left = lr.N - 1; left < 0 {
				return newError(CodeConflict, "Remove the large files, or add them to .gitignore.", "the changed files have more than %d MiB", maxWorkBytes>>20)
			}
			return nil
		})
		if err != nil {
			return fail(err)
		}
		return nil
	}
	var rules, others []*workFile
	var paths, subs []string
	for i := range files {
		f := &files[i]
		switch {
		case tree.InSubmodule(f.path):
			subs = append(subs, f.path)
		case workspace.IsRuleFile(f.path):
			rules = append(rules, f)
		default:
			others = append(others, f)
			paths = append(paths, f.path)
		}
	}
	if len(subs) > 0 {
		r.work.Warnings = append(r.work.Warnings, "The branch does not have "+namePaths(subs)+", because these files are in submodules.")
	}
	if xerr := put(rules); xerr != nil {
		return n, xerr
	}
	ignored, err := tree.Ignored(ctx, paths)
	if err != nil {
		return n, fail(err)
	}
	others = slices.DeleteFunc(others, func(f *workFile) bool { return ignored[f.path] })
	return n, put(others)
}

// The branch.

// placeWork adds the objects of the work to the host repository, and makes or
// moves the branch. add adds the objects that the repository does not have.
// saved tells that the work is from an earlier CollectWork, so the branch can
// have newer work of the sandbox.
func (m *manager) placeWork(ctx context.Context, sandboxID string, w Work, branch string, saved bool, add func(context.Context, *workspace.ObjectStore) error) (*BranchResult, error) {
	repo := w.Repository
	if !workspace.ValidBranch(branch) || !workspace.ValidObjectID(w.Commit) || !workspace.ValidObjectID(w.Base) {
		return nil, errInvalid("Give another name.", "%q is not a valid name for a Git branch", cleanText(branch, 200))
	}
	m.repoMu.Lock()
	defer m.repoMu.Unlock()
	store, err := workspace.OpenObjects(ctx, repo)
	if err != nil {
		return nil, errWork(ctx, "read the commits", repo, err)
	}
	defer store.Close()
	refs, err := workspace.Refs(ctx, repo)
	if err != nil {
		return nil, errWork(ctx, "read the branches", repo, err)
	}
	old, err := workspace.BranchOf(ctx, repo, branch)
	if err != nil {
		return nil, errWork(ctx, "read the branches", repo, err)
	}
	if old.CheckedOut != "" && old.Commit != w.Commit {
		return nil, newError(CodeConflict, "Commit the files in this folder yourself, or give another branch with --branch.",
			"the work tree %s has the branch %s checked out, so Sandpit does not change the branch", cleanText(old.CheckedOut, 400), branch)
	}
	if have, err := store.HasCommits(ctx, []string{w.Commit}); err != nil {
		return nil, errWork(ctx, "read the commits", repo, err)
	} else if !have[w.Commit] {
		if err := add(ctx, store); err != nil {
			return nil, errWork(ctx, "add the commits", repo, err)
		}
	}
	if err := store.CheckConnected(ctx, []string{w.Commit}, workspace.Objects(refs)); err != nil {
		return nil, errWork(ctx, "check the commits", repo, err)
	}
	res := &BranchResult{Work: w, Branch: branch}
	if old.Commit == w.Commit {
		m.noteBranch(sandboxID, branch, w.Commit)
		return res, nil
	}
	if old.Commit != "" {
		forward, err := store.IsAncestor(ctx, old.Commit, w.Commit)
		if err != nil {
			return nil, errWork(ctx, "compare the commits", repo, err)
		}
		if !forward {
			if m.workBranches(sandboxID)[branch] != old.Commit {
				return nil, newError(CodeConflict, "Give another name with --branch, or delete the branch: git branch -D "+branch,
					"the branch %s of %s has commits that are not from this sandbox", branch, cleanText(repo, 400))
			}
			next, newer, err := m.joinWork(ctx, store, w, old.Commit, saved)
			if err != nil {
				return nil, errWork(ctx, "make a commit", repo, err)
			}
			if newer {
				res.Warnings = append(slices.Clone(w.Warnings), "The branch "+branch+" has newer work of the sandbox, so it stays as it is. To get the files of the saved result, give another name with --branch.")
			}
			res.Commit = next
			if err := res.list(ctx, store); err != nil {
				return nil, errWork(ctx, "read the commits", repo, err)
			}
		}
	}
	if res.Commit == old.Commit {
		return res, nil
	}
	if err := workspace.SetBranch(ctx, repo, branch, res.Commit, old.Commit); err != nil {
		return nil, errWork(ctx, "write the branch", repo, err)
	}
	res.Created, res.Moved = old.Commit == "", old.Commit != ""
	m.noteBranch(sandboxID, branch, res.Commit)
	m.log.Info("made a branch from the work of a sandbox", "sandbox", sandboxID, "repo", repo, "branch", branch, "commit", res.Commit)
	return res, nil
}

// newerWork tells if the commit old, which Sandpit made or took from the same
// sandbox, has newer work than the commit saved. When the agent made no
// commit, or changed its last one, old does not reach saved. Then the times of
// the commits tell it.
func newerWork(ctx context.Context, store *workspace.ObjectStore, saved, old string) (bool, error) {
	if has, err := store.IsAncestor(ctx, saved, old); err != nil || has {
		return has, err
	}
	was, err := store.CommitTime(ctx, saved)
	if err != nil {
		return false, err
	}
	is, err := store.CommitTime(ctx, old)
	return err == nil && is.After(was), err
}

// joinWork makes a commit with the files of the work after the commit old,
// which an earlier MakeBranch made for the same sandbox. The branch then
// moves only forward, so a push needs no force. When the work is a saved one
// and old has newer work, joinWork gives old and true: a commit with the files
// of the saved work would undo the newer work.
func (m *manager) joinWork(ctx context.Context, store *workspace.ObjectStore, w Work, old string, saved bool) (commit string, newer bool, err error) {
	tree, err := store.TreeOf(ctx, w.Commit)
	if err != nil {
		return "", false, err
	}
	before, err := store.TreeOf(ctx, old)
	if err != nil {
		return "", false, err
	}
	if tree == before {
		return old, false, nil
	}
	if saved {
		if newer, err := newerWork(ctx, store, w.Commit, old); err != nil || newer {
			return old, newer, err
		}
	}
	parents := []string{old}
	message := "Update the work"
	if len(w.Commits) > 0 {
		message = w.Commits[0].Subject
	}
	more, err := store.CountCommits(ctx, []string{w.Commit}, []string{old})
	if err != nil {
		return "", false, err
	}
	if more > 1 {
		// The new commits of a clone stay in the history. A single one has
		// only the files that the branch gets now.
		parents = append(parents, w.Commit)
	}
	commit, err = store.CommitTree(ctx, tree, parents, m.workIdentity(ctx), message)
	return commit, false, err
}

// workBranches returns the branches that MakeBranch made for a sandbox, with
// their commits.
func (m *manager) workBranches(id string) map[string]string {
	out := map[string]string{}
	if !validID(id) {
		return out
	}
	f, err := os.Open(filepath.Join(m.paths.SandboxDataDir(id), workBranchesFile))
	if err != nil {
		return out
	}
	defer f.Close()
	var b bytes.Buffer
	if _, err := b.ReadFrom(io.LimitReader(f, 1<<20)); err != nil || json.Unmarshal(b.Bytes(), &out) != nil || out == nil {
		return map[string]string{}
	}
	return out
}

// noteBranch records a branch of a sandbox. The sandbox can be gone.
func (m *manager) noteBranch(id, branch, commit string) {
	list := m.workBranches(id)
	if list[branch] == commit || !validID(id) || len(list) >= maxWorkBranches {
		return
	}
	dir := m.paths.SandboxDataDir(id)
	if _, err := os.Stat(dir); err != nil {
		return
	}
	list[branch] = commit
	data, err := json.Marshal(list)
	if err == nil {
		err = writeFileAtomic(filepath.Join(dir, workBranchesFile), data)
	}
	if err != nil {
		m.log.Warn("cannot record a branch of a sandbox", "sandbox", id, "err", err)
	}
}
