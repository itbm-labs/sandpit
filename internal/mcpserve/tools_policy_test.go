package mcpserve

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestPolicyCheck(t *testing.T) {
	h := newHarness(t, Options{Scope: ScopeRead})
	h.addRunning("sb")
	h.fake.Lock()
	h.fake.Rules = []api.PolicyRule{{Id: "user:gh", Decision: "allow", Hosts: []string{"api.github.com"}, Kind: "user"}}
	h.fake.Unlock()
	var out policyCheckOut
	h.call("policy_check", map[string]any{"host": "api.github.com", "port": 443, "method": "GET", "path": "/user", "sandbox": "sb"}, &out)
	if out.Decision != "allow" || out.RuleID != "user:gh" || out.Host != "api.github.com" || out.Port != 443 {
		t.Errorf("check = %+v", out)
	}
	reqs := h.fake.RequestsTo("POST", "/v1/policy/check")
	var req api.PolicyCheckRequest
	if len(reqs) != 1 || json.Unmarshal(reqs[0].Body, &req) != nil {
		t.Fatalf("requests = %+v", reqs)
	}
	if deref(req.Method) != "GET" || deref(req.Path) != "/user" || deref(req.Sandbox) != "sb" || deref(req.Port) != 443 {
		t.Errorf("request = %s", reqs[0].Body)
	}
	h.call("policy_check", map[string]any{"host": "evil.example"}, &out)
	if out.Decision != "deny" {
		t.Errorf("check = %+v", out)
	}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{}, "give a url or a host"},
		{map[string]any{"host": "x", "port": 70000}, "port must be"},
		{map[string]any{"host": "x", "sandbox": "a/b"}, "bad character"},
		{map[string]any{"host": strings.Repeat("h", 513)}, "too long"},
	} {
		if msg := h.callErr("policy_check", tc.args); !strings.Contains(msg, tc.want) {
			t.Errorf("policy_check %v: error %q, want %q", tc.args, msg, tc.want)
		}
	}
}

func TestPolicyLog(t *testing.T) {
	h := newHarness(t, Options{Scope: ScopeRead})
	base := time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)
	var recs []api.NetworkRecord
	for i := range 60 {
		d := api.NetworkRecordDecision("allow")
		if i%2 == 1 {
			d = "deny"
		}
		recs = append(recs, api.NetworkRecord{
			Time:     base.Add(time.Duration(i) * time.Minute),
			Sandbox:  "sb",
			Host:     fmt.Sprintf("h%d.example", i),
			Port:     443,
			Decision: d,
			RuleId:   "preset:x",
			PathType: "http",
			Path:     ptr("/p\x1b[2J"),
		})
	}
	recs = append(recs, api.NetworkRecord{Time: base.Add(2 * time.Hour), Sandbox: "other", Host: "o.example", Port: 443, Decision: "allow", RuleId: "r", PathType: "mcp", McpServer: ptr("github"), McpTool: ptr("create_issue")})
	h.fake.Lock()
	h.fake.LogRecords = recs
	h.fake.Unlock()

	var out policyLogOut
	h.call("policy_log", map[string]any{}, &out)
	if len(out.Records) != defaultLogLimit {
		t.Fatalf("got %d records, want %d", len(out.Records), defaultLogLimit)
	}
	// The last records are kept.
	last := out.Records[len(out.Records)-1]
	if last.Sandbox != "other" || last.MCPServer != "github" || last.MCPTool != "create_issue" || last.PathType != "mcp" {
		t.Errorf("last record = %+v", last)
	}
	if strings.Contains(out.Records[0].Path, "\x1b") {
		t.Errorf("path %q has an escape", out.Records[0].Path)
	}
	h.call("policy_log", map[string]any{"sandbox": "sb", "decision": "deny", "limit": 200}, &out)
	if len(out.Records) != 30 {
		t.Errorf("deny records of sb: %d, want 30", len(out.Records))
	}
	for _, r := range out.Records {
		if r.Decision != "deny" || r.Sandbox != "sb" {
			t.Errorf("record = %+v", r)
		}
	}
	h.call("policy_log", map[string]any{"since": base.Add(59 * time.Minute).Format(time.RFC3339)}, &out)
	if len(out.Records) != 2 || out.Records[0].Time != base.Add(59*time.Minute).Format(time.RFC3339) {
		t.Errorf("records since = %+v", out.Records)
	}
	q := h.fake.RequestsTo("GET", "/v1/policy/log")
	if len(q) == 0 || !strings.Contains(q[0].Query, "limit=50") {
		t.Errorf("requests = %+v", q)
	}
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"limit": 201}, "limit must be"},
		{map[string]any{"decision": "ask"}, "decision must be"},
		{map[string]any{"since": "yesterday"}, "RFC 3339"},
		{map[string]any{"sandbox": "a/b"}, "bad character"},
	} {
		if msg := h.callErr("policy_log", tc.args); !strings.Contains(msg, tc.want) {
			t.Errorf("policy_log %v: error %q, want %q", tc.args, msg, tc.want)
		}
	}
}
