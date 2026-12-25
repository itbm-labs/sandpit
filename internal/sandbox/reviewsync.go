package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/review"
)

// The host versions of applied files in a running sandbox.
//
// After an apply, the upper layer still has the applied entries, and they hide
// the host files until the next start. When the host changes such a file
// again, or when a merge wrote another version than the sandbox has, the
// agent works with an old version. So after each scan, the reviewLoop sends
// the host versions of these files to the guest agent
// (guestproto.OpReviewSync). The guest agent writes a file only when the
// sandbox did not change it after the apply, and when no process writes it.
// A compare also does this step before it uses its list (reviewRun.record), so
// that a diff directly after an apply shows the result.
//
// An older guest agent does not know the operation. The sandbox then sees the
// host versions after its next start.

const (
	// hostSyncFiles and hostSyncBytes limit one round. The next scan sends
	// the other files.
	hostSyncFiles = 256
	hostSyncBytes = 32 << 20
	// hostSyncTimeout limits one round. A round holds the review lock.
	hostSyncTimeout = 20 * time.Second
	// hostSyncBusy and hostSyncRetry are the wait before the daemon sends a
	// file again that a process had open for writing, or that the guest agent
	// could not write.
	hostSyncBusy  = 10 * time.Second
	hostSyncRetry = 5 * time.Minute
	// After a round of more than hostSyncSlow, the next round waits at least
	// hostSyncLoad times its duration, so that an apply gets the review lock.
	hostSyncSlow = time.Second
	hostSyncLoad = 4
)

// hostSync keeps the results of the host versions of a runtime. The review
// lock protects it, but not rounds.
type hostSync struct {
	// rounds is the number of rounds that changed files of the sandbox.
	rounds atomic.Uint64
	seen   map[string]hostSyncSeen
	// failed tells that the last round had an error.
	failed bool
	// next is the earliest time of the next round.
	next time.Time
}

// rest sets the time of the next round after a round that took d.
func (h *hostSync) rest(d time.Duration) {
	h.next = time.Time{}
	if d > hostSyncSlow {
		h.next = time.Now().Add(d * hostSyncLoad)
	}
}

// hostSyncSeen is the last result for a path.
type hostSyncSeen struct {
	key review.HostKey
	// retry is the time from which the daemon sends the same version again,
	// or zero for never.
	retry time.Time
}

// note keeps the result of the key k of the path p.
func (h *hostSync) note(p string, k review.HostKey, wait time.Duration) {
	if h.seen == nil {
		h.seen = map[string]hostSyncSeen{}
	}
	s := hostSyncSeen{key: k}
	if wait > 0 {
		s.retry = time.Now().Add(wait)
	}
	h.seen[p] = s
}

// known tells that the daemon does not send the version k of p now.
func (h *hostSync) known(p string, k review.HostKey) bool {
	s, ok := h.seen[p]
	return ok && s.key == k && (s.retry.IsZero() || time.Now().Before(s.retry))
}

// syncHostLogged is syncHost, but it only logs an error: a scan does not need
// the host versions. It logs only the first error of a sequence.
func (r *reviewRun) syncHostLogged(ctx context.Context, rt *runtime, entries []guestproto.ReviewEntry) (more bool) {
	from := time.Now()
	if from.Before(rt.hostSync.next) {
		return false
	}
	defer func() { rt.hostSync.rest(time.Since(from)) }()
	more, err := r.syncHost(ctx, rt, entries)
	if err != nil && ctx.Err() == nil && !rt.hostSync.failed {
		r.m.log.Info("cannot send the host versions of applied files to a sandbox in review mode; the sandbox sees them after its next start",
			"sandbox", r.sb.Name, "err", cleanText(err.Error(), maxErrText))
	}
	rt.hostSync.failed = err != nil
	return more
}

// syncHost sends the host versions of the applied files that are not the
// versions of the sandbox. entries is a complete list of the upper layer. The
// caller holds the review lock. more tells that the next scan has more files
// to send.
func (r *reviewRun) syncHost(ctx context.Context, rt *runtime, entries []guestproto.ReviewEntry) (more bool, err error) {
	old := r.m.reviewState(r.e)
	if old == nil || len(old.Applied) == 0 {
		rt.hostSync.seen = nil
		return false, nil
	}
	features, err := rt.guestFeatures(ctx)
	if err != nil || !slices.Contains(features, guestproto.FeatureReviewSync) {
		return false, err
	}
	for p := range rt.hostSync.seen {
		if _, ok := old.Applied[p]; !ok {
			delete(rt.hostSync.seen, p)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, hostSyncTimeout)
	defer cancel()
	list, more, err := old.HostVersions(ctx, entries, review.HostVersionsOptions{
		Root:     r.root,
		Seen:     rt.hostSync.known,
		Same:     func(p string, k review.HostKey) { rt.hostSync.note(p, k, 0) },
		MaxFiles: hostSyncFiles,
		MaxBytes: hostSyncBytes,
	})
	if err != nil || len(list) == 0 {
		return false, err
	}
	st := old.Clone()
	save := r.m.baseSaver(r.sb)
	done := 0
	err = rt.sendHost(ctx, list, func(v review.HostVersion, result string) {
		switch result {
		case guestproto.SyncDone:
			st.TakeHost(v, time.Now().UTC(), save)
			done++
		case guestproto.SyncBusy:
			rt.hostSync.note(v.Item.Path, v.Key, hostSyncBusy)
		case guestproto.SyncChanged:
			rt.hostSync.note(v.Item.Path, v.Key, 0)
		default:
			rt.hostSync.note(v.Item.Path, v.Key, hostSyncRetry)
		}
	})
	if done > 0 {
		rt.hostSync.rounds.Add(1)
		r.m.updateReview(r.e, old, st)
		r.m.log.Debug("a sandbox in review mode has the host versions of applied files", "sandbox", r.sb.Name, "files", done)
	}
	return more && err == nil, err
}

// sendHost sends the versions of list to the guest agent, and calls result with
// each answer.
func (rt *runtime) sendHost(ctx context.Context, list []review.HostVersion, result func(review.HostVersion, string)) error {
	st, _, err := rt.stream(ctx, guestproto.Request{Op: guestproto.OpReviewSync})
	if err != nil {
		return err
	}
	defer st.Close()
	stop := context.AfterFunc(ctx, func() { st.Close() })
	defer stop()
	for len(list) > 0 {
		n := syncBatch(list)
		err := sendBatch(st, list[:n], result)
		if err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			return fmt.Errorf("send the host version of an applied file: %w", err)
		}
		list = list[n:]
	}
	return nil
}

// syncBatch gives the number of the versions at the start of list that go in
// one batch.
func syncBatch(list []review.HostVersion) int {
	size := int64(0)
	for i, v := range list {
		size += v.Item.Size
		if i == guestproto.MaxReviewSyncBatch || i > 0 && size > guestproto.MaxReviewSyncBatchBytes {
			return i
		}
	}
	return len(list)
}

// hostChanged makes the reviewLoop of a running sandbox look at the host now.
func (m *manager) hostChanged(e *entry) {
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	if rt != nil {
		rt.hostEvent()
	}
}

// sendBatch sends one batch of host versions and reads the answers.
func sendBatch(st net.Conn, list []review.HostVersion, result func(review.HostVersion, string)) error {
	files := make([]guestproto.ReviewSyncFile, len(list))
	for i, v := range list {
		files[i] = guestproto.ReviewSyncFile{Item: v.Item, Data: v.Data}
	}
	if err := guestproto.WriteReviewSyncBatch(st, files); err != nil {
		return err
	}
	for _, v := range list {
		answer, err := guestproto.ReadReviewSynced(st)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
		result(v, answer.Result)
	}
	return nil
}
