package fsevents

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// maxEcho is the largest number of replayed paths that a Watch keeps for
// the echo check. When there are more, the oldest go first.
const maxEcho = 4 * MaxPending

// batchOverhead is the JSON size of an FSBatch with no events, plus a
// margin.
const batchOverhead = 64

// eventOverhead is the largest JSON size of an FSEvent with an empty path:
// {"root":65535,"path":"","kind":"overflow","dir":false} and a comma.
const eventOverhead = 56

// key is a path in a root.
type key struct {
	root uint16
	path string
}

type echoMark struct {
	k key
	t time.Time
}

// echoTimes are the times of one replayed path: sent is the time of Replayed,
// and seen the time from which EchoWindow counts.
type echoTimes struct{ sent, seen time.Time }

// Watch is the watch of one sandbox. It coalesces the events of its
// Source, and drops the echoes of the replay in the guest. The methods
// are safe for concurrent use.
type Watch struct {
	nroots int
	now    func() time.Time

	mu       sync.Mutex
	window   time.Duration        // from Window up to MaxWindow
	events   []guestproto.FSEvent // waiting events, in arrival order
	index    map[key]int          // position in events
	first    time.Time            // arrival of the oldest waiting event
	rest     bool                 // events are the rest of a batch
	overflow bool                 // events is one FSOverflow event
	echo     map[key]echoTimes
	echoQ    []echoMark
	closed   bool
	err      error

	wake     chan struct{} // a signal when events stops being empty, and when a full batch waits
	done     chan struct{} // closed by Close and fail
	doneOnce sync.Once

	limited atomic.Bool
	watches atomic.Int64
	onLimit func()
	release func() // removes the watches from the Source
	relOnce sync.Once
}

// newWatch returns a Watch for nroots roots. release is called one time,
// by Close.
func newWatch(nroots int, onLimit, release func()) *Watch {
	return &Watch{
		nroots:  nroots,
		window:  Window,
		now:     time.Now,
		index:   map[key]int{},
		echo:    map[key]echoTimes{},
		wake:    make(chan struct{}, 1),
		done:    make(chan struct{}),
		onLimit: onLimit,
		release: release,
	}
}

// Next waits for events and returns them as one batch. It waits Window
// after the first event, so that more events of the same path become one
// event. In a burst, it waits longer, at most MaxWindow, but not when burstFull
// events wait. A batch has at most MaxBatch events, and its JSON frame is
// smaller than guestproto.MaxFrame. When events wait that do not
// fit, the next call returns them at once.
//
// When more than MaxPending paths wait, the batch is one FSOverflow event
// with no path. The guest then replays a change of each root.
//
// Next returns ErrClosed after Close, the error of the Source when the
// Source stops, and the error of ctx when ctx ends.
func (w *Watch) Next(ctx context.Context) ([]guestproto.FSEvent, error) {
	for {
		w.mu.Lock()
		if w.closed {
			err := w.err
			w.mu.Unlock()
			if err == nil {
				err = ErrClosed
			}
			return nil, err
		}
		if len(w.events) > 0 {
			wait := w.first.Add(w.window).Sub(w.now())
			if wait <= 0 || w.window > Window && len(w.events) >= burstFull {
				b := w.takeLocked()
				w.mu.Unlock()
				return b, nil
			}
			w.mu.Unlock()
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			case <-w.done:
				t.Stop()
			case <-w.wake:
				t.Stop()
			case <-t.C:
			}
			continue
		}
		w.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-w.done:
		case <-w.wake:
		}
	}
}

// takeLocked removes the first batch from the waiting events and returns
// it. w.mu must be held, and events must not be empty.
func (w *Watch) takeLocked() []guestproto.FSEvent {
	w.nextWindowLocked()
	if w.overflow {
		b := w.events
		w.events, w.overflow, w.rest = nil, false, false
		clear(w.index)
		return b
	}
	n, size := 0, batchOverhead
	for n < len(w.events) && n < MaxBatch {
		s := eventOverhead + jsonStringLen(w.events[n].Path)
		if n > 0 && size+s > guestproto.MaxFrame {
			break
		}
		size += s
		n++
	}
	b := make([]guestproto.FSEvent, n)
	copy(b, w.events[:n])
	rest := w.events[n:]
	w.events = append(w.events[:0:0], rest...)
	clear(w.index)
	for i, ev := range w.events {
		w.index[key{ev.Root, ev.Path}] = i
	}
	if w.rest = len(w.events) > 0; w.rest {
		// The next call returns the rest at once.
		w.first = w.now().Add(-MaxWindow)
	}
	return b
}

// nextWindowLocked sets the window after a batch with the waiting events. The
// next batches with the rest of these events do not change it.
func (w *Watch) nextWindowLocked() {
	switch {
	case w.rest:
	case w.overflow || len(w.events) >= burstEvents:
		w.window = min(2*w.window, MaxWindow)
	default:
		w.window = Window
	}
}

// add adds an event from the Source. attrib tells that the event comes
// from a host attrib change, which can be an echo of the replay.
func (w *Watch) add(ev guestproto.FSEvent, attrib bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.overflow {
		return
	}
	k := key{ev.Root, ev.Path}
	now := w.now()
	if attrib && w.isEchoLocked(k, now) {
		return
	}
	if i, ok := w.index[k]; ok {
		old := &w.events[i]
		old.Kind = mergeKind(old.Kind, ev.Kind)
		old.Dir = ev.Dir
		return
	}
	if len(w.events) >= MaxPending {
		w.setOverflowLocked(now)
		return
	}
	if len(w.events) == 0 {
		w.first = now
		w.signal()
	}
	w.index[k] = len(w.events)
	w.events = append(w.events, ev)
	if len(w.events) == burstFull {
		w.signal()
	}
}

// addOverflow replaces the waiting events with one FSOverflow event, for
// example when the host lost events.
func (w *Watch) addOverflow() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.overflow {
		return
	}
	w.setOverflowLocked(w.now())
}

func (w *Watch) setOverflowLocked(now time.Time) {
	if len(w.events) == 0 {
		w.first = now
		w.signal()
	}
	w.events = append(w.events[:0], guestproto.FSEvent{Kind: guestproto.FSOverflow})
	clear(w.index)
	w.overflow = true
}

func (w *Watch) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// mergeKind returns the kind of two events of one path in a window. The
// last remove wins, because the path is then gone. Otherwise the order is
// create, rename, write, attrib.
func mergeKind(old, kind string) string {
	switch {
	case kind == guestproto.FSRemove:
		return kind
	case old == guestproto.FSRemove:
		return kind
	case kindRank(kind) > kindRank(old):
		return kind
	}
	return old
}

func kindRank(kind string) int {
	switch kind {
	case guestproto.FSCreate:
		return 4
	case guestproto.FSRename:
		return 3
	case guestproto.FSWrite:
		return 2
	}
	return 1
}

// Replayed records that the guest replays the events. The replay changes
// the mode of a path to the same mode, and the host then sees an attrib
// event. For EchoWindow, the Watch drops a host attrib event on the path
// or on its folder. For an FSOverflow event it drops the attrib event of
// each root. Call Replayed before you send the batch to the guest, and Acked
// after the guest replayed it.
func (w *Watch) Replayed(events []guestproto.FSEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	w.pruneEchoLocked(now)
	w.eachEcho(events, func(k key) { w.markLocked(k, echoTimes{now, now}) })
}

// Acked starts EchoWindow again for the events of the last Replayed: a busy
// guest can need a long time for a batch. It does not change the time with
// which the macOS and Windows Sources compare the modification time of a path,
// because the host can write the path during the replay.
func (w *Watch) Acked(events []guestproto.FSEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	w.eachEcho(events, func(k key) {
		if t, ok := w.echo[k]; ok && t.seen.Before(now) {
			w.markLocked(k, echoTimes{t.sent, now})
		}
	})
}

// eachEcho calls f for each path that the replay of the events changes.
func (w *Watch) eachEcho(events []guestproto.FSEvent, f func(key)) {
	for _, ev := range events {
		if ev.Kind == guestproto.FSOverflow {
			for r := 0; r < w.nroots; r++ {
				f(key{uint16(r), "."})
			}
			continue
		}
		f(key{ev.Root, ev.Path})
		if ev.Path != "." && ev.Path != "" {
			parent, _ := splitRel(ev.Path)
			f(key{ev.Root, eventPath(parent)})
		}
	}
}

func (w *Watch) markLocked(k key, t echoTimes) {
	if len(w.echoQ) >= maxEcho {
		w.dropEchoLocked()
	}
	w.echo[k] = t
	w.echoQ = append(w.echoQ, echoMark{k, t.seen})
}

func (w *Watch) dropEchoLocked() {
	m := w.echoQ[0]
	w.echoQ = w.echoQ[1:]
	if t, ok := w.echo[m.k]; ok && !t.seen.After(m.t) {
		delete(w.echo, m.k)
	}
}

func (w *Watch) pruneEchoLocked(now time.Time) {
	for len(w.echoQ) > 0 && now.Sub(w.echoQ[0].t) > EchoWindow {
		w.dropEchoLocked()
	}
	if len(w.echoQ) == 0 {
		w.echoQ = nil
	}
}

func (w *Watch) isEchoLocked(k key, now time.Time) bool {
	t, ok := w.echo[k]
	return ok && now.Sub(t.seen) <= EchoWindow
}

// Limited tells if the Watch got to its watch cap. Some folders then have
// no watch, and the guest does not see their changes. The daemon then
// adds "file-events" to the limited features of the sandbox. Limited
// stays true until Close.
func (w *Watch) Limited() bool { return w.limited.Load() }

// setLimited records that the Watch got to its cap.
func (w *Watch) setLimited() {
	if w.limited.CompareAndSwap(false, true) && w.onLimit != nil {
		go w.onLimit()
	}
}

// Watches returns the number of folders that the Watch watches now.
func (w *Watch) Watches() int { return int(w.watches.Load()) }

// Close stops the Watch and removes its watches. Next then returns
// ErrClosed. Close of a closed Watch does nothing.
func (w *Watch) Close() error {
	w.relOnce.Do(func() {
		if w.release != nil {
			w.release()
		}
	})
	w.fail(nil)
	return nil
}

// fail stops the Watch with err. The Source calls it when it stops.
func (w *Watch) fail(err error) {
	w.mu.Lock()
	if !w.closed {
		w.closed, w.err = true, err
		w.events, w.overflow = nil, false
		clear(w.index)
	}
	w.mu.Unlock()
	w.doneOnce.Do(func() { close(w.done) })
}

// jsonStringLen returns the largest length of s as a JSON string of
// encoding/json, without the quotes. s must be valid UTF-8.
func jsonStringLen(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '"' || c == '\\' || c == '\n' || c == '\r' || c == '\t' || c == '\b' || c == '\f':
			n += 2
		case c < 0x20 || c == '<' || c == '>' || c == '&':
			n += 6
		case c == 0xe2 && i+2 < len(s) && s[i+1] == 0x80 && (s[i+2] == 0xa8 || s[i+2] == 0xa9):
			// U+2028 and U+2029 become   and  .
			n += 6
			i += 2
		default:
			n++
		}
	}
	return n
}
