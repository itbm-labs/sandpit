package sinks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

// fakeClock is a clock that moves only when the test moves it.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// fastTiming returns short times for the tests, with the clock now.
func fastTiming(now func() time.Time) *timing {
	return &timing{
		batchWait:  5 * time.Millisecond,
		minBackoff: 2 * time.Millisecond,
		maxBackoff: 10 * time.Millisecond,
		alertAfter: 5 * time.Minute,
		alertEvery: 10 * time.Minute,
		now:        now,
	}
}

// fakeSender records the records that it gets. A test can make it fail or
// wait.
type fakeSender struct {
	mu      sync.Mutex
	got     []Record
	sends   int
	closed  int
	err     error         // when set, Send fails
	partial int           // with err: the number of records that Send sends
	gate    chan struct{} // when set, Send waits until the test closes it
	// entered gets a value each time Send starts.
	entered chan struct{}
}

func newFakeSender() *fakeSender { return &fakeSender{entered: make(chan struct{}, 1000)} }

func (f *fakeSender) Send(ctx context.Context, batch []Record) (int, error) {
	f.mu.Lock()
	f.sends++
	gate := f.gate
	f.mu.Unlock()
	f.entered <- struct{}{}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		n := min(f.partial, len(batch))
		f.got = append(f.got, batch[:n]...)
		return n, f.err
	}
	f.got = append(f.got, batch...)
	return len(batch), nil
}

func (f *fakeSender) Close() error {
	f.mu.Lock()
	f.closed++
	f.mu.Unlock()
	return nil
}

func (f *fakeSender) set(fn func(f *fakeSender)) {
	f.mu.Lock()
	fn(f)
	f.mu.Unlock()
}

func (f *fakeSender) records() []Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Record(nil), f.got...)
}

func (f *fakeSender) closes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// fakeSenders gives each sink name its own fakeSender, and counts the
// calls of NewSender.
type fakeSenders struct {
	mu    sync.Mutex
	by    map[string]*fakeSender
	makes map[string]int
	err   error // when set, NewSender fails
}

func newFakeSenders() *fakeSenders {
	return &fakeSenders{by: map[string]*fakeSender{}, makes: map[string]int{}}
}

func (fs *fakeSenders) New(s Spec) (Sender, error) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.makes[s.Name]++
	if fs.err != nil {
		return nil, fs.err
	}
	return fs.get(s.Name), nil
}

func (fs *fakeSenders) get(name string) *fakeSender {
	if fs.by[name] == nil {
		fs.by[name] = newFakeSender()
	}
	return fs.by[name]
}

func (fs *fakeSenders) sender(name string) *fakeSender {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.get(name)
}

func (fs *fakeSenders) made(name string) int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.makes[name]
}

// waitFor waits until cond is true.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// testManager starts a manager whose jsonl sinks use fake senders.
func testManager(t *testing.T, tm *timing) (*Manager, *events.Bus, *fakeSenders) {
	t.Helper()
	bus := events.NewBus(100)
	fs := newFakeSenders()
	if tm == nil {
		tm = fastTiming(time.Now)
	}
	m, err := New(Options{Bus: bus, Senders: map[string]NewSender{config.SinkJSONL: fs.New}, Hostname: "host", timing: tm})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		m.Close(ctx)
	})
	return m, bus, fs
}

// absPath makes the slash path p absolute on this system: C:/w for /w on
// Windows.
func absPath(p string) string {
	if runtime.GOOS == "windows" {
		return "C:" + p
	}
	return p
}

func jsonlSpec(name string, types ...string) Spec {
	// A sink needs an absolute path of the host. The fake senders write no
	// file.
	path := filepath.Join(os.TempDir(), name+".jsonl")
	return Spec{EventSink: config.EventSink{Name: name, Type: config.SinkJSONL, Path: path, Types: types}}
}

// status returns the status of the sink of this name.
func status(t *testing.T, m *Manager, name string) Status {
	t.Helper()
	for _, s := range m.Status() {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("no sink %q in %+v", name, m.Status())
	return Status{}
}

// waitStatus waits until the status of a sink is ok, and returns it. The
// sink changes its counters a moment after the sender has the records.
func waitStatus(t *testing.T, m *Manager, name, what string, ok func(Status) bool) Status {
	t.Helper()
	var st Status
	waitFor(t, what, func() bool {
		st = status(t, m, name)
		return ok(st)
	})
	return st
}

// delivered tells if a sink has delivered n events.
func delivered(n uint64) func(Status) bool {
	return func(st Status) bool { return st.Delivered >= n }
}

func TestNewNeedsBus(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Error("New() with no bus did not fail")
	}
}

func TestManagerDelivers(t *testing.T) {
	m, bus, fs := testManager(t, nil)
	m.Apply([]Spec{jsonlSpec("all"), jsonlSpec("alerts", events.TypeAlert, "made.up")})
	bus.Alert("box", events.Alert{Kind: events.AlertDiskLimit, Message: "full"})
	bus.Publish(events.Event{Type: "made.up", Data: map[string]any{"secret": "x"}})
	bus.Publish(events.Event{Type: events.TypeNetworkDecision, Sandbox: "box", Data: audit.Record{Sandbox: "box", Host: "example.com", Port: 443, Decision: "deny"}})
	all, alerts := fs.sender("all"), fs.sender("alerts")
	waitFor(t, "two records in sink all", func() bool { return len(all.records()) == 2 })
	waitFor(t, "one record in sink alerts", func() bool { return len(alerts.records()) == 1 })
	recs := all.records()
	if recs[0].Type != events.TypeAlert || recs[1].Type != events.TypeNetworkDecision {
		t.Errorf("types %q, %q", recs[0].Type, recs[1].Type)
	}
	if recs[0].Severity != SeverityWarning || recs[1].Severity != SeverityNotice {
		t.Errorf("severities %d, %d", recs[0].Severity, recs[1].Severity)
	}
	if recs[0].Sandbox != "box" || recs[0].Seq == 0 || recs[0].Time.IsZero() {
		t.Errorf("record %+v", recs[0])
	}
	m0 := decode(t, recs[0].JSON)
	if m0["type"] != events.TypeAlert || m0["sandbox"] != "box" {
		t.Errorf("record JSON %s", recs[0].JSON)
	}
	if data, _ := m0["data"].(map[string]any); data["message"] != "full" {
		t.Errorf("record data %v", m0["data"])
	}
	time.Sleep(20 * time.Millisecond)
	if n := len(alerts.records()); n != 1 {
		t.Errorf("sink alerts got %d records, want 1", n)
	}
	st := waitStatus(t, m, "all", "two delivered events", delivered(2))
	if st.State != StateOK || st.Delivered != 2 || st.Dropped != 0 || st.Failed != 0 || st.Queued != 0 || st.LastSuccess.IsZero() {
		t.Errorf("status %+v", st)
	}
	if st.Type != config.SinkJSONL || st.Format != config.SinkFormatSandpit || st.Protocol != "" || st.Locked {
		t.Errorf("status %+v", st)
	}
	if st := status(t, m, "alerts"); len(st.Types) != 2 || st.Types[0] != events.TypeAlert {
		t.Errorf("status types %v", st.Types)
	}
}

func TestManagerDropsOldest(t *testing.T) {
	m, bus, fs := testManager(t, nil)
	f := fs.sender("a")
	gate := make(chan struct{})
	f.set(func(f *fakeSender) { f.gate = gate })
	sp := jsonlSpec("a")
	sp.Queue = config.MinSinkQueue
	m.Apply([]Spec{sp})
	first := bus.Publish(events.Event{Type: events.TypeOperation, Data: map[string]any{"id": "first"}})
	<-f.entered // The worker sends the first event, and waits.
	var last int64
	start := time.Now()
	for i := 0; i < 150; i++ {
		last = bus.Publish(events.Event{Type: events.TypeOperation}).Seq
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("150 events took %s: the bus waited for the sink", d)
	}
	waitFor(t, "a full queue", func() bool {
		st := status(t, m, "a")
		return st.Queued == 101 && st.Dropped == 50
	})
	close(gate)
	waitFor(t, "101 records", func() bool { return len(f.records()) == 101 })
	recs := f.records()
	if recs[0].Seq != first.Seq {
		t.Errorf("first record seq %d, want %d", recs[0].Seq, first.Seq)
	}
	// The queue kept the 100 newest events, in order.
	for i, r := range recs[1:] {
		if want := last - 99 + int64(i); r.Seq != want {
			t.Fatalf("record %d: seq %d, want %d", i+1, r.Seq, want)
		}
	}
	st := waitStatus(t, m, "a", "101 delivered events", delivered(101))
	if st.Delivered != 101 || st.Dropped != 50 || st.Queued != 0 {
		t.Errorf("status %+v", st)
	}
}

func TestManagerBatches(t *testing.T) {
	tm := fastTiming(time.Now)
	tm.batchWait = time.Hour
	m, bus, fs := testManager(t, tm)
	m.Apply([]Spec{jsonlSpec("a")})
	f := fs.sender("a")
	for i := 0; i < MaxBatch+10; i++ {
		bus.Publish(events.Event{Type: events.TypeOperation})
	}
	// A full batch goes at once. The other 10 wait for the batch time.
	waitFor(t, "a full batch", func() bool { return len(f.records()) == MaxBatch })
	time.Sleep(20 * time.Millisecond)
	if n := len(f.records()); n != MaxBatch {
		t.Errorf("got %d records before the batch time, want %d", n, MaxBatch)
	}
	waitStatus(t, m, "a", "10 queued events", func(st Status) bool { return st.Queued == 10 })
}

func TestManagerRetryAndAlert(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	m, bus, fs := testManager(t, fastTiming(clock.Now))
	alerts := bus.SubscribeBuffered(events.Filter{Types: []string{events.TypeAlert}}, 100)
	defer alerts.Close()
	f := fs.sender("a")
	f.set(func(f *fakeSender) { f.err = errors.New("connection refused\nby\x1b[31m the server") })
	m.Apply([]Spec{jsonlSpec("a", events.TypeOperation)})
	ev := bus.Publish(events.Event{Type: events.TypeOperation})
	waitFor(t, "failures", func() bool { return status(t, m, "a").Failed >= 3 })
	st := status(t, m, "a")
	if st.State != StateFailing || st.Delivered != 0 || st.Queued != 1 {
		t.Errorf("status %+v", st)
	}
	if strings.ContainsAny(st.LastError, "\n\x1b") || !strings.Contains(st.LastError, "connection refused") {
		t.Errorf("last error %q is not clean", st.LastError)
	}
	if got := drainAlerts(alerts); len(got) != 0 {
		t.Fatalf("alert before 5 minutes: %+v", got)
	}
	clock.Add(5 * time.Minute)
	var a events.Alert
	waitFor(t, "the alert", func() bool {
		got := drainAlerts(alerts)
		if len(got) > 0 {
			a = got[0]
		}
		return len(got) > 0
	})
	if a.Kind != events.AlertEventSink || a.Details["sink"] != "a" || a.Details["type"] != config.SinkJSONL {
		t.Errorf("alert %+v", a)
	}
	if !strings.Contains(a.Message, `"a"`) || !strings.Contains(a.Message, "5 minutes") || strings.ContainsAny(a.Message, "\n\x1b") {
		t.Errorf("alert message %q", a.Message)
	}
	// No second alert in the next 10 minutes.
	n := status(t, m, "a").Failed
	waitFor(t, "more failures", func() bool { return status(t, m, "a").Failed >= n+3 })
	clock.Add(9 * time.Minute)
	n = status(t, m, "a").Failed
	waitFor(t, "more failures", func() bool { return status(t, m, "a").Failed >= n+3 })
	if got := drainAlerts(alerts); len(got) != 0 {
		t.Fatalf("second alert within 10 minutes: %+v", got)
	}
	clock.Add(time.Minute)
	waitFor(t, "the second alert", func() bool {
		got := drainAlerts(alerts)
		if len(got) > 0 {
			a = got[0]
		}
		return len(got) > 0
	})
	if !strings.Contains(a.Message, "15 minutes") {
		t.Errorf("second alert message %q", a.Message)
	}
	// The sink works again: it sends the event that it kept.
	f.set(func(f *fakeSender) { f.err = nil })
	waitFor(t, "the record", func() bool { return len(f.records()) == 1 })
	if r := f.records()[0]; r.Seq != ev.Seq {
		t.Errorf("record seq %d, want %d", r.Seq, ev.Seq)
	}
	waitFor(t, "state ok", func() bool { return status(t, m, "a").State == StateOK })
	if st := status(t, m, "a"); st.Delivered != 1 || st.LastError == "" {
		t.Errorf("status %+v", st)
	}
}

// drainAlerts returns the alerts that wait in a subscription.
func drainAlerts(s *events.Subscription) []events.Alert {
	var out []events.Alert
	for {
		select {
		case e := <-s.C:
			if a, ok := e.Data.(events.Alert); ok {
				out = append(out, a)
			}
		default:
			return out
		}
	}
}

func TestManagerPartialSend(t *testing.T) {
	tm := fastTiming(time.Now)
	tm.batchWait = 50 * time.Millisecond
	m, bus, fs := testManager(t, tm)
	f := fs.sender("a")
	f.set(func(f *fakeSender) { f.err, f.partial = errors.New("broken pipe"), 2 })
	m.Apply([]Spec{jsonlSpec("a")})
	var want []int64
	for i := 0; i < 5; i++ {
		want = append(want, bus.Publish(events.Event{Type: events.TypeOperation}).Seq)
	}
	waitFor(t, "a partial send", func() bool { return len(f.records()) >= 2 })
	f.set(func(f *fakeSender) { f.err = nil })
	waitFor(t, "all records", func() bool { return len(f.records()) >= 5 })
	time.Sleep(20 * time.Millisecond)
	recs := f.records()
	if len(recs) != 5 {
		t.Fatalf("got %d records, want 5 (no record twice)", len(recs))
	}
	for i, r := range recs {
		if r.Seq != want[i] {
			t.Errorf("record %d: seq %d, want %d", i, r.Seq, want[i])
		}
	}
	if st := waitStatus(t, m, "a", "5 delivered events", delivered(5)); st.Delivered != 5 || st.Failed == 0 {
		t.Errorf("status %+v", st)
	}
}

func TestManagerNewSenderFails(t *testing.T) {
	m, bus, fs := testManager(t, nil)
	fs.mu.Lock()
	fs.err = errors.New("bad file")
	fs.mu.Unlock()
	m.Apply([]Spec{jsonlSpec("a")})
	bus.Publish(events.Event{Type: events.TypeOperation})
	waitFor(t, "failures", func() bool { return fs.made("a") >= 3 })
	if st := status(t, m, "a"); st.State != StateFailing || st.LastError != "bad file" {
		t.Errorf("status %+v", st)
	}
	fs.mu.Lock()
	fs.err = nil
	fs.mu.Unlock()
	waitFor(t, "the record", func() bool { return len(fs.sender("a").records()) == 1 })
}

func TestManagerReload(t *testing.T) {
	m, bus, fs := testManager(t, nil)
	m.Apply([]Spec{jsonlSpec("a"), jsonlSpec("b")})
	f := fs.sender("a")
	bus.Publish(events.Event{Type: events.TypeOperation})
	waitFor(t, "first record", func() bool { return len(f.records()) == 1 })

	// The same specs: the sinks keep running.
	m.Apply([]Spec{jsonlSpec("a"), jsonlSpec("b")})
	bus.Publish(events.Event{Type: events.TypeOperation})
	waitFor(t, "second record", func() bool { return len(f.records()) == 2 })
	if n := fs.made("a"); n != 1 {
		t.Errorf("NewSender called %d times for an unchanged sink, want 1", n)
	}

	// A changed spec starts the sink again with its counters and its
	// queue. Hold the sender, so that events wait.
	gate := make(chan struct{})
	f.set(func(f *fakeSender) { f.gate = gate })
	ev := bus.Publish(events.Event{Type: events.TypeOperation})
	<-f.entered
	<-f.entered // The send of the event above waits.
	for i := 0; i < 3; i++ {
		bus.Publish(events.Event{Type: events.TypeOperation})
	}
	waitFor(t, "4 queued events", func() bool { return status(t, m, "a").Queued == 4 })
	changed := jsonlSpec("a")
	changed.Queue = 200
	m.Apply([]Spec{changed, jsonlSpec("b")})
	if n := f.closes(); n != 1 {
		t.Errorf("old sender closed %d times, want 1", n)
	}
	close(gate)
	waitFor(t, "6 records", func() bool { return len(f.records()) == 6 })
	if n := fs.made("a"); n != 2 {
		t.Errorf("NewSender called %d times after a change, want 2", n)
	}
	if r := f.records()[2]; r.Seq != ev.Seq {
		t.Errorf("record 2 seq %d, want %d: the batch of the old worker goes first", r.Seq, ev.Seq)
	}
	st := waitStatus(t, m, "a", "6 delivered events", delivered(6))
	if st.Delivered != 6 || st.Dropped != 0 {
		t.Errorf("status %+v", st)
	}

	// A removed sink stops.
	b := fs.sender("b")
	waitFor(t, "6 records in sink b", func() bool { return len(b.records()) == 6 })
	m.Apply([]Spec{jsonlSpec("a")})
	if got := m.Status(); len(got) != 1 || got[0].Name != "a" {
		t.Errorf("status after remove: %+v", got)
	}
	if n := fs.sender("b").closes(); n != 1 {
		t.Errorf("removed sender closed %d times, want 1", n)
	}
	bus.Publish(events.Event{Type: events.TypeOperation})
	time.Sleep(20 * time.Millisecond)
	if n := len(b.records()); n != 6 {
		t.Errorf("removed sink got %d records, want 6", n)
	}
}

// A change of the types keeps the events that wait.
func TestManagerReloadKeepsQueue(t *testing.T) {
	tm := fastTiming(time.Now)
	tm.batchWait = time.Hour
	m, bus, fs := testManager(t, tm)
	m.Apply([]Spec{jsonlSpec("a")})
	for i := 0; i < 3; i++ {
		bus.Publish(events.Event{Type: events.TypeOperation})
	}
	waitFor(t, "3 queued events", func() bool { return status(t, m, "a").Queued == 3 })
	m.Apply([]Spec{jsonlSpec("a", events.TypeOperation)})
	if st := status(t, m, "a"); st.Queued != 3 {
		t.Errorf("queued %d after the change, want 3", st.Queued)
	}
	m.Close(context.Background())
	if n := len(fs.sender("a").records()); n != 3 {
		t.Errorf("got %d records after Close, want 3", n)
	}
}

func TestManagerDisabled(t *testing.T) {
	bus := events.NewBus(100)
	fs := newFakeSenders()
	m, err := New(Options{Bus: bus, Senders: map[string]NewSender{config.SinkJSONL: fs.New}, timing: fastTiming(time.Now)})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	otlp := Spec{EventSink: config.EventSink{Name: "otel", Type: config.SinkOTLP, Endpoint: "https://otel.example.com:4318/v1/logs"}}
	ocsf := jsonlSpec("ocsf")
	ocsf.Format = config.SinkFormatOCSF
	bad := jsonlSpec("Bad Name")
	m.Apply([]Spec{otlp, ocsf, bad, jsonlSpec("ok")})
	bus.Publish(events.Event{Type: events.TypeOperation})
	waitFor(t, "the record of sink ok", func() bool { return len(fs.sender("ok").records()) == 1 })
	for _, tc := range []struct{ name, want string }{
		{"otel", "Event sinks of type otlp are not available in this version of Sandpit."},
		{"ocsf", "The record format ocsf is not available in this version of Sandpit."},
		{"Bad Name", "The sink is not valid: name must be"},
	} {
		st := status(t, m, tc.name)
		if st.State != StateDisabled || !strings.HasPrefix(st.LastError, tc.want) || st.Queued != 0 || st.Delivered != 0 {
			t.Errorf("sink %s: status %+v", tc.name, st)
		}
	}
	if st := status(t, m, "otel"); st.Protocol != config.OTLPHTTPProtobuf {
		t.Errorf("protocol %q", st.Protocol)
	}
	if n := fs.made("ocsf"); n != 0 {
		t.Errorf("NewSender called %d times for a disabled sink", n)
	}

	// The OCSF formatter and the otlp sender come with the options.
	var calls atomic.Int32
	m2, err := New(Options{
		Bus: bus,
		Senders: map[string]NewSender{
			config.SinkJSONL: fs.New,
			config.SinkOTLP:  fs.New,
		},
		Formats: map[string]Formatter{config.SinkFormatOCSF: func(e events.Event) ([]byte, bool) {
			calls.Add(1)
			if e.Type != events.TypeAlert {
				return nil, false
			}
			return []byte(fmt.Sprintf(`{"class_uid":2004,"seq":%d}`, e.Seq)), true
		}},
		timing: fastTiming(time.Now),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close(context.Background())
	m2.Apply([]Spec{otlp, ocsf})
	bus.Publish(events.Event{Type: events.TypeOperation})
	bus.Alert("", events.Alert{Kind: "k"})
	waitFor(t, "the OCSF record", func() bool { return len(fs.sender("ocsf").records()) == 1 })
	waitFor(t, "the otlp records", func() bool { return len(fs.sender("otel").records()) == 2 })
	if r := fs.sender("ocsf").records()[0]; !strings.HasPrefix(string(r.JSON), `{"class_uid":2004`) {
		t.Errorf("OCSF record %s", r.JSON)
	}
	if calls.Load() != 2 {
		t.Errorf("formatter called %d times, want 2", calls.Load())
	}
	for _, st := range m2.Status() {
		if st.State != StateOK {
			t.Errorf("status %+v", st)
		}
	}
	// A sink that becomes disabled keeps its counters.
	m2.Apply([]Spec{otlp, {EventSink: config.EventSink{Name: "ocsf", Type: config.SinkHTTP, Endpoint: "https://x.example.com/"}}})
	if st := status(t, m2, "ocsf"); st.State != StateDisabled || st.Delivered != 1 {
		t.Errorf("status %+v", st)
	}
}

func TestManagerDuplicateNames(t *testing.T) {
	m, bus, fs := testManager(t, nil)
	second := jsonlSpec("a", events.TypeAlert)
	m.Apply([]Spec{jsonlSpec("a", events.TypeOperation), second})
	if got := m.Status(); len(got) != 1 || got[0].Types[0] != events.TypeOperation {
		t.Fatalf("status %+v", got)
	}
	bus.Publish(events.Event{Type: events.TypeOperation})
	waitFor(t, "the record", func() bool { return len(fs.sender("a").records()) == 1 })
}

func TestManagerCloseDrains(t *testing.T) {
	tm := fastTiming(time.Now)
	tm.batchWait = time.Hour
	m, bus, fs := testManager(t, tm)
	m.Apply([]Spec{jsonlSpec("a"), {EventSink: config.EventSink{Name: "off", Type: config.SinkHTTP, Endpoint: "https://x.example.com/"}}})
	for i := 0; i < 3; i++ {
		bus.Publish(events.Event{Type: events.TypeOperation})
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	start := time.Now()
	m.Close(ctx)
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("Close took %s", d)
	}
	f := fs.sender("a")
	if n := len(f.records()); n != 3 {
		t.Errorf("got %d records after Close, want 3", n)
	}
	if n := f.closes(); n != 1 {
		t.Errorf("sender closed %d times, want 1", n)
	}
	m.Close(ctx) // A second Close does nothing.
	m.Apply([]Spec{jsonlSpec("b")})
	if got := m.Status(); len(got) != 2 {
		t.Errorf("Apply after Close changed the sinks: %+v", got)
	}
}

func TestManagerCloseTimeout(t *testing.T) {
	m, bus, fs := testManager(t, nil)
	f := fs.sender("a")
	f.set(func(f *fakeSender) { f.err = errors.New("down") })
	m.Apply([]Spec{jsonlSpec("a")})
	bus.Publish(events.Event{Type: events.TypeOperation})
	waitFor(t, "a failure", func() bool { return status(t, m, "a").Failed > 0 })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	m.Close(ctx)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Close took %s with a failing sink", d)
	}
	if n := f.closes(); n != 1 {
		t.Errorf("sender closed %d times, want 1", n)
	}
	if m.Lost() != 0 {
		t.Errorf("Lost() = %d", m.Lost())
	}
}

func TestMakeRecord(t *testing.T) {
	e := events.Event{Seq: 7, Time: time.Unix(100, 0), Type: events.TypeAlert, Sandbox: "box"}
	r := makeRecord(e, []byte("{\n  \"a\": 1\n}"))
	if string(r.JSON) != `{"a":1}` {
		t.Errorf("compacted record %s", r.JSON)
	}
	if !r.Time.Equal(e.Time) || r.Time.Location() != time.UTC || r.Seq != 7 || r.Sandbox != "box" {
		t.Errorf("record %+v", r)
	}
	r = makeRecord(e, []byte("not\njson"))
	m := decode(t, r.JSON)
	if m["truncated"] != true || m["type"] != events.TypeAlert || m["seq"] != float64(7) {
		t.Errorf("record of bad JSON %s", r.JSON)
	}
	big := `{"m":"` + strings.Repeat("x", MaxRecord) + `"}`
	r = makeRecord(e, []byte(big))
	m = decode(t, r.JSON)
	if m["truncated"] != true || m["size"] != float64(len(big)) || m["sandbox"] != "box" {
		t.Errorf("record of a large body %s", r.JSON)
	}
	// A large alert through the formatter.
	b, _ := FormatSandpit(events.Event{Seq: 8, Type: events.TypeAlert, Data: events.Alert{Message: strings.Repeat("y", 2*MaxRecord)}})
	if r := makeRecord(events.Event{Seq: 8, Type: events.TypeAlert}, b); len(r.JSON) > 1024 {
		t.Errorf("large alert gives a record of %d bytes", len(r.JSON))
	}
}

func TestSeverity(t *testing.T) {
	for _, tc := range []struct {
		e    events.Event
		want Severity
	}{
		{events.Event{Type: events.TypeAlert, Data: events.Alert{Kind: events.AlertCredentialMisuse}}, SeverityError},
		{events.Event{Type: events.TypeAlert, Data: &events.Alert{Kind: events.AlertOrgPolicy}}, SeverityError},
		{events.Event{Type: events.TypeAlert, Data: events.Alert{Kind: events.AlertDiskLimit}}, SeverityWarning},
		{events.Event{Type: events.TypeAlert, Data: (*events.Alert)(nil)}, SeverityWarning},
		{events.Event{Type: events.TypeNetworkDecision, Data: audit.Record{Decision: "deny"}}, SeverityNotice},
		{events.Event{Type: events.TypeNetworkDecision, Data: &audit.Record{Decision: "deny"}}, SeverityNotice},
		{events.Event{Type: events.TypeNetworkDecision, Data: audit.Record{Decision: "allow"}}, SeverityInfo},
		{events.Event{Type: events.TypeNetworkDecision, Data: (*audit.Record)(nil)}, SeverityInfo},
		{events.Event{Type: events.TypeOperation}, SeverityInfo},
	} {
		if got := severity(tc.e); got != tc.want {
			t.Errorf("severity(%s %+v) = %d, want %d", tc.e.Type, tc.e.Data, got, tc.want)
		}
	}
}

func TestCleanText(t *testing.T) {
	if got := cleanText("a\nb\x00c\u202ed", 100); got != "a b c d" {
		t.Errorf("cleanText() = %q", got)
	}
	if got := cleanText(strings.Repeat("é", 10), 5); got != "éé..." {
		t.Errorf("cleanText() = %q", got)
	}
	if got := minutes(90 * time.Second); got != "1 minute" {
		t.Errorf("minutes() = %q", got)
	}
}
