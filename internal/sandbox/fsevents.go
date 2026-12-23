package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/itbm/sandpit/internal/config"
	"github.com/itbm/sandpit/internal/fsevents"
	"github.com/itbm/sandpit/internal/guestproto"
)

// Replay of host file events.
//
// gVisor and virtio-fs give a guest program no inotify event when a host
// program changes a file in a mount. For a sandbox in direct mode, the
// fsLoop of the runtime watches the host folders with the fsevents.Source
// of the daemon (Options.FileEvents). It sends the events in batches on
// one guestproto.OpFSEvents stream. The guest agent replays each event
// with an operation that gives an inotify event in the guest and does not
// change the data.
//
// The roots of the replay are the folder mounts that the guest can write,
// in the order of Sandbox.Mounts. A read-only mount is not a root, because
// the guest cannot replay an event in it. The source of each mount is the
// host root, and its destination is the guest root
// (guestproto.Request.Roots). The shadow folders and the guest paths of
// the other mounts under a root are not watched, because the guest does
// not see the host files there.
//
// In review mode on a microVM backend, the only root is the workspace. Its
// guest root is guestproto.ReviewLowerDir, the lower layer of the review
// overlay. The guest agent makes no inotify events there. It makes the
// guest kernel forget the old names, because the overlay else fails with
// ESTALE for a file that a host program replaced (guest/agent/fsreplay.go).
// On the gVisor backend, the host kernel has the overlay, and there is no
// replay.
//
// The replay runs only when all of these are true:
//   - the sandbox is in direct mode, or in review mode on a microVM backend;
//   - the daemon has a Source;
//   - file_events.enabled was on at the start of the sandbox;
//   - the guest agent lists guestproto.FeatureFSEvents.
//
// A guest agent that does not list the feature, or does not know the
// call, gets no replay until the next start of the sandbox.
//
// A sandbox keeps the file_events settings of its start in
// Sandbox.FileEvents. A reconnect of the sessions and a restart of the
// daemon use these values. The next start reads the settings again.
//
// For each batch, the loop calls Watch.Replayed before it writes the
// batch, so that the Watch drops the host echo of the replay. Then it
// writes the batch with guestproto.WriteFSBatch, and reads exactly one
// FSAck with guestproto.ReadFSAck. The ack is untrusted guest data.
//
// When the stream fails, the loop opens a new stream with a backoff. The
// backoff starts again at its minimum after a stream that the guest
// confirmed a batch on, and after the end of the guest connection, so
// that the replay starts again soon after the guest connects again. The
// loop keeps the Watch, so the host events of that time wait in the Watch,
// and it sends the batch that the guest did not confirm again. A new
// runtime makes a new Watch.
//
// The Watch has a cap: file_events.max_watches folders, and at most a
// quarter of fs.inotify.max_user_watches (the Source applies that part).
// When the Watch gets to its cap, the sandbox gets the limited feature
// LimitedFileEvents. Each runtime sets or clears it again.

// LimitedFileEvents is the limited feature of a sandbox whose file event
// watch got to its cap. Some folders then have no watch, and their host
// changes give no file events in the guest.
const LimitedFileEvents = "file-events"

const (
	// fsBackoffMin and fsBackoffMax limit the wait before a new
	// OpFSEvents stream after a failed one.
	fsBackoffMin = 200 * time.Millisecond
	fsBackoffMax = 30 * time.Second
	// fsAckTimeout limits the time to write one batch and read its ack.
	fsAckTimeout = 30 * time.Second
	// fsWarnFailures is the number of failed streams in a series before
	// the loop logs a warning.
	fsWarnFailures = 5
)

// FileEventsStart are the file_events settings of one start of a sandbox.
// A running sandbox keeps them, also after a reconnect of its sessions or a
// restart of the daemon. The next start reads the settings again.
type FileEventsStart struct {
	// StartedAt is the Sandbox.StartedAt of the start.
	StartedAt time.Time `json:"started_at"`
	// Enabled is file_events.enabled at the start.
	Enabled bool `json:"enabled"`
	// MaxWatches is file_events.max_watches at the start.
	MaxWatches int `json:"max_watches,omitempty"`
}

// Errors of the file event loop.
var (
	// errFSOldGuest tells that the guest agent cannot replay file events.
	errFSOldGuest = errors.New("the guest agent does not replay file events")
	// errFSWatch wraps the error of a Watch that stopped.
	errFSWatch = errors.New("the file event watch stopped")
	// errFSGuestGone tells that the guest connection of a stream ended.
	errFSGuestGone = errors.New("the guest connection ended")
)

// fsGuestError is an error answer of the guest agent to an OpFSEvents
// call. msg is cleaned.
type fsGuestError struct{ msg string }

func (e *fsGuestError) Error() string { return "the guest agent refuses the file event call: " + e.msg }

// fsPlan is the file event replay of one runtime.
type fsPlan struct {
	// roots are the host folders of the Watch, and guest their guest
	// paths, in the same order.
	roots []fsevents.Root
	guest []string
	// maxWatches is the watch cap of the start.
	maxWatches int
}

// fileEventRoots returns the roots of the replay of sb: each mount that the
// guest can write and whose source is a folder, in the order of sb.Mounts,
// and at most guestproto.MaxFSRoots. The host roots are for the Source, and
// guest has the guest path of each root for guestproto.Request.Roots. Each
// root excludes the shadow folders and the guest paths of the other mounts
// under it, relative to the root. The review mount of a microVM is a root
// too, with the lower layer as its guest path.
func fileEventRoots(sb *Sandbox) ([]fsevents.Root, []string) {
	var roots []fsevents.Root
	var guest []string
	for i, mt := range sb.Mounts {
		lower := mt.Review && reviewInGuest(sb)
		if (mt.ReadOnly && !lower) || len(mt.Destination) > guestproto.MaxFSPath || !hostFolder(mt.Source) {
			continue
		}
		if len(roots) == guestproto.MaxFSRoots {
			break
		}
		r := fsevents.Root{Path: mt.Source}
		exclude := func(p string) {
			if p == mt.Destination || !within(p, mt.Destination) {
				return
			}
			rel, err := filepath.Rel(mt.Destination, p)
			if err != nil {
				return
			}
			if rel = filepath.ToSlash(rel); !slices.Contains(r.Exclude, rel) {
				r.Exclude = append(r.Exclude, rel)
			}
		}
		for _, s := range sb.Shadows {
			exclude(s)
		}
		for j, o := range sb.Mounts {
			if j != i {
				exclude(o.Destination)
			}
		}
		roots = append(roots, r)
		if lower {
			guest = append(guest, guestproto.ReviewLowerDir)
		} else {
			guest = append(guest, mt.Destination)
		}
	}
	return roots, guest
}

// reviewInGuest tells if sb is in review mode and the guest kernel has the
// review overlay. This is so on the microVM backends.
func reviewInGuest(sb *Sandbox) bool {
	if sb.Mode != ModeReview {
		return false
	}
	switch sb.Backend {
	case backendLibkrun, backendVZ, backendOpenVMM:
		return true
	}
	return false
}

// hostFolder tells if p is a folder on the host, and if no part of p is a
// symbolic link. The guest can write in a folder above the source of a
// nested mount, and put a link there while the sandbox runs. The Source
// would then watch a host folder that the guest does not see.
// checkSources refuses a start for the same reason.
func hostFolder(p string) bool {
	fi, err := os.Lstat(p)
	if err != nil || !fi.IsDir() {
		return false
	}
	real, err := filepath.EvalSymlinks(p)
	return err == nil && real == p
}

// validFSEvents returns the events that guestproto.WriteFSBatch accepts
// and whose root is one of nroots. The Source gives only such events; the
// check makes sure that one bad event cannot stop the replay.
func validFSEvents(events []guestproto.FSEvent, nroots int) []guestproto.FSEvent {
	return slices.DeleteFunc(events, func(ev guestproto.FSEvent) bool {
		switch ev.Kind {
		case guestproto.FSCreate, guestproto.FSWrite, guestproto.FSRemove, guestproto.FSRename, guestproto.FSAttrib, guestproto.FSOverflow:
		default:
			return true
		}
		return int(ev.Root) >= nroots || len(ev.Path) > guestproto.MaxFSPath || !utf8.ValidString(ev.Path)
	})
}

// fileEventsStart returns the file_events settings of the current start of
// sb. When sb has no values for this start, it reads the settings and keeps
// them in the state of the sandbox.
func (rt *runtime) fileEventsStart(sb *Sandbox) FileEventsStart {
	if !sb.StartedAt.IsZero() && sb.FileEvents.StartedAt.Equal(sb.StartedAt) {
		fe := sb.FileEvents
		if fe.MaxWatches < 1 || fe.MaxWatches > config.MaxWatchesLimit {
			fe.MaxWatches = config.DefaultMaxWatches
		}
		return fe
	}
	s := rt.m.settings()
	fe := FileEventsStart{StartedAt: sb.StartedAt, Enabled: s.FileEventsEnabled(), MaxWatches: s.FileEventsMaxWatches()}
	if !sb.StartedAt.IsZero() {
		rt.m.update(rt.e, func(x *Sandbox) {
			if rt.e.rt == rt && x.StartedAt.Equal(fe.StartedAt) {
				x.FileEvents = fe
			}
		})
	}
	return fe
}

// newFSPlan returns the file event replay of the runtime, or nil when the
// sandbox has no replay. A sandbox that can have a replay keeps the settings of
// its start also when the daemon has no Source, so that a later daemon
// with a Source uses the values of the start.
func (rt *runtime) newFSPlan() *fsPlan {
	m := rt.m
	m.mu.Lock()
	current := rt.e.rt == rt && !rt.e.gone
	sb := cloneSandbox(rt.e.sb)
	m.mu.Unlock()
	if !current || (sb.Mode != ModeDirect && !reviewInGuest(sb)) {
		return nil
	}
	fe := rt.fileEventsStart(sb)
	if !fe.Enabled || m.fsrc == nil {
		return nil
	}
	roots, guest := fileEventRoots(sb)
	if len(roots) == 0 {
		return nil
	}
	return &fsPlan{roots: roots, guest: guest, maxWatches: fe.MaxWatches}
}

// setFSLimited puts LimitedFileEvents in the limited features of the
// sandbox when limited returns true, and removes it when limited returns
// false. It does nothing when the runtime is not the current runtime of
// the sandbox. The manager calls limited under its lock, so that the last
// call sees the last state of the Watch.
func (rt *runtime) setFSLimited(limited func() bool) {
	m := rt.m
	m.mu.Lock()
	current := rt.e.rt == rt && !rt.e.gone
	same := slices.Equal(rt.e.sb.Limited, fileEventsLimited(rt.e.sb.Limited, limited()))
	m.mu.Unlock()
	if !current || same {
		return
	}
	m.update(rt.e, func(s *Sandbox) {
		if rt.e.rt == rt {
			s.Limited = fileEventsLimited(s.Limited, limited())
		}
	})
}

// fsLoop replays the host file events of the sandbox in the guest while
// the sessions run. It ends when the sessions stop, when the sandbox has no
// replay, when the guest agent cannot replay file events, or when the
// Watch stops.
func (rt *runtime) fsLoop() {
	m := rt.m
	// The limited feature of an earlier runtime goes. The Watch of this
	// runtime sets it again.
	rt.setFSLimited(func() bool { return false })
	plan := rt.newFSPlan()
	if plan == nil {
		return
	}
	var w *fsevents.Watch
	defer func() {
		if w != nil {
			_ = w.Close()
		}
	}()
	var pending []guestproto.FSEvent
	backoff, failures := fsBackoffMin, 0
	for {
		served, err := rt.fsSession(plan, &w, &pending)
		if rt.ctx.Err() != nil {
			return
		}
		switch {
		case errors.Is(err, errFSOldGuest):
			m.log.Warn("the guest agent does not replay file events; restart the sandbox to use file events", "sandbox", rt.name)
			return
		case errors.Is(err, fsevents.ErrClosed):
			// The Source closed: the daemon stops.
			return
		case errors.Is(err, errFSWatch):
			m.log.Warn("cannot watch the host folders of the sandbox; file events are off until the next start",
				"sandbox", rt.name, "err", cleanText(err.Error(), maxErrText))
			return
		}
		// A stream that the guest connection ended is a reconnect: the
		// next stream opens soon, also when the stream had no batch.
		if served || errors.Is(err, errFSGuestGone) {
			backoff, failures = fsBackoffMin, 0
		}
		// The guest agent can answer before it listens for all calls, so a
		// short series of failures is normal at a start.
		failures++
		var gerr *fsGuestError
		if errors.As(err, &gerr) && failures == fsWarnFailures {
			m.log.Warn("the guest agent refuses file events", "sandbox", rt.name, "err", gerr.msg)
		} else {
			m.log.Debug("file event stream ended", "sandbox", rt.name, "err", cleanText(fmt.Sprint(err), maxErrText))
		}
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, fsBackoffMax)
	}
}

// fsSession checks the guest features, makes the Watch *w when there is
// none, and serves one OpFSEvents stream. served tells if the guest
// confirmed a batch on the stream.
func (rt *runtime) fsSession(plan *fsPlan, w **fsevents.Watch, pending *[]guestproto.FSEvent) (served bool, err error) {
	features, err := rt.guestFeatures(rt.ctx)
	if err != nil {
		return false, err
	}
	if !slices.Contains(features, guestproto.FeatureFSEvents) {
		return false, errFSOldGuest
	}
	if *w == nil {
		nw, err := rt.m.fsrc.Watch(fsevents.Options{
			Roots:      plan.roots,
			MaxWatches: plan.maxWatches,
			OnLimit:    func() { rt.fsAtCap(plan) },
		})
		if err != nil {
			if errors.Is(err, fsevents.ErrClosed) {
				return false, err
			}
			return false, fmt.Errorf("%w: %w", errFSWatch, err)
		}
		*w = nw
		rt.setFSLimited(nw.Limited)
		rt.m.log.Debug("file event watch started", "sandbox", rt.name, "roots", len(plan.roots), "watches", nw.Watches())
	}
	return rt.replayStream(*w, plan, pending)
}

// fsAtCap is the OnLimit function of the Watch.
func (rt *runtime) fsAtCap(plan *fsPlan) {
	rt.m.log.Warn("the file event watch of the sandbox is at its cap; some host changes give no file events in the guest",
		"sandbox", rt.name, "max_watches", plan.maxWatches)
	rt.setFSLimited(func() bool { return true })
}

// replayStream opens one OpFSEvents stream and sends the batches of w until
// the stream fails, the guest connection ends or the sessions stop. pending
// holds the events that the guest did not confirm: the stream sends them
// first. served tells if the guest confirmed a batch.
func (rt *runtime) replayStream(w *fsevents.Watch, plan *fsPlan, pending *[]guestproto.FSEvent) (served bool, err error) {
	c, err := rt.client(rt.ctx)
	if err != nil {
		return false, err
	}
	st, resp, err := rt.stream(rt.ctx, guestproto.Request{Op: guestproto.OpFSEvents, Roots: slices.Clone(plan.guest)})
	if err != nil {
		if oldGuestText(err.Error()) {
			return false, errFSOldGuest
		}
		if resp.Error != "" {
			return false, &fsGuestError{msg: cleanText(resp.Error, maxErrText)}
		}
		return false, err
	}
	defer st.Close()
	// The stream ends with the guest connection. The wait for host events
	// then ends too, so that the loop connects again at once and not only
	// at the next event.
	ctx, cancel := context.WithCancel(rt.ctx)
	defer cancel()
	go func() {
		select {
		case <-c.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	stop := context.AfterFunc(ctx, func() { _ = st.Close() })
	defer stop()
	var events, skipped int
	defer func() {
		if served {
			rt.m.log.Debug("file events replayed", "sandbox", rt.name, "events", events, "skipped", skipped)
		}
	}()
	// streamErr returns errFSGuestGone for an error that comes from the
	// end of the guest connection, because the stream closes then.
	streamErr := func(err error) error {
		if ctx.Err() != nil && rt.ctx.Err() == nil {
			return errFSGuestGone
		}
		return err
	}
	for {
		if len(*pending) == 0 {
			batch, err := w.Next(ctx)
			if err != nil {
				switch {
				case rt.ctx.Err() != nil || errors.Is(err, fsevents.ErrClosed):
					return served, err
				case ctx.Err() != nil:
					return served, errFSGuestGone
				}
				return served, fmt.Errorf("%w: %w", errFSWatch, err)
			}
			if *pending = validFSEvents(batch, len(plan.roots)); len(*pending) == 0 {
				continue
			}
		}
		// Replayed comes before the write: the guest can replay the batch
		// before the ack comes back, and the host then sees the echo.
		w.Replayed(*pending)
		if err := st.SetDeadline(time.Now().Add(fsAckTimeout)); err != nil {
			return served, streamErr(err)
		}
		n, err := guestproto.WriteFSBatch(st, *pending)
		if err != nil {
			return served, streamErr(err)
		}
		ack, err := guestproto.ReadFSAck(st, n)
		if err != nil {
			return served, streamErr(err)
		}
		*pending = (*pending)[n:]
		served = true
		events += n
		skipped += ack.Skipped
	}
}
