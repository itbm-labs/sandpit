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
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// Review mode: the create rules, the review state, and the Diff, Patch and
// Apply calls. See the package documentation.

const (
	// reviewStateFile is the file of the review state of a sandbox in
	// review mode, in the data folder of the sandbox. It holds the records
	// of the applied and the discarded changes, which can be too large for
	// the state file.
	reviewStateFile = "review-state.json"
	// reviewStateVersion is the version of the format of reviewStateFile.
	reviewStateVersion = 1
	// maxReviewStateFile limits the size of a review state file that the
	// manager reads.
	maxReviewStateFile = 256 << 20
	// reviewStopTimeout limits the check of the changes before a stop.
	reviewStopTimeout = 10 * time.Second
	// patchBuffer is the part of a patch that Patch reads before it
	// returns, so that an error in this part comes before the body.
	patchBuffer = 4 << 20
	// reviewGitIndex and reviewGitExclude are the largest sizes of the index
	// and of info/exclude of the host repository that a diff reads.
	reviewGitIndex   = 256 << 20
	reviewGitExclude = 1 << 20
	// reviewGetBudget is the largest JSON size of the paths of one
	// guestproto.OpReviewGet request. The request is one frame of at most
	// guestproto.MaxFrame bytes, and its other fields are short.
	reviewGetBudget = guestproto.MaxFrame - 16<<10
	// maxReviewListBytes is the largest sum of the lengths of the paths
	// and the link targets of one list. The manager keeps the list in
	// memory, and the diff and its JSON answer hold the text again. With
	// no limit, a list of guestproto.MaxReviewEntries entries with long
	// paths and long link targets would hold gigabytes. At this limit,
	// the manager stops the list and marks it as truncated, as the guest
	// agent does at guestproto.MaxReviewEntries entries.
	maxReviewListBytes = 32 << 20
	// reviewPathHint is the hint of an error about a path of a request.
	reviewPathHint = "Give a path relative to the workspace, or an absolute path in the workspace."
)

// hasWorkspace tells if a sandbox in the mode has a host workspace: direct,
// clone and review mode do.
func hasWorkspace(mode Mode) bool {
	return mode == ModeDirect || mode == ModeClone || mode == ModeReview
}

// checkReviewMounts refuses an extra mount that the guest can write. In
// review mode, only apply writes to the host.
func checkReviewMounts(extra []backend.Mount) *Error {
	for i, mt := range extra {
		if !mt.ReadOnly {
			return errInvalid("Add :ro to the mount, or use the mode direct.",
				"mount %d: a sandbox in review mode can have only read-only extra mounts", i+1)
		}
	}
	return nil
}

// reviewMounts returns the mounts of a sandbox in review mode, before the
// extra mounts, and the warnings of the create. The workspace is the
// read-only lower layer of the review overlay, at its own path. For a
// linked worktree, the main Git directory is read-only at its own path, so
// that git status and git diff work in the guest. git commit then fails,
// and a warning tells the user to commit on the host.
func (m *manager) reviewMounts(ws workspace.Info) ([]backend.Mount, []string, *Error) {
	gws := guestPath(ws.Path)
	mounts := []backend.Mount{{Source: ws.RealPath, Destination: gws, ReadOnly: true, Review: true}}
	var warnings []string
	common, trusted := trustedCommonDir(ws)
	if !trusted {
		m.log.Warn("the Git files of a workspace name a main Git directory that is not trusted",
			"workspace", ws.Path, "common_dir", ws.CommonDir)
		warnings = append(warnings, forgedCommonDirWarning(ws))
	}
	if common != "" {
		if real, err := realpath.Eval(common); err == nil && !within(real, ws.RealPath) {
			if xerr := m.checkProtected(real); xerr != nil {
				return nil, nil, xerr
			}
			dst := guestPath(common)
			// A mount over the workspace would hide the review overlay.
			if checkDestination(dst) == nil && !within(dst, gws) && !within(gws, dst) {
				mounts = append(mounts, backend.Mount{Source: real, Destination: dst, ReadOnly: true})
				warnings = append(warnings, fmt.Sprintf("The workspace is a linked Git worktree. The sandbox can read the main Git directory %s, "+
					"but git commit does not work in review mode. Apply the changes, then commit on the host.", dst))
			}
		}
	}
	if ws.WorkTree != "" && ws.WorkTree != ws.RealPath {
		warnings = append(warnings, fmt.Sprintf("The workspace is a subfolder of the Git work tree %s, so Git does not work in the sandbox. Use %s as the workspace.", ws.WorkTree, ws.WorkTree))
	}
	return mounts, warnings, nil
}

// checkWorkspace returns the warnings of the workspace of a new sandbox in
// direct or review mode (workspace.Check). In review mode, it keeps only
// the warning about a network folder, and reads only one file: the guest
// cannot write the host files, so a hard link in the workspace is no risk.
func checkWorkspace(ctx context.Context, mode Mode, path string, shadows []string) []workspace.Warning {
	if mode != ModeReview {
		return workspace.Check(ctx, path, shadows, 0)
	}
	var out []workspace.Warning
	for _, w := range workspace.Check(ctx, path, shadows, 1) {
		if w.Kind == events.AlertNetworkFolder {
			out = append(out, w)
		}
	}
	return out
}

// reviewMount returns the mount of a sandbox in review mode that is the
// lower layer of the review overlay: the workspace.
func reviewMount(sb *Sandbox) (backend.Mount, bool) {
	if sb.Mode != ModeReview {
		return backend.Mount{}, false
	}
	for _, mt := range sb.Mounts {
		if mt.Review {
			return mt, true
		}
	}
	return backend.Mount{}, false
}

// checkReviewMode returns the review mount of sb, or the error for a
// sandbox that is not in review mode.
func checkReviewMode(sb *Sandbox) (backend.Mount, *Error) {
	if sb.Mode != ModeReview {
		return backend.Mount{}, changesElsewhere(sb)
	}
	mt, ok := reviewMount(sb)
	if !ok {
		return backend.Mount{}, newError(CodeInternal, "Remove the sandbox (sandpit rm "+sb.Name+") and make it again.",
			"sandbox %s has no review mount", sb.Name)
	}
	return mt, nil
}

// reviewConfig returns guestproto.Config.Review of a sandbox in review
// mode, or nil. The gVisor helper mounts the overlay with "user.overlay."
// attributes, also as root, so UserXattr is true for the gvisor backend.
// The microVM drivers set their own value.
func reviewConfig(sb *Sandbox) *guestproto.ReviewConfig {
	mt, ok := reviewMount(sb)
	if !ok {
		return nil
	}
	return &guestproto.ReviewConfig{Path: mt.Destination, Upper: guestproto.ReviewUpperDir, UserXattr: sb.Backend == backendGVisor}
}

// reviewPrune returns the prune list of the next start of a sandbox in
// review mode: the records of the applied and the discarded changes
// (review.State.PruneList).
func (m *manager) reviewPrune(sb *Sandbox) []guestproto.ReviewPrune {
	if _, ok := reviewMount(sb); !ok {
		return nil
	}
	m.mu.Lock()
	var st *review.State
	if e := m.byID[sb.ID]; e != nil {
		st = e.review
	}
	m.mu.Unlock()
	return st.PruneList()
}

// reviewRemoveWarning returns the warning of a remove of a sandbox in
// review mode with changes that were not applied at the last check, or "".
func reviewRemoveWarning(sb *Sandbox) string {
	r := sb.Review
	if sb.Mode != ModeReview || r == nil {
		return ""
	}
	switch {
	case r.Unchecked && r.Pending > 0:
		return fmt.Sprintf("At the last check, sandbox %s had %s in review mode that you did not apply, and it can have more: Sandpit could not check it before the remove. The remove deleted them with the sandbox disk.",
			sb.Name, countChanges(r.Pending))
	case r.Unchecked:
		return fmt.Sprintf("Sandpit could not count the changes of sandbox %s in review mode before the remove. Changes that you did not apply went with the sandbox disk.", sb.Name)
	case r.Pending > 0:
		return fmt.Sprintf("At the last check, sandbox %s had %s in review mode that you did not apply. The remove deleted them with the sandbox disk.",
			sb.Name, countChanges(r.Pending))
	}
	return ""
}

// countChanges returns "1 change" or "N changes".
func countChanges(n int) string {
	if n == 1 {
		return "1 change"
	}
	return fmt.Sprintf("%d changes", n)
}

// checkReviewSandbox checks the review fields of a state file: only a
// sandbox in review mode has a review state and a review mount. Its first
// mount is the review mount: the read-only workspace. All its mounts are
// read-only.
func checkReviewSandbox(sb *Sandbox) error {
	if sb.Mode != ModeReview {
		if sb.Review != nil {
			return errors.New("a sandbox that is not in review mode has a review state")
		}
		for _, mt := range sb.Mounts {
			if mt.Review {
				return errors.New("a sandbox that is not in review mode has a review mount")
			}
		}
		return nil
	}
	if !isHostAbsClean(sb.Workspace) {
		return errors.New("a sandbox in review mode needs an absolute workspace path")
	}
	if len(sb.Mounts) == 0 || !sb.Mounts[0].Review {
		return errors.New("a sandbox in review mode needs the workspace as its first mount")
	}
	for i, mt := range sb.Mounts {
		switch {
		case !mt.ReadOnly:
			return errors.New("a sandbox in review mode has a mount that the guest can write")
		case mt.Review && (i != 0 || mt.Destination != guestPath(sb.Workspace)):
			return errors.New("the review mount of a sandbox is not the workspace")
		}
	}
	if sb.Review != nil && (sb.Review.Pending < 0 || sb.Review.Folders < 0) {
		return errors.New("the review state has a negative number of changes")
	}
	return nil
}

// The review state.

// reviewStateData is the format of reviewStateFile.
type reviewStateData struct {
	Version int           `json:"version"`
	State   *review.State `json:"state"`
}

// reviewSummary returns the summary of st for Sandbox.Review: a State
// with no records.
func reviewSummary(st *review.State) *review.State {
	if st == nil {
		return &review.State{}
	}
	return &review.State{Pending: st.Pending, Folders: st.Folders, CheckedAt: st.CheckedAt, AppliedAt: st.AppliedAt, Unchecked: st.Unchecked}
}

// loadReview reads the review state file of a loaded sandbox in review
// mode into e.review, and sets the summary in e.sb.Review. The file is
// written before the state file, so its summary wins. A file that is
// missing or not valid gives a state with no records and the summary of
// the state file. The caller is load, before other goroutines see e.
func (m *manager) loadReview(e *entry) {
	sb := e.sb
	st, err := readReviewState(m.paths.SandboxDataDir(sb.ID))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			m.log.Warn("cannot read the review state of a sandbox; the records of the applied and the discarded changes are lost",
				"sandbox", sb.Name, "err", err)
		}
		st = reviewSummary(sb.Review)
	}
	if isRunningState(sb.State) {
		// The sandbox wrote files after the last check. An older daemon does not
		// tell it in the file.
		if st == nil {
			st = &review.State{}
		}
		st.Unchecked = true
	}
	e.review = st
	sb.Review = reviewSummary(st)
}

// readReviewState reads and checks the review state file in the data
// folder dir. It returns an error that wraps fs.ErrNotExist when the file
// does not exist.
func readReviewState(dir string) (*review.State, error) {
	f, err := os.Open(filepath.Join(dir, reviewStateFile))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxReviewStateFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxReviewStateFile {
		return nil, errors.New("the review state file is too large")
	}
	return parseReviewState(data)
}

// parseReviewState reads and checks the data of a review state file.
func parseReviewState(data []byte) (*review.State, error) {
	var d reviewStateData
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("bad review state file: %w", err)
	}
	if d.Version != reviewStateVersion {
		return nil, fmt.Errorf("review state file version %d is not supported", d.Version)
	}
	if err := checkReviewState(d.State); err != nil {
		return nil, err
	}
	return d.State, nil
}

// checkReviewState checks a review state from a file.
func checkReviewState(st *review.State) error {
	if st == nil {
		return errors.New("the review state file has no state")
	}
	if st.Pending < 0 || st.Folders < 0 {
		return errors.New("the review state has a negative number of changes")
	}
	for p, b := range st.Base {
		if q, err := guestproto.CleanReviewPath(p); err != nil || q != p {
			return errors.New("the review state has a base record with a path that is not valid")
		}
		if err := review.CheckBase(b); err != nil {
			return fmt.Errorf("the review state has a base record that is not valid: %w", err)
		}
	}
	for _, recs := range []map[string]review.Record{st.Applied, st.Discarded} {
		for p := range recs {
			if q, err := guestproto.CleanReviewPath(p); err != nil || q != p {
				return errors.New("the review state has a record with a path that is not valid")
			}
		}
	}
	return nil
}

// saveReview writes the review state file of the sandbox id. It does not
// make the data folder: a sandbox that was removed gets no file.
func (m *manager) saveReview(id string, st *review.State) error {
	data, err := marshalReview(st)
	if err != nil {
		return err
	}
	return m.writeState(filepath.Join(m.paths.SandboxDataDir(id), reviewStateFile), data)
}

// marshalReview returns the content of the review state file of st.
func marshalReview(st *review.State) ([]byte, error) {
	data, err := json.Marshal(reviewStateData{Version: reviewStateVersion, State: st})
	if err != nil {
		return nil, err
	}
	if len(data) > maxReviewStateFile {
		// The next daemon could not read such a file, and would lose all
		// records. The last file still has most of them.
		return nil, errors.New("the review state is too large for its file")
	}
	return data, nil
}

// writeReviewState writes the review state file in the folder dir of a
// checkpoint, a restore or a fork.
func writeReviewState(dir string, st *review.State) error {
	data, err := marshalReview(st)
	if err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, reviewStateFile), data)
}

// reviewState returns the review state of e. Nobody changes it: copy it
// with Clone before a change.
func (m *manager) reviewState(e *entry) *review.State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return e.review
}

// lockReview takes the review lock of e.
func lockReview(ctx context.Context, e *entry) error {
	select {
	case e.reviewLock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func unlockReview(e *entry) { <-e.reviewLock }

// updateReview makes st the review state of e. old is the state that st is a
// copy of. When the two are not the same, updateReview writes the review
// state file, then the state file when its summary changed. It keeps a new
// State.ScannedAt alone only in memory. st must not change after the call.
// The caller holds the review lock of e.
func (m *manager) updateReview(e *entry, old, st *review.State) {
	m.mu.Lock()
	if e.gone || e.sb.Mode != ModeReview {
		m.mu.Unlock()
		return
	}
	e.review = st
	summary := sameSummary(e.sb.Review, st)
	if !summary {
		e.sb.Review = reviewSummary(st)
	}
	id, name := e.sb.ID, e.sb.Name
	m.mu.Unlock()
	if !sameReview(old, st) {
		if err := m.saveReview(id, st); err != nil {
			m.log.Warn("cannot write the review state of a sandbox", "sandbox", name, "err", err)
		} else {
			m.dropBase(id, old, st)
		}
	}
	if summary {
		return
	}
	if err := m.save(e); err != nil {
		m.log.Warn("cannot write the sandbox state", "sandbox", name, "err", err)
	}
}

// sameSummary tells if a and b have the same summary (reviewSummary).
func sameSummary(a, b *review.State) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Pending == b.Pending && a.Folders == b.Folders && a.CheckedAt.Equal(b.CheckedAt) && a.AppliedAt.Equal(b.AppliedAt) && a.Unchecked == b.Unchecked
}

// sameReview tells if the state b, a changed copy of a, is still the same,
// except for the time of the last scan.
func sameReview(a, b *review.State) bool {
	if a == nil || b == nil {
		return a == b
	}
	return sameSummary(a, b) && a.Boot.Equal(b.Boot) && a.Rev() == b.Rev()
}

// observeReview updates the review state after the last compare of r, which
// gave d (review.State.Observe). last tells that the sandbox writes no more
// files, so the number of changes stays correct (review.State.Unchecked). It
// waits for the review lock until ctx ends, and tells if it stored the number.
//
// When an apply or a discard changed the state after the compare started, d does
// not show what it did, so observeReview does nothing.
func (r *reviewRun) observeReview(ctx context.Context, d *review.Diff, last bool) bool {
	m, e := r.m, r.e
	if lockReview(ctx, e) != nil {
		return false
	}
	defer unlockReview(e)
	old := m.reviewState(e)
	if !appliedAt(old).Equal(appliedAt(r.base)) {
		return false
	}
	st := old.Clone()
	if st == nil {
		st = &review.State{}
	}
	st.Observe(d, time.Now().UTC())
	if !last {
		st.Unchecked = true
	}
	m.updateReview(e, old, st)
	return true
}

// observeDiff is observeReview for a diff or a patch. The update is not part of
// the result, so it waits only a short time for the review lock, for example
// for the end of a scan. It does not wait when the compare waited in vain: while
// an apply holds the lock, the apply updates the state itself.
func (r *reviewRun) observeDiff(ctx context.Context, d *review.Diff) {
	wait := reviewLockWait
	if r.busy {
		wait = time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	r.observeReview(ctx, d, r.rt == nil)
}

// appliedAt returns the time of the last apply or discard of st, or the
// zero time.
func appliedAt(st *review.State) time.Time {
	if st == nil {
		return time.Time{}
	}
	return st.AppliedAt
}

// The upper layer.

// reviewSource reads the upper layer of a sandbox in review mode. All data
// that it gives is untrusted.
type reviewSource interface {
	review.Fetcher
	// list returns the entries of the upper layer, and tells if the list
	// stopped at guestproto.MaxReviewEntries.
	list(ctx context.Context) ([]guestproto.ReviewEntry, bool, error)
	// scan is list with no SHA-256 of the files. When the source cannot
	// make such a list, it makes a list with the SHA-256, and hashed is
	// true.
	scan(ctx context.Context) (entries []guestproto.ReviewEntry, truncated, hashed bool, err error)
	// boot is the list of the upper layer at the last start, after the
	// prune, with no SHA-256. The error is errNoBootList when there is no
	// such list.
	boot(ctx context.Context) ([]guestproto.ReviewEntry, bool, error)
}

// guestReview reads the upper layer of a running sandbox from its guest
// agent (guestproto.OpReviewList and guestproto.OpReviewGet).
type guestReview struct {
	rt   *runtime
	name string
}

func (g *guestReview) list(ctx context.Context) ([]guestproto.ReviewEntry, bool, error) {
	return g.read(ctx, guestproto.Request{Op: guestproto.OpReviewList})
}

// read sends a list request and reads its stream.
func (g *guestReview) read(ctx context.Context, req guestproto.Request) ([]guestproto.ReviewEntry, bool, error) {
	st, resp, err := g.rt.stream(ctx, req)
	if err != nil {
		return nil, false, reviewCallError(g.name, "list the changes", resp, err)
	}
	return readGuestList(ctx, st)
}

// readGuestList reads the list of the stream st, and closes st.
func readGuestList(ctx context.Context, st net.Conn) ([]guestproto.ReviewEntry, bool, error) {
	cs := newCtxStream(ctx, st)
	defer cs.Close()
	entries, truncated, _, err := readReviewList(cs, maxReviewListBytes)
	return entries, truncated, err
}

// Fetch gets the tar stream of the paths. A request is one frame, so a
// long list of long paths goes in more than one request, and Fetch joins
// their tar streams (joinTars).
func (g *guestReview) Fetch(ctx context.Context, paths []string) (io.ReadCloser, error) {
	groups := splitReviewGet(paths)
	if len(groups) == 1 {
		return g.get(ctx, groups[0])
	}
	return joinTars(ctx, groups, g.get), nil
}

// get sends one guestproto.OpReviewGet request, and returns its tar
// stream.
func (g *guestReview) get(ctx context.Context, paths []string) (io.ReadCloser, error) {
	st, resp, err := g.rt.stream(ctx, guestproto.Request{Op: guestproto.OpReviewGet, Paths: paths})
	if err != nil {
		return nil, reviewCallError(g.name, "read the changed files", resp, err)
	}
	return newCtxStream(ctx, st), nil
}

// reviewCallError maps the error of a review call to the guest agent. The
// request of the manager is valid, so a refusal of the guest tells that it
// cannot read the upper layer now: CodeUnavailable. The text of the guest
// is untrusted, so it is cleaned.
func reviewCallError(name, what string, resp guestproto.Response, err error) *Error {
	if !resp.OK && resp.Error != "" {
		return newError(CodeUnavailable, "Check the sandbox: sandpit inspect "+name,
			"sandbox %s cannot %s: %s", name, what, cleanText(resp.Error, maxErrText))
	}
	return guestError(name, err)
}

// readerReview reads the upper layer of a sandbox with its driver
// (backend.ReviewReader). The sandbox can run when the driver is a
// backend.LiveReviewReader.
type readerReview struct {
	r  backend.ReviewReader
	id string
}

func (s *readerReview) list(ctx context.Context) ([]guestproto.ReviewEntry, bool, error) {
	return s.read(ctx, s.r.ReviewList)
}

// read reads the list that write, a function of the driver, writes.
func (s *readerReview) read(ctx context.Context, write func(ctx context.Context, id string, w io.Writer) error) ([]guestproto.ReviewEntry, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	errc := make(chan error, 1)
	go func() {
		err := write(ctx, s.id, pw)
		pw.CloseWithError(err)
		errc <- err
	}()
	entries, truncated, cut, err := readReviewList(pr, maxReviewListBytes)
	if err == nil && !cut {
		if _, end := guestproto.ReadReviewBatch(pr); !errors.Is(end, io.EOF) {
			err = errors.New("the list of changes has data after its last batch")
		}
	}
	// The close stops a write of the driver after an error of the read,
	// and the cancel stops a driver that does not write now. After a list
	// with no error, the driver has already returned, because the pipe
	// gave io.EOF.
	pr.Close()
	cancel()
	werr := <-errc
	if err != nil && werr != nil && !errors.Is(werr, io.ErrClosedPipe) && !errors.Is(werr, context.Canceled) {
		// The error of the driver tells why the list ended.
		err = werr
	}
	if err != nil {
		return nil, false, err
	}
	return entries, truncated, nil
}

func (s *readerReview) Fetch(ctx context.Context, paths []string) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	ps := &pipeStream{PipeReader: pr, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(ps.done)
		pw.CloseWithError(s.r.ReviewGet(ctx, s.id, paths, pw))
	}()
	return ps, nil
}

// pipeStream is the read side of a pipe that a goroutine writes. Close
// stops the goroutine and waits for its end.
type pipeStream struct {
	*io.PipeReader
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func (s *pipeStream) Close() error {
	s.once.Do(func() {
		s.cancel()
		s.PipeReader.Close()
		<-s.done
	})
	return nil
}

// readReviewList reads the guestproto.ReviewBatch frames of a list until
// its last batch. The frames are untrusted data: ReadReviewBatch checks
// each entry, and readReviewList refuses more than
// guestproto.MaxReviewEntries entries. When the paths and the link targets
// of the entries pass maxBytes bytes, readReviewList stops before the
// entry that passes the limit, and returns the list as truncated. cut then
// tells that it did not read to the last batch.
func readReviewList(r io.Reader, maxBytes int) (entries []guestproto.ReviewEntry, truncated, cut bool, err error) {
	var out []guestproto.ReviewEntry
	size := 0
	for n := 0; ; n++ {
		if n > guestproto.MaxReviewEntries {
			return nil, false, false, errors.New("the list of changes has too many batches")
		}
		b, err := guestproto.ReadReviewBatch(r)
		if errors.Is(err, io.EOF) {
			return nil, false, false, errors.New("the list of changes ended before its last batch")
		}
		if err != nil {
			return nil, false, false, fmt.Errorf("read the list of changes: %w", err)
		}
		if len(b.Entries) > guestproto.MaxReviewEntries-len(out) {
			return nil, false, false, fmt.Errorf("the list of changes has more than %d entries", guestproto.MaxReviewEntries)
		}
		for i := range b.Entries {
			size += len(b.Entries[i].Path) + len(b.Entries[i].Link)
			if size > maxBytes {
				return append(out, b.Entries[:i]...), true, true, nil
			}
		}
		out = append(out, b.Entries...)
		if b.Done {
			return out, b.Truncated, false, nil
		}
	}
}

// splitReviewGet splits the paths of a fetch into groups, so that the
// guestproto.OpReviewGet request of each group fits in one frame. It keeps
// the order of the paths.
func splitReviewGet(paths []string) [][]string {
	var groups [][]string
	start, size := 0, 0
	for i, p := range paths {
		b, _ := json.Marshal(p)
		n := len(b) + 1 // and a comma
		if i > start && size+n > reviewGetBudget {
			groups = append(groups, paths[start:i])
			start, size = i, 0
		}
		size += n
	}
	return append(groups, paths[start:])
}

// joinTars gets the tar streams of the groups of paths one after the
// other, and writes their entries as one tar stream. The entries come from
// the guest: the reader of the result checks them (review.Fetcher). Close
// of the result stops the work.
func joinTars(ctx context.Context, groups [][]string, get func(context.Context, []string) (io.ReadCloser, error)) io.ReadCloser {
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	ps := &pipeStream{PipeReader: pr, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(ps.done)
		tw := tar.NewWriter(pw)
		err := func() error {
			for _, g := range groups {
				if err := copyTar(ctx, tw, g, get); err != nil {
					return err
				}
			}
			return tw.Close()
		}()
		pw.CloseWithError(err)
	}()
	return ps
}

// copyTar writes the entries of the tar stream of paths to tw: the name,
// the type, the mode, the link target, and the content of a file.
func copyTar(ctx context.Context, tw *tar.Writer, paths []string, get func(context.Context, []string) (io.ReadCloser, error)) error {
	rc, err := get(ctx, paths)
	if err != nil {
		return err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	for n := 0; ; n++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if n >= len(paths) {
			return fmt.Errorf("the sandbox sent more than %d entries", len(paths))
		}
		h := &tar.Header{Name: hdr.Name, Typeflag: hdr.Typeflag, Mode: hdr.Mode, Linkname: hdr.Linkname}
		if hdr.Typeflag == tar.TypeReg {
			h.Size = hdr.Size
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if h.Size > 0 {
			if _, err := io.Copy(tw, tr); err != nil {
				return err
			}
		}
	}
}

// A review run.

// reviewRun is one read of the upper layer of a sandbox in review mode,
// with the host workspace.
type reviewRun struct {
	m    *manager
	e    *entry
	sb   *Sandbox
	root *os.Root
	src  reviewSource
	skip []string
	// rt is the runtime of a running sandbox, or nil.
	rt *runtime
	// base is the review state that the last compare used.
	base *review.State
	// busy tells that the last compare did not get the review lock.
	busy bool
	// locked tells that the caller holds the review lock.
	locked bool
	// unlock releases the operation lock that openReview took for a
	// stopped sandbox, or is nil.
	unlock func()
	once   sync.Once
}

// close closes the workspace and releases the operation lock that the run
// took.
func (r *reviewRun) close() {
	r.once.Do(func() {
		r.root.Close()
		if r.unlock != nil {
			r.unlock()
		}
	})
}

// openReview opens the upper layer and the host workspace of the sandbox
// e. The upper layer of a running sandbox comes from its driver when the
// driver can read it on the host (backend.LiveReviewReader), else from the
// guest agent. The upper layer of a stopped sandbox comes from its driver
// (backend.ReviewReader). For a
// stopped sandbox, the run holds the operation lock of e until close, so
// that no start changes the upper layer, unless the caller holds the lock
// (locked). With running, openReview refuses a sandbox that does not run.
// The caller closes the run.
func (m *manager) openReview(ctx context.Context, e *entry, locked, running bool) (*reviewRun, *Error) {
	var unlock func()
	fail := func(xerr *Error) (*reviewRun, *Error) {
		if unlock != nil {
			unlock()
		}
		return nil, xerr
	}
	for {
		m.mu.Lock()
		if e.gone {
			name := e.sb.Name
			m.mu.Unlock()
			return fail(newError(CodeNotFound, "", "sandbox %s was removed", name))
		}
		sb := cloneSandbox(e.sb)
		rt := e.rt
		m.mu.Unlock()
		mt, xerr := checkReviewMode(sb)
		if xerr != nil {
			return fail(xerr)
		}
		if (guestServes(sb) || sb.State == StateStopping && locked) && rt != nil {
			// The run reads the upper layer while the sandbox runs, so it
			// needs no lock. The checks of a stop read it before the guest
			// stops (checkAtStop).
			if unlock != nil {
				unlock()
				unlock = nil
			}
			var src reviewSource
			if lr, ok := m.drivers[sb.Backend].(backend.LiveReviewReader); ok {
				src = &readerReview{r: lr, id: sb.ID}
			} else if src, xerr = guestSource(ctx, rt, sb.Name); xerr != nil {
				return nil, xerr
			}
			r, xerr := m.newReviewRun(e, sb, mt, src, nil)
			if xerr != nil {
				return nil, xerr
			}
			r.rt = rt
			return r, nil
		}
		switch {
		case running:
			return fail(errNotRunning(sb.Name))
		case sb.State != StateStopped && sb.State != StateError:
			return fail(newError(CodeConflict, "Wait for the operation of the sandbox, then try again.",
				"sandbox %s is %s", sb.Name, sb.State))
		}
		rr, ok := m.drivers[sb.Backend].(backend.ReviewReader)
		if !ok {
			return fail(newError(CodeConflict, "Start the sandbox: sandpit start "+sb.Name,
				"sandbox %s is not running, and the %s backend cannot read the changes of a stopped sandbox", sb.Name, sb.Backend))
		}
		if locked || unlock != nil {
			if xerr := m.checkRestoring(sb); xerr != nil {
				return fail(xerr)
			}
			return m.newReviewRun(e, sb, mt, &readerReview{r: rr, id: sb.ID}, unlock)
		}
		if err := lockEntry(ctx, e); err != nil {
			return nil, asError(err, CodeUnavailable)
		}
		unlock = func() { unlockEntry(e) }
		// The state can change while openReview waits for the lock, so
		// look at it again.
	}
}

// guestSource returns the reader of the upper layer of a running sandbox.
// The guest agent must list guestproto.FeatureReview.
func guestSource(ctx context.Context, rt *runtime, name string) (reviewSource, *Error) {
	features, err := rt.guestFeatures(ctx)
	if errors.Is(err, errGuestChanged) {
		features, err = rt.guestFeatures(ctx)
	}
	if err != nil {
		return nil, guestError(name, err)
	}
	if !slices.Contains(features, guestproto.FeatureReview) {
		return nil, newError(CodeUnavailable, "Stop the sandbox and start it again, so that it gets the current guest agent: sandpit stop "+name+", then sandpit start "+name,
			"the guest agent of sandbox %s cannot read the changes of review mode", name)
	}
	return &guestReview{rt: rt, name: name}, nil
}

// newReviewRun opens the host workspace for a run. On an error, it runs
// unlock.
func (m *manager) newReviewRun(e *entry, sb *Sandbox, mt backend.Mount, src reviewSource, unlock func()) (*reviewRun, *Error) {
	root, xerr := m.openWorkspace(sb, mt)
	if xerr != nil {
		if unlock != nil {
			unlock()
		}
		return nil, xerr
	}
	return &reviewRun{m: m, e: e, sb: sb, root: root, src: src, skip: reviewSkip(sb, mt), unlock: unlock}, nil
}

// openWorkspace opens the host workspace of a sandbox in review mode, the
// source of its review mount. As checkSources does at a start, it refuses a
// workspace that is not the same real path as at create, or that is now in
// a Sandpit folder.
func (m *manager) openWorkspace(sb *Sandbox, mt backend.Mount) (*os.Root, *Error) {
	hint := "Remove the sandbox (sandpit rm " + sb.Name + ") and make it again."
	real, err := realpath.Eval(mt.Source)
	if err != nil {
		return nil, newError(CodeConflict, hint, "the workspace %s of sandbox %s does not exist any more", mt.Source, sb.Name)
	}
	if real != mt.Source {
		m.log.Warn("a workspace changed into a symbolic link; the review call is refused", "sandbox", sb.Name, "source", mt.Source, "real", real)
		return nil, newError(CodeForbidden, hint, "the workspace %s of sandbox %s is now a symbolic link to %s", mt.Source, sb.Name, real)
	}
	if xerr := m.checkProtected(real); xerr != nil {
		return nil, xerr
	}
	root, err := os.OpenRoot(mt.Source)
	if err != nil {
		return nil, newError(CodeInternal, "", "cannot open the workspace %s of sandbox %s: %s", mt.Source, sb.Name, cleanText(err.Error(), maxErrText))
	}
	return root, nil
}

// reviewSkip returns the paths that a diff ignores, relative to the
// workspace: the shadow folders and the guest paths of the other mounts in
// the workspace. The backend makes their mount points in the upper layer.
func reviewSkip(sb *Sandbox, mt backend.Mount) []string {
	prefix := mt.Destination + "/"
	var out []string
	add := func(p string) {
		if rel, ok := strings.CutPrefix(p, prefix); ok && rel != "" {
			out = append(out, rel)
		}
	}
	for _, s := range sb.Shadows {
		add(s)
	}
	for _, o := range sb.Mounts {
		if !o.Review {
			add(o.Destination)
		}
	}
	return out
}

// reviewPaths converts the paths of a request to paths relative to the
// workspace (review.CompareOptions.Paths). A path is relative, or an
// absolute path in the workspace: the guest path or the real host path. On
// Windows, a host path is a path such as C:\proj\a.txt. reviewPaths changes
// it to its guest path (workspace.GuestPathFor), as the CLI does.
func reviewPaths(mt backend.Mount, in []string) ([]string, *Error) {
	if len(in) > review.MaxApplyPaths {
		return nil, errInvalid("Name fewer paths.", "too many paths: %d (the limit is %d)", len(in), review.MaxApplyPaths)
	}
	if len(in) == 0 {
		return nil, nil
	}
	bases := []string{mt.Destination}
	if src := guestPath(mt.Source); src != "" {
		bases = append(bases, src)
	}
	out := make([]string, 0, len(in))
	for i, p := range in {
		if p == "" || strings.IndexByte(p, 0) >= 0 {
			return nil, errInvalid(reviewPathHint, "path %d is empty or has a NUL byte", i+1)
		}
		if hostOS == "windows" {
			// A path that is not on a drive has no guest path, and stays
			// as it is.
			if g := guestPath(p); g != "" {
				p = g
			}
		}
		if path.IsAbs(p) || filepath.IsAbs(p) {
			// filepath.IsAbs finds a host path of Windows with no guest
			// path, for example a network share. It is not in the
			// workspace.
			rel, ok := "", false
			c := path.Clean(filepath.ToSlash(p))
			for _, base := range bases {
				if c == base {
					rel, ok = ".", true
					break
				}
				if r, found := strings.CutPrefix(c, base+"/"); found {
					rel, ok = r, true
					break
				}
			}
			if !ok {
				return nil, errInvalid(reviewPathHint, "the path %q is not in the workspace %s", cleanText(p, 256), mt.Destination)
			}
			p = rel
		}
		if q := strings.TrimRight(p, "/"); q != "." {
			if _, err := guestproto.CleanReviewPath(q); err != nil {
				return nil, errInvalid(reviewPathHint, "path %d: %s", i+1, cleanText(err.Error(), maxErrText))
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// compareOptions select what reviewRun.compare shows.
type compareOptions struct {
	// paths are paths of reviewPaths.
	paths []string
	// git and ignored are review.CompareOptions.Git and Ignored.
	git, ignored bool
}

// compare lists the upper layer, updates the base records with the list
// (reviewRun.record), and compares it with the host workspace. When the
// sandbox takes host versions after the list, compare makes a new list. It
// keeps the review state that it used in r.base.
func (r *reviewRun) compare(ctx context.Context, o compareOptions) (*review.Diff, *Error) {
	var entries []guestproto.ReviewEntry
	var truncated bool
	for i, old := 0, true; old && i < reviewLists; i++ {
		rounds := uint64(0)
		if r.rt != nil {
			rounds = r.rt.hostSync.rounds.Load()
		}
		started := time.Now().UTC()
		var err error
		if entries, truncated, err = r.src.list(ctx); err != nil {
			return nil, r.fail(ctx, "list the changes", err)
		}
		if r.base, old, err = r.record(ctx, entries, truncated, started, rounds); err != nil {
			return nil, r.fail(ctx, "read the host files", err)
		}
	}
	repo, closeRepo := r.hostRepo()
	defer closeRepo()
	d, err := review.Compare(ctx, entries, review.CompareOptions{
		Root:      r.root,
		State:     r.base,
		Skip:      r.skip,
		Paths:     o.paths,
		Truncated: truncated,
		Started:   r.sb.StartedAt,
		Git:       o.git,
		Ignored:   o.ignored,
		Fetch:     r.src,
		Repo:      repo,
	})
	if err != nil {
		return nil, r.fail(ctx, "compare the changes", err)
	}
	return d, nil
}

// hostRepo opens the Git repository of the host workspace for a compare. The
// caller calls the function after the compare. When the workspace is not the
// top folder of a repository, or the daemon cannot read it, the compare uses
// only the .gitignore files.
func (r *reviewRun) hostRepo() (*review.GitRepo, func()) {
	repo, err := workspace.OpenRepo(r.root, r.root.Name())
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			r.m.log.Debug("cannot open the Git repository of a workspace", "sandbox", r.sb.Name, "err", cleanText(err.Error(), maxErrText))
		}
		return nil, func() {}
	}
	g := &review.GitRepo{Index: func() ([]byte, error) { return repo.Index(reviewGitIndex) }}
	if b, err := repo.Config(); err == nil {
		g.SHA256, g.IgnoreCase = workspace.GitSHA256(b), workspace.GitIgnoreCase(b)
	}
	if b, err := repo.Exclude(reviewGitExclude); err == nil {
		g.Exclude = b
	}
	return g, repo.Close
}

// gitSHA256 tells if the Git repository of the host workspace has SHA-256
// object IDs. "git apply" needs the IDs of the repository for a binary file.
func (r *reviewRun) gitSHA256() bool {
	g, done := r.hostRepo()
	defer done()
	return g != nil && g.SHA256
}

// fail maps an error of the step what of the run.
func (r *reviewRun) fail(ctx context.Context, what string, err error) *Error {
	if ctx.Err() != nil {
		return asError(ctx.Err(), CodeUnavailable)
	}
	return reviewError(r.sb.Name, what, err)
}

// reviewError maps an error of the review engine or of the reader of the
// upper layer. what tells the step, for example "compare the changes". The
// errors of package review quote paths in an escaped form, and never hold
// file content or link targets.
func reviewError(name, what string, err error) *Error {
	var xerr *Error
	if errors.As(err, &xerr) {
		return xerr
	}
	msg := cleanText(err.Error(), maxErrText)
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return asError(err, CodeUnavailable)
	case errors.Is(err, review.ErrInvalidRequest):
		return errInvalid("", "%s", msg)
	case errors.Is(err, review.ErrNoChange):
		return errInvalid("See the changes with: sandpit diff "+name, "%s", msg)
	case errors.Is(err, review.ErrNotSeen):
		return newError(CodeConflict, "The sandbox changed the files. Load the changes again: sandpit diff "+name, "%s", msg)
	case errors.Is(err, review.ErrTruncated):
		return errInvalid("Name the paths to apply.", "%s", msg)
	case errors.Is(err, review.ErrPatchLimit):
		return errInvalid("Name fewer paths, or show only the list of changes: sandpit diff --stat "+name,
			"the patch of sandbox %s is larger than %d MiB (%d MiB with the content of binary files)",
			name, review.DefaultMaxPatchBytes>>20, review.DefaultMaxBinaryPatchBytes>>20)
	}
	return newError(CodeInternal, "Try again. The agent can change files while Sandpit reads them.",
		"cannot %s of sandbox %s: %s", what, name, msg)
}

// The calls.

func (m *manager) diff(ctx context.Context, key string, o DiffOptions) (*review.Diff, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if sb.Mode == ModeClone {
		return m.cloneDiff(ctx, e, sb, o)
	}
	mt, xerr := checkReviewMode(sb)
	if xerr != nil {
		return nil, xerr
	}
	paths, xerr := reviewPaths(mt, o.Paths)
	if xerr != nil {
		return nil, xerr
	}
	r, xerr := m.openReview(ctx, e, false, false)
	if xerr != nil {
		return nil, xerr
	}
	defer r.close()
	for try := 1; ; try++ {
		d, xerr := r.compare(ctx, compareOptions{paths: paths, git: o.Git, ignored: o.Ignored})
		if xerr != nil {
			return nil, xerr
		}
		r.observeDiff(ctx, d)
		if err := review.CountCommits(ctx, d, r.src); err != nil {
			return nil, r.fail(ctx, "count the commits", err)
		}
		if !o.Stat {
			return d, nil
		}
		err := review.Stat(ctx, d, r.root, r.src, review.PatchOptions{})
		if err == nil {
			return d, nil
		}
		if try == reviewTries || !errors.Is(err, review.ErrChanged) {
			return nil, r.fail(ctx, "count the changed lines", err)
		}
	}
}

func (m *manager) patch(ctx context.Context, key string, o PatchOptions) (io.ReadCloser, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	if o.Context < 0 || o.Context > review.MaxContext {
		return nil, errInvalid("", "the number of context lines must be from 0 to %d", review.MaxContext)
	}
	sb, _ := m.snapshot(e)
	if sb.Mode == ModeClone {
		return m.clonePatch(ctx, e, sb, o)
	}
	mt, xerr := checkReviewMode(sb)
	if xerr != nil {
		return nil, xerr
	}
	paths, xerr := reviewPaths(mt, o.Paths)
	if xerr != nil {
		return nil, xerr
	}
	if err := review.CheckApplyRequest(review.ApplyRequest{Expect: o.Expect}); err != nil {
		return nil, reviewError(sb.Name, "check the changes", err)
	}
	for try := 1; ; try++ {
		body, changed, xerr := m.patchOnce(ctx, e, paths, o)
		switch {
		case xerr == nil:
			return body, nil
		case try == reviewTries || !changed:
			return nil, xerr
		}
	}
}

// patchOnce makes the patch of patch. changed tells that it failed because the
// sandbox changed a file after the list.
func (m *manager) patchOnce(ctx context.Context, e *entry, paths []string, o PatchOptions) (body io.ReadCloser, changed bool, xerr *Error) {
	r, xerr := m.openReview(ctx, e, false, false)
	if xerr != nil {
		return nil, false, xerr
	}
	d, xerr := r.compare(ctx, compareOptions{paths: paths, git: o.Git, ignored: o.Ignored})
	if xerr != nil {
		r.close()
		return nil, false, xerr
	}
	r.observeDiff(ctx, d)
	// The patch reads the guest again. With the digests that the client
	// saw, the patch shows only those changes: the tar stream must match
	// the SHA-256 of the list, and the list must match the digests. An
	// apply with the same digests then writes the content of the patch.
	if err := review.CheckSeen(d, o.Expect); err != nil {
		r.close()
		return nil, false, reviewError(r.sb.Name, "check the changes", err)
	}
	po := review.PatchOptions{Context: o.Context, Binary: o.Binary, SHA256: r.gitSHA256()}
	pctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	retry := false
	ps := &pipeStream{PipeReader: pr, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(ps.done)
		// The run ends with the patch: a stopped sandbox keeps its
		// operation lock until then.
		defer r.close()
		var err error
		if werr := review.WritePatch(pctx, pw, d, r.root, r.src, po); werr != nil {
			retry = errors.Is(werr, review.ErrChanged)
			err = r.fail(pctx, "write the patch", werr)
		}
		pw.CloseWithError(err)
	}()
	var head bytes.Buffer
	if _, err := head.ReadFrom(io.LimitReader(pr, patchBuffer)); err != nil {
		// The writer sets retry before its end.
		ps.Close()
		return nil, retry, asError(err, CodeInternal)
	}
	if head.Len() < patchBuffer {
		// The whole patch is in head.
		ps.Close()
		return io.NopCloser(&head), false, nil
	}
	return &patchStream{Reader: io.MultiReader(&head, pr), ps: ps}, false, nil
}

// patchStream is a patch that is larger than patchBuffer: the first part,
// then the rest from the pipe of WritePatch.
type patchStream struct {
	io.Reader
	ps *pipeStream
}

func (s *patchStream) Close() error { return s.ps.Close() }

func (m *manager) apply(ctx context.Context, key string, req review.ApplyRequest) (*review.ApplyResult, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	mt, xerr := checkReviewMode(sb)
	if xerr != nil {
		return nil, xerr
	}
	if req.Paths, xerr = reviewPaths(mt, req.Paths); xerr != nil {
		return nil, xerr
	}
	if err := review.CheckApplyRequest(req); err != nil {
		return nil, reviewError(sb.Name, "apply the changes", err)
	}
	if err := lockEntry(ctx, e); err != nil {
		return nil, asError(err, CodeUnavailable)
	}
	defer unlockEntry(e)
	if xerr := m.checkGone(e); xerr != nil {
		return nil, xerr
	}
	r, xerr := m.openReview(ctx, e, true, false)
	if xerr != nil {
		return nil, xerr
	}
	defer r.close()
	// The state of the workspace before the apply, for an undo. The agent
	// can change more files during the checkpoint, so the apply compares
	// again after it.
	var ac applyCheckpoint
	if !req.DryRun && !req.Discard && m.settings().CheckpointBeforeApply() {
		d, xerr := r.compare(ctx, compareOptions{paths: req.Paths, ignored: req.Ignored})
		if xerr != nil {
			return nil, xerr
		}
		var paths []string
		for _, c := range d.Changes {
			if c.Refused == "" {
				paths = append(paths, c.Path)
			}
		}
		ac = m.checkpointBeforeApply(ctx, e, paths)
	}
	applied := 0
	defer func() { m.settleApplyCheckpoint(e, ac.cp, applied) }()
	if err := lockReview(ctx, e); err != nil {
		return nil, asError(err, CodeUnavailable)
	}
	defer unlockReview(e)
	r.locked = true
	// Apply needs a diff with no paths or with exactly the paths of the
	// request.
	d, xerr := r.compare(ctx, compareOptions{paths: req.Paths, ignored: req.Ignored})
	if xerr != nil {
		return nil, xerr
	}
	if err := review.CountCommits(ctx, d, r.src); err != nil {
		return nil, r.fail(ctx, "count the commits", err)
	}
	old := m.reviewState(e)
	st := old.Clone()
	if st == nil {
		st = &review.State{}
	}
	now := time.Now().UTC()
	st.Observe(d, now)
	if r.rt != nil {
		st.Unchecked = true
	}
	res, err := review.Apply(ctx, d, r.root, r.src, req, review.ApplyOptions{
		State: st,
		Now:   func() time.Time { return time.Now().UTC() },
		Save:  m.baseSaver(sb),
		Load:  m.baseLoader(sb),
	})
	// After an error, st still has the records of the items that Apply
	// did.
	if res != nil && res.Applied > 0 && !req.DryRun {
		applied = res.Applied
		if ac.cp != nil {
			res.Checkpoint = ac.cp.ID
		}
		var done []string
		for _, it := range res.Items {
			if it.Status == review.StatusApplied {
				done = append(done, it.Path)
			}
		}
		res.CheckpointWarning = ac.warning(done)
	}
	m.updateReview(e, old, st)
	if res != nil && !req.DryRun && !req.Discard {
		// After a merge, the host has a newer version than the sandbox.
		m.hostChanged(e)
	}
	if res != nil && !req.DryRun {
		m.log.Info("applied the review changes of a sandbox", "sandbox", sb.Name, "discard", req.Discard,
			"applied", res.Applied, "refused", res.Refused, "conflicts", res.Conflicts)
		m.publishReview(sb.Name, req.Discard, res)
	}
	if err != nil {
		xerr := r.fail(ctx, "apply the changes", err)
		if res == nil {
			return nil, xerr
		}
		return res, xerr
	}
	return res, nil
}

// publishReview sends the events.TypeReview event of an apply or a
// discard.
func (m *manager) publishReview(name string, discard bool, res *review.ApplyResult) {
	if m.bus == nil {
		return
	}
	ev := events.Review{Sandbox: name, Action: events.ReviewActionApply, Applied: res.Applied, Refused: res.Refused, Conflicts: res.Conflicts}
	if discard {
		ev.Action, ev.Applied, ev.Discarded = events.ReviewActionDiscard, 0, res.Applied
	}
	m.bus.Publish(events.Event{Type: events.TypeReview, Sandbox: name, Data: ev})
}

// reviewAtStop updates the summary of the review state of a sandbox in review
// mode before a stop (checkAtStop), so that inspect and remove show the number
// of changes while the sandbox is stopped. It gives up on an error: the state
// then stays Unchecked. last tells that no process of the sandbox runs.
func (m *manager) reviewAtStop(ctx context.Context, e *entry, last bool) {
	m.observeSandbox(ctx, e, true, last)
}

// countReview is reviewAtStop for a sandbox in review mode that stopped before
// the manager could count its changes. It works when the driver reads the
// upper layer of a stopped sandbox (backend.ReviewReader).
func (m *manager) countReview(ctx context.Context, e *entry) {
	m.observeSandbox(ctx, e, false, true)
}

// observeSandbox lists the changes of a sandbox in review mode one time, for at
// most reviewStopTimeout, and puts their number in the review state. running
// and last are as for openReview and observeReview. The caller holds the
// operation lock of e.
func (m *manager) observeSandbox(ctx context.Context, e *entry, running, last bool) {
	sb, _ := m.snapshot(e)
	ctx, cancel := context.WithTimeout(ctx, reviewStopTimeout)
	defer cancel()
	r, xerr := m.openReview(ctx, e, true, running)
	if xerr != nil {
		m.log.Info("cannot count the review changes of a sandbox", "sandbox", sb.Name, "err", xerr.Message)
		return
	}
	defer r.close()
	d, xerr := r.compare(ctx, compareOptions{})
	if xerr != nil {
		m.log.Info("cannot count the review changes of a sandbox", "sandbox", sb.Name, "err", xerr.Message)
		return
	}
	// The caller holds the operation lock, so no apply changes the state in the
	// meantime. Only a long scan can hold the review lock.
	if !r.observeReview(ctx, d, last) {
		m.log.Info("cannot keep the number of the review changes of a sandbox", "sandbox", sb.Name)
	}
}

// reviewWrites notes that the sandbox e in review mode can write files again
// after the last check of its changes.
func (m *manager) reviewWrites(e *entry) {
	ctx, cancel := context.WithTimeout(m.ctx, reviewStopTimeout)
	defer cancel()
	sb, _ := m.snapshot(e)
	if sb.Mode != ModeReview || lockReview(ctx, e) != nil {
		return
	}
	defer unlockReview(e)
	old := m.reviewState(e)
	st := old.Clone()
	if st == nil {
		st = &review.State{}
	}
	st.Unchecked = true
	m.updateReview(e, old, st)
}
