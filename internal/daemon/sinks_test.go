package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/sinks"
)

// fakeSinkOrg is an organisation policy for the event sinks.
type fakeSinkOrg struct {
	mu sync.Mutex
	st orgpolicy.Status
	c  *orgpolicy.Constraints
}

func (f *fakeSinkOrg) Current() (*orgpolicy.Bundle, orgpolicy.Status) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return nil, f.st
}

func (f *fakeSinkOrg) Constraints() *orgpolicy.Constraints {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.c
}

func (f *fakeSinkOrg) set(st orgpolicy.Status, c *orgpolicy.Constraints) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.st, f.c = st, c
}

// sinkLogBuffer is a log buffer that is safe for concurrent use.
type sinkLogBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *sinkLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *sinkLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// sinkSettings holds settings that a test can change.
type sinkSettings struct {
	mu sync.Mutex
	s  config.Settings
}

func (s *sinkSettings) get() config.Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.s
}

func (s *sinkSettings) set(sinks ...config.EventSink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.s.EventSinks = sinks
}

// sinkNames returns "name" or "name(locked)" for each sink, in order.
func sinkNames(st []sinks.Status) string {
	var out []string
	for _, s := range st {
		n := s.Name
		if s.Locked {
			n += "(locked)"
		}
		out = append(out, n)
	}
	return strings.Join(out, " ")
}

// waitSinks waits until the names of the sinks are want.
func waitSinks(t *testing.T, es *eventSinks, want string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		got := sinkNames(es.SinkStatus())
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("sinks %q, want %q", got, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitFile waits until the file at path holds text.
func waitFile(t *testing.T, path, text string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(path)
		if strings.Contains(string(b), text) {
			return string(b)
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not hold %q; it has %q", path, text, b)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func jsonlSink(name, path string) config.EventSink {
	return config.EventSink{Name: name, Type: config.SinkJSONL, Path: path}
}

func TestEventSinksSettingsAndOrg(t *testing.T) {
	dir := t.TempDir()
	bus := events.NewBus(100)
	settings := &sinkSettings{}
	settings.set(jsonlSink("file", filepath.Join(dir, "file.jsonl")), jsonlSink("siem", filepath.Join(dir, "user-siem.jsonl")))
	var logs sinkLogBuffer
	es, err := newEventSinks(sinkOptions{Bus: bus, Store: secrets.NewMemory(), Settings: settings.get, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer es.close()
	waitSinks(t, es, "file siem")

	// The organisation sinks come first and are locked. The organisation
	// sink siem replaces the sink of the settings.
	org := &fakeSinkOrg{}
	org.set(orgpolicy.Status{State: orgpolicy.StateActive, Name: "acme", Serial: 7}, &orgpolicy.Constraints{Sinks: []config.EventSink{
		jsonlSink("siem", filepath.Join(dir, "org-siem.jsonl")),
		jsonlSink("audit", filepath.Join(dir, "audit.jsonl")),
	}})
	es.setOrg(org)
	waitSinks(t, es, "siem(locked) audit(locked) file")
	if !strings.Contains(logs.String(), `"sinks":["siem"]`) {
		t.Errorf("the log does not name the replaced sink:\n%s", logs.String())
	}
	if m := es.ocsfMeta(); m.OrgPolicy != "acme" || m.OrgSerial != 7 || m.Version == "" {
		t.Errorf("OCSF meta %+v", m)
	}

	bus.Alert("", events.Alert{Kind: events.AlertEventSink, Message: "first alert"})
	for _, f := range []string{"org-siem.jsonl", "audit.jsonl", "file.jsonl"} {
		waitFile(t, filepath.Join(dir, f), "first alert")
	}
	if _, err := os.Stat(filepath.Join(dir, "user-siem.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the replaced sink of the settings wrote its file: %v", err)
	}

	// A bundle that is not valid keeps the sinks of the last valid
	// bundle.
	org.set(orgpolicy.Status{State: orgpolicy.StateInvalid}, &orgpolicy.Constraints{Closed: "the signature is not valid"})
	es.apply()
	waitSinks(t, es, "siem(locked) audit(locked) file")
	if m := es.ocsfMeta(); m.OrgPolicy != "" {
		t.Errorf("OCSF meta of a bundle that is not valid %+v", m)
	}

	// An org.policy event applies the change: with no bundle, the
	// organisation sinks stop and the sink of the settings runs again.
	org.set(orgpolicy.Status{State: orgpolicy.StateNone}, nil)
	bus.Publish(events.Event{Type: events.TypeOrgPolicy, Data: events.OrgPolicyEvent{State: string(orgpolicy.StateNone)}})
	waitSinks(t, es, "file siem")

	// A reload of the settings applies the new list.
	settings.set(jsonlSink("other", filepath.Join(dir, "other.jsonl")))
	es.apply()
	waitSinks(t, es, "other")
	bus.Alert("", events.Alert{Kind: events.AlertEventSink, Message: "second alert"})
	waitFile(t, filepath.Join(dir, "other.jsonl"), "second alert")
}

func TestEventSinksCloseSendsWaitingEvents(t *testing.T) {
	dir := t.TempDir()
	bus := events.NewBus(100)
	settings := &sinkSettings{}
	settings.set(jsonlSink("file", filepath.Join(dir, "file.jsonl")))
	es, err := newEventSinks(sinkOptions{Bus: bus, Store: secrets.NewMemory(), Settings: settings.get})
	if err != nil {
		t.Fatal(err)
	}
	waitSinks(t, es, "file")
	bus.Alert("", events.Alert{Kind: events.AlertEventSink, Message: "last alert"})
	// Close sends the event at once, without the batch wait of 1
	// second.
	start := time.Now()
	es.close()
	if d := time.Since(start); d > sinkCloseTimeout {
		t.Errorf("close took %v", d)
	}
	b, err := os.ReadFile(filepath.Join(dir, "file.jsonl"))
	if err != nil || !strings.Contains(string(b), "last alert") {
		t.Errorf("file after close = %q, %v", b, err)
	}
	// A change after close does nothing.
	settings.set()
	es.apply()
	if got := sinkNames(es.SinkStatus()); got != "file" {
		t.Errorf("sinks after close %q", got)
	}
}

// TestStopSendsSummaries checks that the sinks get the summary records that the
// daemon writes when it stops, so that a SIEM has the same counts as the local
// log.
func TestStopSendsSummaries(t *testing.T) {
	useFileSecrets(t)
	p := testPaths(t)
	file := filepath.Join(t.TempDir(), "sink.jsonl")
	if err := os.MkdirAll(filepath.Dir(p.SettingsFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.SettingsFile(), fmt.Appendf(nil, "event_sinks:\n  - name: file\n    type: jsonl\n    path: %q\n    types: [network.decision]\n", file), 0o600); err != nil {
		t.Fatal(err)
	}
	var gw *gateway.Gateway
	old := newGateway
	newGateway = func(o gateway.Options) (g *gateway.Gateway, err error) {
		g, err = old(o)
		gw = g
		return g, err
	}
	t.Cleanup(func() { newGateway = old })
	stop := startDaemon(t, p)

	// The policy denies the queries of the guest.
	const total = 40
	q := new(dns.Msg)
	q.SetQuestion("blocked.example.", dns.TypeA)
	msg, err := q.Pack()
	if err != nil {
		t.Fatal(err)
	}
	sb := &gateway.Sandbox{ID: "abcdef012345", Name: "box"}
	for range total {
		guest, conn := net.Pipe()
		go gw.HandleStream(context.Background(), sb, helperproto.StreamHeader{Type: helperproto.TypeDNS, Transport: "udp"}, conn)
		_ = guest.SetDeadline(time.Now().Add(20 * time.Second))
		if err := helperproto.WriteFrame(guest, msg); err != nil {
			t.Fatal(err)
		}
		if _, err := helperproto.ReadFrame(guest); err != nil {
			t.Fatal(err)
		}
		guest.Close()
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}

	// count returns the queries that the records of a file stand for, and the
	// number of summary records.
	count := func(path string, record func([]byte) audit.Record) (queries, summaries int) {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for line := range bytes.Lines(b) {
			r := record(line)
			if r.Host != "blocked.example" {
				t.Errorf("%s: line %s", path, line)
			}
			queries += max(r.Count, 1)
			summaries += min(r.Count, 1)
		}
		return queries, summaries
	}
	local, sums := count(p.AuditLog(), func(line []byte) (r audit.Record) {
		if err := json.Unmarshal(line, &r); err != nil {
			t.Fatal(err)
		}
		return r
	})
	if local != total || sums == 0 {
		t.Errorf("the audit log has %d queries and %d summaries, want %d queries", local, sums, total)
	}
	sent, sums := count(file, func(line []byte) audit.Record {
		var e struct{ Data audit.Record }
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		return e.Data
	})
	if sent != total || sums == 0 {
		t.Errorf("the sink has %d queries and %d summaries, want %d queries", sent, sums, total)
	}
}

func TestEventSinksCredential(t *testing.T) {
	store := secrets.NewMemory()
	bus := events.NewBus(100)
	es, err := newEventSinks(sinkOptions{Bus: bus, Store: store, Settings: func() config.Settings { return config.Settings{} }})
	if err != nil {
		t.Fatal(err)
	}
	defer es.close()
	if err := es.SetSinkCredential("web", map[string]string{"Authorization": "Bearer sk-daemon-secret"}); err != nil {
		t.Fatal(err)
	}
	b, err := store.Get(secrets.ScopeSystem, "sink-web")
	if err != nil {
		t.Fatal(err)
	}
	h, err := sinks.DecodeCredential(b)
	if err != nil || h["Authorization"] != "Bearer sk-daemon-secret" {
		t.Errorf("stored credential %v, %v", h, err)
	}
	if err := es.SetSinkCredential("web", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(secrets.ScopeSystem, "sink-web"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("credential after the remove: %v", err)
	}
	err = es.SetSinkCredential("web", map[string]string{"Authorization": "Bearer sk-daemon-secret\n"})
	if err == nil || strings.Contains(err.Error(), "sk-daemon-secret") {
		t.Errorf("error of a bad value %v", err)
	}
}

// TestEventSinksHTTP checks the senders and the formats of the daemon: an
// http sink with the ocsf format sends OCSF records with the credential
// headers of the secret store.
func TestEventSinksHTTP(t *testing.T) {
	type request struct {
		auth, contentType string
		body              []byte
	}
	got := make(chan request, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- request{auth: r.Header.Get("Authorization"), contentType: r.Header.Get("Content-Type"), body: b}
	}))
	defer srv.Close()

	store := secrets.NewMemory()
	bus := events.NewBus(100)
	settings := &sinkSettings{}
	settings.set(config.EventSink{Name: "web", Type: config.SinkHTTP, Endpoint: srv.URL + "/ingest", Format: config.SinkFormatOCSF, Types: []string{events.TypeAlert}})
	var logs sinkLogBuffer
	es, err := newEventSinks(sinkOptions{Bus: bus, Store: store, Settings: settings.get, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer es.close()
	if err := es.SetSinkCredential("web", map[string]string{"Authorization": "Bearer sk-http-secret"}); err != nil {
		t.Fatal(err)
	}
	bus.Alert("", events.Alert{Kind: events.AlertEventSink, Message: "to the collector"})
	var r request
	select {
	case r = <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("the collector got no request")
	}
	if r.auth != "Bearer sk-http-secret" || r.contentType != "application/x-ndjson" {
		t.Errorf("request headers %q %q", r.auth, r.contentType)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(r.body), &rec); err != nil {
		t.Fatalf("body %q: %v", r.body, err)
	}
	if _, ok := rec["class_uid"]; !ok || !strings.Contains(string(r.body), "to the collector") {
		t.Errorf("record %s is not an OCSF record of the alert", r.body)
	}
	if st := es.SinkStatus(); len(st) != 1 || st[0].State != sinks.StateOK {
		t.Errorf("status %+v", st)
	}
	if strings.Contains(logs.String(), "sk-http-secret") {
		t.Errorf("the log holds the credential:\n%s", logs.String())
	}
}

// TestEventSinksCredentialOwner checks that the credential of a sink of
// the settings never goes to the endpoint of an organisation sink with
// the same name, and that the credential of the organisation sink never
// goes to the endpoint of the sink of the settings.
func TestEventSinksCredentialOwner(t *testing.T) {
	type request struct{ auth, body string }
	collector := func() (*httptest.Server, chan request) {
		ch := make(chan request, 64)
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			ch <- request{auth: r.Header.Get("Authorization"), body: string(b)}
		}))
		t.Cleanup(srv.Close)
		return srv, ch
	}
	userSrv, userGot := collector()
	orgSrv, orgGot := collector()
	// alert sends an alert with the message msg, and returns the
	// Authorization header of the request with msg at the collector ch.
	bus := events.NewBus(100)
	alert := func(ch chan request, msg string) string {
		t.Helper()
		bus.Alert("", events.Alert{Kind: events.AlertEventSink, Message: msg})
		deadline := time.After(10 * time.Second)
		for {
			select {
			case r := <-ch:
				if strings.Contains(r.body, msg) {
					return r.auth
				}
			case <-deadline:
				t.Fatalf("the collector got no request with %q", msg)
			}
		}
	}
	store := secrets.NewMemory()
	stored := func(name string) string {
		t.Helper()
		b, err := store.Get(secrets.ScopeSystem, name)
		if errors.Is(err, secrets.ErrNotFound) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		h, err := sinks.DecodeCredential(b)
		if err != nil {
			t.Fatal(err)
		}
		return h["Authorization"]
	}

	settings := &sinkSettings{}
	settings.set(config.EventSink{Name: "siem", Type: config.SinkHTTP, Endpoint: userSrv.URL + "/ingest", Types: []string{events.TypeAlert}})
	var logs sinkLogBuffer
	es, err := newEventSinks(sinkOptions{Bus: bus, Store: store, Settings: settings.get, Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer es.close()
	waitSinks(t, es, "siem")
	const userToken, orgToken = "Bearer sk-user-personal", "Bearer sk-org-collector"
	if err := es.SetSinkCredential("siem", map[string]string{"Authorization": userToken}); err != nil {
		t.Fatal(err)
	}
	if got := alert(userGot, "alert one"); got != userToken {
		t.Errorf("the sink of the settings sent %q", got)
	}

	// The organisation sink siem replaces the sink of the settings. It
	// does not get the credential of the sink of the settings.
	org := &fakeSinkOrg{}
	org.set(orgpolicy.Status{State: orgpolicy.StateActive, Name: "acme", Serial: 1}, &orgpolicy.Constraints{Sinks: []config.EventSink{
		{Name: "siem", Type: config.SinkHTTP, Endpoint: orgSrv.URL + "/org", Types: []string{events.TypeAlert}},
	}})
	es.setOrg(org)
	waitSinks(t, es, "siem(locked)")
	if got := alert(orgGot, "alert two"); got != "" {
		t.Errorf("the organisation endpoint got the credential of the sink of the settings: %q", got)
	}

	// While the organisation sink has the name, a credential is the
	// credential of the organisation sink. The credential of the sink of
	// the settings stays.
	if err := es.SetSinkCredential("siem", map[string]string{"Authorization": orgToken}); err != nil {
		t.Fatal(err)
	}
	if got := alert(orgGot, "alert three"); got != orgToken {
		t.Errorf("the organisation sink sent %q", got)
	}
	if got := stored("sink-siem"); got != userToken {
		t.Errorf("the credential of the sink of the settings is %q", got)
	}
	if got := stored("org-sink-siem"); got != orgToken {
		t.Errorf("the credential of the organisation sink is %q", got)
	}

	// With no bundle, the sink of the settings runs again with its own
	// credential, not with the credential of the organisation sink.
	org.set(orgpolicy.Status{State: orgpolicy.StateNone}, nil)
	es.apply()
	waitSinks(t, es, "siem")
	if got := alert(userGot, "alert four"); got != userToken {
		t.Errorf("the sink of the settings sent %q after the organisation sink stopped", got)
	}

	// A remove removes the credential of the sink that has the name now.
	if err := es.SetSinkCredential("siem", nil); err != nil {
		t.Fatal(err)
	}
	if got := alert(userGot, "alert five"); got != "" {
		t.Errorf("the sink of the settings sent %q after the remove", got)
	}
	if stored("sink-siem") != "" || stored("org-sink-siem") != orgToken {
		t.Errorf("after the remove: settings %q, organisation %q", stored("sink-siem"), stored("org-sink-siem"))
	}
	// When no sink has the name, a remove removes both credentials.
	settings.set()
	es.apply()
	waitSinks(t, es, "")
	if err := es.SetSinkCredential("siem", nil); err != nil {
		t.Fatal(err)
	}
	if stored("sink-siem") != "" || stored("org-sink-siem") != "" {
		t.Errorf("after the remove with no sink: settings %q, organisation %q", stored("sink-siem"), stored("org-sink-siem"))
	}
	for _, v := range []string{userToken, orgToken} {
		if strings.Contains(logs.String(), v) {
			t.Errorf("the log holds a credential:\n%s", logs.String())
		}
	}
}
