package bridge

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// emitter records the events of the forwarder.
type emitter struct {
	mu      sync.Mutex
	batches []EventBatch
	states  []services.DaemonState
	other   []string
}

func (e *emitter) Emit(name string, data any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch v := data.(type) {
	case EventBatch:
		if name != EventEvents {
			e.other = append(e.other, name)
		}
		e.batches = append(e.batches, v)
	case services.DaemonState:
		if name != EventDaemon {
			e.other = append(e.other, name)
		}
		e.states = append(e.states, v)
	default:
		e.other = append(e.other, name)
	}
}

// events returns the sequence numbers of all events in the batches, and
// the sum of the dropped counts.
func (e *emitter) events() ([]int64, int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var seqs []int64
	dropped := 0
	for _, b := range e.batches {
		for _, ev := range b.Events {
			seqs = append(seqs, ev.Seq)
		}
		dropped += b.Dropped
	}
	return seqs, dropped
}

func (e *emitter) lastState() (services.DaemonState, int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.states) == 0 {
		return services.DaemonState{}, 0
	}
	return e.states[len(e.states)-1], len(e.states)
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startForwarder(t *testing.T, f *Forwarder) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Run did not return")
		}
	})
}

func newForwarder(t *testing.T, host string, e *emitter) *Forwarder {
	t.Helper()
	c, err := client.New(host)
	if err != nil {
		t.Fatal(err)
	}
	f := NewForwarder(c, e, nil)
	f.Interval = 20 * time.Millisecond
	f.MinBackoff = 10 * time.Millisecond
	f.MaxBackoff = 40 * time.Millisecond
	return f
}

func TestForwarderSendsBatches(t *testing.T) {
	fake := clienttest.New(t)
	e := &emitter{}
	f := newForwarder(t, fake.Host(), e)
	var subMu sync.Mutex
	var subSeqs []int64
	cancelSub := f.Subscribe(func(ev api.Event) {
		subMu.Lock()
		defer subMu.Unlock()
		subSeqs = append(subSeqs, ev.Seq)
	})
	defer cancelSub()
	var stateMu sync.Mutex
	var states []services.DaemonState
	f.OnState(func(s services.DaemonState) {
		stateMu.Lock()
		defer stateMu.Unlock()
		states = append(states, s)
	})
	startForwarder(t, f)
	eventually(t, "connected", func() bool { return f.State().Connected })
	st := f.State()
	if st.Version != "0.1.0-fake" || st.Socket != f.client.Socket() || st.Error != "" {
		t.Errorf("state = %+v", st)
	}
	for i := range 3 {
		fake.Publish("sandbox.state", "demo", map[string]any{"state": fmt.Sprint("s", i)})
	}
	eventually(t, "3 events", func() bool { seqs, _ := e.events(); return len(seqs) == 3 })
	seqs, dropped := e.events()
	if !slices.Equal(seqs, []int64{1, 2, 3}) || dropped != 0 {
		t.Errorf("seqs %v, dropped %d", seqs, dropped)
	}
	subMu.Lock()
	if !slices.Equal(subSeqs, []int64{1, 2, 3}) {
		t.Errorf("subscriber got %v", subSeqs)
	}
	subMu.Unlock()
	if f.LastEventID() != "3" {
		t.Errorf("LastEventID = %q", f.LastEventID())
	}
	if s, n := e.lastState(); n != 1 || !s.Connected {
		t.Errorf("daemon states: %d, last %+v", n, s)
	}
	stateMu.Lock()
	if len(states) != 1 || !states[0].Connected {
		t.Errorf("OnState got %+v", states)
	}
	stateMu.Unlock()
	if len(e.other) != 0 {
		t.Errorf("other events: %v", e.other)
	}
}

func TestForwarderReconnects(t *testing.T) {
	fake := clienttest.New(t)
	fake.Lock()
	fake.DropEventsAfter = 2
	fake.Unlock()
	fake.Publish("a", "", nil)
	fake.Publish("b", "", nil)
	e := &emitter{}
	f := newForwarder(t, fake.Host(), e)
	startForwarder(t, f)
	eventually(t, "2 events", func() bool { seqs, _ := e.events(); return len(seqs) == 2 })
	fake.Publish("c", "", nil)
	fake.Publish("d", "", nil)
	eventually(t, "4 events", func() bool { seqs, _ := e.events(); return len(seqs) == 4 })
	seqs, _ := e.events()
	if !slices.Equal(seqs, []int64{1, 2, 3, 4}) {
		t.Errorf("seqs = %v (lost or repeated events)", seqs)
	}
	fake.Lock()
	ids := slices.Clone(fake.LastEventIDs)
	fake.Unlock()
	if len(ids) < 2 || ids[0] != "" || ids[1] != "2" {
		t.Errorf("Last-Event-ID headers = %q", ids)
	}
	eventually(t, "connected again", func() bool {
		s, n := e.lastState()
		return n >= 3 && s.Connected
	})
}

func TestForwarderDaemonDown(t *testing.T) {
	e := &emitter{}
	f := newForwarder(t, "unix://"+filepath.Join(t.TempDir(), "none.sock"), e)
	startForwarder(t, f)
	eventually(t, "a state", func() bool { _, n := e.lastState(); return n > 0 })
	time.Sleep(150 * time.Millisecond)
	s, n := e.lastState()
	if s.Connected || s.Error == "" || !strings.Contains(s.Error, "cannot connect") {
		t.Errorf("state = %+v", s)
	}
	// The state does not change between tries, so it is sent once.
	if n != 1 {
		t.Errorf("the forwarder sent %d states", n)
	}
}

func TestForwarderLimits(t *testing.T) {
	c, err := client.New("unix:///nonexistent.sock")
	if err != nil {
		t.Fatal(err)
	}
	e := &emitter{}
	f := NewForwarder(c, e, nil)
	for i := range MaxBatchEvents + 20 {
		f.queue(api.Event{Seq: int64(i + 1), Type: "network.decision", Data: map[string]any{"host": "example.com"}})
	}
	f.queue(api.Event{Seq: 9999, Type: "x", Data: map[string]any{"big": strings.Repeat("x", MaxEventData)}})
	f.flush()
	seqs, dropped := e.events()
	if len(seqs) != MaxBatchEvents || seqs[0] != 1 || seqs[len(seqs)-1] != MaxBatchEvents || dropped != 21 {
		t.Errorf("batch of %d events, dropped %d", len(seqs), dropped)
	}
	// An empty interval sends nothing.
	f.flush()
	if len(e.batches) != 1 {
		t.Errorf("%d batches", len(e.batches))
	}
	// An event with too much data is dropped also when the batch is
	// empty, and a batch with only drops has an empty list.
	f.queue(api.Event{Seq: 1, Type: "x", Data: map[string]any{"big": strings.Repeat("x", MaxEventData)}})
	f.flush()
	if b := e.batches[1]; b.Events == nil || len(b.Events) != 0 || b.Dropped != 1 {
		t.Errorf("batch = %+v", b)
	}
	// The total data of a batch is limited.
	n := MaxBatchBytes/(MaxEventData-100) + 5
	for i := range n {
		f.queue(api.Event{Seq: int64(i), Type: "x", Data: map[string]any{"d": strings.Repeat("y", MaxEventData-100)}})
	}
	f.flush()
	if b := e.batches[2]; b.Dropped == 0 || len(b.Events)+b.Dropped != n {
		t.Errorf("batch of %d events, dropped %d, want %d in all", len(b.Events), b.Dropped, n)
	}
}

func TestNextBackoff(t *testing.T) {
	d := DefaultMinBackoff
	var got []time.Duration
	for range 7 {
		got = append(got, d)
		d = nextBackoff(d, DefaultMaxBackoff)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	if !slices.Equal(got, want) {
		t.Errorf("backoff = %v", got)
	}
}

// TestForwarderShowsNotifications checks that the daemon knows when the
// app shows the notifications, and that Refresh loses no event.
func TestForwarderShowsNotifications(t *testing.T) {
	srv := clienttest.New(t)
	e := &emitter{}
	f := newForwarder(t, srv.Host(), e)
	f.MinBackoff = time.Hour // only Refresh connects again
	var shows atomic.Bool
	f.ShowsNotifications = shows.Load
	f.Refresh() // before the first connection
	startForwarder(t, f)
	eventually(t, "the connection", func() bool { return f.State().Connected && len(srv.RequestsTo("GET", "/v1/events")) >= 1 })
	first := srv.Publish("agent.state", "box", map[string]any{"state": "working"})
	eventually(t, "the first event", func() bool { s, _ := e.events(); return len(s) == 1 })
	if n := srv.NotificationStreams(); n != 0 {
		t.Fatalf("%d streams show notifications, want 0", n)
	}
	shows.Store(true)
	f.Refresh()
	last := srv.Publish("agent.state", "box", map[string]any{"state": "finished"})
	eventually(t, "a stream that shows the notifications", func() bool { return srv.NotificationStreams() == 1 })
	eventually(t, "the second event", func() bool { s, _ := e.events(); return len(s) == 2 })
	if s, dropped := e.events(); !slices.Equal(s, []int64{first.Seq, last.Seq}) || dropped != 0 {
		t.Errorf("events %v, dropped %d", s, dropped)
	}
	if st, n := e.lastState(); !st.Connected || n != 1 {
		t.Errorf("state %+v after %d changes, want 1 change", st, n)
	}
}
