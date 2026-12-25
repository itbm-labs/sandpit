package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
)

// ocsfLine is the part of an OCSF record that the tests read.
type ocsfLine struct {
	ClassUID   int    `json:"class_uid"`
	ActivityID int    `json:"activity_id"`
	Time       int64  `json:"time"`
	StatusID   int    `json:"status_id"`
	ActionID   int    `json:"action_id"`
	Message    string `json:"message"`
	Metadata   struct {
		Version   string `json:"version"`
		Sequence  int64  `json:"sequence"`
		EventCode string `json:"event_code"`
		LogName   string `json:"log_name"`
		Product   struct {
			Name string `json:"name"`
		} `json:"product"`
	} `json:"metadata"`
	SrcEndpoint *struct {
		Name string `json:"name"`
	} `json:"src_endpoint"`
	DstEndpoint *struct {
		Hostname string `json:"hostname"`
	} `json:"dst_endpoint"`
	Policy *struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	} `json:"policy"`
	Unmapped struct {
		Sandpit map[string]any `json:"sandpit"`
	} `json:"unmapped"`
}

// getOCSFLog gets GET /v1/policy/log/ocsf and returns the records.
func getOCSFLog(t *testing.T, h *harness, query string) []ocsfLine {
	t.Helper()
	resp, body := h.do("GET", "/v1/policy/log/ocsf"+query, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d: %s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != ndjson {
		t.Fatalf("Content-Type %q", ct)
	}
	var out []ocsfLine
	for _, line := range strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") {
		if line == "" {
			continue
		}
		var l ocsfLine
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			t.Fatalf("line %q: %v", line, err)
		}
		out = append(out, l)
	}
	return out
}

func TestPolicyLogOCSF(t *testing.T) {
	org := &fakeOrg{st: orgpolicy.Status{State: orgpolicy.StateActive, Name: "acme", Serial: 9}}
	h := newHarness(t, func(o *Options) { o.Org = org })
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "sb1"})
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	h.aud.Write(audit.Record{Time: base, Sandbox: "sb1", Host: "a.com", Port: 443, PathType: audit.PathForward, Decision: "allow", RuleID: "r-1"})
	h.aud.Write(audit.Record{Time: base.Add(time.Minute), Sandbox: "sb1", Host: "b.com", Port: 443, PathType: audit.PathTCP,
		Decision: "deny", RuleID: "org-no-b", Reason: "no rule"})
	h.aud.Write(audit.Record{Time: base.Add(2 * time.Minute), Sandbox: "sb2", Host: "c.com", Port: 443, PathType: audit.PathIntercepted,
		Decision: "allow", RuleID: "r-2", Method: "GET", Path: "/x?token=secret-value", Status: 200})
	h.aud.Write(audit.Record{Time: base.Add(3 * time.Minute), Sandbox: "sb2", Host: "d.com", Port: 53, PathType: audit.PathDNS,
		Decision: "deny", RuleID: "preset:default-deny"})

	all := getOCSFLog(t, h, "")
	if len(all) != 4 {
		t.Fatalf("%d records, want 4", len(all))
	}
	for i, want := range []int{4001, 4001, 4002, 4003} {
		if all[i].ClassUID != want {
			t.Errorf("record %d: class %d, want %d", i, all[i].ClassUID, want)
		}
		if all[i].Metadata.Version != "1.10.0" || all[i].Metadata.Product.Name != "Sandpit" || all[i].Metadata.LogName != "policy-log" {
			t.Errorf("record %d: metadata %+v", i, all[i].Metadata)
		}
		if i > 0 && all[i].Time < all[i-1].Time {
			t.Error("the records are not oldest first")
		}
	}
	if p := all[1].Policy; p == nil || p.Name != "acme" || p.Version != "9" {
		t.Errorf("org rule policy %+v", p)
	}
	if p := all[0].Policy; p == nil || p.Name != "local" {
		t.Errorf("local rule policy %+v", p)
	}
	_, body := h.do("GET", "/v1/policy/log/ocsf", nil)
	if strings.Contains(string(body), "secret-value") {
		t.Errorf("the export has the query of a path: %s", body)
	}

	tests := []struct {
		query string
		hosts []string
	}{
		{"?decision=deny", []string{"b.com", ""}},
		{"?sandbox=0123456789ab", []string{"a.com", "b.com"}},
		{"?limit=1", []string{""}},
		{"?limit=0", []string{"a.com", "b.com", "c.com", ""}},
		{"?limit=1000000", []string{"a.com", "b.com", "c.com", ""}},
		{"?since=" + url.QueryEscape(base.Add(time.Minute).Format(time.RFC3339)) + "&until=" +
			url.QueryEscape(base.Add(2*time.Minute).Format(time.RFC3339)), []string{"b.com", "c.com"}},
		{"?until=" + url.QueryEscape(base.Add(-time.Hour).Format(time.RFC3339)), nil},
	}
	for _, tt := range tests {
		got := getOCSFLog(t, h, tt.query)
		var hosts []string
		for _, l := range got {
			host := ""
			if l.DstEndpoint != nil {
				host = l.DstEndpoint.Hostname
			}
			hosts = append(hosts, host)
		}
		if strings.Join(hosts, ",") != strings.Join(tt.hosts, ",") {
			t.Errorf("%s: hosts %q, want %q", tt.query, hosts, tt.hosts)
		}
	}

	for _, q := range []string{
		"?limit=-1",
		"?decision=ask",
		"?since=" + url.QueryEscape(base.Format(time.RFC3339)) + "&until=" + url.QueryEscape(base.Add(-time.Second).Format(time.RFC3339)),
	} {
		h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/policy/log/ocsf"+q, nil)
	}
}

// ocsfStream reads the lines of an OCSF event stream. Empty lines (the
// keep-alive) come as "".
func ocsfStream(t *testing.T, client *http.Client, u string, hdr ...string) (*http.Response, <-chan string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := client.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); resp.Body.Close() })
	ch := make(chan string, 64)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			ch <- sc.Text()
		}
	}()
	return resp, ch
}

// nextRecord returns the next record of a stream, after the keep-alive
// lines.
func nextRecord(t *testing.T, ch <-chan string) ocsfLine {
	t.Helper()
	timeout := time.After(30 * time.Second)
	for {
		select {
		case line, ok := <-ch:
			if !ok {
				t.Fatal("the stream ended")
			}
			if line == "" {
				continue
			}
			var l ocsfLine
			if err := json.Unmarshal([]byte(line), &l); err != nil {
				t.Fatalf("line %q: %v", line, err)
			}
			return l
		case <-timeout:
			t.Fatal("no record in time")
		}
	}
}

func TestEventsOCSF(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	h.bus.Publish(events.Event{Type: events.TypeOperation})
	e1 := h.bus.Publish(events.Event{Type: events.TypeSandboxState, Sandbox: "box",
		Data: map[string]string{"id": "0123456789ab", "name": "box", "state": "running"}})
	// An unknown type gives no record.
	h.bus.Publish(events.Event{Type: "secret.thing", Sandbox: "box", Data: map[string]string{"value": "secret-value"}})
	e3 := h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "box", Data: events.Alert{Kind: "git-config", Message: "hook"}})

	resp, ch := ocsfStream(t, h.ts.Client(), h.ts.URL+"/v1/events?format=ocsf", "Last-Event-ID", strconv.FormatInt(e1.Seq-1, 10))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != ndjson {
		t.Fatalf("status %d, Content-Type %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	r1 := nextRecord(t, ch)
	if r1.ClassUID != 6002 || r1.ActivityID != 3 || r1.Metadata.Sequence != e1.Seq || r1.Metadata.EventCode != "sandbox.state" {
		t.Fatalf("first record %+v", r1)
	}
	r3 := nextRecord(t, ch)
	if r3.ClassUID != 2004 || r3.Metadata.Sequence != e3.Seq {
		t.Fatalf("second record %+v", r3)
	}
	// A live audit record.
	h.aud.Write(audit.Record{Sandbox: "box", Host: "x.example", Port: 443, PathType: audit.PathForward, Decision: "deny", RuleID: "r"})
	if r := nextRecord(t, ch); r.ClassUID != 4001 || r.ActionID != 2 || r.Metadata.EventCode != "network.decision" {
		t.Fatalf("live record %+v", r)
	}

	// Filters: type and sandbox (an ID is the sandbox name).
	_, ch2 := ocsfStream(t, h.ts.Client(), h.ts.URL+"/v1/events?format=ocsf&types=alert,operation&sandbox=0123456789ab")
	h.bus.Publish(events.Event{Type: events.TypeSandboxState, Sandbox: "box", Data: map[string]string{"name": "box", "state": "stopped"}})
	h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "other", Data: events.Alert{Kind: "x"}})
	e6 := h.bus.Publish(events.Event{Type: events.TypeAlert, Sandbox: "box", Data: events.Alert{Kind: "hard-link", Message: "two links"}})
	if r := nextRecord(t, ch2); r.Metadata.Sequence != e6.Seq {
		t.Fatalf("filtered record %+v, want seq %d", r, e6.Seq)
	}

	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/events?format=ocsf", nil, "Last-Event-ID", "x")
}

func TestEventsOCSFKeepAliveAndReplay(t *testing.T) {
	h := newHarness(t)
	h.srv.keepAlive = 20 * time.Millisecond
	_, ch := ocsfStream(t, h.ts.Client(), h.ts.URL+"/v1/events?format=ocsf")
	select {
	case line := <-ch:
		if line != "" {
			t.Fatalf("first line %q, want a keep-alive", line)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no keep-alive")
	}

	// A replay larger than the buffer of a subscription comes in full.
	first := h.bus.Publish(events.Event{Type: events.TypeMCPServer, Data: events.MCPServerEvent{Sandbox: "b", Server: "s", State: "ready"}})
	for range 600 {
		h.bus.Publish(events.Event{Type: events.TypeMCPServer, Data: events.MCPServerEvent{Sandbox: "b", Server: "s", State: "ready"}})
	}
	_, ch2 := ocsfStream(t, h.ts.Client(), h.ts.URL+"/v1/events?format=ocsf", "Last-Event-ID", strconv.FormatInt(first.Seq, 10))
	for want := first.Seq + 1; want <= first.Seq+600; want++ {
		if r := nextRecord(t, ch2); r.Metadata.Sequence != want {
			t.Fatalf("seq %d, want %d", r.Metadata.Sequence, want)
		}
	}
}

func TestEventsOCSFRedaction(t *testing.T) {
	th := newTokenHarness(t)
	_, value := th.token("viewer", tokens.ScopeRead)
	_, ch := ocsfStream(t, th.ssh.Client(), th.ssh.URL+"/v1/events?format=ocsf&types=oauth.browser", "Authorization", "Bearer "+value)
	// The stream is open when the headers come, but the subscription can
	// start a moment later: publish until a record comes.
	data := events.OAuthBrowser{Sandbox: "box", Decision: events.OAuthBrowserDenied, Reason: "the reason",
		Host: "login.example.com", Path: "/authorize/secret-path"}
	deadline := time.Now().Add(5 * time.Second)
	for {
		th.bus.Publish(events.Event{Type: events.TypeOAuthBrowser, Sandbox: "box", Data: data})
		select {
		case line := <-ch:
			if line == "" {
				continue
			}
			if strings.Contains(line, "secret-path") || strings.Contains(line, "the reason") {
				t.Fatalf("a read token sees the path or the reason: %s", line)
			}
			if !strings.Contains(line, "login.example.com") {
				t.Fatalf("no host: %s", line)
			}
			th.srv.limiter.resetForTest()
			return
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("no record")
		}
	}
}

func TestOCSFHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	rec.expect(t, "streamEventsOCSF", func() {
		if resp, _ := ocsfStream(t, h.ts.Client(), h.ts.URL+"/v1/events?format=ocsf"); resp.StatusCode != http.StatusOK {
			t.Errorf("status %d", resp.StatusCode)
		}
	})
	rec.expectNot(t, "streamEventsOCSF", func() {
		_, ch, _ := openEvents(t, h, "?format=sandpit")
		if m := <-ch; !m.comment {
			t.Errorf("first message %+v, want a comment", m)
		}
	})
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/events?format=cef", nil)
	if resp, _ := h.do("GET", "/v1/policy/log/ocsf", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("policy log status %d", resp.StatusCode)
	}
}
