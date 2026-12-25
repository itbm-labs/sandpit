package sandbox

import (
	"context"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
)

// The base records of review mode.
//
// The conflict check of review mode needs the version of each host file that
// the sandbox started from (review.Base). The upper layer does not tell it,
// so the runtime of a sandbox in review mode scans the upper layer while the
// sandbox runs (reviewLoop), and records the host version of each new path.
//
//   - A scan is a list of the upper layer with no SHA-256. On the gVisor
//     backend, the driver makes it on the host. On a microVM backend, the
//     guest agent makes it.
//   - The first scan comes at once. The next scans come after
//     reviewScanMin, and later after up to reviewScanMax while the sandbox
//     writes no new path. A slow scan gives a longer wait (reviewScanLoad).
//   - A host file event gives a scan at once (hostEvent). A path that the
//     host changed before a scan, and that the sandbox writes after it, is
//     then no conflict.
//   - A diff, a patch, an apply and a stop also record their list first
//     (reviewRun.record).
//   - The daemon makes one more scan when it stops (lastScans).
//
// The records are in the review state file, and the content of small text
// files is in the folder reviewBaseDir of the sandbox data. When the daemon
// stops, the sandbox can run on. The next daemon then compares the change
// time of the host files with the time of the last scan
// (review.State.ScannedAt).
//
// A start prunes the applied and the discarded entries from the upper layer.
// The backend keeps the list of the entries after the prune
// (guestproto.OpReviewBoot). The manager reads that list before the first
// compare after the start (review.State.Boot), and drops the records of the
// pruned paths. The sandbox sees the host version of these paths again, so
// their old records must not make a conflict.

const (
	// reviewBaseDir is the folder of the saved host files of a sandbox in
	// review mode, in its data folder. The name of a file is the hex
	// SHA-256 of its content.
	reviewBaseDir = "review-base"
	// reviewScanMin and reviewScanMax limit the time between two scans.
	reviewScanMin = 3 * time.Second
	reviewScanMax = 10 * time.Second
	// reviewScanBlind is the longest time between two scans when nobody
	// watches the host files.
	reviewScanBlind = 5 * time.Second
	// reviewScanLoad limits the part of the time that the scans use: the
	// wait after a scan is at least this many times its duration.
	reviewScanLoad = 20
	// reviewScanOld and reviewEventOld are the time between two scans, and
	// the shortest time before a scan for a host event, when the guest agent
	// must hash all files for a list.
	reviewScanOld  = 5 * time.Minute
	reviewEventOld = time.Minute
	// reviewEventWait is the wait after a host event, so that one scan
	// serves the events that come together.
	reviewEventWait = 100 * time.Millisecond
	// reviewLockWait limits the wait of a diff for the review lock.
	reviewLockWait = 2 * time.Second
	// reviewSyncWait limits the round of host versions of a compare
	// (reviewRun.settle).
	reviewSyncWait = 5 * time.Second
	// reviewLists is the largest number of lists of one compare, and
	// reviewTries the number of tries of a diff or a patch when the sandbox
	// changes a file between the list and the read of the file.
	reviewLists = 3
	reviewTries = 2
	// reviewLastWait limits the last scans before the daemon stops.
	reviewLastWait = 2 * time.Second
)

// errNoBootList tells that a backend has no list of the upper layer of the
// last start.
var errNoBootList = errors.New("there is no list of the upper layer of the last start")

// hostEvent tells the reviewLoop that the host changed files in the
// workspace.
func (rt *runtime) hostEvent() {
	select {
	case rt.hostEvents <- struct{}{}:
	default:
	}
}

// reviewLoop scans the upper layer of a sandbox in review mode while the
// sessions run.
func (rt *runtime) reviewLoop() {
	m := rt.m
	defer m.keepScanTime(rt.e)
	m.sweepBase(rt.ctx, rt.e)
	idle := reviewScanMin
	failures := 0
	for {
		res, err := rt.reviewScan(rt.ctx, true)
		if rt.ctx.Err() != nil {
			return
		}
		wait, gap := reviewScanMin, time.Duration(0)
		switch {
		case err != nil:
			// The guest agent can need a moment at a start.
			failures++
			wait = min(time.Duration(failures)*time.Second, reviewScanMax)
			if failures == fsWarnFailures {
				m.log.Warn("cannot scan the changes of a sandbox in review mode", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
			}
		case res.hashed:
			failures, wait, gap = 0, reviewScanOld, reviewEventOld
		default:
			failures = 0
			longest := reviewScanMax
			if !rt.hostWatched.Load() {
				longest = reviewScanBlind
			}
			if res.changed {
				idle = reviewScanMin
			} else {
				idle = min(idle*3/2, longest)
			}
			wait = max(idle, res.took*reviewScanLoad)
			gap = res.took * reviewScanLoad / 4
		}
		timer := time.NewTimer(wait)
		select {
		case <-rt.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			continue
		case <-rt.hostEvents:
			timer.Stop()
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(max(gap, reviewEventWait)):
		}
		// The user works in the workspace now, so the next scans come soon.
		idle = reviewScanMin
		// The scan starts after these events.
		select {
		case <-rt.hostEvents:
		default:
		}
	}
}

// scanResult is the result of a scan.
type scanResult struct {
	// changed tells that the records changed.
	changed bool
	// hashed tells that the source read all files for the list.
	hashed bool
	// took is the duration of the list and of the records. It does not have
	// the wait for the review lock, for example during a long apply, and the
	// host versions for the sandbox: these must not delay the next scan.
	took time.Duration
}

// lastScans scans the upper layers of the running sandboxes in review mode
// before the daemon stops. The sandboxes run on, and the user can edit the
// same files before the next daemon starts. A path with a record then has a
// known order and a base for a merge.
func (m *manager) lastScans() {
	var rts []*runtime
	m.mu.Lock()
	for _, e := range m.byID {
		if e.rt != nil && !e.gone && e.sb.Mode == ModeReview {
			rts = append(rts, e.rt)
		}
	}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(m.ctx, reviewLastWait)
	defer cancel()
	var wg sync.WaitGroup
	for _, rt := range rts {
		wg.Go(func() {
			if _, err := rt.reviewScan(ctx, false); err != nil {
				// The next daemon can then only find more conflicts.
				m.log.Debug("cannot scan the changes of a sandbox before the daemon stops", "sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
			}
		})
	}
	wg.Wait()
}

// reviewScan scans the upper layer one time and updates the base records.
// With send, it then sends the host versions of applied files to the sandbox
// (reviewsync.go).
func (rt *runtime) reviewScan(ctx context.Context, send bool) (scanResult, error) {
	r, xerr := rt.m.openReview(ctx, rt.e, false, true)
	if xerr != nil {
		return scanResult{}, xerr
	}
	defer r.close()
	started := time.Now()
	entries, truncated, hashed, err := r.src.scan(ctx)
	if err != nil {
		return scanResult{}, err
	}
	res := scanResult{hashed: hashed, took: time.Since(started)}
	if err := lockReview(ctx, rt.e); err != nil {
		return res, err
	}
	defer unlockReview(rt.e)
	locked := time.Now()
	before := rt.m.reviewState(rt.e).Rev()
	if _, err := r.recordLocked(ctx, entries, truncated, started); err != nil {
		return res, err
	}
	res.took += time.Since(locked)
	more := send && !truncated && r.syncHostLogged(ctx, rt, entries)
	res.changed = more || rt.m.reviewState(rt.e).Rev() != before
	return res, nil
}

// record updates the base records with a list of the upper layer that
// started at the time started, and returns the review state for a compare.
// While another call holds the review lock for a long time, record does not
// keep the new records.
//
// The sandbox can take host versions of applied files after the list, for
// example the result of a merge directly after an apply. The files of the list
// are then not the files of the sandbox. old tells that, and the caller needs a
// new list. rounds is hostSync.rounds before the list.
func (r *reviewRun) record(ctx context.Context, entries []guestproto.ReviewEntry, truncated bool, started time.Time, rounds uint64) (st *review.State, old bool, err error) {
	if !r.locked {
		lctx, cancel := context.WithTimeout(ctx, reviewLockWait)
		defer cancel()
		if err := lockReview(lctx, r.e); err != nil {
			if ctx.Err() != nil {
				return nil, false, ctx.Err()
			}
			r.busy = true
			st, err := r.newRecords(ctx, r.m.reviewState(r.e), entries, truncated, started, nil)
			return st, r.synced(rounds), err
		}
		defer unlockReview(r.e)
	}
	r.busy = false
	if st, err = r.recordLocked(ctx, entries, truncated, started); err != nil {
		return st, false, err
	}
	if r.rt != nil && !truncated && !r.synced(rounds) {
		// The reviewLoop would send these versions soon, during the rest of
		// the diff.
		sctx, cancel := context.WithTimeout(ctx, reviewSyncWait)
		defer cancel()
		r.syncHostLogged(sctx, r.rt, entries)
	}
	return st, r.synced(rounds), nil
}

// synced tells if the sandbox took host versions after hostSync.rounds was
// rounds.
func (r *reviewRun) synced(rounds uint64) bool {
	return r.rt != nil && r.rt.hostSync.rounds.Load() != rounds
}

// recordLocked is record for a caller that holds the review lock.
func (r *reviewRun) recordLocked(ctx context.Context, entries []guestproto.ReviewEntry, truncated bool, started time.Time) (*review.State, error) {
	old := r.m.reviewState(r.e)
	st, err := r.newRecords(ctx, old, entries, truncated, started, r.m.baseSaver(r.sb))
	if err != nil {
		return old, err
	}
	r.m.updateReview(r.e, old, st)
	return st, nil
}

// newRecords returns a copy of the review state old with the records of the
// list. After a start of the sandbox, it first uses the list of that start.
func (r *reviewRun) newRecords(ctx context.Context, old *review.State, entries []guestproto.ReviewEntry, truncated bool, started time.Time, save review.SaveFunc) (*review.State, error) {
	st := old.Clone()
	if st == nil {
		st = &review.State{}
	}
	if st.ScannedAt.IsZero() {
		// Before the first scan, or a state file with no base records.
		st.ScannedAt = r.sb.CreatedAt
	}
	o := review.RecordOptions{Root: r.root, Skip: r.skip, Save: save}
	if !st.Boot.IsZero() {
		boot, bootTruncated, err := r.src.boot(ctx)
		switch {
		case errors.Is(err, errNoBootList):
			// The records of the pruned paths stay. They can give a
			// conflict that is none, but they never hide one.
			st.Boot = time.Time{}
		case err != nil:
			r.m.log.Debug("cannot read the list of the upper layer of the last start", "sandbox", r.sb.Name, "err", cleanText(err.Error(), maxErrText))
		default:
			o.Started, o.Truncated = st.Boot, bootTruncated
			if _, err := st.Record(ctx, boot, o); err != nil {
				return nil, err
			}
			st.Boot = time.Time{}
		}
	}
	o.Started, o.Truncated = started, truncated
	if _, err := st.Record(ctx, entries, o); err != nil {
		return nil, err
	}
	return st, nil
}

// reviewStarted notes a start of the sandbox e in review mode, which began at
// the time began: the next records first use the list of the upper layer that
// the backend made after the prune.
func (m *manager) reviewStarted(ctx context.Context, e *entry, began time.Time) {
	sb, _ := m.snapshot(e)
	if sb.Mode != ModeReview {
		return
	}
	if err := lockReview(ctx, e); err != nil {
		return
	}
	defer unlockReview(e)
	old := m.reviewState(e)
	st := old.Clone()
	if st == nil {
		st = &review.State{}
	}
	st.Boot = began.UTC()
	// The sandbox can write files now.
	st.Unchecked = true
	m.updateReview(e, old, st)
}

// keepScanTime writes the time of the last scan at the end of the sessions.
// The other scans keep it only in memory.
func (m *manager) keepScanTime(e *entry) {
	ctx, cancel := context.WithTimeout(context.Background(), reviewLockWait)
	defer cancel()
	if lockReview(ctx, e) != nil {
		// Without the time, the next daemon can only find more conflicts.
		return
	}
	defer unlockReview(e)
	m.mu.Lock()
	st, id, name, gone := e.review, e.sb.ID, e.sb.Name, e.gone
	m.mu.Unlock()
	if gone || st == nil || st.ScannedAt.IsZero() {
		return
	}
	if err := m.saveReview(id, st); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.log.Warn("cannot write the review state of a sandbox", "sandbox", name, "err", err)
	}
}

// baseSaver returns the function that keeps the content of a host file of
// the sandbox sb in reviewBaseDir.
func (m *manager) baseSaver(sb *Sandbox) review.SaveFunc {
	dir := filepath.Join(m.paths.SandboxDataDir(sb.ID), reviewBaseDir)
	warned := false
	return func(sum string, data []byte) bool {
		file := filepath.Join(dir, sum)
		if fi, err := os.Lstat(file); err == nil && fi.Mode().IsRegular() && fi.Size() == int64(len(data)) {
			return true
		}
		// Only the sandbox makes its data folder: a sandbox that was removed
		// gets no file.
		err := os.Mkdir(dir, 0o700)
		if err == nil || errors.Is(err, fs.ErrExist) {
			err = writeFileAtomic(file, data)
		}
		if err != nil && !warned {
			warned = true
			m.log.Warn("cannot keep the host version of a file of a sandbox in review mode; its changes have no merge", "sandbox", sb.Name, "err", err)
		}
		return err == nil
	}
}

// readBase reads the host file with the hex SHA-256 sum that baseSaver kept
// for the sandbox id.
func (m *manager) readBase(id, sum string) ([]byte, error) {
	if b, err := hex.DecodeString(sum); err != nil || len(b) != 32 {
		return nil, errors.New("the name of a saved host file is not valid")
	}
	return os.ReadFile(filepath.Join(m.paths.SandboxDataDir(id), reviewBaseDir, sum))
}

// baseLoader returns the function that reads the host files that baseSaver
// kept for the sandbox sb.
func (m *manager) baseLoader(sb *Sandbox) review.LoadFunc {
	return func(sum string) ([]byte, bool) {
		data, err := m.readBase(sb.ID, sum)
		if err != nil {
			m.log.Info("cannot read the host version of a file of a sandbox in review mode for a merge", "sandbox", sb.Name, "err", err)
		}
		return data, err == nil
	}
}

// dropBase removes the saved host files that old uses and st does not.
func (m *manager) dropBase(id string, old, st *review.State) {
	if old == nil || old.Rev() == st.Rev() {
		return
	}
	uses := st.Contents()
	for sum := range old.Contents() {
		if !uses[sum] {
			_ = os.Remove(filepath.Join(m.paths.SandboxDataDir(id), reviewBaseDir, sum))
		}
	}
}

// The review state of a checkpoint and of a fork.
//
// A checkpoint of a sandbox in review mode has the review state file and the
// folder reviewBaseDir, as the data folder of the sandbox has them. A restore
// and a fork need both: without the base records, a file that the user changed
// on the host after the checkpoint would be no conflict.

// copyReview copies the review state of e and the saved host files to the
// folder dst of a checkpoint or a fork, and returns the state. It first scans
// the upper layer of a running sandbox, so that the state has a record for each
// path. The caller holds the operation lock of e, and not the review lock.
func (m *manager) copyReview(ctx context.Context, e *entry, dst string) (*review.State, error) {
	m.mu.Lock()
	rt, id, name := e.rt, e.sb.ID, e.sb.Name
	m.mu.Unlock()
	if rt != nil {
		sctx, cancel := context.WithTimeout(ctx, reviewSyncWait)
		if _, err := rt.reviewScan(sctx, false); err != nil {
			// A path with no record can only give one more conflict.
			m.log.Debug("cannot scan the changes of a sandbox before a copy", "sandbox", name, "err", cleanText(err.Error(), maxErrText))
		}
		cancel()
	}
	if err := lockReview(ctx, e); err != nil {
		return nil, err
	}
	defer unlockReview(e)
	st := m.reviewState(e)
	if st == nil {
		st = &review.State{}
	}
	if err := writeReviewState(dst, st); err != nil {
		return nil, err
	}
	m.copyBase(m.paths.SandboxDataDir(id), dst, st)
	return copiedReview(st), nil
}

// checkCopiedReview notes in the review state of the checkpoint folder dir which
// of the host entries that the sandbox hides changed since then
// (review.State.CheckHidden). The caller made the copy of the workspace ws
// just before.
func (m *manager) checkCopiedReview(ctx context.Context, sb *Sandbox, dir, ws string) {
	if sb.Mode != ModeReview {
		return
	}
	err := func() error {
		st, err := readReviewState(dir)
		if err != nil {
			return err
		}
		root, err := os.OpenRoot(ws)
		if err != nil {
			return err
		}
		defer root.Close()
		if !st.CheckHidden(ctx, root) {
			return nil
		}
		return writeReviewState(dir, st)
	}()
	if err != nil {
		m.log.Warn("cannot check the review state of a checkpoint", "sandbox", sb.Name, "err", cleanText(err.Error(), maxErrText))
	}
}

// copiedReview returns the review state st for another run of the disk: a
// restored checkpoint or a fork. The list of the last start belongs to the run
// of before, and nobody counted the changes on the copy.
func copiedReview(st *review.State) *review.State {
	st = st.Clone()
	st.Boot, st.Unchecked = time.Time{}, true
	return st
}

// readCopiedReview reads the review state of a checkpoint, of the restore
// folder or of a fork in the folder dir. A state that the manager cannot read
// gives an empty one: the records of the applied and the discarded changes are
// then lost.
func (m *manager) readCopiedReview(dir, name string) *review.State {
	st, err := readReviewState(dir)
	if err != nil {
		m.log.Warn("cannot read the review state of a checkpoint; the records of the applied and the discarded changes are lost",
			"sandbox", name, "dir", dir, "err", err)
		st = &review.State{}
	}
	return copiedReview(st)
}

// copyBase puts the saved host files that st uses from the folder reviewBaseDir
// of src into the one of dst. Nobody changes such a file, so a hard link is
// enough. A file that copyBase cannot copy only means that a change has no
// merge.
func (m *manager) copyBase(src, dst string, st *review.State) {
	src, dst = filepath.Join(src, reviewBaseDir), filepath.Join(dst, reviewBaseDir)
	uses := st.Contents()
	if len(uses) == 0 {
		return
	}
	if err := os.Mkdir(dst, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		m.log.Warn("cannot make the folder of the host versions of a sandbox in review mode", "dir", dst, "err", err)
		return
	}
	failed := 0
	for sum := range uses {
		from, to := filepath.Join(src, sum), filepath.Join(dst, sum)
		if err := os.Link(from, to); err == nil || errors.Is(err, fs.ErrExist) {
			continue
		}
		data, err := os.ReadFile(from)
		if err == nil {
			err = writeFileAtomic(to, data)
		}
		if err != nil {
			failed++
		}
	}
	if failed > 0 {
		m.log.Info("cannot copy some host versions of a sandbox in review mode; their changes have no merge", "dir", dst, "files", failed)
	}
}

// sweepBase removes the saved host files that the review state of e does not
// use. A daemon that stopped before it wrote the state leaves such files.
func (m *manager) sweepBase(ctx context.Context, e *entry) {
	if lockReview(ctx, e) != nil {
		return
	}
	defer unlockReview(e)
	m.mu.Lock()
	st, id := e.review, e.sb.ID
	m.mu.Unlock()
	dir := filepath.Join(m.paths.SandboxDataDir(id), reviewBaseDir)
	files, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	uses := st.Contents()
	for _, f := range files {
		if !uses[f.Name()] {
			_ = os.Remove(filepath.Join(dir, f.Name()))
		}
	}
}

// scan is a list with no SHA-256, when the guest agent knows
// guestproto.FeatureReviewScan.
func (g *guestReview) scan(ctx context.Context) (entries []guestproto.ReviewEntry, truncated, hashed bool, err error) {
	features, err := g.rt.guestFeatures(ctx)
	if err != nil {
		return nil, false, false, err
	}
	fast := slices.Contains(features, guestproto.FeatureReviewScan)
	entries, truncated, err = g.read(ctx, guestproto.Request{Op: guestproto.OpReviewList, NoHash: fast})
	return entries, truncated, !fast, err
}

// boot is the list of stage 0 of the guest.
func (g *guestReview) boot(ctx context.Context) ([]guestproto.ReviewEntry, bool, error) {
	features, err := g.rt.guestFeatures(ctx)
	if err != nil {
		return nil, false, err
	}
	if !slices.Contains(features, guestproto.FeatureReviewScan) {
		return nil, false, errNoBootList
	}
	st, resp, err := g.rt.stream(ctx, guestproto.Request{Op: guestproto.OpReviewBoot})
	if err != nil {
		if !resp.OK && resp.Error != "" {
			return nil, false, errNoBootList
		}
		return nil, false, guestError(g.name, err)
	}
	return readGuestList(ctx, st)
}

// scan is a list with no SHA-256, when the driver can make one.
func (s *readerReview) scan(ctx context.Context) (entries []guestproto.ReviewEntry, truncated, hashed bool, err error) {
	if lr, ok := s.r.(backend.LiveReviewReader); ok {
		entries, truncated, err = s.read(ctx, lr.ReviewScan)
		return entries, truncated, false, err
	}
	entries, truncated, err = s.list(ctx)
	return entries, truncated, true, err
}

// boot is the list that the helper made at the last start.
func (s *readerReview) boot(ctx context.Context) ([]guestproto.ReviewEntry, bool, error) {
	lr, ok := s.r.(backend.LiveReviewReader)
	if !ok {
		return nil, false, errNoBootList
	}
	entries, truncated, err := s.read(ctx, lr.ReviewBoot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, errNoBootList
	}
	return entries, truncated, err
}
