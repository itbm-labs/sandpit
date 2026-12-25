// Package sinks sends a copy of the daemon events to places outside the
// daemon: event sinks. A sink is a JSON lines file (jsonl), a syslog
// server (syslog), or a sender that the caller adds with Options.Senders,
// for example OpenTelemetry logs.
//
// # Flow
//
// The Manager has one subscription to the event bus
// (events.Bus.SubscribeBuffered, 65536 events). It copies each event of a
// known type (EventTypes) into the queue of each sink that wants the type.
// Each sink has its own bounded queue (the queue key, default 10000
// events) and its own worker. When a queue is full, the sink drops the
// oldest event and counts it. So a slow or failing sink never blocks the
// bus, the gateway or another sink.
//
// The worker sends the events in batches of at most MaxBatch events. It
// sends a batch when MaxBatch events wait, or 1 second after the first
// event of the batch arrived. When a send fails, the worker keeps the
// batch and tries again after a wait that starts at 1 second and doubles
// up to 60 seconds. When a sink fails for 5 minutes, the manager sends an
// alert of kind events.AlertEventSink, and then at most one alert every
// 10 minutes while the sink fails.
//
// # Records
//
// The format of a sink turns each event into a record: one JSON object
// with no line break. The sandpit format (FormatSandpit) gives the event
// as GET /v1/events gives it, but with only the data fields that this
// package allows (see config.go): no secret value, token, code or full
// URL goes to a sink. A record that is larger than MaxRecord bytes is
// replaced by a short record with "truncated": true. Options.Formats adds
// other formats, for example OCSF.
//
// # Reload
//
// Apply sets the sinks, for example after a reload of the settings. A
// sink that did not change keeps running. A sink that changed starts
// again with its queue and its counters. A removed sink stops at once,
// and the events in its queue are lost.
//
// No record, log message, status or alert of this package holds a header
// value or another credential of a sink.
package sinks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

// States of a sink.
const (
	// StateOK: the last send worked, or the sink did not send yet.
	StateOK = "ok"
	// StateFailing: the last send failed. The sink tries again.
	StateFailing = "failing"
	// StateDisabled: the sink cannot work, for example because this
	// version of Sandpit has no sender for its type. It gets no events.
	StateDisabled = "disabled"
)

// Limits.
const (
	// MaxRecord is the largest record in bytes. A larger record is
	// replaced by a short record with "truncated": true.
	MaxRecord = 64 << 10
	// MaxBatch is the largest number of records in one send.
	MaxBatch = 512
	// busBuffer is the buffer of the subscription to the event bus.
	busBuffer = 65536
	// maxErrorText is the largest error text of a status or an alert.
	maxErrorText = 300
)

// timing holds the times of the manager. Tests make them shorter.
type timing struct {
	// batchWait is the longest wait for a full batch.
	batchWait time.Duration
	// minBackoff and maxBackoff limit the wait after a failed send.
	minBackoff, maxBackoff time.Duration
	// alertAfter is the time of failures before the first alert.
	alertAfter time.Duration
	// alertEvery is the shortest time between two alerts of one sink.
	alertEvery time.Duration
	// lostEvery is the shortest time between two log messages about
	// events that the subscription lost.
	lostEvery time.Duration
	now       func() time.Time
}

var defaultTiming = timing{
	batchWait:  time.Second,
	minBackoff: time.Second,
	maxBackoff: time.Minute,
	alertAfter: 5 * time.Minute,
	alertEvery: 10 * time.Minute,
	lostEvery:  time.Minute,
	now:        time.Now,
}

// Severity is the importance of an event, with the values of the syslog
// severities of RFC 5424.
type Severity int

// Severities of records.
const (
	// SeverityError: an alert of kind credential-misuse or org-policy.
	SeverityError Severity = 3
	// SeverityWarning: the other alerts.
	SeverityWarning Severity = 4
	// SeverityNotice: a network decision that denies a connection.
	SeverityNotice Severity = 5
	// SeverityInfo: all other events.
	SeverityInfo Severity = 6
)

// Record is one event in the format of a sink.
type Record struct {
	// Seq, Time, Type and Sandbox come from the event.
	Seq     int64
	Time    time.Time
	Type    string
	Sandbox string
	// Severity is the importance of the event.
	Severity Severity
	// JSON is the record: one JSON object with no line break, at most
	// MaxRecord bytes.
	JSON []byte
}

// Formatter turns an event into the JSON object of a record. It returns
// false for an event that has no record in its format. The manager calls
// it only for the event types of EventTypes. It must not change the
// event.
type Formatter func(e events.Event) ([]byte, bool)

// Sender sends records to the place of one sink. The worker of the sink
// calls Send and Close from one goroutine.
type Sender interface {
	// Send sends a batch of records, oldest first, and returns the
	// number of records that it sent. With a nil error, all records are
	// sent. With an error, the first n records are sent, and the worker
	// sends the others again later. Send stops soon after ctx ends. Its
	// error must not hold a credential or a header value.
	Send(ctx context.Context, batch []Record) (n int, err error)
	// Close releases the connection or the file of the sender.
	Close() error
}

// NewSender makes the Sender of a sink. The worker calls it before the
// first send, and again after a failure of NewSender. Its error must not
// hold a credential or a header value.
type NewSender func(s Spec) (Sender, error)

// Options configure a Manager.
type Options struct {
	// Bus is the event bus. It is required.
	Bus *events.Bus
	// Log gets the messages of the manager. Nil discards them.
	Log *slog.Logger
	// Senders makes the senders of sink types, for example otlp and
	// http. An entry for jsonl or syslog replaces the sender of this
	// package. A sink of a type with no sender has the state disabled.
	Senders map[string]NewSender
	// Formats has the record formats other than sandpit, for example
	// ocsf. A sink of a format with no Formatter has the state disabled.
	Formats map[string]Formatter
	// Hostname is the host name in syslog messages. Empty means the
	// name of the host (os.Hostname).
	Hostname string

	// timing replaces the default times in tests.
	timing *timing
}

// Status is the state of a sink.
type Status struct {
	Name     string
	Type     string
	Protocol string
	Format   string
	Types    []string
	// State is StateOK, StateFailing or StateDisabled.
	State  string
	Locked bool
	// Delivered counts the records that the sink sent.
	Delivered uint64
	// Dropped counts the events that the sink lost because its queue was
	// full.
	Dropped uint64
	// Failed counts the sends that failed.
	Failed uint64
	// Queued is the number of events that wait, with the batch that the
	// sink sends now.
	Queued int
	// LastError tells why the last send failed, or why the sink is
	// disabled. It is clean text of at most 300 bytes, and it never holds
	// a credential.
	LastError string
	// LastSuccess is the time of the last send that worked, or zero.
	LastSuccess time.Time
}

// Manager runs the event sinks. It is safe for concurrent use.
type Manager struct {
	bus      *events.Bus
	log      *slog.Logger
	senders  map[string]NewSender
	formats  map[string]Formatter
	hostname string
	t        timing

	sub *events.Subscription
	// cur holds the current sinks. Apply replaces the slice, and never
	// changes a slice that it stored.
	cur atomic.Pointer[[]*sink]
	// dispatched is closed when the dispatch goroutine ends.
	dispatched chan struct{}

	// mu orders Apply and Close.
	mu     sync.Mutex
	closed bool
}

// New starts a manager with no sinks. Call Apply to add sinks, and Close
// to stop the manager.
func New(opts Options) (*Manager, error) {
	if opts.Bus == nil {
		return nil, fmt.Errorf("sinks: no event bus")
	}
	m := &Manager{
		bus:        opts.Bus,
		log:        opts.Log,
		senders:    opts.Senders,
		formats:    opts.Formats,
		hostname:   opts.Hostname,
		t:          defaultTiming,
		dispatched: make(chan struct{}),
	}
	if m.log == nil {
		m.log = slog.New(slog.DiscardHandler)
	}
	if opts.timing != nil {
		m.t = *opts.timing
	}
	if m.hostname == "" {
		m.hostname, _ = os.Hostname()
	}
	m.cur.Store(&[]*sink{})
	m.sub = m.bus.SubscribeBuffered(events.Filter{}, busBuffer)
	go m.dispatch()
	return m, nil
}

// dispatch copies each event of a known type into the queues of the sinks
// that want it.
func (m *Manager) dispatch() {
	defer close(m.dispatched)
	var lost uint64
	var logged time.Time
	for e := range m.sub.C {
		if knownType(e.Type) {
			for _, s := range *m.cur.Load() {
				s.offer(e)
			}
		}
		if d := m.sub.Dropped(); d != lost {
			if now := m.t.now(); now.Sub(logged) >= m.t.lostEvery {
				m.log.Warn("event sinks: the daemon made events faster than the sinks could take them, and lost some events for all sinks",
					"lost", d-lost)
				lost, logged = d, now
			}
		}
	}
}

// Lost returns the number of events that the manager lost before it
// could put them in the queues of the sinks, because it could not keep up
// with the event bus. These events are not in the Dropped count of a
// sink.
func (m *Manager) Lost() uint64 { return m.sub.Dropped() }

// Apply sets the sinks. It keeps each sink whose spec did not change,
// starts again each sink whose spec changed (with its queue and its
// counters), adds the new sinks and stops the sinks that are not in specs.
// When two specs have the same name, Apply uses the first. A spec that is
// not valid (config.EventSink.Validate) or that has a Problem gives a
// disabled sink. Apply does nothing after Close.
func (m *Manager) Apply(specs []Spec) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	old := make(map[string]*sink)
	var broken []*sink
	for _, s := range *m.cur.Load() {
		if s.spec.Problem != "" {
			// It has no worker, and its name can be the name of a sink that
			// runs.
			broken = append(broken, s)
			continue
		}
		old[s.spec.Name] = s
	}
	seen := make(map[string]bool, len(specs))
	next := make([]*sink, 0, len(specs))
	for _, sp := range specs {
		if sp.Problem != "" {
			i := slices.IndexFunc(broken, func(s *sink) bool { return s.spec.equal(sp) })
			if i >= 0 {
				next = append(next, broken[i]) // Do not log it again.
			} else {
				next = append(next, m.start(sp, nil))
			}
			continue
		}
		if seen[sp.Name] {
			m.log.Warn("event sinks: two sinks have the same name; the daemon uses the first", "sink", cleanText(sp.Name, 64))
			continue
		}
		seen[sp.Name] = true
		o := old[sp.Name]
		delete(old, sp.Name)
		switch {
		case o == nil:
			next = append(next, m.start(sp, nil))
		case o.spec.equal(sp):
			next = append(next, o)
		default:
			o.stop()
			next = append(next, m.start(sp, o))
			m.log.Info("event sinks: the sink changed and starts again", "sink", sp.Name)
		}
	}
	m.cur.Store(&next)
	for _, o := range old {
		o.stop()
		m.log.Info("event sinks: the sink was removed", "sink", o.spec.Name)
	}
}

// Status returns the state of each sink, in the order of Apply.
func (m *Manager) Status() []Status {
	cur := *m.cur.Load()
	out := make([]Status, 0, len(cur))
	for _, s := range cur {
		out = append(out, s.status())
	}
	return out
}

// Close stops the manager. It ends the subscription, and gives each sink
// until ctx ends to send the events that wait. Then it stops the sinks
// and closes their senders. Close is safe to call more than once.
func (m *Manager) Close(ctx context.Context) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.mu.Unlock()
	m.sub.Close()
	<-m.dispatched
	cur := *m.cur.Load()
	for _, s := range cur {
		s.startDrain()
	}
	for _, s := range cur {
		select {
		case <-s.done:
		case <-ctx.Done():
		}
	}
	for _, s := range cur {
		s.stop()
	}
}

// start makes and starts the sink of sp. prev is the sink that sp
// replaces, or nil. The new sink takes the queue and the counters of prev.
func (m *Manager) start(sp Spec, prev *sink) *sink {
	s := &sink{m: m, spec: sp, state: StateOK, done: make(chan struct{})}
	if prev != nil {
		s.delivered, s.failed, s.lastSuccess, s.lastAlert = prev.delivered, prev.failed, prev.lastSuccess, prev.lastAlert
		s.baseDropped = prev.baseDropped
	}
	if len(sp.Types) > 0 {
		s.types = make(map[string]bool, len(sp.Types))
		for _, t := range sp.Types {
			if !knownType(t) {
				m.log.Warn("event sinks: the sink has an event type that this version of Sandpit does not send; the sink gets no events of this type",
					"sink", sp.Name, "type", cleanText(t, 64))
			}
			s.types[t] = true
		}
	}
	reason := ""
	if sp.Problem != "" {
		reason = "The sink is not valid: " + sp.Problem
	} else if err := sp.Validate(); err != nil {
		reason = "The sink is not valid: " + err.Error()
	} else if s.newSender = m.senderFor(sp.Type); s.newSender == nil {
		reason = fmt.Sprintf("Event sinks of type %s are not available in this version of Sandpit.", sp.Type)
	} else if s.format = m.formatFor(sp.RecordFormat()); s.format == nil {
		reason = fmt.Sprintf("The record format %s is not available in this version of Sandpit.", sp.RecordFormat())
	}
	if reason != "" {
		if prev != nil && prev.q != nil {
			_, d := prev.q.counts()
			s.baseDropped += d
		}
		s.state, s.lastError = StateDisabled, cleanText(reason, maxErrorText)
		close(s.done)
		m.log.Warn("event sinks: the sink is disabled", "sink", cleanText(sp.Name, 64), "reason", s.lastError)
		return s
	}
	if prev != nil && prev.q != nil {
		s.q = prev.q
		s.q.resize(sp.QueueSize())
	} else {
		s.q = newQueue(sp.QueueSize())
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.drain = make(chan struct{})
	go s.run(ctx)
	return s
}

// senderFor returns the function that makes the sender of a sink type, or
// nil.
func (m *Manager) senderFor(typ string) NewSender {
	if f := m.senders[typ]; f != nil {
		return f
	}
	switch typ {
	case config.SinkJSONL:
		return newJSONL
	case config.SinkSyslog:
		host := m.hostname
		return func(s Spec) (Sender, error) { return newSyslog(s, host) }
	}
	return nil
}

// formatFor returns the formatter of a record format, or nil.
func (m *Manager) formatFor(format string) Formatter {
	if f := m.formats[format]; f != nil {
		return f
	}
	if format == config.SinkFormatSandpit {
		return FormatSandpit
	}
	return nil
}

// sink is one running or disabled sink.
type sink struct {
	m    *Manager
	spec Spec
	// types are the event types of the sink, or nil for all types.
	types     map[string]bool
	newSender NewSender
	format    Formatter
	// q is the queue, or nil for a disabled sink.
	q *queue

	// cancel stops the worker. drain tells it to send what waits and
	// stop. done is closed when the worker ends (at once for a disabled
	// sink).
	cancel    context.CancelFunc
	drain     chan struct{}
	drainOnce sync.Once
	done      chan struct{}

	mu           sync.Mutex
	state        string
	delivered    uint64
	failed       uint64
	baseDropped  uint64 // the drops of the queues of earlier specs
	inflight     int
	lastError    string
	lastSuccess  time.Time
	failingSince time.Time
	lastAlert    time.Time
}

// offer puts an event in the queue when the sink wants it.
func (s *sink) offer(e events.Event) {
	if s.q == nil || s.types != nil && !s.types[e.Type] {
		return
	}
	s.q.push(e)
}

// stop stops the worker and waits for it. The worker puts the events that
// it did not send back in the queue.
func (s *sink) stop() {
	if s.cancel != nil {
		s.cancel()
	}
	<-s.done
}

// startDrain tells the worker to send the events that wait without the
// batch wait, and to stop when the queue is empty.
func (s *sink) startDrain() {
	if s.drain != nil {
		s.drainOnce.Do(func() { close(s.drain) })
	}
}

// status returns the state of the sink.
func (s *sink) status() Status {
	st := Status{
		Name:     s.spec.Name,
		Type:     s.spec.Type,
		Protocol: s.spec.OTLPProtocol(),
		Format:   s.spec.RecordFormat(),
		Types:    append([]string(nil), s.spec.Types...),
		Locked:   s.spec.Locked,
	}
	var queued int
	var dropped uint64
	if s.q != nil {
		queued, dropped = s.q.counts()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st.State, st.Delivered, st.Failed = s.state, s.delivered, s.failed
	st.Dropped = s.baseDropped + dropped
	st.Queued = queued + s.inflight
	st.LastError, st.LastSuccess = s.lastError, s.lastSuccess
	return st
}

// item is an event of a batch and its record.
type item struct {
	ev  events.Event
	rec Record
}

// run is the worker of the sink.
func (s *sink) run(ctx context.Context) {
	defer close(s.done)
	var sender Sender
	defer func() {
		if sender != nil {
			if err := sender.Close(); err != nil {
				s.m.log.Debug("event sinks: close of the sender failed", "sink", s.spec.Name, "error", cleanError(err))
			}
		}
	}()
	var batch []item
	backoff := s.m.t.minBackoff
	for {
		if len(batch) == 0 {
			evs, ok := s.next(ctx)
			if !ok {
				return
			}
			batch = s.encode(evs)
			s.setInflight(len(batch))
			if len(batch) == 0 {
				continue
			}
		}
		var err error
		if sender == nil {
			sender, err = s.newSender(s.spec)
			if err != nil {
				sender = nil
			}
		}
		if err == nil {
			recs := make([]Record, len(batch))
			for i, it := range batch {
				recs[i] = it.rec
			}
			var n int
			n, err = sender.Send(ctx, recs)
			if err == nil {
				n = len(batch)
			}
			n = min(max(n, 0), len(batch))
			if n > 0 {
				batch = batch[n:]
				s.succeed(n)
				backoff = s.m.t.minBackoff
			}
			s.setInflight(len(batch))
		}
		if err == nil {
			continue
		}
		if ctx.Err() != nil {
			s.giveBack(batch)
			return
		}
		s.fail(err)
		if !s.sleep(ctx, backoff) {
			s.giveBack(batch)
			return
		}
		backoff = min(2*backoff, s.m.t.maxBackoff)
	}
}

// next waits for events and returns the next batch. It returns false when
// the worker must stop: ctx ended, or the sink drains and its queue is
// empty.
func (s *sink) next(ctx context.Context) ([]events.Event, bool) {
	for {
		if n, _ := s.q.counts(); n > 0 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-s.drain:
			if n, _ := s.q.counts(); n == 0 {
				return nil, false
			}
		case <-s.q.ready:
		}
	}
	t := time.NewTimer(s.m.t.batchWait)
	defer t.Stop()
wait:
	for {
		if n, _ := s.q.counts(); n >= MaxBatch {
			break
		}
		select {
		case <-ctx.Done():
			return nil, false
		case <-s.drain:
			break wait
		case <-t.C:
			break wait
		case <-s.q.ready:
		}
	}
	return s.q.take(MaxBatch), true
}

// encode makes the records of a batch. An event with no record in the
// format of the sink is not in the result.
func (s *sink) encode(evs []events.Event) []item {
	out := make([]item, 0, len(evs))
	for _, e := range evs {
		body, ok := s.format(e)
		if !ok {
			continue
		}
		out = append(out, item{ev: e, rec: makeRecord(e, body)})
	}
	return out
}

// giveBack puts the events of a batch that the worker did not send back
// in the queue, for the next worker of the sink.
func (s *sink) giveBack(batch []item) {
	evs := make([]events.Event, len(batch))
	for i, it := range batch {
		evs[i] = it.ev
	}
	s.q.requeue(evs)
	s.setInflight(0)
}

// sleep waits d, and returns false when ctx ends first.
func (s *sink) sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (s *sink) setInflight(n int) {
	s.mu.Lock()
	s.inflight = n
	s.mu.Unlock()
}

// succeed records a send of n records that worked.
func (s *sink) succeed(n int) {
	s.mu.Lock()
	was := s.state
	s.state = StateOK
	s.delivered += uint64(n)
	s.lastSuccess = s.m.t.now()
	s.failingSince = time.Time{}
	s.mu.Unlock()
	if was == StateFailing {
		s.m.log.Info("event sinks: the sink works again", "sink", s.spec.Name)
	}
}

// fail records a send that failed, and sends the alert when the sink
// failed for long enough.
func (s *sink) fail(err error) {
	msg := cleanError(err)
	now := s.m.t.now()
	s.mu.Lock()
	was := s.state
	s.state = StateFailing
	s.failed++
	s.lastError = msg
	if s.failingSince.IsZero() {
		s.failingSince = now
	}
	failing := now.Sub(s.failingSince)
	alert := failing >= s.m.t.alertAfter && (s.lastAlert.IsZero() || now.Sub(s.lastAlert) >= s.m.t.alertEvery)
	if alert {
		s.lastAlert = now
	}
	s.mu.Unlock()
	if was != StateFailing {
		s.m.log.Warn("event sinks: a send to the sink failed; the sink tries again", "sink", s.spec.Name, "type", s.spec.Type, "error", msg)
	}
	if alert {
		s.m.log.Warn("event sinks: the sink failed for a long time", "sink", s.spec.Name, "for", failing.Round(time.Second).String())
		s.m.bus.Alert("", events.Alert{
			Kind:    events.AlertEventSink,
			Message: fmt.Sprintf("Sandpit could not send events to the event sink %q for %s: %s", s.spec.Name, minutes(failing), msg),
			Details: map[string]string{"sink": s.spec.Name, "type": s.spec.Type},
		})
	}
}

// minutes gives a duration as a number of whole minutes, for a message.
func minutes(d time.Duration) string {
	n := int(d / time.Minute)
	if n == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", n)
}

// FormatSandpit is the formatter of the sandpit format. Its record is the
// event as GET /v1/events gives it: an object with seq, time, type,
// sandbox and data. The data has only the fields that this package allows
// for the event type. It returns false for an event type that a sink
// cannot get.
func FormatSandpit(e events.Event) ([]byte, bool) {
	if !knownType(e.Type) {
		return nil, false
	}
	b, err := json.Marshal(struct {
		Seq     int64           `json:"seq"`
		Time    time.Time       `json:"time"`
		Type    string          `json:"type"`
		Sandbox string          `json:"sandbox,omitempty"`
		Data    json.RawMessage `json:"data"`
	}{e.Seq, e.Time.UTC(), e.Type, e.Sandbox, cleanData(e.Type, e.Data)})
	return b, err == nil
}

// makeRecord makes the record of an event from the JSON object that the
// formatter gave. A body that is too large, or that has a line break that
// json.Compact cannot remove, gives the short record of truncated.
func makeRecord(e events.Event, body []byte) Record {
	r := Record{Seq: e.Seq, Time: e.Time.UTC(), Type: e.Type, Sandbox: e.Sandbox, Severity: severity(e), JSON: body}
	if bytes.ContainsAny(body, "\r\n") {
		var c bytes.Buffer
		if err := json.Compact(&c, body); err != nil || bytes.ContainsAny(c.Bytes(), "\r\n") {
			r.JSON = truncated(r, len(body))
			return r
		}
		r.JSON = c.Bytes()
	}
	if len(r.JSON) > MaxRecord {
		r.JSON = truncated(r, len(r.JSON))
	}
	return r
}

// truncated returns the short record that replaces a record of size bytes
// that a sink cannot send: the seq, time, type and sandbox of the event,
// "truncated": true and the size.
func truncated(r Record, size int) []byte {
	b, err := json.Marshal(struct {
		Seq       int64     `json:"seq"`
		Time      time.Time `json:"time"`
		Type      string    `json:"type"`
		Sandbox   string    `json:"sandbox,omitempty"`
		Truncated bool      `json:"truncated"`
		Size      int       `json:"size"`
	}{r.Seq, r.Time, cleanText(r.Type, 64), cleanText(r.Sandbox, 128), true, size})
	if err != nil {
		return []byte(`{"truncated":true}`)
	}
	return b
}

// severity returns the severity of an event.
func severity(e events.Event) Severity {
	switch e.Type {
	case events.TypeAlert:
		var kind string
		switch a := e.Data.(type) {
		case events.Alert:
			kind = a.Kind
		case *events.Alert:
			if a != nil {
				kind = a.Kind
			}
		}
		if kind == events.AlertCredentialMisuse || kind == events.AlertOrgPolicy {
			return SeverityError
		}
		return SeverityWarning
	case events.TypeNetworkDecision:
		var decision string
		switch r := e.Data.(type) {
		case audit.Record:
			decision = r.Decision
		case *audit.Record:
			if r != nil {
				decision = r.Decision
			}
		}
		if decision == "deny" {
			return SeverityNotice
		}
	}
	return SeverityInfo
}

// cleanError returns the text of err for a status, a log or an alert.
func cleanError(err error) string {
	return cleanText(err.Error(), maxErrorText)
}

// cleanText makes text safe to show: it replaces control characters, bidi
// controls and bad UTF-8 with spaces. It cuts the text to at most max
// bytes and then adds "..." to show the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == ' ' || r == ' ' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
