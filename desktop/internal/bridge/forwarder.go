package bridge

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/security"
	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Names of the Wails events that the forwarder sends.
const (
	// EventEvents carries the events of the daemon (EventBatch).
	EventEvents = "sandpit:events"
	// EventDaemon carries the connection state of the daemon
	// (services.DaemonState). The forwarder sends it when the state
	// changes.
	EventDaemon = "sandpit:daemon"
)

// Limits and times of the forwarder.
const (
	// MaxBatchEvents is the most events in one EventBatch.
	MaxBatchEvents = 500
	// MaxEventData is the largest data of one event in bytes, as JSON. The
	// forwarder does not send a larger event to the page.
	MaxEventData = 64 << 10
	// MaxBatchBytes is the largest total data of one EventBatch in bytes.
	MaxBatchBytes = 4 << 20
	// DefaultInterval is the time between two batches.
	DefaultInterval = 250 * time.Millisecond
	// DefaultMinBackoff is the first wait before the forwarder connects
	// again.
	DefaultMinBackoff = time.Second
	// DefaultMaxBackoff is the longest wait before the forwarder connects
	// again.
	DefaultMaxBackoff = 30 * time.Second
	// versionWait is how long the forwarder waits for the version of the
	// daemon after it connects.
	versionWait = 2 * time.Second
)

// EventBatch is the data of the EventEvents event: the events of the
// daemon in one interval, in the order of the daemon.
type EventBatch struct {
	// Events are at most MaxBatchEvents events.
	Events []api.Event `json:"events"`
	// Dropped is the number of events of the interval that the batch does
	// not hold: events over MaxBatchEvents or MaxBatchBytes, and events
	// with more than MaxEventData bytes of data. When Dropped is not
	// zero, the page must load its lists again with the API.
	Dropped int `json:"dropped,omitempty"`
}

// Forwarder reads the event stream of the daemon (GET /v1/events) and
// sends it to the page as Wails events:
//
//   - EventEvents with an EventBatch at most once per interval (250 ms);
//   - EventDaemon with a services.DaemonState when the connection state
//     changes.
//
// When the connection breaks, the forwarder connects again after a wait
// of 1 second, then 2, 4 and up to 30 seconds. It sends Last-Event-ID, so
// that no event is lost. Go parts of the app (for example the tray) get
// each event with Subscribe, also the events that a batch drops.
//
// It is safe for concurrent use.
type Forwarder struct {
	client *client.Client
	emit   services.Emitter
	log    *slog.Logger

	// Interval is the time between two batches. Zero: DefaultInterval.
	Interval time.Duration
	// MinBackoff and MaxBackoff are the first and the longest wait before
	// the forwarder connects again. Zero: DefaultMinBackoff and
	// DefaultMaxBackoff. Change these fields only before Run.
	MinBackoff time.Duration
	MaxBackoff time.Duration
	// ShowsNotifications tells if the app can show the notification events
	// on the desktop. While it is true, the daemon shows no notifications
	// itself. Run calls it for each connection. Nil: false. Change this
	// field only before Run.
	ShowsNotifications func() bool

	mu       sync.Mutex
	subs     map[int]func(api.Event)
	stateFns map[int]func(services.DaemonState)
	nextSub  int
	state    services.DaemonState
	lastID   string
	pending  []api.Event
	bytes    int
	dropped  int
	// stream is the open event stream, or nil. again tells that Refresh
	// wants a new one.
	stream *client.EventStream
	again  bool
}

// NewForwarder returns a forwarder that sends events with emit. log can be
// nil.
func NewForwarder(c *client.Client, emit services.Emitter, log *slog.Logger) *Forwarder {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Forwarder{
		client:   c,
		emit:     emit,
		log:      log,
		subs:     map[int]func(api.Event){},
		stateFns: map[int]func(services.DaemonState){},
		state:    services.DaemonState{Socket: c.Socket()},
	}
}

// Subscribe calls fn with each event of the daemon, in order, on the
// goroutine of the forwarder. fn must not block and must not change the
// event. fn must not wait for the main thread of the app (for example with
// a synchronous call to the main thread): use an asynchronous call. The
// returned function ends the subscription.
func (f *Forwarder) Subscribe(fn func(api.Event)) (cancel func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.nextSub
	f.nextSub++
	f.subs[id] = fn
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.subs, id)
	}
}

// OnState calls fn with each new connection state, on the goroutine of the
// forwarder. fn must not block, and must not wait for the main thread of
// the app. The returned function ends the subscription.
func (f *Forwarder) OnState(fn func(services.DaemonState)) (cancel func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.nextSub
	f.nextSub++
	f.stateFns[id] = fn
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.stateFns, id)
	}
}

// State returns the connection state of the daemon.
func (f *Forwarder) State() services.DaemonState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}

// LastEventID returns the sequence number of the last event, or "".
func (f *Forwarder) LastEventID() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastID
}

func (f *Forwarder) interval() time.Duration {
	if f.Interval > 0 {
		return f.Interval
	}
	return DefaultInterval
}

func (f *Forwarder) minBackoff() time.Duration {
	if f.MinBackoff > 0 {
		return f.MinBackoff
	}
	return DefaultMinBackoff
}

func (f *Forwarder) maxBackoff() time.Duration {
	if f.MaxBackoff > 0 {
		return f.MaxBackoff
	}
	return DefaultMaxBackoff
}

// nextBackoff doubles d, up to max.
func nextBackoff(d, max time.Duration) time.Duration {
	d *= 2
	if d > max || d <= 0 {
		return max
	}
	return d
}

// Run reads the event stream until ctx ends. It returns after the last
// batch.
func (f *Forwarder) Run(ctx context.Context) {
	flushDone := make(chan struct{})
	go func() {
		defer close(flushDone)
		f.flushLoop(ctx)
	}()
	defer func() { <-flushDone }()

	backoff := f.minBackoff()
	for ctx.Err() == nil {
		shows := f.ShowsNotifications != nil && f.ShowsNotifications()
		s, err := f.client.Events(ctx, client.EventFilter{LastEventID: f.LastEventID(), NoReconnect: true, ShowsNotifications: shows})
		if err == nil {
			backoff = f.minBackoff()
			f.setStream(s)
			f.setState(true, f.version(ctx), nil)
			err = f.read(s)
			s.Close()
		}
		if ctx.Err() != nil {
			return
		}
		if f.setStream(nil) {
			continue
		}
		f.setState(false, "", err)
		t := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		backoff = nextBackoff(backoff, f.maxBackoff())
	}
}

// setStream keeps the open event stream. With nil, it tells if Refresh
// closed the last one.
func (f *Forwarder) setStream(s *client.EventStream) (again bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stream = s
	if s == nil {
		again, f.again = f.again, false
	} else if f.again {
		// Refresh came while the stream opened.
		s.Close()
	}
	return again
}

// Refresh connects to the event stream again, for example after the result
// of ShowsNotifications changed. No event is lost, and the connection
// state does not change.
func (f *Forwarder) Refresh() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.again = true
	if f.stream != nil {
		f.stream.Close()
	}
}

// version returns the version of the daemon, or "".
func (f *Forwarder) version(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, versionWait)
	defer cancel()
	info, err := f.client.SystemInfo(ctx)
	if err != nil {
		return ""
	}
	return security.CleanText(info.Version, 128)
}

// read reads events until the stream ends.
func (f *Forwarder) read(s *client.EventStream) error {
	for {
		ev, err := s.Next()
		if err != nil {
			return err
		}
		f.mu.Lock()
		f.lastID = s.LastEventID()
		subs := make([]func(api.Event), 0, len(f.subs))
		for _, fn := range f.subs {
			subs = append(subs, fn)
		}
		f.mu.Unlock()
		for _, fn := range subs {
			fn(ev)
		}
		f.queue(ev)
	}
}

// queue keeps an event for the next batch, or counts it as dropped.
func (f *Forwarder) queue(ev api.Event) {
	size := 0
	if b, err := json.Marshal(ev.Data); err == nil {
		size = len(b)
	} else {
		size = MaxEventData + 1
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if size > MaxEventData || len(f.pending) >= MaxBatchEvents || f.bytes+size > MaxBatchBytes {
		f.dropped++
		return
	}
	f.pending = append(f.pending, ev)
	f.bytes += size
}

// flushLoop sends a batch each interval until ctx ends, and then sends
// the last batch.
func (f *Forwarder) flushLoop(ctx context.Context) {
	t := time.NewTicker(f.interval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			f.flush()
			return
		case <-t.C:
			f.flush()
		}
	}
}

// flush sends the events of the interval, if there are any.
func (f *Forwarder) flush() {
	f.mu.Lock()
	if len(f.pending) == 0 && f.dropped == 0 {
		f.mu.Unlock()
		return
	}
	b := EventBatch{Events: f.pending, Dropped: f.dropped}
	f.pending, f.bytes, f.dropped = nil, 0, 0
	f.mu.Unlock()
	if b.Events == nil {
		b.Events = []api.Event{}
	}
	if b.Dropped > 0 {
		f.log.Info("The app dropped events of the daemon for the page.", "dropped", b.Dropped)
	}
	f.emit.Emit(EventEvents, b)
}

// setState records the connection state, and sends it when it changed.
func (f *Forwarder) setState(connected bool, version string, err error) {
	st := services.DaemonState{Connected: connected, Version: version, Socket: f.client.Socket()}
	if !connected && err != nil {
		st.Error = services.AsError(err).Message
	}
	f.mu.Lock()
	if st == f.state {
		f.mu.Unlock()
		return
	}
	f.state = st
	fns := make([]func(services.DaemonState), 0, len(f.stateFns))
	for _, fn := range f.stateFns {
		fns = append(fns, fn)
	}
	f.mu.Unlock()
	if connected {
		f.log.Info("The app is connected to the daemon.", "version", version)
	} else {
		f.log.Info("The app cannot reach the daemon.", "error", st.Error)
	}
	f.emit.Emit(EventDaemon, st)
	for _, fn := range fns {
		fn(st)
	}
}
