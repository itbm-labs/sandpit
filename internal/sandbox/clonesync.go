package sandbox

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Clone mode: the check of the clone, and the automatic fetch.
//
// The commits of a sandbox in clone mode are only on the sandbox disk. The
// manager counts the commits that the host repository does not have and the
// files that are not committed, and keeps the numbers in CloneState: at a
// stop, before a forced remove, and when a client asks for it (CheckClone),
// for example at the end of an agent session. With clone.auto_fetch, the
// check first gets the commits: git in the guest writes a bundle, the
// manager adds its pack to the object store of the host repository, and
// makes the branches refs/remotes/sandpit-<name>/*. It does not do this for an
// attempt of a task that runs (SetCloneHold): the other attempts read the host
// repository, so they would see the work of this one.
//
// The commits that only a new tag has, or only a detached HEAD, come under the
// name of an extra branch (clonetags.go).
//
// All that the guest sends is untrusted. The manager checks the format and
// the limits of the answers, and package workspace imports the pack with a
// private Git directory (workspace.ObjectStore).

const (
	// cloneStopTimeout limits the check of the clone before a stop.
	cloneStopTimeout = 2 * time.Minute
	// cloneRemoveTimeout limits the check of the clone before a forced
	// remove of a running sandbox.
	cloneRemoveTimeout = time.Minute
	// cloneDiskStopTimeout limits the check of the clone before the stop
	// of a sandbox above its disk limit.
	cloneDiskStopTimeout = 30 * time.Second
	// cloneCheckTimeout limits a check that a client asks for.
	cloneCheckTimeout = 5 * time.Minute
	// cloneHostTimeout limits the count of the commits on the host for Get
	// and List.
	cloneHostTimeout = 5 * time.Second
	// maxCloneBundle is the largest bundle that the manager gets from a
	// guest.
	maxCloneBundle = 1 << 30
	// maxCloneTips is the largest number of commits of the host that the
	// manager names to git in the guest.
	maxCloneTips = 1000
	// maxCloneBranches is the largest number of branches of a clone.
	maxCloneBranches = 2000
	// maxCloneTags is the largest number of new tags of a clone that the
	// manager reads.
	maxCloneTags = 1000
	// maxStoredBranches is the largest number of branches in CloneState.
	maxStoredBranches = 200
	// maxCloneField is the longest field of the answer of the probe, and
	// maxCloneEntry is the longest tag or path that the manager reads. A
	// path has at most 4096 bytes.
	maxCloneField = 512 << 10
	maxCloneEntry = 8 << 10
	// maxCopiedEntries and maxCopiedBytes limit the names of the copied files
	// that the manager reads. The number of files that Sandpit copies has a
	// smaller limit.
	maxCopiedEntries = 100000
	maxCopiedBytes   = 32 << 20
	// maxCloneCount is the largest number of commits or files that the
	// manager accepts from a guest.
	maxCloneCount = 1 << 30
	// maxCloneNote is the longest CloneState.Note.
	maxCloneNote = 400
	// cloneProbeExecID and cloneBundleExecID start the IDs of the guest
	// execs of a check. The ID ends with 8 hex digits, so the exec API
	// cannot give it (see cloneExecID).
	cloneProbeExecID  = guestproto.QuietExecPrefix + "probe-"
	cloneBundleExecID = guestproto.QuietExecPrefix + "bundle-"
	// cloneBundleFile is the bundle in the Git folder of the clone.
	cloneBundleFile = "sandpit-fetch.bundle"
)

// CloneBranch is a branch of the clone of a sandbox at the last check.
type CloneBranch struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
}

// Unknown tells that the numbers of the clone state can be too small: no
// check worked since the last start of the sandbox. A sandbox that runs is
// always unknown.
func (c *CloneState) Unknown() bool {
	return c != nil && c.Ready && (c.Unchecked || c.CheckedAt.IsZero())
}

// Lost tells what the removal of the sandbox disk deletes, for example "2
// commits that are not on the host and 1 file that is not committed". It
// returns "" when the last check found nothing.
func (c *CloneState) Lost() string {
	if c == nil || !c.Ready {
		return ""
	}
	return cloneinfo.Lost(c.UnfetchedCommits, c.UncommittedFiles, c.Stashes)
}

// cloneRemoveWarning returns the warning of a remove of a sandbox in clone
// mode that deleted work, or that can have deleted work, or "".
func cloneRemoveWarning(sb *Sandbox) string {
	c := sb.Clone
	if c == nil || !c.Ready {
		return ""
	}
	lost := c.Lost()
	switch {
	case c.Unknown() && lost != "":
		return fmt.Sprintf("At the last check, sandbox %s had %s, and it can have more: Sandpit could not check it before the remove. The remove deleted this work with the sandbox disk.", sb.Name, lost)
	case c.Unknown():
		return fmt.Sprintf("Sandpit could not check the clone of sandbox %s before the remove. Commits that you did not fetch went with the sandbox disk.", sb.Name)
	case lost != "":
		return fmt.Sprintf("Sandbox %s had %s. The remove deleted this work with the sandbox disk.", sb.Name, lost)
	}
	return ""
}

// checkCloneCounts checks the numbers and the branches of a clone state of
// a state file.
func checkCloneCounts(c *CloneState) error {
	if c.UnfetchedCommits < 0 || c.UnmergedCommits < 0 || c.UncommittedFiles < 0 || c.Stashes < 0 {
		return errors.New("the clone state has a negative number")
	}
	if len(c.Branches) > maxStoredBranches {
		return errors.New("the clone state has too many branches")
	}
	for _, b := range c.Branches {
		if !workspace.ValidBranch(b.Name) || !workspace.ValidObjectID(b.Commit) {
			return errors.New("the clone state has a bad branch")
		}
	}
	return nil
}

// updateClone changes the clone state of e in a copy, so that a snapshot of
// before does not change, and writes the state file.
func (m *manager) updateClone(e *entry, f func(c *CloneState)) {
	m.update(e, func(s *Sandbox) {
		if s.Clone != nil {
			c := *s.Clone
			f(&c)
			s.Clone = &c
		}
	})
}

// cloneStarted marks the clone of a sandbox in clone mode that starts: it
// can get commits that the last check did not see.
func (m *manager) cloneStarted(e *entry) {
	m.mu.Lock()
	c := e.sb.Clone
	mark := c != nil && c.Ready && !c.Unchecked
	m.mu.Unlock()
	if mark {
		m.updateClone(e, func(c *CloneState) { c.Unchecked = true })
	}
}

// cloneAtStop checks the clone of a sandbox in clone mode before a stop or a
// forced remove (checkAtStop), for at most timeout, and gives up on an error:
// the clone state then stays unknown. last tells that no process of the sandbox
// runs. progress can be nil.
func (m *manager) cloneAtStop(ctx context.Context, e *entry, rt *runtime, timeout time.Duration, last bool, progress func(string)) {
	if progress != nil {
		progress("getting the commits of the sandbox")
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if xerr := m.checkClone(cctx, e, rt, last); xerr != nil {
		m.log.Warn("cannot check the clone of a sandbox before its stop", "sandbox", rt.name, "err", xerr.Message)
	}
}

// checkCloneNow is CheckClone.
func (m *manager) checkCloneNow(ctx context.Context, key string) (*Sandbox, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if sb.Mode != ModeClone || sb.Clone == nil {
		return nil, errInvalid("", "sandbox %s is not in clone mode", sb.Name)
	}
	cctx, cancel := context.WithTimeout(ctx, cloneCheckTimeout)
	defer cancel()
	switch {
	case sb.State == StateStopping:
		// The stop checks the clone (checkAtStop). A session that ended because
		// of the stop asks for the result.
		if err := lockEntry(cctx, e); err != nil {
			return nil, asError(err, CodeUnavailable)
		}
		unlockEntry(e)
	case guestServes(sb) && sb.Clone.Ready:
		rt, xerr := m.guestRuntime(e)
		if xerr != nil {
			return nil, xerr
		}
		if xerr := m.checkClone(cctx, e, rt, false); xerr != nil {
			return nil, xerr
		}
	}
	return m.get(ctx, key)
}

// checkClone counts the commits and the files of the clone of e that are
// only on the sandbox disk, and stores the numbers. With clone.auto_fetch,
// it first fetches the commits into the host repository. last tells that no
// process of the sandbox runs and that the sandbox stops after the check, so its
// numbers stay correct.
func (m *manager) checkClone(ctx context.Context, e *entry, rt *runtime, last bool) *Error {
	select {
	case e.cloneLock <- struct{}{}:
		defer func() { <-e.cloneLock }()
	case <-ctx.Done():
		return asError(ctx.Err(), CodeUnavailable)
	}
	sb, _ := m.snapshot(e)
	if sb.Clone == nil {
		return errInvalid("", "sandbox %s is not in clone mode", sb.Name)
	}
	r := &cloneRun{m: m, rt: rt, name: sb.Name, clone: sb.Clone, fetch: m.settings().CloneAutoFetch()}
	m.mu.Lock()
	hold := m.cloneHold
	m.mu.Unlock()
	if hold != nil && r.fetch {
		r.held = hold(sb)
		r.fetch = r.held == ""
	}
	res, xerr := r.check(ctx)
	if xerr != nil {
		note := "The last check of the clone did not work: " + xerr.Message
		m.updateClone(e, func(c *CloneState) { c.Note = cleanText(note, maxCloneNote) })
		return xerr
	}
	m.updateClone(e, func(c *CloneState) {
		c.CheckedAt = time.Now().UTC()
		c.Unchecked = !last || res.partial
		c.UnfetchedCommits, c.UnmergedCommits = res.unfetched, res.unmerged
		c.UncommittedFiles, c.Stashes = res.files, res.stashes
		c.Branch, c.Head, c.Branches = res.branch, res.head, res.stored()
		c.Note = cleanText(res.note, maxCloneNote)
	})
	if res.fetched {
		m.log.Info("fetched the commits of a sandbox in clone mode", "sandbox", sb.Name, "repo", sb.Clone.Source,
			"branches", len(res.branches), "unmerged", res.unmerged)
	}
	return nil
}

// cloneRun is one check of a clone.
type cloneRun struct {
	m     *manager
	rt    *runtime
	name  string
	clone *CloneState
	fetch bool
	// held tells why there is no fetch now (SetCloneHold), or is empty.
	held string
}

// cloneResult is what a check found.
type cloneCheckResult struct {
	cloneProbe
	// unfetched is the number of commits that no ref of the host has, and
	// unmerged the number of commits that only refs/remotes/<remote>/* has.
	unfetched int
	unmerged  int
	fetched   bool
	// detached is the name of the branch that nameHead added, or empty.
	detached string
	// tagRefs are the refs of the tags that addTags added as branches, and
	// tagCommits are their commits.
	tagRefs    []string
	tagCommits []string
	// partial tells that the check did not see all commits.
	partial bool
	// note tells why the fetch did not get all commits, or is empty.
	note string
}

// stored returns the branches for CloneState, or nil when there are too
// many: the state then has no list, and not a wrong one.
func (r *cloneCheckResult) stored() []CloneBranch {
	if len(r.branches) > maxStoredBranches {
		return nil
	}
	var out []CloneBranch
	for _, b := range r.branches {
		if workspace.ValidBranch(b.Name) {
			out = append(out, CloneBranch{Name: b.Name, Commit: b.Object})
		}
	}
	return out
}

func (r *cloneRun) check(ctx context.Context) (*cloneCheckResult, *Error) {
	c := r.clone
	hostErr := func(what string, err error) *Error {
		return newError(CodeInternal, "Check the repository with: "+gitCommand(c.Source, "status"),
			"cannot %s in %s: %s", what, c.Source, cleanText(err.Error(), maxErrText))
	}
	refs, err := workspace.Refs(ctx, c.Source)
	if err != nil {
		return nil, hostErr("read the branches", err)
	}
	store, err := workspace.OpenObjects(ctx, c.Source)
	if err != nil {
		return nil, hostErr("read the commits", err)
	}
	defer store.Close()

	tips := cloneTips(refs, c.Remote)
	probe, xerr := r.probe(ctx, tips, refs)
	if xerr != nil {
		return nil, xerr
	}
	res := &cloneCheckResult{cloneProbe: *probe}
	_, others := workspace.SplitRefs(refs, c.Remote)
	if xerr := r.addTags(ctx, store, res, cloneTips(others, c.Remote)); xerr != nil {
		if ctx.Err() != nil {
			return nil, asError(ctx.Err(), CodeUnavailable)
		}
		// The branches are more important.
		res.partial = true
		res.note = "Sandpit cannot read the new tags of the clone: " + xerr.Message
	}
	res.nameHead()
	missing := func() (bool, error) {
		have, err := store.HasCommits(ctx, workspace.Objects(res.branches))
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(res.branches, func(b workspace.Ref) bool { return !have[b.Object] }), nil
	}
	lack, err := missing()
	if err != nil {
		return nil, hostErr("read the commits", err)
	}
	if lack && r.fetch {
		if err := r.fetchObjects(ctx, store, res, tips); err != nil {
			if ctx.Err() != nil {
				return nil, asError(ctx.Err(), CodeUnavailable)
			}
			res.setNote("The automatic fetch did not work: " + cleanText(err.Error(), maxErrText))
		} else if lack, err = missing(); err != nil {
			return nil, hostErr("read the commits", err)
		}
	}
	if !lack {
		// The commits are there, but parents of them can be missing, for
		// example after an import that stopped.
		if err := store.CheckConnected(ctx, workspace.Objects(res.branches), workspace.Objects(refs)); err != nil {
			if ctx.Err() != nil {
				return nil, asError(ctx.Err(), CodeUnavailable)
			}
			lack = true
			if r.fetch {
				res.setNote("The automatic fetch did not get all objects: " + cleanText(err.Error(), maxErrText))
			}
		}
	}
	if !lack {
		if err := res.dropHead(ctx, store, others); err != nil {
			return nil, hostErr("count the commits", err)
		}
	}
	if !lack && r.fetch {
		failed, err := r.setBranches(ctx, store, res.branches)
		switch {
		case err != nil:
			res.setNote("The automatic fetch cannot write the branches: " + cleanText(err.Error(), maxErrText))
		case len(failed) == 1:
			res.setNote(fmt.Sprintf("The automatic fetch cannot write the branch %s in the host repository.", cleanText(failed[0].Name, 100)))
			res.fetched = true
		case len(failed) > 1:
			res.setNote(fmt.Sprintf("The automatic fetch cannot write %d branches in the host repository, for example %s.", len(failed), cleanText(failed[0].Name, 100)))
			res.fetched = true
		default:
			res.fetched = true
		}
	}
	if res.unfetched, res.unmerged, err = cloneCounts(ctx, store, c.Source, c.Remote, workspace.Objects(res.branches), lack, res.commits); err != nil {
		return nil, hostErr("count the commits", err)
	}
	if res.unfetched > 0 && r.held != "" {
		res.setNote(r.held)
	}
	return res, nil
}

// setNote sets the note, unless the check has one: the first problem can be
// the cause of the next one.
func (r *cloneCheckResult) setNote(note string) {
	if r.note == "" {
		r.note = note
	}
}

// setBranches writes the refs of the remote. The lock is that of the
// changes of the remotes, so that two calls do not change the refs of one
// repository at the same time.
func (r *cloneRun) setBranches(ctx context.Context, store *workspace.ObjectStore, branches []workspace.Ref) ([]workspace.Ref, error) {
	r.m.repoMu.Lock()
	defer r.m.repoMu.Unlock()
	return store.SetRemoteBranches(ctx, r.clone.Remote, branches)
}

// cloneTips returns the commits of the host refs that the manager names to
// git in the guest, so that git leaves out the commits that the host has.
// The branches come first, because the clone can have more tags than
// maxCloneTips.
func cloneTips(refs []workspace.Ref, remote string) []string {
	own, others := workspace.SplitRefs(refs, remote)
	isTag := func(r workspace.Ref) bool { return strings.HasPrefix(r.Name, "refs/tags/") }
	list := append(own, slices.DeleteFunc(slices.Clone(others), isTag)...)
	for _, r := range others {
		if isTag(r) {
			list = append(list, r)
		}
	}
	ids := workspace.Objects(list)
	return ids[:min(len(ids), maxCloneTips)]
}

// cloneCounts returns the number of commits of the clone that no ref of the
// host repository repo has, and the number of commits that only the refs of
// remote have. tips are the commits of the branches of the clone. When the
// host lacks some of them, the first number is guest, the count of the
// guest, and at least 1.
func cloneCounts(ctx context.Context, store *workspace.ObjectStore, repo, remote string, tips []string, lack bool, guest int) (unfetched, unmerged int, err error) {
	refs, err := workspace.Refs(ctx, repo)
	if err != nil {
		return 0, 0, err
	}
	own, others := workspace.SplitRefs(refs, remote)
	if lack {
		unfetched = max(1, guest)
	} else if unfetched, err = store.CountCommits(ctx, tips, workspace.Objects(refs)); err != nil {
		return 0, 0, err
	}
	unmerged, err = store.CountCommits(ctx, workspace.Objects(own), workspace.Objects(others))
	return unfetched, unmerged, err
}

// The probe.

// cloneProbe is what git in the guest tells about the clone.
type cloneProbe struct {
	// head is the commit of HEAD, or "" with no commit. branch is the short
	// name of the branch of HEAD, or "" for a detached HEAD.
	head   string
	branch string
	// branches are the branches, with short names. The names are not
	// checked (workspace.ValidBranch).
	branches []workspace.Ref
	// tags are the tags, with short names, that the host does not have. The
	// object can be a tag object. moreTags tells that the clone has more than
	// maxCloneTags of them.
	tags     []workspace.Ref
	moreTags bool
	// commits is the number of commits that the host did not have, as far
	// as the guest knows.
	commits int
	stashes int
	// files is the number of files that git status shows: changed, added,
	// deleted and untracked files that .gitignore does not ignore. A file
	// that Sandpit copied from the host does not count while it is the same
	// (cloneCopiedScript).
	files int
}

// cloneProbeScript prints the state of the clone $1. The other arguments
// are commits that the host has. It waits for a line on stdin first, so that
// it gives no output before the manager reads it. Each field ends with a NUL
// byte: the commit of HEAD, the ref of HEAD, the branches (one line each), the
// tags (one line each), the number of new commits of HEAD and the branches, and
// the number of stash entries. Then the entries of the files come: the files
// that Sandpit copied from the host and an empty entry, the files that changed
// after the copy and an empty entry, and the entries of git status.
//
// The "--" after the commits matters: without it, git refuses HEAD when the work
// tree has a file with that name, on macOS also "head".
const cloneProbeScript = `IFS= read -r _ || exit 3
c=$1
shift
cd "$c" || exit 3
g() { git --git-dir="$c/.git" --work-tree="$c" "$@"; }
command -v git >/dev/null || exit 127
head=$(g rev-parse --verify --quiet 'HEAD^{commit}')
printf '%s\0%s\0' "$head" "$(g symbolic-ref --quiet HEAD)"
g for-each-ref --format='%(objectname) %(refname)' refs/heads || exit 4
printf '\0'
g for-each-ref --format='%(objectname) %(refname)' refs/tags || exit 4
printf '\0'
set -- --not --remotes=` + cloneOrigin + ` "$@"
[ -z "$head" ] || set -- HEAD "$@"
printf '%s\0' "$(g rev-list --count --ignore-missing --branches "$@" --)"
printf '%s\0' "$(g rev-list --count --walk-reflogs refs/stash -- 2>/dev/null)"
i=$c/.git/` + cloneCopiedFile + `
if [ -s "$i.list" ] && [ -f "$i" ] && (
  GIT_INDEX_FILE=$i
  export GIT_INDEX_FILE
  g update-index -q --refresh >/dev/null 2>&1
  g diff-files --name-only -z >"$i.new" 2>/dev/null
); then
  cat "$i.list"
  printf '\0'
  cat "$i.new"
  printf '\0'
else
  printf '\0\0'
fi
rm -f "$i.new"
g status --porcelain=v1 -z --no-renames --untracked-files=all`

// probe asks git in the guest for the state of the clone. refs are the refs of
// the host, and tips are commits of them.
func (r *cloneRun) probe(ctx context.Context, tips []string, refs []workspace.Ref) (*cloneProbe, *Error) {
	p := &probeParser{hostTags: map[string]string{}}
	for _, ref := range refs {
		if name, ok := strings.CutPrefix(ref.Name, "refs/tags/"); ok {
			p.hostTags[name] = ref.Object
		}
	}
	code, msg, xerr := r.m.guestScript(ctx, r.rt, r.name, cloneProbeExecID+randHex(4), cloneProbeScript, append([]string{r.clone.Path}, tips...), p)
	if xerr != nil {
		return nil, xerr
	}
	if code != 0 {
		return nil, r.gitFailed("read the state of the clone", code, msg)
	}
	out, err := p.finish()
	if err != nil {
		return nil, newError(CodeInternal, "Examine the clone in the sandbox: sandpit exec "+r.name+" -- git status",
			"git in sandbox %s gave an answer that is not valid: %s", r.name, err)
	}
	return out, nil
}

// gitFailed is the error of a git command in the guest.
func (r *cloneRun) gitFailed(what string, code int, msg string) *Error {
	if msg == "" {
		msg = "no output"
	}
	return newError(CodeInternal, "Examine the clone in the sandbox: sandpit exec "+r.name+" -- git status",
		"git cannot %s in sandbox %s (exit code %d): %s", what, r.name, code, msg)
}

// The sections of the output of cloneProbeScript.
const (
	probeHead = iota
	probeBranch
	probeBranches
	probeTags
	probeCommits
	probeStashes
	// The entries of probeCopied and of probeChanged end with an empty entry.
	probeCopied
	probeChanged
	probeFiles
)

// probeParser reads the output of cloneProbeScript. It is an io.Writer, so
// that the numbers of files and tags have no limit. The output is untrusted.
type probeParser struct {
	// hostTags are the tags of the host, with the ID of the object of each.
	hostTags map[string]string

	section int
	// part is the current field, line or entry. long tells that part has only
	// its start.
	part   []byte
	long   bool
	fields [probeCopied]string

	tags     []workspace.Ref
	moreTags bool
	// copied has the paths of the files that Sandpit copied from the host and
	// that did not change. The value tells that the copy deleted the file.
	// status is the status of the next path.
	copied     map[string]bool
	copiedSize int
	status     string
	files      int
	err        error
}

func (p *probeParser) Write(b []byte) (int, error) {
	n := len(b)
	for len(b) > 0 && p.err == nil {
		ends := "\x00"
		if p.section == probeTags {
			ends = "\n\x00"
		}
		i := bytes.IndexAny(b, ends)
		if i < 0 {
			p.add(b)
			break
		}
		p.add(b[:i])
		if p.err == nil {
			p.end(b[i])
		}
		b = b[i+1:]
	}
	return n, nil
}

// add adds bytes to the current part.
func (p *probeParser) add(b []byte) {
	limit := maxCloneEntry
	if p.section < probeCopied && p.section != probeTags {
		limit = maxCloneField
	}
	if room := limit - len(p.part); len(b) > room {
		if p.section < probeCopied {
			p.err = errors.New("a field is too long")
			return
		}
		b, p.long = b[:room], true
	}
	p.part = append(p.part, b...)
}

// end ends the current part, which has the byte sep after it.
func (p *probeParser) end(sep byte) {
	s, long := string(p.part), p.long
	p.part, p.long = p.part[:0], false
	switch p.section {
	case probeTags:
		if s != "" {
			p.tag(s)
		}
		if sep == '\n' {
			return
		}
	case probeCopied:
		if s != "" {
			p.copy(s, long)
			return
		}
	case probeChanged:
		if s != "" {
			delete(p.copied, s)
			return
		}
	case probeFiles:
		p.file(s, long)
		return
	default:
		p.fields[p.section] = s
	}
	p.section++
}

// tag reads a line of the tags. It keeps only a tag that the host does not
// have, or that has another object there.
func (p *probeParser) tag(line string) {
	id, ref, _ := strings.Cut(line, " ")
	name, ok := strings.CutPrefix(ref, "refs/tags/")
	switch {
	case !ok || !workspace.ValidObjectID(id):
		p.err = errors.New("bad tag")
	case p.hostTags[name] == id:
	case len(p.tags) >= maxCloneTags:
		p.moreTags = true
	default:
		p.tags = append(p.tags, workspace.Ref{Name: name, Object: id})
	}
}

// copy reads an entry of the copied files: a status, or the path after it.
// A path above the limits counts as a file of the agent.
func (p *probeParser) copy(s string, long bool) {
	if p.status == "" {
		p.status = s
		return
	}
	if !long && len(p.copied) < maxCopiedEntries && p.copiedSize+len(s) <= maxCopiedBytes {
		if p.copied == nil {
			p.copied = map[string]bool{}
		}
		p.copied[s] = p.status == "D"
		p.copiedSize += len(s)
	}
	p.status = ""
}

// file counts an entry of git status, for example " M name".
func (p *probeParser) file(s string, long bool) {
	if !long && len(s) > 3 {
		if deleted, ok := p.copied[s[3:]]; ok && deleted == strings.Contains(s[:2], "D") {
			return
		}
	}
	if p.files < maxCloneCount {
		p.files++
	}
}

func (p *probeParser) finish() (*cloneProbe, error) {
	if p.err != nil {
		return nil, p.err
	}
	if p.section < probeFiles {
		return nil, errors.New("the answer is not complete")
	}
	out := &cloneProbe{head: p.fields[probeHead], files: p.files, tags: p.tags, moreTags: p.moreTags}
	if out.head != "" && !workspace.ValidObjectID(out.head) {
		return nil, errors.New("bad commit ID of HEAD")
	}
	if b, ok := strings.CutPrefix(p.fields[probeBranch], "refs/heads/"); ok && workspace.ValidBranch(b) {
		out.branch = b
	}
	for line := range strings.Lines(p.fields[probeBranches]) {
		id, ref, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		name, ok := strings.CutPrefix(ref, "refs/heads/")
		if !ok || !workspace.ValidObjectID(id) {
			return nil, errors.New("bad branch")
		}
		if len(out.branches) >= maxCloneBranches {
			return nil, fmt.Errorf("the clone has more than %d branches", maxCloneBranches)
		}
		out.branches = append(out.branches, workspace.Ref{Name: name, Object: id})
	}
	var err error
	if out.commits, err = probeCount(p.fields[probeCommits]); err != nil {
		return nil, errors.New("bad number of commits")
	}
	if n := p.fields[probeStashes]; n != "" {
		// With no stash, git gives no number.
		if out.stashes, err = probeCount(n); err != nil {
			return nil, errors.New("bad number of stash entries")
		}
	}
	return out, nil
}

func probeCount(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > maxCloneCount {
		return 0, errors.New("bad number")
	}
	return n, nil
}

// The fetch.

// cloneBundleScript writes the bundle $2 with the commits of the clone $1. The
// other arguments are the tags to add, then --not and the commits that the host
// has.
const cloneBundleScript = `IFS= read -r _ || exit 3
c=$1 f=$1/.git/$2
shift 2
cd "$c" || exit 3
rm -f "$f" "$f.lock"
g() { git --git-dir="$c/.git" --work-tree="$c" "$@"; }
command -v git >/dev/null || exit 127
head=$(g rev-parse --verify --quiet 'HEAD^{commit}')
[ -z "$head" ] || set -- HEAD "$@"
g bundle create "$f" --ignore-missing --branches "$@" -- >/dev/null && exit
code=$?
rm -f "$f" "$f.lock"
exit $code`

// cloneCleanScript removes the bundle or the diff $2 of the clone $1, also
// the files that git left next to it.
const cloneCleanScript = `IFS= read -r _
f=$1/.git/$2
rm -f "$f" "$f.lock" "$f.index" "$f.index.lock"`

// errCloneTooLarge is the error of a fetch above maxCloneBundle.
var errCloneTooLarge = errors.New("the new commits are too large")

// fetchObjects gets the commits of the clone that the host does not have,
// and adds them to the object store. Then res has the branches of the
// bundle, because the agent can commit between the probe and the bundle.
//
// The first bundle leaves out the commits that the clone got from the host.
// The host can miss them now, for example after a git gc that followed the
// delete of a branch. The second bundle then has them.
func (r *cloneRun) fetchObjects(ctx context.Context, store *workspace.ObjectStore, res *cloneCheckResult, tips []string) error {
	var first error
	for _, not := range [][]string{{"--remotes=" + cloneOrigin}, nil} {
		b, err := r.fetchBundle(ctx, store, slices.Concat(res.tagRefs, []string{"--not"}, not, tips))
		if err == nil {
			ids := slices.Clone(res.tagCommits)
			for _, ref := range b.Refs {
				// The object of a tag can be a tag object.
				if !strings.HasPrefix(ref.Name, "refs/tags/") {
					ids = append(ids, ref.Object)
				}
			}
			if err = store.CheckConnected(ctx, ids, tips); err == nil {
				res.update(b)
				return nil
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if first == nil {
			first = err
		}
		if errors.Is(err, errCloneTooLarge) {
			break
		}
	}
	return first
}

// update takes the branches of the bundle b.
func (r *cloneCheckResult) update(b *workspace.Bundle) {
	// The agent can make a commit with a detached HEAD after the probe.
	defer r.nameHead()
	for _, ref := range b.Refs {
		name, ok := strings.CutPrefix(ref.Name, "refs/heads/")
		if ref.Name == "HEAD" {
			if r.branch != "" {
				continue
			}
			name, ok, r.head = r.detached, r.detached != "", ref.Object
		}
		if !ok {
			continue
		}
		if name == r.branch {
			r.head = ref.Object
		}
		i := slices.IndexFunc(r.branches, func(b workspace.Ref) bool { return b.Name == name })
		switch {
		case i >= 0:
			r.branches[i].Object = ref.Object
		case ref.Name != "HEAD" && len(r.branches) < maxCloneBranches:
			r.branches = append(r.branches, workspace.Ref{Name: name, Object: ref.Object})
		}
	}
}

// fetchBundle makes a bundle in the guest, and adds its pack to the object
// store of the host. revs are the last arguments of cloneBundleScript.
func (r *cloneRun) fetchBundle(ctx context.Context, store *workspace.ObjectStore, revs []string) (*workspace.Bundle, error) {
	args := append([]string{r.clone.Path, cloneBundleFile}, revs...)
	code, msg, xerr := r.m.guestScript(ctx, r.rt, r.name, cloneBundleExecID+randHex(4), cloneBundleScript, args, io.Discard)
	if xerr != nil {
		return nil, xerr
	}
	if code != 0 {
		return nil, r.gitFailed("write the commits to a file", code, msg)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, _, _ = r.m.guestScript(cctx, r.rt, r.name, cloneBundleExecID+randHex(4), cloneCleanScript, []string{r.clone.Path, cloneBundleFile}, io.Discard)
	}()
	// A file, and not the output of git: the guest closes an exec stream
	// whose reader is slower than the command.
	st, resp, err := r.rt.stream(ctx, guestproto.Request{Op: guestproto.OpFilesGet, Path: r.clone.Path + "/.git/" + cloneBundleFile})
	if err != nil {
		return nil, guestCallError(r.name, resp, err)
	}
	cs := newCtxStream(ctx, st)
	defer cs.Close()
	tr := tar.NewReader(cs)
	hdr, err := tr.Next()
	switch {
	case err != nil:
		return nil, fmt.Errorf("read the commits from the guest: %w", err)
	case hdr.Typeflag != tar.TypeReg:
		return nil, errors.New("the guest gave no file with the commits")
	case hdr.Size > maxCloneBundle:
		return nil, fmt.Errorf("%w: %d MiB, and the limit is %d MiB. Fetch them with: %s", errCloneTooLarge, hdr.Size>>20, maxCloneBundle>>20, gitCommand(r.clone.Source, "fetch", r.clone.Remote))
	}
	br := bufio.NewReaderSize(tr, 64<<10)
	b, err := workspace.ReadBundle(br)
	if err != nil {
		return nil, err
	}
	if b.SHA256 != store.SHA256() {
		return nil, errors.New("the clone and the host repository have different object formats")
	}
	if len(b.Refs) > maxCloneBranches+maxCloneTags+1 {
		return nil, fmt.Errorf("the clone has more than %d branches", maxCloneBranches)
	}
	if err := store.ImportPack(ctx, br, maxCloneBundle); err != nil {
		return nil, err
	}
	return b, nil
}

// guestScript runs a shell script as the agent user in the guest of rt, with
// the guest exec ID id. The script must read one line from stdin before it
// writes: guestScript sends the line when it reads the output, so that the
// guest drops no output. It copies stdout to out, and returns the exit code
// and the last lines of stderr. When ctx ends, it stops the script.
func (m *manager) guestScript(ctx context.Context, rt *runtime, name, id, script string, args []string, out io.Writer) (int, string, *Error) {
	argv := append([]string{"sh", "-c", script, "sandpit"}, args...)
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpExecStart, ExecID: id, Argv: argv, Env: cloneEnv, Cwd: "/", Stdin: true})
	if err != nil {
		if ctx.Err() != nil {
			return -1, "", asError(ctx.Err(), CodeUnavailable)
		}
		return -1, "", guestCallError(name, resp, err)
	}
	st, resp, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpExecAttach, ExecID: id})
	if err != nil {
		m.stopGuestExec(ctx, rt, id, nil)
		if ctx.Err() != nil {
			return -1, "", asError(ctx.Err(), CodeUnavailable)
		}
		return -1, "", guestCallError(name, resp, err)
	}
	defer st.Close()
	type result struct {
		code int
		tail []byte
		err  error
	}
	done := make(chan result, 1)
	exited := make(chan struct{})
	go func() {
		var r result
		if r.err = guestproto.WriteTyped(st, guestproto.FrameStdin, []byte("\n")); r.err == nil {
			r.code, r.tail, r.err = readScriptOutput(st, out)
		}
		done <- r
		close(exited)
	}()
	select {
	case r := <-done:
		if r.err != nil {
			return -1, "", newError(CodeUnavailable, "Check the sandbox: sandpit inspect "+name,
				"the connection to git in sandbox %s ended before git ended: %s", name, cleanText(r.err.Error(), maxErrText))
		}
		return r.code, lastLines(r.tail, maxCloneLines), nil
	case <-ctx.Done():
	}
	m.stopGuestExec(ctx, rt, id, exited)
	return -1, "", asError(ctx.Err(), CodeUnavailable)
}

// readScriptOutput reads the typed frames of a guest attach stream until
// the exit frame. It copies stdout to out, and returns the exit code and the
// last bytes of stderr. The stream is untrusted guest data.
func readScriptOutput(r io.Reader, out io.Writer) (int, []byte, error) {
	var tail []byte
	for {
		typ, data, err := guestproto.ReadTyped(r)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return -1, tail, err
		}
		switch typ {
		case guestproto.FrameStdout:
			if _, err := out.Write(data); err != nil {
				return -1, tail, err
			}
		case guestproto.FrameStderr:
			tail = append(tail, data...)
			if len(tail) > maxCloneOutput {
				tail = append(tail[:0], tail[len(tail)-maxCloneOutput:]...)
			}
		case guestproto.FrameExit:
			var x guestproto.Exit
			if err := json.Unmarshal(data, &x); err != nil {
				return -1, tail, fmt.Errorf("bad exit frame: %w", err)
			}
			return x.ExitCode, tail, nil
		}
	}
}

// The numbers of the host for Get and List.

// cloneHostCounts is the last count of the commits of a clone on the host.
type cloneHostCounts struct {
	// print is the fingerprint of the refs of the host repository
	// (workspace.RefsFingerprint) at the count.
	print string
	// checked is CloneState.CheckedAt of the count.
	checked int64
}

// refreshClone updates the numbers of the clone state of sb, a copy of e.sb,
// when the refs of the host repository changed since the last count: the
// user can fetch, merge or delete a branch at any time. On an error, the
// numbers stay.
func (m *manager) refreshClone(ctx context.Context, e *entry, sb *Sandbox) {
	c := sb.Clone
	if c == nil || !c.Ready || c.CheckedAt.IsZero() {
		return
	}
	dir := mainGitDir(c.Source)
	if dir == "" {
		return
	}
	now := cloneHostCounts{print: workspace.RefsFingerprint(dir), checked: c.CheckedAt.UnixNano()}
	m.mu.Lock()
	same := e.cloneHost == now
	m.mu.Unlock()
	if same {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, cloneHostTimeout)
	defer cancel()
	store, err := workspace.OpenObjects(cctx, c.Source)
	if err != nil {
		return
	}
	defer store.Close()
	var tips []string
	for _, b := range c.Branches {
		tips = append(tips, b.Commit)
	}
	have, err := store.HasCommits(cctx, tips)
	if err != nil {
		return
	}
	// With no list of branches, the number of the last check stays.
	lack := c.UnfetchedCommits > 0 && len(tips) == 0 || slices.ContainsFunc(tips, func(id string) bool { return !have[id] })
	unfetched, unmerged, err := cloneCounts(cctx, store, c.Source, c.Remote, tips, lack, c.UnfetchedCommits)
	if err != nil {
		return
	}
	n := *c
	n.UnfetchedCommits, n.UnmergedCommits = unfetched, unmerged
	sb.Clone = &n
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.sb.Clone == nil || !e.sb.Clone.CheckedAt.Equal(c.CheckedAt) {
		// A check changed the state in the meantime.
		return
	}
	stored := *e.sb.Clone
	stored.UnfetchedCommits, stored.UnmergedCommits = unfetched, unmerged
	e.sb.Clone = &stored
	e.cloneHost = now
}
