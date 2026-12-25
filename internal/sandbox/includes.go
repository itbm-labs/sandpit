package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// The host files that a clone or a new worktree does not get from Git: the
// files of CreateRequest.Include and of the file .worktreeinclude, and the
// changes that are not committed (CreateRequest.IncludeUncommitted).
//
// A copy that does not work gives a warning, and the sandbox starts: a file
// that nobody can read must not make the sandbox unusable.

const (
	// maxIncludes is the largest number of include patterns.
	maxIncludes = 100
	// maxCopiedNames is the number of names in CopiedFiles.
	maxCopiedNames = 20
	// maxNamedFiles is the number of files that a warning names.
	maxNamedFiles = 5
	// copyFilesTimeout limits the copy into a clone.
	copyFilesTimeout = 10 * time.Minute
	// cloneFilesExecID starts the IDs of the guest execs that change files
	// of a new clone (see cloneProbeExecID).
	cloneFilesExecID = guestproto.QuietExecPrefix + "files-"
	// cloneCopiedFile is the index of cloneCopiedScript in the Git folder of
	// the clone. The list has the suffix .list.
	cloneCopiedFile = "sandpit-copied"
	// maxRemoveArgs is the largest number of bytes of the names that one
	// guest exec deletes.
	maxRemoveArgs = 32 << 10
)

// CopiedFiles are the host files that Sandpit copied into the clone or the
// worktree of a new sandbox.
type CopiedFiles struct {
	Count int `json:"count"`
	// Names are the first maxCopiedNames paths, relative to the top folder
	// of the repository, with "/".
	Names []string `json:"names"`
}

// checkInclude checks the include options of a create request.
func checkInclude(req CreateRequest, mode Mode) *Error {
	if len(req.Include) == 0 && !req.IncludeUncommitted {
		return nil
	}
	if mode != ModeClone && req.Worktree == "" {
		if hasWorkspace(mode) {
			return errInvalid("Remove the option. Or use --mode clone or --worktree BRANCH.",
				"a sandbox in the mode %s has all files of its workspace, so it copies no extra files", mode)
		}
		return errInvalid("Use --mode clone or --worktree BRANCH.", "a sandbox in the mode %s has no Git repository to copy files from", mode)
	}
	if len(req.Include) > maxIncludes {
		return errInvalid("", "too many include patterns: %d (the limit is %d)", len(req.Include), maxIncludes)
	}
	for _, p := range req.Include {
		if err := workspace.CheckPattern(p); err != nil {
			return errInvalid("Give a pattern in the syntax of .gitignore, for example .env or config/*.local.", "bad include pattern %q: %v", cleanText(p, 100), err)
		}
	}
	return nil
}

// hostFiles are the host files to copy.
type hostFiles struct {
	// set is nil when there is no file to copy.
	set *workspace.FileSet
	// deleted are the files that the work tree of the host does not have.
	deleted  []string
	warnings []string
}

func (f *hostFiles) close() {
	if f.set != nil {
		_ = f.set.Close()
	}
}

func (f *hostFiles) warn(format string, args ...any) {
	f.warnings = append(f.warnings, fmt.Sprintf(format, args...))
}

// copied returns the state of a copy that worked, or nil.
func (f *hostFiles) copied() *CopiedFiles {
	if f.set == nil {
		return nil
	}
	names := f.set.Names()
	c := &CopiedFiles{Count: len(names), Names: []string{}}
	for _, n := range names[:min(len(names), maxCopiedNames)] {
		c.Names = append(c.Names, cleanText(n, 200))
	}
	return c
}

// fileList names the first files of a list, for example "a, b and 3 more".
func fileList(names []string) string {
	var parts []string
	for _, n := range names[:min(len(names), maxNamedFiles)] {
		parts = append(parts, cleanText(n, 200))
	}
	if n := len(names) - len(parts); n > 0 {
		return strings.Join(parts, ", ") + fmt.Sprintf(" and %d more", n)
	}
	return strings.Join(parts, ", ")
}

// openHostFiles finds the files of the work tree top to copy. For a clone, it
// also warns about the changes that are not committed. The caller closes the
// result.
func openHostFiles(ctx context.Context, top string, patterns []string, uncommitted, clone bool) *hostFiles {
	f := &hostFiles{}
	fail := func(what string, err error) *hostFiles {
		f.warn("Sandpit cannot %s of %s: %s.", what, top, cleanText(err.Error(), maxErrText))
		return f
	}
	t, err := workspace.OpenHostTree(ctx, top)
	if errors.Is(err, workspace.ErrNoCommits) {
		if clone {
			f.warn("The repository %s has no commits, so the clone has no files. Make a first commit, then remove the sandbox and make it again.", top)
		}
		return f
	}
	if err != nil {
		return fail("read the files", err)
	}
	defer t.Close()

	names, err := t.Included(ctx)
	if err != nil {
		fail("copy the files of "+workspace.WorktreeInclude, err)
	}
	if len(patterns) > 0 {
		found, err := t.Match(ctx, patterns)
		switch {
		case err != nil:
			fail("copy the include files", err)
		case len(found) == 0:
			f.warn("No file of %s matches the include patterns, so Sandpit copied none: %s. A pattern finds only files that Git does not track.", top, fileList(patterns))
		}
		names = append(names, found...)
	}
	if clone || uncommitted {
		u, err := t.Uncommitted(ctx)
		if err != nil {
			fail("read the changes", err)
			u = &workspace.Uncommitted{}
		}
		if uncommitted {
			names = append(names, u.Changed...)
			f.deleted = u.Deleted
		} else {
			f.warnUncommitted(top, u, names)
		}
	}
	if len(names) == 0 {
		return f
	}
	set, err := workspace.NewFileSet(top, names)
	if errors.Is(err, workspace.ErrTooManyFiles) {
		f.warn("The files to copy from %s are too many, so Sandpit copied none of them: %v. Use patterns that match fewer files.", top, err)
		f.deleted = nil
		return f
	}
	if err != nil {
		f.deleted = nil
		return fail("copy the files", err)
	}
	if len(set.Skipped) > 0 {
		f.warn("Sandpit did not copy %s, because a link must not lead out of the repository, and a special file has no contents: %s.",
			cloneinfo.Count(len(set.Skipped), "path", "paths"), fileList(set.Skipped))
	}
	if len(set.Names()) == 0 {
		_ = set.Close()
		return f
	}
	f.set = set
	return f
}

// warnUncommitted warns about the changes u that a clone does not have.
// copied are the files that the clone gets.
func (f *hostFiles) warnUncommitted(top string, u *workspace.Uncommitted, copied []string) {
	have := make(map[string]bool, len(copied))
	for _, n := range copied {
		have[n] = true
	}
	missing := slices.DeleteFunc(u.All(), func(n string) bool { return have[n] })
	if len(missing) == 0 {
		return
	}
	verb := "have"
	if len(missing) == 1 {
		verb = "has"
	}
	f.warn("%s of %s %s changes that are not committed, so the clone does not have them: %s. Commit them, then run in the sandbox: git pull source HEAD. Or make the sandbox again with --include-uncommitted.",
		cloneinfo.Count(len(missing), "file", "files"), top, verb, fileList(missing))
}

// copyIntoWorktree copies the host files of a create request into the new
// worktree wt. It returns the copied files and the warnings. The error tells
// that the create cannot go on.
func copyIntoWorktree(ctx context.Context, req CreateRequest, repo workspace.Info, wt *workspace.Worktree) (*CopiedFiles, []string, *Error) {
	if repo.WorkTree == "" {
		return nil, nil, nil
	}
	if !wt.New {
		if len(req.Include) > 0 || req.IncludeUncommitted {
			return nil, []string{fmt.Sprintf("The worktree %s was there before, so Sandpit copied no files into it.", wt.Path)}, nil
		}
		return nil, nil, nil
	}
	if req.IncludeUncommitted {
		same, err := workspace.SameHead(ctx, repo.WorkTree, wt.Path)
		if err != nil {
			return nil, nil, newError(CodeInternal, "", "cannot compare the worktree with %s: %s", repo.WorkTree, cleanText(err.Error(), maxErrText))
		}
		if !same {
			return nil, nil, errInvalid("Commit the changes. Or make the worktree with no --include-uncommitted.",
				"the branch %q starts at another commit than the changes of %s, so Sandpit cannot copy them", cleanText(wt.Branch, 128), repo.WorkTree)
		}
	}
	f := openHostFiles(ctx, repo.WorkTree, req.Include, req.IncludeUncommitted, false)
	defer f.close()
	var err error
	if f.set != nil {
		if !req.IncludeUncommitted {
			// Another branch can track a file that this one does not.
			err = f.set.SkipExisting(wt.Path)
		}
		if err == nil {
			err = f.set.CopyTo(ctx, wt.Path)
		}
	}
	if err == nil && len(f.deleted) > 0 {
		err = workspace.RemoveFiles(wt.Path, f.deleted)
	}
	if ctx.Err() != nil {
		return nil, nil, asError(ctx.Err(), CodeUnavailable)
	}
	if err != nil {
		f.warn("Sandpit did not copy all files into the worktree %s: %s.", wt.Path, cleanText(err.Error(), maxErrText))
		return nil, f.warnings, nil
	}
	c := f.copied()
	if c != nil && c.Count == 0 {
		c = nil
	}
	return c, f.warnings, nil
}

// copyIntoClone copies the host files of the sandbox sb into its new clone in
// the guest of rt. The error tells that the sandbox does not run.
func (m *manager) copyIntoClone(ctx context.Context, rt *runtime, sb *Sandbox) (*CopiedFiles, []string, *Error) {
	c := sb.Clone
	ctx, cancel := context.WithTimeout(ctx, copyFilesTimeout)
	defer cancel()
	f := openHostFiles(ctx, c.Source, c.Include, c.IncludeUncommitted, true)
	defer f.close()
	var err error
	if f.set != nil {
		err = m.putFiles(ctx, rt, c.Path, f.set)
	}
	if err == nil && len(f.deleted) > 0 {
		err = m.removeFromClone(ctx, rt, sb, f.deleted)
	}
	if f.set != nil || len(f.deleted) > 0 {
		m.noteCopied(ctx, rt, sb)
	}
	if ctx.Err() != nil {
		return nil, nil, guestError(sb.Name, ctx.Err())
	}
	if err != nil {
		f.warn("Sandpit did not copy all files into the clone: %s. Copy them with: sandpit cp PATH %s:%s", asError(err, CodeInternal).Message, sb.Name, c.Path)
		return nil, f.warnings, nil
	}
	return f.copied(), f.warnings, nil
}

// putFiles writes the files of set to the guest folder dst.
func (m *manager) putFiles(ctx context.Context, rt *runtime, dst string, set *workspace.FileSet) error {
	pr, pw := io.Pipe()
	var werr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		werr = set.WriteTar(pw)
		pw.CloseWithError(werr)
	}()
	err := putTar(ctx, rt, dst, pr)
	// The guest can stop to read before the end of the stream.
	pr.Close()
	<-done
	if werr != nil && !errors.Is(werr, io.ErrClosedPipe) {
		return werr
	}
	return err
}

// cloneRemoveScript deletes the files $2... of the clone $1.
const cloneRemoveScript = `read -r _
cd "$1" || exit 1
shift
rm -f -- "$@"`

// removeFromClone deletes the files names of the clone of sb.
func (m *manager) removeFromClone(ctx context.Context, rt *runtime, sb *Sandbox, names []string) error {
	for len(names) > 0 {
		n, size := 0, 0
		for n < len(names) && (n == 0 || size+len(names[n]) < maxRemoveArgs) {
			size += len(names[n]) + 1
			n++
		}
		args := append([]string{sb.Clone.Path}, names[:n]...)
		code, msg, xerr := m.guestScript(ctx, rt, sb.Name, cloneFilesExecID+randHex(4), cloneRemoveScript, args, io.Discard)
		if xerr != nil {
			return xerr
		}
		if code != 0 {
			return newError(CodeInternal, "", "rm failed with exit code %d: %s", code, msg)
		}
		names = names[n:]
	}
	return nil
}

// cloneCopiedScript keeps which files of the new clone $1 Git shows because
// Sandpit copied or deleted them, so that they do not count as work of the agent
// (cloneProbeScript). It makes an index with all files, and the list of the
// differences to the commit. It runs before the agent starts. The copy of the
// index keeps its time (see cloneDiffScript).
const cloneCopiedScript = `IFS= read -r _ || exit 3
c=$1 i=$1/.git/` + cloneCopiedFile + `
cd "$c" || exit 3
rm -f "$i" "$i.lock" "$i.list"
cp -p "$c/.git/index" "$i" || exit 4
GIT_INDEX_FILE=$i
export GIT_INDEX_FILE
g() { git --git-dir="$c/.git" --work-tree="$c" "$@"; }
g add --all . && g diff-index --cached --name-status --no-renames -z HEAD -- >"$i.list" && exit
code=$?
rm -f "$i" "$i.lock" "$i.list"
exit $code`

// noteCopied runs cloneCopiedScript in the clone of sb. Without its result,
// the copied files count as files that the agent did not commit.
func (m *manager) noteCopied(ctx context.Context, rt *runtime, sb *Sandbox) {
	code, msg, xerr := m.guestScript(ctx, rt, sb.Name, cloneFilesExecID+randHex(4), cloneCopiedScript, []string{sb.Clone.Path}, io.Discard)
	if xerr == nil && code != 0 {
		xerr = newError(CodeInternal, "", "git failed with exit code %d: %s", code, msg)
	}
	if xerr != nil {
		m.log.Warn("cannot note the copied files of a clone; they count as files that are not committed", "sandbox", sb.Name, "err", xerr.Message)
	}
}

// addWarnings adds the warnings that the sandbox does not have. The caller
// holds m.mu.
func addWarnings(sb *Sandbox, warnings []string) {
	for _, w := range warnings {
		if !slices.Contains(sb.Warnings, w) {
			// A new list, so that a snapshot of before does not change.
			sb.Warnings = append(slices.Clone(sb.Warnings), w)
		}
	}
}
