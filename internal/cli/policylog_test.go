package cli

import (
	"encoding/json"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// deniedRecord is a record of a connection that the default of the preset
// blocked.
func deniedRecord(t time.Time, sandbox, host string, port int) api.NetworkRecord {
	return api.NetworkRecord{Time: t, Sandbox: sandbox, Decision: api.NetworkRecordDecisionDeny, Host: host, Port: port,
		PathType: api.PathTypeForward, RuleId: "preset:default-deny", Reason: ptr("No rule allows it.")}
}

func setRecords(h *harness, recs ...api.NetworkRecord) {
	h.srv.Lock()
	defer h.srv.Unlock()
	h.srv.LogRecords = recs
}

func TestParseSinceDays(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{
		"10m": 10 * time.Minute, "1d": 24 * time.Hour, "2d12h": 60 * time.Hour, "0.5d": 12 * time.Hour, "-1h": time.Hour, "0d": 0,
	} {
		got, err := parseSince(in, now)
		if err != nil || !got.Equal(now.Add(-want)) {
			t.Errorf("parseSince(%q) = %v, %v", in, got, err)
		}
	}
	for _, in := range []string{"d", "xd", "1dx", "1d-2h", "-1d", "NaNd", "1e9d", "yesterday", ""} {
		if _, err := parseSince(in, now); err == nil {
			t.Errorf("parseSince(%q) gave no error", in)
		}
	}
}

func TestPolicyLogOptions(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	now := time.Now().UTC().Truncate(time.Millisecond)
	old := deniedRecord(now.AddDate(0, 0, -3), "box", "old.example", 443)
	allowed := api.NetworkRecord{Time: now, Sandbox: "box", Decision: api.NetworkRecordDecisionAllow, Host: "a.example.com", Ip: ptr("203.0.113.9"), Port: 443,
		PathType: api.PathTypeForward, RuleId: "r-1", BytesSent: ptr(int64(2048)), BytesReceived: ptr(int64(10)), DurationMs: ptr(int64(1500))}
	setRecords(h, old, deniedRecord(now, "gone", "b.example.com", 80), allowed)

	h.mustRun(0, "policy", "log")
	if !strings.Contains(h.out(), old.Time.Local().Format("2006-01-02 15:04:05")) || !strings.Contains(h.out(), "\n"+now.Local().Format("15:04:05")+" ") {
		t.Errorf("times: %q", h.out())
	}
	if strings.Contains(h.out(), "SENT") {
		t.Errorf("the table has bytes with no --wide: %q", h.out())
	}
	h.mustRun(0, "policy", "log", "--wide", "--rule", "r-1")
	for _, want := range []string{"IP", "SENT", "203.0.113.9", "2.0 KiB", "10 B", "2s"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("--wide: %q has no %q", h.out(), want)
		}
	}
	if strings.Contains(h.out(), "old.example") {
		t.Errorf("--rule: %q", h.out())
	}
	h.mustRun(0, "policy", "log", "--dest", "https://b.example.com:80/x", "--format", "json")
	var list []api.NetworkRecord
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 1 || list[0].Host != "b.example.com" {
		t.Errorf("--dest: %q", h.out())
	}
	// The last request looks for the records with no host.
	reqs := h.srv.RequestsTo("GET", "/v1/policy/log")
	for i, want := range []string{"b.example.com:80", "*"} {
		if q, _ := url.ParseQuery(reqs[len(reqs)-2+i].Query); q.Get("host") != want {
			t.Errorf("query %v, want the host %s", q, want)
		}
	}

	// --limit 0 shows no history.
	for _, format := range []string{"json", "ocsf"} {
		h.mustRun(0, "policy", "log", "--limit", "0", "--sandbox", "box", "--format", format)
		if out := strings.TrimSpace(h.out()); out != "" && out != "[]" || h.errs() != "" {
			t.Errorf("--limit 0 --format %s: %q, %q", format, h.out(), h.errs())
		}
	}

	// A sandbox that does not exist gets a warning, but not when the log
	// has its records.
	for _, args := range [][]string{{"--sandbox", "bxo"}, {"--sandbox", "bxo", "--limit", "0"}, {"--sandbox", "bxo", "--summary"}, {"--sandbox", "bxo", "--format", "ocsf"}} {
		h.mustRun(0, append([]string{"policy", "log"}, args...)...)
		if !strings.Contains(h.errs(), "Warning: no sandbox has the name bxo") {
			t.Errorf("%v: stderr %q", args, h.errs())
		}
	}
	for _, args := range [][]string{{"--sandbox", "gone"}, {"--sandbox", "gone", "--limit", "0"}, {"--sandbox", "box", "--rule", "nope"}} {
		h.mustRun(0, append([]string{"policy", "log"}, args...)...)
		if h.errs() != "" {
			t.Errorf("%v: stderr %q", args, h.errs())
		}
	}
	for _, args := range [][]string{{"--dest", "a b"}, {"--dest", "gopher://x/"}, {"--summary", "--follow"}, {"--summary", "--wide"}, {"--wide", "--format", "ocsf"}} {
		if code := h.run(append([]string{"policy", "log"}, args...)...); code != 125 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

// The fake daemon does not filter the OCSF records, as a daemon that is
// older than the filters. The CLI then filters them.
func TestPolicyLogOCSFFilter(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	dns := deniedRecord(now, "box", "b.example.com", 53)
	dns.PathType = api.PathTypeDns
	setRecords(h, deniedRecord(now, "box", "a.example.org", 443), dns, deniedRecord(now, "box", "c.example.com", 80))
	for _, tt := range []struct {
		args []string
		want int
	}{
		{nil, 3},
		{[]string{"--dest", "*.example.com"}, 2},
		{[]string{"--dest", "*.example.com:80"}, 1},
		{[]string{"--rule", "preset:default-deny"}, 3},
		{[]string{"--rule", "r-1"}, 0},
	} {
		h.mustRun(0, append([]string{"policy", "log", "--format", "ocsf"}, tt.args...)...)
		if n := strings.Count(h.out(), "\n"); n != tt.want {
			t.Errorf("%v: %d records, want %d", tt.args, n, tt.want)
		}
	}
}

func TestPolicyLogFollowFilter(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	setRecords(h, deniedRecord(now, "box", "old.example.com", 443))
	done := make(chan int, 1)
	go func() {
		done <- h.run("--format", "json", "policy", "log", "-f", "--limit", "0", "--dest", "*.example.com")
	}()
	waitUntil(t, "the history request", func() bool { return len(h.srv.RequestsTo("GET", "/v1/policy/log")) == 1 })
	h.srv.Publish("network.decision", "box", eventData(t, deniedRecord(now.Add(time.Second), "box", "other.example", 443)))
	h.srv.Publish("network.decision", "box", eventData(t, deniedRecord(now.Add(2*time.Second), "box", "new.example.com", 443)))
	waitUntil(t, "the new record", func() bool { return strings.Contains(h.out(), "new.example.com") })
	if !h.signal(os.Interrupt) {
		t.Fatal("no SIGINT handler")
	}
	if code := <-done; code != 0 || strings.Contains(h.out(), "old.example.com") || strings.Contains(h.out(), "other.example") {
		t.Errorf("exit %d, output %q", code, h.out())
	}
}

func TestPolicyLogSummary(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	narrowed := deniedRecord(now, "box", "api.github.com", 443)
	narrowed.RuleId, narrowed.Method, narrowed.Path = "builtin:http-not-allowed", ptr("POST"), ptr("/repos/a b")
	bad := deniedRecord(now, "box", "$(id).example\x1b[2J", 443)
	mine := deniedRecord(now, "box", "mine.example", 443)
	mine.RuleId = "r-7"
	allowed := deniedRecord(now, "box", "ok.example", 443)
	allowed.Decision, allowed.RuleId, allowed.BytesSent = api.NetworkRecordDecisionAllow, "r-1", ptr(int64(1024))
	name := deniedRecord(now, "box", "cdn.playwright.dev", 53)
	name.PathType = api.PathTypeDns
	recs := []api.NetworkRecord{narrowed, bad, mine, allowed, allowed, allowed, allowed, name}
	for i := range 3 {
		recs = append(recs, deniedRecord(now.Add(time.Duration(i)*time.Second), "box", "cdn.playwright.dev", 443))
	}
	setRecords(h, recs...)
	h.mustRun(0, "policy", "log", "--summary")
	lines := strings.Split(h.out(), "\n")
	if !strings.HasPrefix(lines[0], "COUNT") || !strings.HasPrefix(lines[1], "3 ") || !strings.Contains(lines[1], "cdn.playwright.dev") {
		t.Errorf("the denied destination with the most records is not the first: %q", lines)
	}
	if last := lines[len(lines)-2]; !strings.HasPrefix(last, "4 ") || !strings.Contains(last, "allow") || !strings.Contains(last, "4.0 KiB") {
		t.Errorf("allowed line %q", last)
	}
	for _, want := range []string{
		"  sandpit policy allow network cdn.playwright.dev:443 --sandbox box\n",
		"  sandpit policy rm r-7\n",
		"  sandpit policy allow http api.github.com:443 --method POST ",
	} {
		if !strings.Contains(h.errs(), want) {
			t.Errorf("commands %q have no %q", h.errs(), want)
		}
	}
	if strings.Contains(h.errs(), "The host *") {
		t.Errorf("stderr %q tells about a summary record", h.errs())
	}
	if strings.Contains(h.errs(), "cdn.playwright.dev --sandbox") {
		t.Errorf("commands %q have a command for the name and for the connection", h.errs())
	}
	if strings.Contains(h.errs(), "$(id)") || strings.Contains(h.out()+h.errs(), "\x1b") || strings.Contains(h.errs(), "ok.example") {
		t.Errorf("commands %q", h.errs())
	}
	h.mustRun(0, "policy", "log", "--summary", "--format", "json")
	var list []logGroup
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 6 || list[0].Count != 3 || !list[0].First.Equal(now) || !list[0].Last.Equal(now.Add(2*time.Second)) {
		t.Errorf("json %q (%v)", h.out(), err)
	}
	reqs := h.srv.RequestsTo("GET", "/v1/policy/log")
	if q, _ := url.ParseQuery(reqs[len(reqs)-1].Query); q.Get("limit") != "10000" {
		t.Errorf("query %v", q)
	}
}

// The summary gives no command for a host that a rule allows now. A denied
// request in an allowed connection still needs its command.
func TestPolicyLogSummaryAllowedNow(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	rec := func(at time.Time, host, rule string, allow bool) api.NetworkRecord {
		r := deniedRecord(at, "box", host, 443)
		r.RuleId = rule
		if allow {
			r.Decision = api.NetworkRecordDecisionAllow
		}
		return r
	}
	post := rec(now, "http.example", "builtin:http-not-allowed", false)
	post.Method, post.Path, post.PathType = ptr("POST"), ptr("/x"), api.PathTypeIntercepted
	setRecords(h,
		rec(now, "now.example", "preset:default-deny", false), rec(now.Add(time.Second), "now.example", "r-1", true),
		rec(now, "before.example", "r-2", true), rec(now.Add(time.Second), "before.example", "preset:default-deny", false),
		post, rec(now.Add(time.Second), "http.example", "r-3", true))
	h.mustRun(0, "policy", "log", "--summary")
	if e := h.errs(); strings.Contains(e, "now.example") || !strings.Contains(e, "allow network before.example:443") || !strings.Contains(e, "allow http http.example:443 --method POST") {
		t.Errorf("commands %q", e)
	}
}

// The daemon writes one summary record for many records of a sandbox. The
// summary counts all of them.
func TestPolicyLogSummaryRecords(t *testing.T) {
	h := newHarness(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	counted := func(r api.NetworkRecord, n int, since time.Time, reason string) api.NetworkRecord {
		r.Count, r.Since, r.Reason = ptr(n), ptr(since), ptr(reason)
		return r
	}
	repeats := counted(deniedRecord(now, "box", "tracker.example", 443), 590, now.Add(-time.Minute), "590 more records like this in the last 1m0s. No rule allows it.")
	hosts := counted(deniedRecord(now, "box", "*", 0), 4000, now.Add(-time.Minute), "4000 more records with this rule in the last 1m0s.\x1b[2J They are for more than one destination.")
	allowed := counted(deniedRecord(now, "box", "registry-1.docker.io", 443), 12, now.Add(-time.Second), "12 more records like this in the last 1s. The gateway gave the layer from its cache.")
	allowed.Decision, allowed.RuleId = api.NetworkRecordDecisionAllow, "preset:registries"
	// A bad count or start does not break the sums.
	bad := counted(deniedRecord(now, "box", "bad.example", 443), -5, now.Add(time.Hour), "")
	setRecords(h, deniedRecord(now.Add(-2*time.Minute), "box", "tracker.example", 443), repeats, hosts, allowed, bad)

	h.mustRun(0, "policy", "log", "--summary", "--format", "json")
	var list []logGroup
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]logGroup{}
	for _, g := range list {
		got[g.Host] = g
	}
	for host, want := range map[string]struct {
		count int
		first time.Time
	}{
		"*":                    {4000, now.Add(-time.Minute)},
		"tracker.example":      {591, now.Add(-2 * time.Minute)},
		"registry-1.docker.io": {12, now.Add(-time.Second)},
		"bad.example":          {1, now},
	} {
		if g := got[host]; g.Count != want.count || !g.First.Equal(want.first) || !g.Last.Equal(now) {
			t.Errorf("%s: %+v, want %+v", host, g, want)
		}
	}

	h.mustRun(0, "policy", "log", "--summary")
	if lines := strings.Split(h.out(), "\n"); !strings.HasPrefix(lines[1], "4000 ") || !strings.HasPrefix(lines[2], "591 ") {
		t.Errorf("summary %q", lines)
	}
	if !strings.Contains(h.errs(), "sandpit policy allow network tracker.example:443 --sandbox box\n") || strings.Contains(h.errs(), "allow network *") ||
		!strings.Contains(h.errs(), "The host * stands for more than one host.") {
		t.Errorf("commands %q", h.errs())
	}

	// A host can be in a record with no name. The note tells how to see it.
	const note = "The log also has only the number of 4000 records, and not the hosts, because a sandbox made too many. Some can be for tracker.example. To see them, run: sandpit policy log --dest '*'"
	for _, args := range [][]string{{}, {"--summary"}, {"--format", "json"}, {"--format", "ocsf"}, {"--rule", "preset:default-deny", "--limit", "1"}} {
		h.mustRun(0, append([]string{"policy", "log", "--dest", "tracker.example"}, args...)...)
		if !strings.Contains(h.errs(), note) {
			t.Errorf("%v: stderr %q", args, h.errs())
		}
	}
	for _, args := range [][]string{{}, {"--dest", "**"}, {"--dest", "tracker.example", "--rule", "r-1"}, {"--dest", "tracker.example", "--decision", "allow"}, {"--dest", "tracker.example", "--limit", "0"}, {"--dest", "tracker.example", "-q"}} {
		h.mustRun(0, append([]string{"policy", "log"}, args...)...)
		if strings.Contains(h.errs(), "The log also has") {
			t.Errorf("%v: stderr %q", args, h.errs())
		}
	}
	h.mustRun(0, "policy", "log", "--dest", "*", "--format", "json")
	var many []api.NetworkRecord
	if err := json.Unmarshal([]byte(h.out()), &many); err != nil || len(many) != 1 || many[0].Host != "*" || h.errs() != "" {
		t.Errorf("--dest '*': %q, %q", h.out(), h.errs())
	}

	// The list tells the count, also for allowed connections.
	h.mustRun(0, "policy", "log", "--wide")
	for _, want := range []string{"590 more records like this", "4000 more records with this rule", "12 more records like this"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("the list has no %q: %q", want, h.out())
		}
	}
	if strings.Contains(h.out(), "\x1b") {
		t.Errorf("the list has a control character: %q", h.out())
	}
}

func TestAllowHint(t *testing.T) {
	a := newApp(newHarness(t).deps())
	rec := func(rule, host string, port int, f func(*api.NetworkRecord)) api.NetworkRecord {
		r := deniedRecord(time.Now(), "box", host, port)
		r.RuleId = rule
		if f != nil {
			f(&r)
		}
		return r
	}
	path := func(p api.PathType) func(*api.NetworkRecord) { return func(r *api.NetworkRecord) { r.PathType = p } }
	for _, tt := range []struct {
		name  string
		rec   api.NetworkRecord
		text  string
		cmd   bool
		group string
	}{
		{"default", rec("preset:default-deny", "a.example", 8443, nil), "sandpit policy allow network a.example:8443 --sandbox box", true, ""},
		{"group", rec("preset:default-deny", "cdn.playwright.dev", 443, nil), "sandpit policy allow network cdn.playwright.dev:443 --sandbox box", true, "sandpit policy allow group playwright --sandbox box"},
		{"DNS", rec("preset:default-deny", "cdn.playwright.dev", 53, path(api.PathTypeDns)), "sandpit policy allow network cdn.playwright.dev --sandbox box", true, "sandpit policy allow group playwright --sandbox box"},
		{"IPv6", rec("preset:default-deny", "2001:db8::1", 22, nil), "sandpit policy allow network [2001:db8::1]:22 --sandbox box", true, ""},
		{"private", rec("builtin:private-address", "10.0.0.5", 22, nil), "sandpit policy allow network 10.0.0.5:22 --sandbox box", true, ""},
		{"loopback", rec("builtin:private-address", "127.0.0.1", 22, nil), "host.sandpit.internal", false, ""},
		{"unspecified address", rec("builtin:private-address", "0.0.0.0", 3000, func(r *api.NetworkRecord) {
			r.Reason = ptr("0.0.0.0 is " + policy.PrivateText(netip.IPv4Unspecified()))
		}), "host.sandpit.internal", false, ""},
		{"unspecified address for the MCP gateway", rec("builtin:private-address", "0.0.0.0", 3000, path(api.PathTypeMcp)), "sandpit policy allow network 127.0.0.1:3000 --sandbox box", false, ""},
		{"unspecified IPv6 address for the MCP gateway", rec("builtin:private-address", "::", 3000, path(api.PathTypeMcp)), "sandpit policy allow network [::1]:3000 --sandbox box", false, ""},
		{"name with an unspecified address", rec("builtin:private-address", "ads.example", 443, func(r *api.NetworkRecord) {
			r.Reason = ptr("ads.example resolves to 0.0.0.0, " + policy.PrivateText(netip.IPv4Unspecified()))
		}), "A block list", false, ""},
		{"private address with a reason", rec("builtin:private-address", "10.0.0.5", 22, func(r *api.NetworkRecord) {
			r.Reason = ptr("10.0.0.5 is " + policy.PrivateText(netip.MustParseAddr("10.0.0.5")))
		}), "sandpit policy allow network 10.0.0.5:22 --sandbox box", true, ""},
		{"loopback for the MCP gateway", rec("builtin:private-address", "127.0.0.1", 3000, path(api.PathTypeMcp)), "sandpit policy allow network 127.0.0.1:3000 --sandbox box", true, ""},
		{"localhost", rec("builtin:private-address", "localhost", 22, nil), "host.sandpit.internal", false, ""},
		{"blocked range", rec("builtin:private-address", "169.254.169.254", 80, nil), "blocked range", false, ""},
		{"host service", rec("builtin:host-services", "host.sandpit.internal", 3000, nil), "sandpit policy allow network host.sandpit.internal:3000 --sandbox box", true, ""},
		{"organisation", rec("org-no-a", "a.example", 443, nil), "administrator", false, ""},
		{"UDP", rec("preset:default-deny", "a.example", 123, path(api.PathTypeUdp)), "UDP", false, ""},
		{"unknown rule", rec("tpl-1", "a.example", 443, nil), "sandpit policy log", false, ""},
		{"option as a host", rec("preset:default-deny", "-x", 443, nil), "not valid", false, ""},
		{"shell characters", rec("preset:default-deny", "a;id", 443, nil), "not valid", false, ""},
		{"more than one host", rec("preset:default-deny", "*", 0, nil), "only the number", false, ""},
	} {
		h := a.allowHint(tt.rec)
		if h.isCommand != tt.cmd || h.group != tt.group || (tt.cmd && h.text != tt.text) || !strings.Contains(h.text, tt.text) {
			t.Errorf("%s: %+v, want %q, %q", tt.name, h, tt.text, tt.group)
		}
	}
}

// The end of run and attach tells which hosts the policy blocked.
func TestAttachBlockSummary(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	setRecords(h, deniedRecord(time.Now().Add(-time.Hour), "box", "before.example", 443))
	var during []api.NetworkRecord
	h.srv.Lock()
	h.srv.ExecFunc = func(x *clienttest.ExecIO) int {
		h.srv.Lock()
		h.srv.LogRecords = append(h.srv.LogRecords, during...)
		h.srv.Unlock()
		return 0
	}
	h.srv.Unlock()

	// Nothing blocked, so nothing to tell.
	h.mustRun(0, "attach", "box")
	if strings.Contains(h.errs(), "blocked") {
		t.Errorf("stderr %q", h.errs())
	}

	now := time.Now().Add(time.Minute)
	dns := deniedRecord(now, "box", "Api.Stripe.com", 53)
	dns.PathType = api.PathTypeDns
	mine := deniedRecord(now, "box", "mine.example", 443)
	mine.RuleId = "r-1"
	answered := deniedRecord(now, "box", "answered.example", 443)
	answered.RuleId = "approval:denied"
	udp := deniedRecord(now, "box", "", 123)
	udp.Ip, udp.PathType = ptr("203.0.113.1"), api.PathTypeUdp
	misuse := deniedRecord(now, "box", "leak.example", 443)
	misuse.Kind = ptr("credential-misuse")
	during = []api.NetworkRecord{dns, mine, answered, udp, misuse, deniedRecord(now, "other", "other.example", 443), deniedRecord(now, "box", "cdn.playwright.dev", 443)}
	for range 3 {
		during = append(during, deniedRecord(now, "box", "api.stripe.com", 443))
	}
	h.mustRun(0, "attach", "box")
	want := `Sandpit blocked 2 hosts in this session:
  api.stripe.com:443 (3 times). To allow it, run: sandpit policy allow network api.stripe.com:443 --sandbox box
  cdn.playwright.dev:443 (1 time). To allow it, run: sandpit policy allow network cdn.playwright.dev:443 --sandbox box
    Or allow all hosts of the group playwright: sandpit policy allow group playwright --sandbox box
`
	if !strings.HasSuffix(h.errs(), want) {
		t.Errorf("stderr %q, want the end %q", h.errs(), want)
	}
	h.mustRun(0, "attach", "box", "-q")
	if strings.Contains(h.errs(), "blocked") {
		t.Errorf("-q: stderr %q", h.errs())
	}

	// Many hosts, and names that the guest made.
	during = nil
	for _, c := range "abcdefg" {
		during = append(during, deniedRecord(now.Add(time.Minute), "box", string(c)+"\x1b[2J.example", 443))
	}
	setRecords(h)
	h.mustRun(0, "attach", "box")
	if !strings.Contains(h.errs(), "blocked 7 hosts") || !strings.Contains(h.errs(), "and 2 more. See them with: sandpit policy log --summary --decision deny --sandbox box") || strings.Contains(h.errs(), "\x1b") {
		t.Errorf("stderr %q", h.errs())
	}

	// The summary records of a sandbox that made very many records.
	repeats := deniedRecord(now.Add(time.Minute), "box", "a.example", 443)
	repeats.Count = ptr(590)
	others := deniedRecord(now.Add(time.Minute), "box", "*", 0)
	others.Count = ptr(4000)
	othersDNS := others
	othersDNS.PathType, othersDNS.Count = api.PathTypeDns, ptr(5)
	during = []api.NetworkRecord{deniedRecord(now.Add(time.Minute), "box", "a.example", 443), repeats, others, othersDNS}
	setRecords(h)
	h.mustRun(0, "attach", "box")
	want = `Sandpit blocked more than 1 host in this session:
  a.example:443 (591 times). To allow it, run: sandpit policy allow network a.example:443 --sandbox box
  other hosts (4005 times). The log has only the number of these records, because the sandbox made too many.
`
	if !strings.HasSuffix(h.errs(), want) {
		t.Errorf("stderr %q, want the end %q", h.errs(), want)
	}

	// An error of the log gives no message, and does not change the result.
	h.srv.Lock()
	h.srv.ExecFunc = func(*clienttest.ExecIO) int { return 3 }
	h.srv.Unlock()
	h.mustRun(3, "attach", "box")
}

// When the command starts the sandbox, the summary also has the blocks of
// the start.
func TestRunBlockSummaryStart(t *testing.T) {
	h := newHarness(t)
	setRecords(h, deniedRecord(time.Now().Add(-time.Hour), "claude-app", "before.example", 443))
	a := newApp(h.deps())
	c, err := a.client()
	if err != nil {
		t.Fatal(err)
	}
	a.started = time.Now().Add(-time.Minute)
	w := a.watchBlocks(t.Context(), c, &api.Sandbox{Name: "claude-app"})
	h.srv.Lock()
	h.srv.LogRecords = append(h.srv.LogRecords, deniedRecord(time.Now().Add(-time.Second), "claude-app", "install.example", 443))
	h.srv.Unlock()
	w.report()
	if !strings.Contains(h.errs(), "blocked 1 host in") || !strings.Contains(h.errs(), "install.example:443") {
		t.Errorf("stderr %q", h.errs())
	}
	// run and attach set the time when they make or start the sandbox.
	ws := h.workspace("app")
	h.stdin = strings.NewReader("")
	h.mustRun(0, "run", "claude", ws)
	reqs := h.srv.RequestsTo("GET", "/v1/policy/log")
	q, _ := url.ParseQuery(reqs[len(reqs)-1].Query)
	h.srv.Lock()
	var created time.Time
	for _, sb := range h.srv.Sandboxes {
		created = sb.CreatedAt
	}
	h.srv.Unlock()
	if since, err := time.Parse(time.RFC3339Nano, q.Get("since")); err != nil || !since.Equal(created) || q.Get("decision") != "deny" {
		t.Errorf("query %v, created %v", q, created)
	}
}
