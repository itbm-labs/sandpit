package gateway

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// TestMisuseRecordsHaveNoValue checks that no audit record, event, alert or
// log line has a secret value or a placeholder that the guest put in the
// path or the host of a request (review finding: the credential-misuse
// record kept the path and the host with the real value).
func TestMisuseRecordsHaveNoValue(t *testing.T) {
	var logBuf safeBuffer
	h := newHarness(t, "default: allow-all\nrules:\n  - deny: network\n    id: deny-denied\n    hosts: [\"denied.example\"]\n",
		func(h *harness, o *Options) { o.Logger = newTestLogger(&logBuf) })
	evs, stop := h.bus.Subscribe(events.Filter{})
	var mu sync.Mutex
	var seen []string
	var alerts []events.Alert
	done := make(chan struct{})
	go func() {
		defer close(done)
		for e := range evs {
			b, err := json.Marshal(e)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			seen = append(seen, string(b))
			if a, ok := e.Data.(events.Alert); ok {
				alerts = append(alerts, a)
			}
			mu.Unlock()
		}
	}()
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	h.upstreamTLS(ipGitHubAPI, http.HandlerFunc(echo), "api.github.com")
	c := h.proxyClient()
	ph := placeholder(h.sb, "github")
	lower := strings.ToLower(realGitHub)
	escaped := strings.Replace(realGitHub, "_", "%5F", 1)

	type check struct {
		name   string
		url    string // a forward proxy request
		raw    string // or a transparent request to ipPlain:80
		status int
		host   string // the host of the record
		path   string // the path of the record
		misuse bool
	}
	checks := []check{
		{name: "real value in the path", url: "http://plain.example/steal/" + realGitHub + "/x", status: 403, host: "plain.example", path: "/steal/[redacted]/x", misuse: true},
		{name: "placeholder in the path", url: "http://plain.example/steal/" + ph, status: 403, host: "plain.example", path: "/steal/[redacted]", misuse: true},
		// An escaped value cannot be cut out of the path, so the whole
		// path goes.
		{name: "escaped real value", url: "http://plain.example/steal/" + escaped, status: 403, host: "plain.example", path: "[redacted]", misuse: true},
		// A path has a case, so this is no misuse, but the record has no
		// value either.
		{name: "real value in another case", url: "http://plain.example/case/" + lower, status: 200, host: "plain.example", path: "/case/[redacted]"},
		{name: "real value in a host label", url: "http://" + lower + ".plain.example/x", status: 403, host: "[redacted].plain.example", path: "/x", misuse: true},
		{name: "transparent path", raw: "GET /t/" + realGitHub + " HTTP/1.1\r\nHost: plain.example\r\nConnection: close\r\n\r\n", status: 403, host: "plain.example", path: "/t/[redacted]", misuse: true},
		{name: "transparent host label", raw: "GET /t HTTP/1.1\r\nHost: " + lower + ".plain.example\r\nConnection: close\r\n\r\n", status: 403, host: "[redacted].plain.example", path: "/t", misuse: true},
		{name: "denied by a rule", url: "http://denied.example/d/" + realGitHub, status: 403, host: "denied.example", path: "/d/[redacted]"},
		// The value goes to the host that owns it: no misuse, but the
		// record has no value either.
		{name: "allowed request to the bound host", url: "https://api.github.com/own/" + realGitHub, status: 200, host: "api.github.com", path: "/own/[redacted]"},
	}
	for _, ck := range checks {
		var resp *http.Response
		if ck.raw != "" {
			conn := h.open(ipPlain + ":80")
			resp, _ = rawRequest(t, conn, bufio.NewReader(conn), ck.raw)
		} else {
			resp, _ = get(t, c, "GET", ck.url, nil, nil)
		}
		if resp.StatusCode != ck.status {
			t.Errorf("%s: status %d, want %d", ck.name, resp.StatusCode, ck.status)
		}
	}
	for _, ck := range checks {
		h.waitRecord(ck.name, func(r audit.Record) bool {
			return r.Host == ck.host && r.Path == ck.path && (r.Kind == audit.KindCredentialMisuse) == ck.misuse
		})
	}
	m := h.waitRecord("misuse in a host label", func(r audit.Record) bool {
		return r.Kind == audit.KindCredentialMisuse && r.Host == "[redacted].plain.example" && r.Path == "/x"
	})
	if m.Reason != "credential misuse: the real value of service github in the request url to [redacted].plain.example:80" {
		t.Errorf("reason %q", m.Reason)
	}

	if err := h.log.Close(); err != nil {
		t.Fatal(err)
	}
	stop()
	<-done
	file, err := os.ReadFile(filepath.Join(h.dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	hostAlerts := 0
	for _, a := range alerts {
		if a.Kind != events.AlertCredentialMisuse || !strings.HasSuffix(a.Details["host"], "plain.example") {
			t.Errorf("alert %+v", a)
		}
		if a.Details["host"] == "[redacted].plain.example" && strings.HasSuffix(a.Message, "to [redacted].plain.example:80") {
			hostAlerts++
		}
	}
	if len(alerts) != 6 || hostAlerts != 2 {
		t.Errorf("%d alerts, %d for a host label; want 6 and 2: %+v", len(alerts), hostAlerts, alerts)
	}
	texts := map[string]string{
		"audit.jsonl": string(file),
		"events":      strings.Join(seen, "\n"),
		"log":         logBuf.String(),
		"records":     fmt.Sprintf("%+v", h.records(func(audit.Record) bool { return true })),
	}
	if !strings.Contains(texts["events"], `"type":"network.decision"`) || !strings.Contains(texts["log"], "credential misuse blocked") {
		t.Fatalf("no events or no log:\n%s\n%s", texts["events"], texts["log"])
	}
	for what, s := range texts {
		ls := strings.ToLower(s)
		for _, v := range []string{realGitHub, ph, escaped, realAnthropic, placeholder(h.sb, "anthropic")} {
			if strings.Contains(ls, strings.ToLower(v)) {
				t.Errorf("%s has %q:\n%s", what, v, s)
			}
		}
	}
}

// TestMisuseFlood checks that a guest cannot fill the audit log, the daemon
// log and the event stream with blocked credentials: after the first ones,
// one summary counts them. The end of the sandbox writes the summary.
func TestMisuseFlood(t *testing.T) {
	var logBuf safeBuffer
	h := newHarness(t, "default: allow-all\n", func(h *harness, o *Options) { o.Logger = newTestLogger(&logBuf) })
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	evs, stop := h.bus.Subscribe(events.Filter{})
	c := h.proxyClient()
	const total = 100
	for i := range total {
		resp, _ := get(t, c, "GET", fmt.Sprintf("http://plain.example/%d", i), nil, map[string]string{"X-Api-Key": placeholder(h.sb, "github")})
		if resp.StatusCode != 403 {
			t.Fatalf("request %d: status %d", i, resp.StatusCode)
		}
	}
	misuse := func(r audit.Record) bool { return r.Kind == audit.KindCredentialMisuse }
	h.waitRecord("misuse", misuse)
	full := len(h.records(misuse))
	if full == 0 || full > 25 {
		t.Fatalf("%d records", full)
	}
	h.gw.Forget(h.sb.ID)
	r := h.waitRecord("summary", func(r audit.Record) bool { return misuse(r) && strings.Contains(r.Reason, "more requests") })
	if want := fmt.Sprintf("blocked %d more requests", total-full); !strings.Contains(r.Reason, want) ||
		!strings.Contains(r.Reason, "Services: github. Hosts: plain.example.") ||
		r.Sandbox != sandboxName || r.Host != "plain.example" || r.Port != 80 || r.Count != total-full || r.Decision != "deny" || r.RuleID != ruleCredentialMisuse {
		t.Fatalf("summary %+v, want %q", r, want)
	}
	stop()
	alerts := 0
	var last events.Alert
	for e := range evs {
		if a, ok := e.Data.(events.Alert); ok {
			alerts++
			last = a
		}
	}
	if alerts != full+1 || last.Kind != events.AlertCredentialMisuse || !strings.Contains(last.Message, "more requests") || last.Details["service"] != "github" {
		t.Fatalf("%d alerts, want %d; the last one is %+v", alerts, full+1, last)
	}
	if n := strings.Count(logBuf.String(), "credential misuse blocked"); n != full+1 {
		t.Fatalf("%d log lines, want %d", n, full+1)
	}
}

// TestFlushRecords checks that the end of the daemon writes the counts of all
// sandboxes: of the blocked credentials and of the other records.
func TestFlushRecords(t *testing.T) {
	setAuditLimits(t, 1, 1, 100)
	auditLimits.Window = time.Hour
	h := newHarness(t, "default: allow-all\nrules:\n  - deny: network\n    hosts: [denied.example]\n")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	c := h.proxyClient()
	const total = 30
	for range total {
		for _, u := range []string{"http://plain.example/x", "http://denied.example/x"} {
			if resp, _ := get(t, c, "GET", u, nil, map[string]string{"X-Api-Key": placeholder(h.sb, "github")}); resp.StatusCode != 403 {
				t.Fatalf("%s: status %d", u, resp.StatusCode)
			}
		}
	}
	h.gw.FlushRecords()
	for _, host := range []string{"plain.example", "denied.example"} {
		is := func(r audit.Record) bool { return r.Host == host }
		waitCounted(t, h, total, is)
		if recs := h.records(is); recs[len(recs)-1].Count == 0 {
			t.Errorf("no summary for %s", host)
		}
	}
}

// switchStore fails each read after fail is set, like a keychain that stops
// answering.
type switchStore struct {
	secrets.Store
	fail atomic.Bool
}

func (s *switchStore) Get(scope, name string) ([]byte, error) {
	if s.fail.Load() {
		return nil, errors.New("the keychain did not answer in time")
	}
	return s.Store.Get(scope, name)
}

// TestScrubUsesInjectedValues checks that the response is scrubbed of the
// value that the request got, when the store fails or the value changes
// while the request runs (review finding: the scrub read the store again,
// and skipped all values when the read failed).
func TestScrubUsesInjectedValues(t *testing.T) {
	var st *switchStore
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		st = &switchStore{Store: h.store}
		o.Injector = credentials.NewInjector(st)
	})
	var change atomic.Value
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fn, _ := change.Load().(func()); fn != nil {
			fn()
		}
		w.Header().Set("X-Echo", r.Header.Get("X-Api-Key"))
		_, _ = io.WriteString(w, "your key is "+r.Header.Get("X-Api-Key"))
	}), "api.anthropic.com")
	c := h.client(false)
	ph := placeholder(h.sb, "anthropic")
	for _, tc := range []struct {
		name string
		fn   func()
	}{
		{"store fails", func() { st.fail.Store(true) }},
		{"value changes", func() {
			st.fail.Store(false)
			if err := h.store.Set(secrets.ScopeGlobal, "anthropic", []byte("sk-ant-api03-NEWNEWNEWNEWNEWNEW")); err != nil {
				t.Error(err)
			}
		}},
	} {
		if err := h.store.Set(secrets.ScopeGlobal, "anthropic", []byte(realAnthropic)); err != nil {
			t.Fatal(err)
		}
		st.fail.Store(false)
		change.Store(tc.fn)
		resp, body := get(t, c, "GET", "https://api.anthropic.com/v1/models", nil, map[string]string{"X-Api-Key": ph})
		if resp.StatusCode != 200 || body != "your key is "+ph || resp.Header.Get("X-Echo") != ph {
			t.Errorf("%s: guest gets %d %q %q", tc.name, resp.StatusCode, resp.Header.Get("X-Echo"), body)
		}
		if strings.Contains(body, realAnthropic) || strings.Contains(resp.Header.Get("X-Echo"), realAnthropic) {
			t.Fatalf("%s: the real value reached the guest", tc.name)
		}
	}
}
