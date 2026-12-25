package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// worktreesSuffix is the end of the name of the folder with the worktrees of
// a repository.
const worktreesSuffix = ".worktrees"

// maxWorktreeDirs and maxWorktreeEntries limit the search for Git repositories
// before the removal of a worktree. They are larger than the limits of the
// guard (maxSearchDirs), because the search runs one time and dependency folders
// have many files.
const (
	maxWorktreeDirs    = 1000000
	maxWorktreeEntries = 10000000
)

// ErrNoCommits tells that a repository has no commits.
var ErrNoCommits = errors.New("the repository has no commits")

// WorktreeOptions are the options of CreateWorktree.
type WorktreeOptions struct {
	// Branch is the branch of the worktree. CreateWorktree makes it when it
	// does not exist.
	Branch string
	// From is the commit, the branch or the tag at which a new branch
	// starts. Empty means the HEAD of the work tree that the caller gives. A
	// branch that exists must contain it.
	From string
}

// Worktree is a linked worktree.
type Worktree struct {
	// Path is the folder of the worktree.
	Path string
	// Repo is the folder of the main work tree. When the main repository has
	// no work tree, it is the work tree that the caller gave.
	Repo   string
	Branch string
	// New tells that CreateWorktree made the folder, and NewBranch that it
	// made the branch.
	New       bool
	NewBranch bool
}

// WorktreeFolder returns the folder that CreateWorktree makes for branch in
// the repository of the workspace info.
func WorktreeFolder(info Info, branch string) string {
	return worktreeFolder(mainWorkTree(info.WorkTree, info.GitDir, info.CommonDir), branch)
}

func worktreeFolder(repo, branch string) string {
	return filepath.Join(repo+worktreesSuffix, filepath.FromSlash(branch))
}

// WorktreeName returns the part of the path of a workspace that names it: the
// branch for a folder of CreateWorktree ("feat/x" for
// "/src/app.worktrees/feat/x"), and the last part for any other folder.
func WorktreeName(p string) string {
	if _, name, ok := splitWorktree(p); ok {
		return name
	}
	return filepath.Base(filepath.Clean(p))
}

// splitWorktree splits the path of a folder of CreateWorktree into the folder
// with the suffix worktreesSuffix and the branch.
func splitWorktree(p string) (folder, branch string, ok bool) {
	p = filepath.Clean(p)
	for d := filepath.Dir(p); d != filepath.Dir(d); d = filepath.Dir(d) {
		if n := filepath.Base(d); len(n) > len(worktreesSuffix) && strings.HasSuffix(n, worktreesSuffix) {
			rel, err := filepath.Rel(d, p)
			return d, filepath.ToSlash(rel), err == nil
		}
	}
	return "", "", false
}

// mainWorkTree returns the main work tree of the repository of the work tree
// top. gitDir and common are its Git directories; common is empty for a work
// tree that is not linked. It returns top when the main repository has no
// work tree with a .git folder.
func mainWorkTree(top, gitDir, common string) string {
	if common != "" && common != gitDir && filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	return top
}

// CreateWorktree makes a Git worktree for a branch next to the main work tree
// of the repository that holds the folder repo, in
// "<main work tree>.worktrees/<branch>". It makes the branch when it does not
// exist. It runs the host git binary.
//
// When a linked worktree for the branch exists, CreateWorktree returns it. The
// branch of the main work tree gives an error, and a new branch in a
// repository with no commits gives ErrNoCommits. git check-ref-format checks
// the branch name. The git commands run with hooks and core.fsmonitor off,
// because an agent can change the repository configuration. For the same
// reason, the checkout uses a private Git directory whose configuration
// has no filter driver: Git LFS files stay pointer files. When the
// checkout fails, CreateWorktree removes the worktree, and the branch
// when it made the branch.
func CreateWorktree(ctx context.Context, repo string, o WorktreeOptions) (*Worktree, error) {
	branch := o.Branch
	if err := checkBranchName(branch); err != nil {
		return nil, err
	}
	if repo == "" {
		return nil, errors.New("empty repository path")
	}
	repo, err := filepath.Abs(repo)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(repo); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("repository %s is not a folder", repo)
	}
	out, err := runGit(ctx, gitTimeout, repo, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-dir", "--git-common-dir")
	if err != nil {
		return nil, fmt.Errorf("%s is not in a Git work tree: %w", repo, err)
	}
	dirs := strings.Split(strings.TrimRight(out, "\r\n"), "\n")
	if len(dirs) != 3 || slices.ContainsFunc(dirs, func(d string) bool { return !filepath.IsAbs(d) }) {
		return nil, fmt.Errorf("%s is not in a Git work tree", repo)
	}
	top := filepath.Clean(dirs[0])
	out, err = runGit(ctx, gitTimeout, top, "check-ref-format", "--branch", branch)
	if err != nil || strings.TrimSpace(out) != branch {
		return nil, fmt.Errorf("invalid branch name %q", branch)
	}
	wt := &Worktree{Repo: mainWorkTree(top, filepath.Clean(dirs[1]), filepath.Clean(dirs[2])), Branch: branch}
	if !isDirPath(wt.Repo) {
		wt.Repo = top
	}

	from := ""
	if o.From != "" {
		if from, err = resolveCommit(ctx, top, o.From); err != nil {
			return nil, err
		}
	}
	_, err = runGit(ctx, gitTimeout, top, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	var ge *gitError
	exists := err == nil
	if err != nil && !(errors.As(err, &ge) && ge.code == 1) {
		return nil, err
	}
	if exists && from != "" {
		_, err := runGit(ctx, gitTimeout, top, "merge-base", "--is-ancestor", from, "refs/heads/"+branch)
		if errors.As(err, &ge) && ge.code == 1 {
			return nil, fmt.Errorf("the branch %q exists and does not contain %q", branch, o.From)
		}
		if err != nil {
			return nil, err
		}
	}
	wts, err := listWorktrees(ctx, top)
	if err != nil {
		return nil, err
	}
	for i, w := range wts {
		if w.branch != "refs/heads/"+branch {
			continue
		}
		if i == 0 {
			return nil, fmt.Errorf("branch %q is checked out in the main work tree %s", branch, w.path)
		}
		if isDirPath(w.path) {
			wt.Path = w.path
			return wt, nil
		}
		if _, err := runGit(ctx, gitTimeout, top, "worktree", "prune"); err != nil {
			return nil, err
		}
		break
	}
	if !exists && from == "" {
		if from, err = headCommit(ctx, top); err != nil {
			return nil, err
		}
	}
	target := worktreeFolder(wt.Repo, branch)
	if fi, err := os.Lstat(target); err == nil && !(fi.IsDir() && isEmptyDir(target)) {
		return nil, fmt.Errorf("folder %s exists, but it is not a worktree of branch %q", target, branch)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return nil, err
	}

	// The worktree is made with --no-checkout: a checkout by git
	// worktree add would use the repository configuration, which an
	// agent can change after the manager checked it, and a filter driver
	// there runs a command on the host. checkoutPlain fills it.
	args := append([]string{}, safeGitArgs...)
	if exists {
		args = append(args, "worktree", "add", "--no-checkout", target, branch)
	} else {
		args = append(args, "worktree", "add", "--no-checkout", "-b", branch, target, from)
	}
	if _, err := runGit(ctx, gitTimeout, top, args...); err != nil {
		return nil, fmt.Errorf("make worktree for branch %q: %w", branch, err)
	}
	wt.Path, wt.New, wt.NewBranch = target, true, !exists
	if err := checkoutPlain(ctx, top, target, branch); err != nil {
		wt.Undo(ctx)
		return nil, fmt.Errorf("check out branch %q: %w", branch, err)
	}
	return wt, nil
}

// Undo removes a worktree that CreateWorktree made just now, and the branch
// when it made the branch. It does nothing for a worktree that existed.
func (wt *Worktree) Undo(ctx context.Context) {
	if !wt.New {
		return
	}
	// The undo also runs after the end of ctx.
	ctx = context.WithoutCancel(ctx)
	_ = os.RemoveAll(wt.Path)
	_, _ = runGit(ctx, gitTimeout, wt.Repo, append(slices.Clone(safeGitArgs), "worktree", "remove", "--force", "--", wt.Path)...)
	removeEmptyParents(wt.Path)
	if wt.NewBranch {
		_, _ = runGit(ctx, gitTimeout, wt.Repo, append(slices.Clone(safeGitArgs), "branch", "-D", "--", wt.Branch)...)
	}
}

// removeEmptyParents removes the empty folders over a worktree that
// CreateWorktree made, up to the folder with the suffix worktreesSuffix.
func removeEmptyParents(p string) {
	folder, _, ok := splitWorktree(p)
	for d := filepath.Dir(p); ok; d = filepath.Dir(d) {
		// The remove of a folder that is not empty fails.
		if os.Remove(d) != nil || d == folder {
			return
		}
	}
}

// resolveCommit returns the ID of the commit that ref names.
func resolveCommit(ctx context.Context, dir, ref string) (string, error) {
	bad := fmt.Errorf("the repository has no commit %q", oneLine(ref))
	if len(ref) > 1024 || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, "\x00\r\n") {
		return "", bad
	}
	out, err := runGit(ctx, gitTimeout, dir, append(slices.Clone(safeGitArgs), "rev-parse", "--verify", "--quiet", ref+"^{commit}")...)
	var ge *gitError
	if errors.As(err, &ge) && ge.code > 0 {
		return "", bad
	}
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(out)
	if !ValidObjectID(id) {
		return "", bad
	}
	return id, nil
}

// headCommit returns the commit of HEAD, or ErrNoCommits.
func headCommit(ctx context.Context, dir string) (string, error) {
	out, err := runGit(ctx, gitTimeout, dir, append(slices.Clone(safeGitArgs), "rev-parse", "--verify", "--quiet", "HEAD^{commit}")...)
	var ge *gitError
	if errors.As(err, &ge) && ge.code == 1 {
		return "", ErrNoCommits
	}
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(out)
	if !ValidObjectID(id) {
		return "", errors.New("cannot read the commit of HEAD")
	}
	return id, nil
}

// SameHead tells if the work trees a and b have the same commit.
func SameHead(ctx context.Context, a, b string) (bool, error) {
	ha, err := headCommit(ctx, a)
	if err != nil {
		return false, err
	}
	hb, err := headCommit(ctx, b)
	return err == nil && ha == hb, err
}

type worktree struct {
	path   string
	branch string
}

// listWorktrees runs "git worktree list --porcelain". The first entry is
// the main work tree.
func listWorktrees(ctx context.Context, top string) ([]worktree, error) {
	out, err := runGit(ctx, gitTimeout, top, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var wts []worktree
	for _, block := range strings.Split(out, "\n\n") {
		var wt worktree
		for _, line := range strings.Split(block, "\n") {
			if p, ok := strings.CutPrefix(line, "worktree "); ok {
				wt.path = filepath.Clean(p)
			} else if b, ok := strings.CutPrefix(line, "branch "); ok {
				wt.branch = b
			}
		}
		if wt.path != "" {
			wts = append(wts, wt)
		}
	}
	return wts, nil
}

// WorktreeStatus tells what the removal of a linked worktree would delete.
type WorktreeStatus struct {
	// Path is the folder, and Repo the folder of the main work tree, as in
	// Worktree.
	Path string
	Repo string
	// Branch is the branch of HEAD, or empty for a detached HEAD.
	Branch string
	// Files are the files that are not committed, with the Git repositories
	// in the worktree. Ignored files are not in the list.
	Files []string
	// Repos are the Git repositories in ignored folders that can have commits
	// that are nowhere else. Unsearched tells that the worktree has too many
	// folders to find all of them. InspectWorktree looks for them only when
	// Files is empty.
	Repos      []string
	Unsearched bool
	// Commits is the number of commits that no ref of the repository has
	// after the removal.
	Commits int
	// Submodules tells that the worktree has the repositories of
	// submodules, and Locked that git worktree lock locked it.
	Submodules bool
	Locked     bool

	common string
	// drop is the branch that goes with the worktree, and dropAt its commit.
	drop, dropAt string
}

// InspectWorktree reads the linked worktree with the top folder p. dropBranch
// is the branch that Remove also deletes, or empty. It stays when
// another work tree has it.
//
// places are the paths, with slashes and relative to p, of the empty files
// that Sandpit makes on the host for a shadow file. An empty file that is not
// in Git is no work there.
//
// An agent could write the worktree, so InspectWorktree reads it as
// HostTree does. The caller checks that the main repository knows the
// worktree.
func InspectWorktree(ctx context.Context, p, dropBranch string, places ...string) (*WorktreeStatus, error) {
	info, err := Inspect(p)
	if err != nil {
		return nil, err
	}
	if info.CommonDir == "" || info.WorkTree != info.RealPath {
		return nil, fmt.Errorf("%s is not the top folder of a linked worktree", p)
	}
	s := &WorktreeStatus{Path: info.Path, Repo: mainWorkTree(info.WorkTree, info.GitDir, info.CommonDir), common: info.CommonDir}
	if _, err := os.Lstat(filepath.Join(info.GitDir, "locked")); err == nil {
		s.Locked = true
	}
	if fi, err := os.Stat(filepath.Join(info.GitDir, "modules")); err == nil && fi.IsDir() {
		s.Submodules = true
	}
	t, err := OpenHostTree(ctx, info.RealPath)
	if err != nil {
		return nil, err
	}
	defer t.Close()
	if s.Files, err = t.status(ctx, places...); err != nil {
		return nil, err
	}
	if len(s.Files) == 0 {
		if s.Repos, s.Unsearched, err = nestedRepos(ctx, info.RealPath); err != nil {
			return nil, err
		}
	}
	head, err := headCommit(ctx, info.RealPath)
	if err != nil {
		return nil, err
	}
	ref, err := gitLine(ctx, info.RealPath, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("read the branch of %s: %w", p, err)
	}
	s.Branch = strings.TrimPrefix(ref, "refs/heads/")
	refs, err := forEachRef(ctx, info.RealPath)
	if err != nil {
		return nil, err
	}
	// A symbolic ref holds no commits of its own: it can name the branch.
	refs = slices.DeleteFunc(refs, func(r Ref) bool { return r.Symbolic })
	var tips []string
	if ref == "" {
		tips = append(tips, head)
	}
	if dropBranch != "" {
		name := "refs/heads/" + dropBranch
		wts, err := listWorktrees(ctx, info.RealPath)
		if err != nil {
			return nil, err
		}
		inUse := slices.ContainsFunc(wts, func(w worktree) bool { return w.branch == name && !samePath(w.path, info.RealPath) })
		if i := slices.IndexFunc(refs, func(r Ref) bool { return r.Name == name }); i >= 0 && !inUse {
			s.drop, s.dropAt = dropBranch, refs[i].Object
			tips = append(tips, s.dropAt)
			refs = slices.Delete(refs, i, i+1)
		}
	}
	if len(tips) == 0 {
		return s, nil
	}
	store, err := OpenObjects(ctx, info.RealPath)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	s.Commits, err = store.CountCommits(ctx, tips, Objects(refs))
	return s, err
}

// nestedRepos returns the Git repositories in the worktree top that can have
// commits that are nowhere else, as paths relative to top. more tells that the
// worktree has too many folders for a complete search.
func nestedRepos(ctx context.Context, top string) (repos []string, more bool, err error) {
	rs := openRoots([]string{top})
	defer closeRoots(rs)
	w := newWalker(rs, nil)
	w.maxDirs, w.maxEntries, w.done = maxWorktreeDirs, maxWorktreeEntries, ctx.Done()
	dirs, complete := findGitDirs(w, nil)
	for _, dir := range dirs {
		// A repository that git cannot read can have commits too.
		if work, err := ownCommits(ctx, dir); err == nil && !work {
			continue
		}
		if rel, ok := relIn(top, dir); ok {
			repos = append(repos, strings.TrimSuffix(rel, "/.git"))
		}
	}
	slices.Sort(repos)
	return repos, !complete, ctx.Err()
}

// ownCommits tells if the Git repository with the Git directory dir has commits
// that its remotes do not have. A tag does not tell where it comes from: it
// counts only in a repository that has no branch of a remote. An agent can write
// the repository: the commands run as for the host repository in
// clonefetch.go.
func ownCommits(ctx context.Context, dir string) (bool, error) {
	refs, err := Refs(ctx, dir)
	if err != nil {
		return false, err
	}
	var own, tags, remote []Ref
	for _, r := range refs {
		switch {
		case r.Symbolic:
		case strings.HasPrefix(r.Name, "refs/remotes/"):
			remote = append(remote, r)
		case strings.HasPrefix(r.Name, "refs/tags/"):
			tags = append(tags, r)
		default:
			own = append(own, r)
		}
	}
	if len(remote) == 0 {
		own = append(own, tags...)
	}
	if len(own) == 0 {
		return false, nil
	}
	store, err := OpenObjects(ctx, dir)
	if err != nil {
		return false, err
	}
	defer store.Close()
	n, err := store.CountCommits(ctx, Objects(own), Objects(remote))
	return n > 0, err
}

// samePath tells if two paths name the same folder.
func samePath(a, b string) bool {
	if a == b {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}

// Remove removes the folder and the entry of a worktree, then the
// branch that InspectWorktree got as dropBranch. It returns the name of the
// branch that it deleted, or "". It runs no command that reads the files of the
// worktree.
func (s *WorktreeStatus) Remove(ctx context.Context) (branch string, err error) {
	if err := os.RemoveAll(s.Path); err != nil {
		return "", err
	}
	git := append(slices.Clone(safeGitArgs), "--git-dir="+s.common)
	if _, err := runGit(ctx, gitTimeout, s.common, append(slices.Clone(git), "worktree", "remove", "--force", "--", s.Path)...); err != nil {
		return "", err
	}
	removeEmptyParents(s.Path)
	if s.drop == "" {
		return "", nil
	}
	// The old commit: a branch that changed after InspectWorktree stays.
	if _, err := runGit(ctx, gitTimeout, s.common, append(git, "update-ref", "-d", "refs/heads/"+s.drop, s.dropAt)...); err != nil {
		return "", fmt.Errorf("delete the branch %s: %w", s.drop, err)
	}
	return s.drop, nil
}
