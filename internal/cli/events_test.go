package cli

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// ocsfLinesOf decodes each line of out as a JSON object.
func ocsfLinesOf(t *testing.T, out string) []map[string]any {
	t.Helper()
	var list []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("line %q: %v", l, err)
		}
		list = append(list, m)
	}
	return list
}

func TestPolicyLogOCSF(t *testing.T) {
	h := newHarness(t)
	t0 := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	r1 := api.NetworkRecord{Time: t0, Sandbox: "box", Decision: api.NetworkRecordDecisionAllow, Host: "pypi.org", Port: 443, PathType: api.PathTypeTransparent, RuleId: "preset:pypi"}
	r2 := api.NetworkRecord{Time: t0.Add(time.Second), Sandbox: "box", Decision: api.NetworkRecordDecisionDeny, Host: "evil.example\x1b[2J", Port: 443, PathType: api.PathTypeIntercepted,
		RuleId: "r-9", Method: ptr("POST"), Path: ptr("/upload?token=SECRET-CANARY"), Reason: ptr("a deny rule matches \u202e")}
	h.srv.Lock()
	h.srv.LogRecords = []api.NetworkRecord{r1, r2}
	h.srv.Unlock()

	h.mustRun(0, "policy", "log", "--format", "ocsf")
	out := h.out()
	recs := ocsfLinesOf(t, out)
	if len(recs) != 2 {
		t.Fatalf("records = %q", out)
	}
	if recs[0]["class_uid"] != float64(4001) || recs[0]["action_id"] != float64(ocsfActionAllowed) {
		t.Errorf("first record = %v", recs[0])
	}
	if recs[1]["class_uid"] != float64(4002) || recs[1]["action_id"] != float64(ocsfActionDenied) {
		t.Errorf("second record = %v", recs[1])
	}
	if strings.Contains(out, "\x1b") || strings.Contains(out, "\u202e") {
		t.Errorf("output has a raw control character: %q", out)
	}
	if strings.Contains(out, "SECRET-CANARY") {
		t.Errorf("output has the query of the path: %q", out)
	}
	reqs := h.srv.RequestsTo("GET", "/v1/policy/log/ocsf")
	if len(reqs) != 1 {
		t.Fatalf("requests = %d", len(reqs))
	}
	if q, _ := url.ParseQuery(reqs[0].Query); q.Get("limit") != "100" {
		t.Errorf("query = %v", q)
	}

	// The flag can come before the command, as the global --format.
	h.mustRun(0, "--format", "ocsf", "policy", "log", "--decision", "deny", "--since", "10m", "--limit", "5", "--sandbox", "box")
	if recs := ocsfLinesOf(t, h.out()); len(recs) != 1 || recs[0]["class_uid"] != float64(4002) {
		t.Errorf("deny records = %q", h.out())
	}
	reqs = h.srv.RequestsTo("GET", "/v1/policy/log/ocsf")
	q, _ := url.ParseQuery(reqs[len(reqs)-1].Query)
	if q.Get("decision") != "deny" || q.Get("limit") != "5" || q.Get("sandbox") != "box" || q.Get("since") == "" {
		t.Errorf("query = %v", q)
	}

	// The other formats of policy log still work.
	h.mustRun(0, "policy", "log", "--format", "json")
	var list []api.NetworkRecord
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 2 {
		t.Errorf("json = %q (%v)", h.out(), err)
	}
	h.mustRun(0, "policy", "log", "--format", "table")
	if !strings.Contains(h.out(), "pypi.org") {
		t.Errorf("table = %q", h.out())
	}

	if code := h.run("policy", "log", "--format", "yaml"); code != 125 || !strings.Contains(h.errs(), "table, json or ocsf") {
		t.Errorf("bad format: exit %d, stderr %q", code, h.errs())
	}
	// The global --format of the other commands does not take ocsf.
	if code := h.run("--format", "ocsf", "system", "info"); code != 125 {
		t.Errorf("system info --format ocsf: exit %d", code)
	}
	if code := h.run("policy", "log", "--format", "ocsf", "--limit", "-1"); code != 125 {
		t.Errorf("negative limit: exit %d", code)
	}
}

func TestPolicyLogOCSFFollow(t *testing.T) {
	h := newHarness(t)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	old := api.NetworkRecord{Time: t0, Sandbox: "box", Decision: api.NetworkRecordDecisionAllow, Host: "old.example", Port: 443, PathType: api.PathTypeTransparent, RuleId: "r-1"}
	h.srv.Lock()
	h.srv.LogRecords = []api.NetworkRecord{old}
	// The stream breaks after the first record, so the CLI must connect
	// again with Last-Event-ID.
	h.srv.DropEventsAfter = 1
	h.srv.Unlock()
	// The record of the history comes again as an event: the CLI must not
	// show it two times.
	h.srv.Publish("network.decision", "box", eventData(t, old))

	done := make(chan int, 1)
	go func() { done <- h.run("policy", "log", "-f", "--format", "ocsf", "--decision", "allow") }()
	waitUntil(t, "the CLI connects again", func() bool {
		h.srv.Lock()
		defer h.srv.Unlock()
		return len(h.srv.LastEventIDs) >= 2
	})
	denied := old
	denied.Time, denied.Host, denied.Decision = t0.Add(time.Second), "denied.example", api.NetworkRecordDecisionDeny
	h.srv.Publish("network.decision", "box", eventData(t, denied))
	older := old
	older.Time, older.Host = t0.Add(-time.Second), "older.example"
	h.srv.Publish("network.decision", "box", eventData(t, older))
	newRec := old
	newRec.Time, newRec.Host = t0.Add(2*time.Second), "new.example"
	h.srv.Publish("network.decision", "box", eventData(t, newRec))
	waitUntil(t, "the new record", func() bool { return strings.Contains(h.out(), "new.example") })
	if !h.signal(os.Interrupt) {
		t.Fatal("policy log -f does not handle SIGINT")
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d, stderr %q", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("policy log -f does not stop at SIGINT")
	}
	out := h.out()
	recs := ocsfLinesOf(t, out)
	if len(recs) != 2 || !strings.Contains(out, "old.example") || !strings.Contains(out, "new.example") {
		t.Errorf("records = %q", out)
	}
	if strings.Contains(out, "denied.example") || strings.Contains(out, "older.example") {
		t.Errorf("records = %q", out)
	}
	h.srv.Lock()
	ids := append([]string(nil), h.srv.LastEventIDs...)
	h.srv.Unlock()
	if ids[0] != "" || ids[1] != "1" {
		t.Errorf("Last-Event-IDs = %q", ids)
	}
	evReqs := h.srv.RequestsTo("GET", "/v1/events")
	if q, _ := url.ParseQuery(evReqs[0].Query); q.Get("types") != "network.decision" || q.Get("format") != "ocsf" || q.Get("sandbox") != "" {
		t.Errorf("events query = %q", evReqs[0].Query)
	}
}

func TestSystemEvents(t *testing.T) {
	h := newHarness(t)
	h.srv.Publish("alert", "box", map[string]any{"kind": "disk-limit", "message": "full\x1b[2J"})
	h.srv.Publish("sandbox.state", "other", map[string]any{"name": "other", "state": "running"})

	done := make(chan int, 1)
	go func() {
		done <- h.run("system", "events", "--type", "network.decision,alert", "--type", "alert", "--sandbox", "box")
	}()
	waitUntil(t, "the alert", func() bool { return strings.Contains(h.out(), "disk-limit") })
	h.srv.Publish("network.decision", "box", map[string]any{"decision": "deny", "host": "x.example", "port": 443})
	waitUntil(t, "the decision", func() bool { return strings.Contains(h.out(), "x.example") })
	if !h.signal(os.Interrupt) {
		t.Fatal("system events does not handle SIGINT")
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d, stderr %q", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("system events does not stop at SIGINT")
	}
	out := h.out()
	if strings.Contains(out, "\x1b") {
		t.Errorf("output has a raw escape: %q", out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	for i, want := range []string{"alert", "network.decision"} {
		var ev api.Event
		if err := json.Unmarshal([]byte(lines[i]), &ev); err != nil || ev.Type != want || ev.Seq == 0 {
			t.Errorf("line %q: %v", lines[i], err)
		}
	}
	reqs := h.srv.RequestsTo("GET", "/v1/events")
	q, _ := url.ParseQuery(reqs[0].Query)
	if q.Get("types") != "network.decision,alert" || q.Get("sandbox") != "box" || q.Get("format") == "ocsf" {
		t.Errorf("events query = %v", q)
	}
}

func TestSystemEventsOCSF(t *testing.T) {
	h := newHarness(t)
	h.srv.Publish("alert", "box", map[string]any{"kind": "credential-misuse", "message": "a token went to the wrong host \u202e"})
	h.srv.Publish("sandbox.state", "box", map[string]any{"name": "box", "state": "running"})

	done := make(chan int, 1)
	go func() { done <- h.run("system", "events", "--format", "ocsf") }()
	waitUntil(t, "two records", func() bool { return strings.Count(h.out(), "\n") >= 2 })
	if !h.signal(os.Interrupt) {
		t.Fatal("system events does not handle SIGINT")
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d, stderr %q", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("system events does not stop at SIGINT")
	}
	out := h.out()
	if strings.Contains(out, "\u202e") {
		t.Errorf("output has a raw bidi control: %q", out)
	}
	recs := ocsfLinesOf(t, out)
	if len(recs) != 2 || recs[0]["class_uid"] != float64(2004) || recs[1]["class_uid"] != float64(6002) {
		t.Errorf("records = %q", out)
	}
	reqs := h.srv.RequestsTo("GET", "/v1/events")
	if q, _ := url.ParseQuery(reqs[0].Query); q.Get("format") != "ocsf" || q.Has("types") {
		t.Errorf("events query = %q", reqs[0].Query)
	}
}

func TestSystemEventsArgs(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{
		{"--format", "table"},
		{"--format", "yaml"},
		{"--type", "Bad Type"},
		{"--type", strings.Repeat("a", maxEventType+1)},
		{"extra"},
	} {
		if code := h.run(append([]string{"system", "events"}, args...)...); code != 125 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	if len(h.srv.RequestsTo("GET", "/v1/events")) != 0 {
		t.Error("a bad command opened the event stream")
	}

	// An unknown type gets a warning, because a newer daemon can have
	// more types.
	done := make(chan int, 1)
	go func() { done <- h.run("system", "events", "--type", "future.type") }()
	waitUntil(t, "the stream", func() bool { return len(h.srv.RequestsTo("GET", "/v1/events")) > 0 })
	h.signal(os.Interrupt)
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d, stderr %q", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("system events does not stop at SIGINT")
	}
	if !strings.Contains(h.errs(), `"future.type" is not a known event type`) {
		t.Errorf("stderr = %q", h.errs())
	}
}

func TestEventTypeList(t *testing.T) {
	got, err := eventTypeList([]string{"alert, network.decision", "", "alert", " ,token"})
	if err != nil || strings.Join(got, "|") != "alert|network.decision|token" {
		t.Errorf("eventTypeList = %q, %v", got, err)
	}
	if got, err := eventTypeList(nil); err != nil || got != nil {
		t.Errorf("eventTypeList(nil) = %q, %v", got, err)
	}
	if _, err := eventTypeList([]string{"alert\x1b[2J"}); err == nil || strings.Contains(err.Error(), "\x1b") {
		t.Errorf("bad type: %v", err)
	}
}

func TestOCSFLines(t *testing.T) {
	var out lockedBuffer
	a := &app{out: &out}
	w := &ocsfLines{a: a}
	for _, line := range []string{"", "  ", "{\"time\": 1,\n \"msg\": \"a\"}", "{\"time\":2,\"msg\":\"bad \xff byte\"}", "{\"msg\":\"\u0085 \"}"} {
		if err := w.write([]byte(line)); err != nil {
			t.Errorf("write %q: %v", line, err)
		}
	}
	want := "{\"time\":1,\"msg\":\"a\"}\n{\"msg\":\"bad � byte\",\"time\":2}\n{\"msg\":\"\\u0085\\u2028\"}\n"
	if got := out.String(); got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	// A record with a bad byte keeps all the digits of its numbers.
	if err := w.write([]byte("{\"n\":9007199254740993,\"m\":\"\xff\"}")); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasSuffix(got, "{\"m\":\"\ufffd\",\"n\":9007199254740993}\n") {
		t.Errorf("output = %q", got)
	}
	for _, line := range []string{"[1]", "nope SECRET-CANARY", `"text"`, "{\"a\":", "{\"a\":1} {\"b\":\"\xff\"}"} {
		err := w.write([]byte(line))
		if err == nil || strings.Contains(err.Error(), "SECRET-CANARY") {
			t.Errorf("write %q: %v", line, err)
		}
	}
}

func TestOCSFLinesDedup(t *testing.T) {
	var out lockedBuffer
	w := &ocsfLines{a: &app{out: &out}}
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	rec := func(ns int64, host, log string, uid string) string {
		at := base.Add(time.Duration(ns))
		m := map[string]any{"time": at.UnixMilli(), "dst_endpoint": map[string]any{"hostname": host},
			"metadata": map[string]any{"log_name": log, "original_time": at.Format(time.RFC3339Nano)}}
		if uid != "" {
			m["finding_info"] = map[string]any{"uid": uid, "title": "Credential misuse"}
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	// The history: each record is written, also two records that are the
	// same.
	for _, line := range []string{
		rec(9, "z", "policy-log", ""),
		rec(10, "a", "policy-log", ""),
		rec(10, "b", "policy-log", ""),
		rec(10, "b", "policy-log", ""),
		rec(10, "f", "policy-log", "digest"),
	} {
		if err := w.history([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	for _, line := range []string{
		// The stream gives the records of the history again, with other
		// metadata.
		rec(10, "a", "events", ""),
		rec(10, "f", "events", "7"),
		rec(9, "z", "events", ""),
		// An older record is in the history too.
		rec(5, "c", "events", ""),
		// A record of the same millisecond, but a later nanosecond, is
		// new.
		rec(11, "a", "events", ""),
		// The stream can send a decision after a newer one: both are new.
		rec(2_000_000, "d", "events", ""),
		rec(1_000_000, "e", "events", ""),
		rec(2_000_000, "d", "events", ""),
		// A record without a time is always written.
		`{"x":1}`,
		`{"x":1}`,
	} {
		if err := w.write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	var hosts []string
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m struct {
			Dst struct {
				Hostname string `json:"hostname"`
			} `json:"dst_endpoint"`
		}
		_ = json.Unmarshal([]byte(l), &m)
		hosts = append(hosts, m.Dst.Hostname)
	}
	if got := strings.Join(hosts, ","); got != "z,a,b,b,f,a,d,e,d,," {
		t.Errorf("hosts = %q", got)
	}

	// Without the history, write writes each record.
	var out2 lockedBuffer
	w = &ocsfLines{a: &app{out: &out2}}
	for range 2 {
		if err := w.write([]byte(rec(10, "a", "events", ""))); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(out2.String(), "\n"); n != 2 {
		t.Errorf("%d records: %q", n, out2.String())
	}
}

func TestReadOCSFLines(t *testing.T) {
	var got []string
	err := readOCSFLines(strings.NewReader("{\"a\":1}\n\n{\"b\":2}"), func(b []byte) error {
		got = append(got, string(b))
		return nil
	})
	if err != nil || strings.Join(got, "|") != `{"a":1}||{"b":2}` {
		t.Errorf("lines = %q, %v", got, err)
	}
	big := bytes.Repeat([]byte("x"), maxOCSFLine+1)
	err = readOCSFLines(bytes.NewReader(big), func([]byte) error { return nil })
	if err == nil || strings.Contains(err.Error(), "xxx") {
		t.Errorf("long line: %v", err)
	}
	if n := ocsfAction([]byte(`{"action_id":2}`)); n != ocsfActionDenied {
		t.Errorf("ocsfAction = %d", n)
	}
	if n := ocsfAction([]byte(`not json`)); n != 0 {
		t.Errorf("ocsfAction = %d", n)
	}
}

func TestWrapWords(t *testing.T) {
	got := wrapWords("aa bb, cc dd ee", "  ", 10)
	if want := "  aa bb,\n  cc dd ee"; got != want {
		t.Errorf("wrapWords = %q, want %q", got, want)
	}
	if got := wrapWords("averyveryverylongword x", "  ", 10); got != "  averyveryverylongword\n  x" {
		t.Errorf("wrapWords = %q", got)
	}
}
