package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Clone mode: Diff and Patch.
//
// The changes of a clone are the difference between the newest commit that
// the host repository also has and the work tree of the clone. In a running
// sandbox, git in the guest makes the list or the patch, with the files that
// are not committed. The refs of sandpit-<name> do not count as commits of the
// host, so the automatic fetch does not change the result. For a stopped
// sandbox, git on the host compares the commits that the last check fetched.

const (
	// cloneDiffExecID starts the IDs of the guest execs of a diff (see
	// cloneProbeExecID).
	cloneDiffExecID = guestproto.QuietExecPrefix + "diff-"
	// cloneDiffFile starts the names of the output files in the Git folder of
	// the clone.
	cloneDiffFile = "sandpit-diff-"
	// cloneDiffTimeout limits the git commands of a diff in the guest.
	cloneDiffTimeout = 5 * time.Minute
	// maxCloneList is the largest list of changes that the manager reads.
	maxCloneList = 256 << 20
	// maxClonePaths is the largest number of bytes of the paths of a diff:
	// they are arguments of git.
	maxClonePaths = 256 << 10
)

// cloneDiffScript writes the difference between the base of the clone $1 and
// its work tree to the file $2 in the Git folder. $3 is the folder with the
// objects of the host, and $4 the number of commits of the host that follow.
// The other arguments are the paths, or none for all. %s is the git command.
//
// It prints the base, the commit of HEAD, the ref of HEAD and the number of
// commits, each with a NUL byte. A private index has the untracked files, so
// that git diff shows them and the index of the agent does not change. It
// keeps the time of the index, or git misses a change of a file with the same
// size in the same second. A diff that an earlier daemon did not remove goes
// after an hour, with its index. The index of a diff that runs stays: its time
// can be old, but its output file is new.
const cloneDiffScript = `IFS= read -r _ || exit 3
c=$1 f=$1/.git/$2 n=$4
export GIT_ALTERNATE_OBJECT_DIRECTORIES="$3"
shift 4
cd "$c" || exit 3
command -v git >/dev/null || exit 127
g() { git --git-dir="$c/.git" --work-tree="$c" "$@"; }
find "$c/.git" -maxdepth 1 -name '` + cloneDiffFile + `*' -mmin +60 -exec sh -c 'for f; do
  d=${f%%%%.lock}; d=${d%%%%.index}
  [ "$d" != "$f" ] && [ -e "$d" ] || rm -f "$f" "$f.index" "$f.index.lock"
done' sh {} + 2>/dev/null
: >"$f" || exit 4
tips=
while [ "$n" -gt 0 ]; do
  tips="$tips $1"
  n=$((n - 1))
  shift
done
head=$(g rev-parse --verify --quiet 'HEAD^{commit}')
have=$(printf '%%s\n' $tips | g cat-file --batch-check='%%(objectname) %%(objecttype)' | sed -n 's/ commit$//p')
base=
if [ -n "$head" ] && [ -n "$have" ]; then
  base=$(g merge-base "$head" $have)
fi
commits=0
if [ -n "$head" ]; then
  commits=$(g rev-list --count "$head" ${base:+--not "$base"} --) || exit 4
fi
from=${base:-$(g hash-object -t tree /dev/null)}
ref=$(g symbolic-ref --quiet HEAD)
index=$(g rev-parse --path-format=absolute --git-path index 2>/dev/null) || index=$c/.git/index
rm -f "$f.index"
if [ -f "$index" ]; then cp -p "$index" "$f.index" || exit 4; fi
export GIT_INDEX_FILE="$f.index"
g -c advice.addEmbeddedRepo=false add --intent-to-add -- . 2>/dev/null ||
  g ls-files -z --others --exclude-standard | xargs -0 -n 1 git --git-dir="$c/.git" --work-tree="$c" --literal-pathspecs -c advice.addEmbeddedRepo=false add --intent-to-add -- 2>/dev/null
g %s "$from" -- "$@" >"$f"
code=$?
rm -f "$f.index"
if [ "$code" -ne 0 ]; then
  rm -f "$f"
  exit "$code"
fi
printf '%%s\0%%s\0%%s\0%%s\0' "$base" "$head" "$ref" "$commits"`

// clonePaths checks the paths of a diff of a clone, as reviewPaths does. It
// returns nil for all paths.
func clonePaths(sb *Sandbox, in []string) ([]string, *Error) {
	mt := backend.Mount{Destination: sb.Clone.Path}
	if len(sb.Mounts) > 0 {
		mt.Source = sb.Mounts[0].Source
	}
	out, xerr := reviewPaths(mt, in)
	if xerr != nil {
		return nil, xerr
	}
	size := 0
	for _, p := range out {
		if p == "." {
			return nil, nil
		}
		size += len(p) + 1
	}
	if size > maxClonePaths {
		return nil, errInvalid("Name a folder, or fewer paths.", "the paths are too long together: %d KiB, and the limit is %d KiB", size>>10, maxClonePaths>>10)
	}
	return out, nil
}

// cloneDiffRun is one diff of a clone.
type cloneDiffRun struct {
	m *manager
	e *entry
	// sb is the sandbox at the start of the run.
	sb    *Sandbox
	paths []string
}

// openCloneDiff checks a diff request for the sandbox of e, in clone mode.
func (m *manager) openCloneDiff(e *entry, sb *Sandbox, paths []string, git, ignored bool) (*cloneDiffRun, *Error) {
	if sb.Clone == nil || !sb.Clone.Ready {
		return nil, newError(CodeConflict, "The first start makes the clone: sandpit start "+sb.Name, "sandbox %s has no clone yet", sb.Name)
	}
	if git || ignored {
		return nil, errInvalid("Leave the option out. To see ignored files, run: sandpit exec "+sb.Name+" -- git status --ignored",
			"sandbox %s is in clone mode, and the options for the changes in .git folders and of ignored paths are only for review mode", sb.Name)
	}
	rel, xerr := clonePaths(sb, paths)
	if xerr != nil {
		return nil, xerr
	}
	return &cloneDiffRun{m: m, e: e, sb: sb, paths: rel}, nil
}

// tips returns the commits of the host repository, with no commit that only a
// ref of the sandbox names.
func (r *cloneDiffRun) tips(ctx context.Context) ([]string, *Error) {
	refs, err := workspace.Refs(ctx, r.sb.Clone.Source)
	if err != nil {
		return nil, r.fail(ctx, err)
	}
	_, others := workspace.SplitRefs(refs, r.sb.Clone.Remote)
	return cloneTips(others, r.sb.Clone.Remote), nil
}

func (r *cloneDiffRun) fail(ctx context.Context, err error) *Error {
	if ctx.Err() != nil {
		return asError(ctx.Err(), CodeUnavailable)
	}
	if _, serr := os.Stat(r.sb.Clone.Source); errors.Is(serr, fs.ErrNotExist) {
		return newError(CodeConflict, folderBackHint(r.sb.Name)+".", "the workspace %s of sandbox %s does not exist any more", r.sb.Clone.Source, r.sb.Name)
	}
	return reviewError(r.sb.Name, "read the changes", err)
}

// open makes the list or the patch. The caller closes the reader. For a
// stopped sandbox, warnings tell what the changes do not have.
func (r *cloneDiffRun) open(ctx context.Context, o workspace.CloneDiffOptions, limit int64) (io.ReadCloser, *review.CloneRange, []string, *Error) {
	if guestServes(r.sb) {
		rt, xerr := r.m.guestRuntime(r.e)
		if xerr != nil {
			return nil, nil, nil, xerr
		}
		rc, cr, xerr := r.openGuest(ctx, rt, o, limit)
		return rc, cr, nil, xerr
	}
	return r.openHost(ctx, o, limit)
}

// hostObjects returns the guest path of the objects of the host repository.
func (r *cloneDiffRun) hostObjects() string {
	if info, err := workspace.Inspect(r.sb.Clone.Source); err == nil && info.CommonDir != "" {
		return guestPath(info.CommonDir) + "/objects"
	}
	return cloneSourceDir + "/.git/objects"
}

// openGuest runs git in the guest. The output goes through a file, because the
// guest closes an exec stream whose reader is slower than the command.
func (r *cloneDiffRun) openGuest(ctx context.Context, rt *runtime, o workspace.CloneDiffOptions, limit int64) (io.ReadCloser, *review.CloneRange, *Error) {
	tips, xerr := r.tips(ctx)
	if xerr != nil {
		return nil, nil, xerr
	}
	c := r.sb.Clone
	file := cloneDiffFile + randHex(8)
	script := fmt.Sprintf(cloneDiffScript, strings.Join(workspace.CloneDiffArgs(o), " "))
	args := append([]string{c.Path, file, r.hostObjects(), fmt.Sprint(len(tips))}, tips...)
	args = append(args, r.paths...)
	gctx, cancel := context.WithTimeout(ctx, cloneDiffTimeout)
	defer cancel()
	var out capWriter
	code, msg, xerr := r.m.guestScript(gctx, rt, r.sb.Name, cloneDiffExecID+randHex(4), script, args, &out)
	clean := sync.OnceFunc(func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _, _ = r.m.guestScript(cctx, rt, r.sb.Name, cloneDiffExecID+randHex(4), cloneCleanScript, []string{c.Path, file}, io.Discard)
	})
	if xerr != nil {
		clean()
		return nil, nil, xerr
	}
	if code != 0 {
		return nil, nil, (&cloneRun{name: r.sb.Name}).gitFailed("show the changes", code, msg)
	}
	cr, err := parseCloneRange(out.b.String())
	if err != nil || out.over {
		clean()
		return nil, nil, r.fail(ctx, errors.New("git in the guest gave an answer that is not valid"))
	}
	rc, err := openGuestFile(ctx, rt, r.sb.Name, c.Path+"/.git/"+file, limit)
	if err != nil {
		clean()
		return nil, nil, r.fail(ctx, err)
	}
	return &closeThen{ReadCloser: rc, then: clean}, cr, nil
}

// parseCloneRange reads the output of cloneDiffScript.
func parseCloneRange(s string) (*review.CloneRange, error) {
	f := strings.Split(s, "\x00")
	if len(f) != 5 || f[4] != "" {
		return nil, errors.New("bad number of fields")
	}
	for _, id := range f[:2] {
		if id != "" && !workspace.ValidObjectID(id) {
			return nil, errors.New("bad commit ID")
		}
	}
	n, err := probeCount(f[3])
	if err != nil {
		return nil, err
	}
	cr := &review.CloneRange{Base: f[0], Head: f[1], Commits: n, Uncommitted: true}
	if b, ok := strings.CutPrefix(f[2], "refs/heads/"); ok && workspace.ValidBranch(b) {
		cr.Branch = b
	}
	return cr, nil
}

// openHost runs git on the host for a stopped sandbox.
func (r *cloneDiffRun) openHost(ctx context.Context, o workspace.CloneDiffOptions, limit int64) (io.ReadCloser, *review.CloneRange, []string, *Error) {
	sb, c := r.sb, r.sb.Clone
	start := "Start it, then try again: sandpit start " + sb.Name
	if sb.State != StateStopped && sb.State != StateError {
		return nil, nil, nil, newError(CodeUnavailable, "Try again in a moment.", "sandbox %s has the state %s", sb.Name, sb.State)
	}
	if c.CheckedAt.IsZero() {
		return nil, nil, nil, newError(CodeConflict, start, "sandbox %s is stopped, and Sandpit could not read its clone before the stop", sb.Name)
	}
	var warnings []string
	if c.Unknown() {
		warnings = append(warnings, fmt.Sprintf("Sandpit could not read the clone of sandbox %s before its stop, so newer changes can be missing. To see them, start it: sandpit start %s", sb.Name, sb.Name))
	} else if lost := cloneinfo.Lost(0, c.UncommittedFiles, 0); lost != "" {
		warnings = append(warnings, fmt.Sprintf("Sandbox %s is stopped, so the changes do not have its %s. To see them, start it: sandpit start %s", sb.Name, lost, sb.Name))
	}
	cr := &review.CloneRange{Head: c.Head, Branch: c.Branch}
	if c.Head == "" {
		return io.NopCloser(strings.NewReader("")), cr, warnings, nil
	}
	tips, xerr := r.tips(ctx)
	if xerr != nil {
		return nil, nil, nil, xerr
	}
	store, err := workspace.OpenObjects(ctx, c.Source)
	if err != nil {
		return nil, nil, nil, r.fail(ctx, err)
	}
	fail := func(xerr *Error) (io.ReadCloser, *review.CloneRange, []string, *Error) {
		_ = store.Close()
		return nil, nil, nil, xerr
	}
	have, err := store.HasCommits(ctx, []string{c.Head})
	if err != nil {
		return fail(r.fail(ctx, err))
	}
	if !have[c.Head] {
		return fail(newError(CodeConflict, start, "sandbox %s is stopped, and the host repository %s does not have its commits", sb.Name, c.Source))
	}
	if cr.Base, err = store.MergeBase(ctx, c.Head, tips); err != nil {
		return fail(r.fail(ctx, err))
	}
	var not []string
	from := cr.Base
	if from == "" {
		from = store.EmptyTree()
	} else {
		not = []string{from}
	}
	if cr.Commits, err = store.CountCommits(ctx, []string{c.Head}, not); err != nil {
		return fail(r.fail(ctx, err))
	}
	dctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer store.Close()
		pw.CloseWithError(store.Diff(dctx, &limitWriter{w: pw, n: limit}, o, from, c.Head, r.paths))
	}()
	return &closeThen{ReadCloser: pr, then: func() {
		cancel()
		<-done
	}}, cr, warnings, nil
}

// cloneDiff is Diff for a sandbox in clone mode.
func (m *manager) cloneDiff(ctx context.Context, e *entry, sb *Sandbox, o DiffOptions) (*review.Diff, error) {
	r, xerr := m.openCloneDiff(e, sb, o.Paths, o.Git, o.Ignored)
	if xerr != nil {
		return nil, xerr
	}
	rc, cr, warnings, xerr := r.open(ctx, workspace.CloneDiffOptions{List: true}, maxCloneList)
	if xerr != nil {
		return nil, xerr
	}
	defer rc.Close()
	d, err := review.ParseGitDiff(rc)
	if err != nil {
		return nil, r.fail(ctx, err)
	}
	d.Clone = cr
	d.Warnings = append(warnings, d.Warnings...)
	return d, nil
}

// clonePatch is Patch for a sandbox in clone mode.
func (m *manager) clonePatch(ctx context.Context, e *entry, sb *Sandbox, o PatchOptions) (io.ReadCloser, error) {
	if len(o.Expect) > 0 {
		return nil, errInvalid("Leave expect out.", "the changes of a sandbox in clone mode have no digests")
	}
	r, xerr := m.openCloneDiff(e, sb, o.Paths, o.Git, o.Ignored)
	if xerr != nil {
		return nil, xerr
	}
	limit := review.DefaultMaxPatchBytes
	if o.Binary {
		limit = review.DefaultMaxBinaryPatchBytes
	}
	rc, _, _, xerr := r.open(ctx, workspace.CloneDiffOptions{Context: o.Context, Binary: o.Binary}, limit)
	if xerr != nil {
		return nil, xerr
	}
	// The first part, so that most errors come before the status of the answer.
	var head bytes.Buffer
	if _, err := head.ReadFrom(io.LimitReader(rc, patchBuffer)); err != nil {
		rc.Close()
		return nil, r.fail(ctx, err)
	}
	if head.Len() < patchBuffer {
		rc.Close()
		return io.NopCloser(&head), nil
	}
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(&head, rc), rc}, nil
}

// closeThen runs then after the first Close.
type closeThen struct {
	io.ReadCloser
	then func()
	once sync.Once
}

func (c *closeThen) Close() error {
	err := c.ReadCloser.Close()
	c.once.Do(c.then)
	return err
}

// capWriter keeps at most maxCloneField bytes. over tells that there were
// more.
type capWriter struct {
	b    strings.Builder
	over bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if w.b.Len()+len(p) > maxCloneField {
		w.over = true
		return len(p), nil
	}
	return w.b.Write(p)
}

// limitWriter gives review.ErrPatchLimit for more than n bytes.
type limitWriter struct {
	w io.Writer
	n int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n -= int64(len(p)); l.n < 0 {
		return 0, review.ErrPatchLimit
	}
	return l.w.Write(p)
}

// openGuestFile opens the regular file p of the guest of rt. A file larger
// than limit gives review.ErrPatchLimit.
func openGuestFile(ctx context.Context, rt *runtime, name, p string, limit int64) (io.ReadCloser, error) {
	st, resp, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpFilesGet, Path: p})
	if err != nil {
		return nil, guestCallError(name, resp, err)
	}
	cs := newCtxStream(ctx, st)
	tr := tar.NewReader(cs)
	hdr, err := tr.Next()
	switch {
	case err != nil:
		err = fmt.Errorf("read the file from the guest: %w", err)
	case hdr.Typeflag != tar.TypeReg:
		err = errors.New("the guest gave no file")
	case hdr.Size > limit:
		err = review.ErrPatchLimit
	}
	if err != nil {
		cs.Close()
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{tr, cs}, nil
}

// changesElsewhere is the error of Diff and Apply for a sandbox in the mode
// direct or mountless, and of Apply for the mode clone: it tells where the
// changes are.
func changesElsewhere(sb *Sandbox) *Error {
	const wait = "To see changes before they reach the host, make a sandbox with --mode review."
	switch {
	case sb.Mode == ModeDirect:
		see := "Look at the files in " + sb.Workspace + "."
		if info, err := workspace.Inspect(sb.Workspace); err == nil && info.GitDir != "" {
			see = "See the changes with: " + gitCommand(sb.Workspace, "diff") + "."
		}
		return errInvalid(see+" "+wait, "sandbox %s is not in review mode: it writes to the workspace %s itself", sb.Name, sb.Workspace)
	case sb.Mode == ModeClone && sb.Clone != nil:
		c := sb.Clone
		branch := c.Branch
		if branch == "" {
			branch = "BRANCH"
		}
		return errInvalid(fmt.Sprintf("Fetch the commits, then merge them: %s, then %s.", gitCommand(c.Source, "fetch", c.Remote), gitCommand(c.Source, "merge", c.Remote+"/"+branch)),
			"sandbox %s is not in review mode: it is in clone mode, and its commits are the way to the host", sb.Name)
	}
	return errInvalid("Copy files from it with: sandpit cp "+sb.Name+":PATH . "+wait, "sandbox %s is not in review mode: it has no workspace on the host", sb.Name)
}
