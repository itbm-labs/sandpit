package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/recordrule"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func init() {
	// The goldens show times in UTC, whatever the time zone of the test
	// machine is.
	displayZone = time.UTC
}

// netRecord returns a network decision record at the test clock plus sec
// seconds.
func netRecord(sandbox, host string, port int, decision api.NetworkRecordDecision, sec int) api.NetworkRecord {
	return api.NetworkRecord{
		Time:     time.Date(2026, 12, 14, 11, 59, 0, 0, time.UTC).Add(time.Duration(sec) * time.Second),
		Sandbox:  sandbox,
		Host:     host,
		Port:     port,
		PathType: api.PathTypeTransparent,
		Decision: decision,
		RuleId:   "preset:balanced",
	}
}

// eventData returns the data of the network.decision event of a record, as
// the daemon sends it.
func eventData(r api.NetworkRecord) map[string]any {
	d := map[string]any{
		"time":      r.Time.Format(time.RFC3339Nano),
		"sandbox":   r.Sandbox,
		"host":      r.Host,
		"port":      r.Port,
		"path_type": string(r.PathType),
		"decision":  string(r.Decision),
		"rule_id":   r.RuleId,
	}
	if r.Ip != nil {
		d["ip"] = *r.Ip
	}
	if r.Reason != nil {
		d["reason"] = *r.Reason
	}
	if r.Kind != nil {
		d["kind"] = *r.Kind
	}
	if r.Count != nil {
		d["count"] = *r.Count
	}
	if r.Since != nil {
		d["since"] = r.Since.Format(time.RFC3339Nano)
	}
	return d
}

// logEvent adds a record to the log of the fake daemon, and sends its
// network.decision event, as the daemon does.
func (h *harness) logEvent(r api.NetworkRecord) {
	h.srv.Lock()
	h.srv.LogRecords = append(h.srv.LogRecords, r)
	h.srv.Unlock()
	h.srv.Publish("network.decision", r.Sandbox, eventData(r))
}

// addLog adds the records of the network log tests to the fake daemon.
func (h *harness) addLog() {
	h.srv.Lock()
	defer h.srv.Unlock()
	deny := netRecord("codex-tools", "evil\x1b[2J\u202e.example.com", 443, api.NetworkRecordDecisionDeny, 2)
	deny.Reason = ptr("no rule allows this host")
	deny.RuleId = ""
	ip := "203.0.113.7"
	byIP := netRecord("claude-app", "", 8443, api.NetworkRecordDecisionDeny, 3)
	byIP.Ip = &ip
	byIP.PathType = api.PathTypeTcp
	byIP.RuleId = ""
	h.srv.LogRecords = []api.NetworkRecord{
		netRecord("claude-app", "api.anthropic.com", 443, api.NetworkRecordDecisionAllow, 0),
		netRecord("claude-app", "registry.npmjs.org", 443, api.NetworkRecordDecisionAllow, 1),
		deny,
		byIP,
	}
}

// logView returns the view on top, or the active tab, as a network log.
func topLog(m *model) *logView {
	switch t := m.top().(type) {
	case *logView:
		return t
	case *detailView:
		return t.log
	}
	return nil
}

// TestNetworkTab checks the Network tab: the history, a live record, the
// keys b (blocked only) and f (stop and start the follow), and a host
// name with control characters.
func TestNetworkTab(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.addLog()
	h.start()
	h.waitReady()
	h.press("3")
	h.waitText("203.0.113.7:8443")
	h.waitFor("the second read of the history", func(m *model) bool { l := topLog(m); return l != nil && !l.loading })
	h.goldenSub("history")
	if got := h.srv.RequestsTo("GET", "/v1/policy/log")[0].Query; got != "limit=1000" {
		t.Errorf("query of the history = %q, want limit=1000", got)
	}
	if strings.ContainsAny(h.frame(), "\x1b\u202e") {
		t.Errorf("the screen has a control character: %q", h.frame())
	}

	// A live record shows at the end, and the selection follows it.
	live := netRecord("gemini-docs", "pypi.org", 443, api.NetworkRecordDecisionAllow, 30)
	h.logEvent(live)
	h.waitText("pypi.org:443")
	h.waitFor("the selection follows the new record", func(m *model) bool {
		r := topLog(m).selected()
		return r != nil && r.r.Host == "pypi.org"
	})
	h.goldenSub("live")

	// f stops the follow: a new record waits.
	h.press("f")
	paused := netRecord("gemini-docs", "files.pythonhosted.org", 443, api.NetworkRecordDecisionAllow, 31)
	h.logEvent(paused)
	h.waitText("Paused: 1 new record wait.")
	if strings.Contains(h.frame(), "files.pythonhosted.org") {
		t.Fatal("a new record shows while the log does not follow")
	}
	h.press("f")
	h.waitText("files.pythonhosted.org:443")
	h.waitText("6 records. Following the log.")

	// b shows the blocked records only, from a new read of the history.
	h.press("b")
	h.waitText("2 records (blocked only)")
	reqs := h.srv.RequestsTo("GET", "/v1/policy/log")
	if q := reqs[len(reqs)-1].Query; !strings.Contains(q, "decision=deny") {
		t.Errorf("query of the blocked records = %q", q)
	}
	h.goldenSub("blocked")
	// An allowed record does not show in the blocked records.
	h.logEvent(netRecord("claude-app", "allowed.example", 443, api.NetworkRecordDecisionAllow, 40))
	h.logEvent(netRecord("claude-app", "blocked.example", 443, api.NetworkRecordDecisionDeny, 41))
	h.waitText("blocked.example:443")
	if strings.Contains(h.frame(), "allowed.example") {
		t.Error("an allowed record shows in the blocked records")
	}
	h.press("b")
	h.waitText("allowed.example:443")
}

// TestNetworkDuplicates checks that a record in the history and in an
// event shows once, and that the log keeps at most maxRows records.
func TestNetworkDuplicates(t *testing.T) {
	h := newHarness(t)
	h.addLog()
	h.start()
	h.waitReady()
	h.press("3")
	h.waitFor("the history", func(m *model) bool { l := topLog(m); return l != nil && l.loaded && !l.loading })
	h.srv.Lock()
	first := h.srv.LogRecords[0]
	h.srv.Unlock()
	h.srv.Publish("network.decision", "claude-app", eventData(first))
	h.logEvent(netRecord("claude-app", "marker.example", 443, api.NetworkRecordDecisionAllow, 50))
	h.waitText("marker.example:443")
	h.inspect(func(m *model) {
		if n := len(topLog(m).rows); n != 5 {
			t.Errorf("%d rows, want 5 (4 from the history and 1 new)", n)
		}
	})

	// The ring keeps the newest maxRows records.
	h.inspect(func(m *model) {
		l := topLog(m)
		for i := range maxRows + 10 {
			l.add(netRecord("claude-app", fmt.Sprintf("h%d.example", i), 443, api.NetworkRecordDecisionAllow, 100+i))
		}
		if len(l.rows) != maxRows || len(l.seen) != maxRows {
			t.Errorf("%d rows and %d keys, want %d", len(l.rows), len(l.seen), maxRows)
		}
		if got := l.rows[maxRows-1].r.Host; got != fmt.Sprintf("h%d.example", maxRows+9) {
			t.Errorf("the newest row is %q", got)
		}
	})
}

// TestNetworkRule checks the keys a, A, d and D: each shows the exact rule
// first, and y adds it.
func TestNetworkRule(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.addLog()
	h.start()
	h.waitReady()
	h.press("3")
	h.waitText("203.0.113.7:8443")
	h.waitFor("the history", func(m *model) bool { l := topLog(m); return l != nil && l.loaded && !l.loading })

	// The last record (selected) has no host name: the rule is for its
	// address.
	h.press("a")
	h.waitText("Allow 203.0.113.7:8443 for the sandbox claude-app?")
	h.goldenSub("prompt")
	h.press("y")
	h.waitText("Added the rule: allow 203.0.113.7:8443 for the sandbox claude-app.")

	// D on the record with a hostile host name: Rule refuses it, and the
	// error does not show the host name.
	h.press("up")
	h.press("D")
	h.waitText("Cannot make a rule from this record: the host name is not valid")
	if n := len(h.srv.RequestsTo("POST", "/v1/policy/rules")); n != 1 {
		t.Fatalf("%d rule requests, want 1", n)
	}

	// A on an allowed record makes a global rule. n adds nothing.
	h.press("up", "A")
	h.waitText("Allow registry.npmjs.org:443 for all sandboxes?")
	h.press("n")
	h.waitFor("the question closes", func(m *model) bool { return m.e.prompt == nil })
	h.press("d")
	h.waitText("Deny registry.npmjs.org:443 for the sandbox claude-app?")
	h.press("y")
	h.waitText("Added the rule: deny registry.npmjs.org:443 for the sandbox claude-app.")

	h.srv.Lock()
	rules := append([]api.PolicyRule(nil), h.srv.Rules...)
	h.srv.Unlock()
	if len(rules) != 2 {
		t.Fatalf("rules = %+v", rules)
	}
	want := []struct {
		host     string
		decision api.RuleDecision
	}{{"203.0.113.7:8443", api.RuleDecisionAllow}, {"registry.npmjs.org:443", api.RuleDecisionDeny}}
	for i, w := range want {
		r := rules[i]
		if len(r.Hosts) != 1 || r.Hosts[0] != w.host || r.Decision != w.decision || r.Kind != api.Network || r.Sandbox == nil || *r.Sandbox != "claude-app" {
			t.Errorf("rule %d = %+v, want %s %s for claude-app", i, r, w.decision, w.host)
		}
	}

	// A DNS record gives no rule.
	dns := netRecord("claude-app", "dns.example", 53, api.NetworkRecordDecisionAllow, 60)
	dns.PathType = api.PathTypeDns
	h.logEvent(dns)
	h.waitText("dns.example:53")
	h.press("G", "a")
	h.waitText("Cannot make a rule from this record: the record is a DNS query")
}

// TestRecordOfEvent checks the records that the log takes from events.
func TestRecordOfEvent(t *testing.T) {
	r := netRecord("box", "a.example", 443, api.NetworkRecordDecisionAllow, 0)
	if got, ok := recordOfEvent(api.Event{Type: "network.decision", Data: eventData(r)}); !ok || got.Host != "a.example" || !got.Time.Equal(r.Time) {
		t.Errorf("recordOfEvent = %+v, %v", got, ok)
	}
	big := eventData(r)
	big["reason"] = strings.Repeat("x", maxRecordJSON)
	for _, ev := range []api.Event{
		{Type: "sandbox.state", Data: eventData(r)},
		{Type: "network.decision"},
		{Type: "network.decision", Data: map[string]any{"sandbox": "box", "port": 443}},
		{Type: "network.decision", Data: map[string]any{"host": 7}},
		{Type: "network.decision", Data: big},
	} {
		if got, ok := recordOfEvent(ev); ok {
			t.Errorf("recordOfEvent(%v) = %+v, want no record", ev.Type, got)
		}
	}
}

// plainEnv returns an env for a view test with no program: plain styles
// and ASCII borders.
func plainEnv(bodyHeight int) *env {
	getenv := func(k string) string {
		if k == "TERM" {
			return "dumb"
		}
		return ""
	}
	return &env{st: newStyles(getenv), bodyHeight: bodyHeight, o: Options{Now: time.Now}}
}

// flat removes the spaces, the new lines and the ASCII borders of a box,
// so that a test can find a text that wraps.
func flat(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '|', '+', '-':
			return -1
		}
		return r
	}, s)
}

// TestRulePromptLongHost checks that the question before a rule shows the
// exact rule, also for a host name of the largest length.
func TestRulePromptLongHost(t *testing.T) {
	host := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 60) + "x"
	if len(host) != recordrule.MaxHost {
		t.Fatalf("host has %d bytes", len(host))
	}
	rule, err := recordrule.Rule(recordrule.Record{Sandbox: "box", Host: host, Port: 65535, Decision: recordrule.Deny, Scope: recordrule.ScopeGlobal})
	if err != nil {
		t.Fatal(err)
	}
	e := plainEnv(26)
	p := rulePrompt(e, rule)
	out := p.view(e.st, testWidth, 26)
	if !strings.Contains(flat(out), "Rule:denynetworkto"+host+":65535") {
		t.Errorf("the question does not show the full rule:\n%s", out)
	}
	for _, l := range strings.Split(out, "\n") {
		if width(l) > testWidth {
			t.Errorf("line %q has %d cells", l, width(l))
		}
	}
}

// TestNarrowLog checks that each line of the log has at most the width of
// the screen, also when the columns do not fit.
func TestNarrowLog(t *testing.T) {
	v := newLogView(plainEnv(10), "", 0)
	v.loaded = true
	for i := range 5 {
		v.add(netRecord("a-sandbox-name", fmt.Sprintf("host%d.example.com", i), 443, api.NetworkRecordDecisionDeny, i))
	}
	v.fix()
	for _, w := range []int{20, 40, 60} {
		for _, l := range strings.Split(v.view(w, 10), "\n") {
			if width(l) > w {
				t.Errorf("at %d cells: line %q has %d cells", w, l, width(l))
			}
		}
	}
}

// TestRecordGroupHint checks that the details give the command for a group
// only when a group rule opens the destination, as sandpit policy log does.
func TestRecordGroupHint(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	h.press("3")
	h.waitFor("the network tab", func(m *model) bool { return topLog(m) != nil })
	denied := func(f func(*api.NetworkRecord)) api.NetworkRecord {
		r := netRecord("claude-app", "cdn.playwright.dev", 443, api.NetworkRecordDecisionDeny, 0)
		r.RuleId = "preset:default-deny"
		f(&r)
		return r
	}
	for _, c := range []struct {
		name string
		rec  api.NetworkRecord
		want bool
	}{
		{"default", denied(func(*api.NetworkRecord) {}), true},
		{"UDP", denied(func(r *api.NetworkRecord) { r.PathType = api.PathTypeUdp }), false},
		{"ping", denied(func(r *api.NetworkRecord) { r.PathType, r.Port = api.PathTypeIcmp, 0 }), false},
		{"deny rule", denied(func(r *api.NetworkRecord) { r.RuleId = "r-1" }), false},
		{"misuse", denied(func(r *api.NetworkRecord) { r.Kind = ptr("credential-misuse") }), false},
	} {
		h.inspect(func(m *model) {
			text := strings.Join(topLog(m).recordLines(c.rec, 200), "\n")
			if got := strings.Contains(text, "To allow the group playwright, run: sandpit policy allow group playwright --sandbox claude-app"); got != c.want {
				t.Errorf("%s: the command shows: %v, want %v:\n%s", c.name, got, c.want, text)
			}
		})
	}
}

// TestNetworkSummaryRecord checks that a summary record tells in the list and
// in the details how many records it stands for, also when it comes as an
// event.
func TestNetworkSummaryRecord(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	h.start()
	h.waitReady()
	h.press("3")
	h.waitFor("the log", func(m *model) bool { l := topLog(m); return l != nil && l.loaded })
	r := netRecord("claude-app", "*", 0, api.NetworkRecordDecisionDeny, 60)
	r.Count, r.Since = ptr(4000), ptr(r.Time.Add(-time.Minute))
	r.Reason = ptr("4000 more records with this rule in the last 1m0s.\x1b[2J They are for more than one destination.")
	h.logEvent(r)
	h.waitText("4000 more records")
	h.press("enter")
	h.waitText("4000 records since 2026-12-14 11:59:00")
	allowed := netRecord("claude-app", "registry-1.docker.io", 443, api.NetworkRecordDecisionAllow, 61)
	allowed.Count, allowed.Reason = ptr(1), ptr("1 more record like this in the last 1s.")
	h.inspect(func(m *model) {
		if text := recordDetails(allowed); text != *allowed.Reason {
			t.Errorf("details %q", text)
		}
		if text := strings.Join(topLog(m).recordLines(allowed, 200), "\n"); !strings.Contains(text, "1 record") {
			t.Errorf("details %q", text)
		}
	})
	if f := h.frame(); strings.Contains(f, "\x1b") {
		t.Errorf("the screen has a control character: %q", f)
	}
}

// TestNetworkDetails checks the details of a record: Enter shows and hides
// them, they follow the selection, and they have the full text of each
// field with no control character.
func TestNetworkDetails(t *testing.T) {
	h := newHarness(t)
	h.addThree()
	long := netRecord("claude-app", strings.Repeat("a-long-name.", 8)+"example.com", 443, api.NetworkRecordDecisionDeny, 5)
	long.Reason = ptr("No rule allows the host, and the balanced preset denies all other destinations. \x1b[31mred")
	long.RuleId = "preset:default-deny"
	long.Method, long.Path, long.Status = ptr("POST"), ptr("/upload/\u202efile"), ptr(403)
	long.BytesSent, long.BytesReceived, long.DurationMs = ptr(int64(2048)), ptr(int64(10)), ptr(int64(1500))
	long.Ip = ptr("203.0.113.9")
	known := netRecord("claude-app", "cdn.playwright.dev", 443, api.NetworkRecordDecisionDeny, 6)
	known.RuleId = "preset:default-deny"
	h.srv.Lock()
	h.srv.LogRecords = []api.NetworkRecord{netRecord("claude-app", "api.anthropic.com", 443, api.NetworkRecordDecisionAllow, 0), long, known}
	h.srv.Unlock()
	h.start()
	h.waitReady()
	h.press("3")
	h.waitText("cdn.playwright.dev:443")
	h.waitFor("the second read of the history", func(m *model) bool { l := topLog(m); return l != nil && !l.loading })
	if strings.Contains(h.frame(), "Decision ") {
		t.Fatal("the details show before Enter")
	}
	h.press("enter")
	h.waitText("To allow the group playwright, run: sandpit policy allow group playwright --sandbox")
	h.press("k")
	h.waitText("sent 2.0 KiB, received 10 B")
	f := h.frame()
	for _, want := range []string{"preset:default-deny", "denies all other", "POST /upload/", "(status 403)", "2026-12-14 11:59:05, took 1.5s", "203.0.113.9", "enter hide details"} {
		if !strings.Contains(f, want) {
			t.Errorf("the details have no %q", want)
		}
	}
	if strings.ContainsAny(f, "\x1b\u202e") {
		t.Errorf("the screen has a control character: %q", f)
	}
	h.goldenSub("details")

	// The selected row stays on the screen, also on a low screen.
	h.inspect(func(m *model) {
		l := topLog(m)
		for i := range 100 {
			l.add(netRecord("claude-app", fmt.Sprintf("h%d.example", i), 443, api.NetworkRecordDecisionAllow, 100+i))
		}
		l.fix()
	})
	h.press("G")
	for _, height := range []int{40, 24, 12, 8} {
		h.tm.Send(tea.WindowSizeMsg{Width: 80, Height: height})
		h.waitFor("the size", func(m *model) bool { return m.height == height })
		f := h.frame()
		if !strings.Contains(f, "h99.example:443") {
			t.Errorf("%d lines: the selected row is not on the screen:\n%s", height, f)
		}
		if n := strings.Count(f, "\n") + 1; n > height {
			t.Errorf("%d lines: the screen has %d lines", height, n)
		}
	}
	h.press("enter")
	h.waitFor("the details close", func(m *model) bool { return !topLog(m).details })
}
