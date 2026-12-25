package server

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestListPolicyGroups(t *testing.T) {
	h := newHarness(t)
	var list []api.PolicyGroup
	h.expect(http.StatusOK, "GET", "/v1/policy/groups", nil, &list)
	if len(list) != len(policy.Groups()) || !slices.IsSortedFunc(list, func(a, b api.PolicyGroup) int { return strings.Compare(a.Name, b.Name) }) {
		t.Fatalf("%d groups, want %d in the order of the names", len(list), len(policy.Groups()))
	}
	downloads := 0
	for _, g := range list {
		if g.Name == "" || g.Description == "" || !strings.HasPrefix(g.Docs, "https://") || g.Hosts == nil {
			t.Errorf("group %+v", g)
		}
		for _, d := range deref(g.Downloads) {
			downloads++
			if d.Host == "" || len(d.Paths) == 0 {
				t.Errorf("download of %s: %+v", g.Name, d)
			}
		}
	}
	if downloads == 0 {
		t.Error("no group has downloads")
	}
}

func TestPolicyGroupRule(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "sb1"})
	body := map[string]any{"decision": "allow", "kind": "group", "hosts": []string{}, "groups": []string{"playwright"}, "sandbox": "sb1"}
	var r api.PolicyRule
	h.expect(http.StatusCreated, "POST", "/v1/policy/rules", body, &r)
	g, _ := policy.GroupByName("playwright")
	if r.Kind != api.Group || !slices.Equal(deref(r.Groups), []string{"playwright"}) || len(g.Hosts) == 0 || !slices.Contains(r.Hosts, g.Hosts[0]) || r.Existed != nil || r.Warnings != nil {
		t.Errorf("rule %+v", r)
	}
	// The same rule again.
	var again api.PolicyRule
	h.expect(http.StatusCreated, "POST", "/v1/policy/rules", body, &again)
	if again.Id != r.Id || !deref(again.Existed) {
		t.Errorf("second rule %+v", again)
	}
	var res api.PolicyCheckResult
	h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": g.Hosts[0], "sandbox": "sb1"}, &res)
	if res.Decision != "allow" {
		t.Errorf("check %+v", res)
	}
	var list []api.PolicyRule
	h.expect(http.StatusOK, "GET", "/v1/policy/rules", nil, &list)
	if len(list) != 1 || !slices.Equal(deref(list[0].Groups), []string{"playwright"}) {
		t.Errorf("rules %+v", list)
	}

	for _, bad := range []map[string]any{
		{"decision": "allow", "kind": "group", "hosts": []string{}},
		{"decision": "allow", "kind": "group", "hosts": []string{}, "groups": []string{"no-such-group"}},
		{"decision": "allow", "kind": "group", "hosts": []string{"a.com"}, "groups": []string{"playwright"}},
		{"decision": "deny", "kind": "group", "hosts": []string{}, "groups": []string{"playwright"}},
		{"decision": "allow", "kind": "network", "hosts": []string{"a.com"}, "groups": []string{"playwright"}},
	} {
		h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/rules", bad)
	}
}

func TestPolicyRuleWarnings(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "sb1"})
	add := func(body map[string]any) string {
		t.Helper()
		var r api.PolicyRule
		h.expect(http.StatusCreated, "POST", "/v1/policy/rules", body, &r)
		return strings.Join(deref(r.Warnings), "\n")
	}
	if w := add(map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"a.com"}, "sandbox": "sb1"}); w != "" {
		t.Errorf("warnings %q", w)
	}
	if w := add(map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"a.com"}, "sandbox": "later"}); !strings.Contains(w, "No sandbox has the name later") {
		t.Errorf("unknown sandbox: warnings %q", w)
	}
	// sandpit env adds its rules before it makes the sandbox.
	if w := add(map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"b.com"}, "sandbox": "later", "source": "env"}); w != "" {
		t.Errorf("env rule: warnings %q", w)
	}
	if w := add(map[string]any{"decision": "allow", "kind": "http", "hosts": []string{"api.unknown.example"}, "methods": []string{"GET"}}); !strings.Contains(w, "sandpit policy allow network api.unknown.example") {
		t.Errorf("http rule: warnings %q", w)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"localhost:3000"}})
}

// The history and the events have the count of the summary records, and an
// ordinary record has no such field.
func TestPolicyLogSummaryRecords(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager()
	since := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	lim := audit.NewLimiter(h.aud, audit.DefaultLimits(), nil)
	h.aud.Write(audit.Record{Time: since, Sandbox: "sb1", Host: "a.example.com", Port: 443, PathType: audit.PathForward, Decision: "deny", RuleID: "preset:default-deny"})
	for range 60 {
		lim.Write(audit.Record{Sandbox: "sb1", Host: "loop.example", Port: 443, PathType: audit.PathForward, Decision: "deny", RuleID: "preset:default-deny"})
	}
	// The query writes the open summary first.
	var recs []map[string]any
	h.expect(http.StatusOK, "GET", "/v1/policy/log", nil, &recs)
	if len(recs) != 12 {
		t.Fatalf("%d records, want 12", len(recs))
	}
	if _, ok := recs[0]["count"]; ok || recs[0]["since"] != nil {
		t.Errorf("record %v", recs[0])
	}
	if last := recs[11]; last["host"] != "loop.example" || last["count"] != float64(50) || last["since"] == nil {
		t.Errorf("summary %v", last)
	}
	if ocsf := getOCSFLog(t, h, ""); len(ocsf) != 12 {
		t.Errorf("%d OCSF records", len(ocsf))
	}
}

func TestPolicyLogFilter(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager()
	base := time.Now().UTC().Add(-time.Hour)
	for i, r := range []audit.Record{
		{Host: "a.example.com", Port: 443, Decision: "deny", RuleID: "preset:default-deny"},
		{Host: "b.example.com", Port: 80, Decision: "allow", RuleID: "r-1"},
		{IP: "203.0.113.9", Port: 22, Decision: "deny", RuleID: "r-2"},
		{Host: "example.org", IP: "203.0.113.10", Port: 443, Decision: "allow", RuleID: "r-1"},
	} {
		r.Time, r.Sandbox, r.PathType = base.Add(time.Duration(i)*time.Second), "sb1", audit.PathForward
		h.aud.Write(r)
	}
	for _, c := range []struct {
		host, rule string
		want       string
	}{
		{"", "", "a.example.com b.example.com 203.0.113.9 example.org"},
		{"*.example.com", "", "a.example.com b.example.com"},
		{"*.example.com:80", "", "b.example.com"},
		{"203.0.113.0/24", "", "203.0.113.9 example.org"},
		{"", "r-1", "b.example.com example.org"},
		{"*.example.com", "r-1", "b.example.com"},
		{"", "r-9", ""},
	} {
		q := url.Values{}
		if c.host != "" {
			q.Set("host", c.host)
		}
		if c.rule != "" {
			q.Set("rule", c.rule)
		}
		var recs []api.NetworkRecord
		h.expect(http.StatusOK, "GET", "/v1/policy/log?"+q.Encode(), nil, &recs)
		var hosts []string
		for _, r := range recs {
			host := r.Host
			if host == "" {
				host = deref(r.Ip)
			}
			hosts = append(hosts, host)
		}
		if got := strings.Join(hosts, " "); got != c.want {
			t.Errorf("%v: %q, want %q", q, got, c.want)
		}
		if n := len(getOCSFLog(t, h, "?"+q.Encode())); n != len(recs) {
			t.Errorf("%v: %d OCSF records, want %d", q, n, len(recs))
		}
	}
	// The limit counts the records after the filter.
	var recs []api.NetworkRecord
	h.expect(http.StatusOK, "GET", "/v1/policy/log?limit=1&host=a.example.com", nil, &recs)
	if len(recs) != 1 {
		t.Errorf("records %+v", recs)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/policy/log?host=a%20b", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/policy/log/ocsf?host=a%20b", nil)
}
