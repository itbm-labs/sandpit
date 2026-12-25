package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestNewChecksOptions(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New with no options: no error")
	}
}

func TestHealth(t *testing.T) {
	h := newHarness(t)
	var got api.Health
	resp := h.expect(http.StatusOK, "GET", "/v1/system/health", nil, &got)
	if got.Status != "ok" {
		t.Errorf("status %q", got.Status)
	}
	if resp.Header.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type %q", resp.Header.Get("Content-Type"))
	}
}

func TestRouting(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v1/nothing", nil)
	h.expectError(http.StatusNotFound, "not_found", "GET", "/v2/sandboxes", nil)
	resp := h.expect(http.StatusMethodNotAllowed, "PATCH", "/v1/policy", nil, nil)
	if !strings.Contains(resp.Header.Get("Allow"), "GET") {
		t.Errorf("Allow %q", resp.Header.Get("Allow"))
	}
	h.expectError(http.StatusMethodNotAllowed, "invalid_argument", "DELETE", "/v1/system/health", nil)
}

func TestRefusesBrowsers(t *testing.T) {
	h := newHarness(t)
	for _, hdr := range [][]string{
		{"Origin", "https://evil.example"},
		{"Origin", "null"},
		{"Origin", ""},
		{"Sec-Fetch-Site", "cross-site"},
		{"Sec-Fetch-Mode", "cors"},
	} {
		h.expectError(http.StatusForbidden, "forbidden", "GET", "/v1/system/health", nil, hdr...)
		h.expectError(http.StatusForbidden, "forbidden", "PUT", "/v1/secrets/global/anthropic", `{"value":"x"}`, hdr...)
	}
	if _, err := h.sec.Get("global", "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("a browser request set a secret: %v", err)
	}
}

func TestBodyChecks(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/policy", `{"default":"balanced","extra":1}`)
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/policy", `{"default":`)
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/policy", `{"default":"balanced"} {}`)
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/policy", `{"default":7}`)
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/policy", `[]`)
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/policy", nil)
	h.expectError(http.StatusUnsupportedMediaType, "invalid_argument", "PUT", "/v1/policy", []byte(`{}`), "Content-Type", "text/plain")
	big := `{"default":"` + strings.Repeat("a", maxJSONBody) + `"}`
	h.expectError(http.StatusRequestEntityTooLarge, "invalid_argument", "PUT", "/v1/policy", big)
}

func TestErrorMapping(t *testing.T) {
	tests := []struct {
		err    error
		status int
		code   string
	}{
		{&sandbox.Error{Code: sandbox.CodeInvalid, Message: "m"}, 400, "invalid_argument"},
		{&sandbox.Error{Code: sandbox.CodeForbidden, Message: "m"}, 403, "forbidden"},
		{&sandbox.Error{Code: sandbox.CodeNotFound, Message: "m"}, 404, "not_found"},
		{&sandbox.Error{Code: sandbox.CodeConflict, Message: "m"}, 409, "conflict"},
		{&sandbox.Error{Code: sandbox.CodeNotImplemented, Message: "m"}, 501, "not_implemented"},
		{&sandbox.Error{Code: sandbox.CodeUnavailable, Message: "m"}, 503, "unavailable"},
		{&sandbox.Error{Code: sandbox.CodeInternal, Message: "m"}, 500, "internal"},
		{&sandbox.Error{Code: "strange", Message: "m"}, 500, "internal"},
		{fmt.Errorf("wrap: %w", &sandbox.Error{Code: sandbox.CodeConflict, Message: "m"}), 409, "conflict"},
		{fmt.Errorf("x: %w", policy.ErrInvalid), 400, "invalid_argument"},
		{fmt.Errorf("x: %w", policy.ErrConflict), 409, "conflict"},
		{fmt.Errorf("x: %w", policy.ErrRuleNotFound), 404, "not_found"},
		{fmt.Errorf("x: %w", approvals.ErrInvalidAnswer), 400, "invalid_argument"},
		{approvals.ErrNotFound, 404, "not_found"},
		{templates.ErrNotFound, 404, "not_found"},
		{templates.ErrInUse, 409, "conflict"},
		{secrets.ErrNotFound, 404, "not_found"},
		{backend.ErrNotRunning, 409, "conflict"},
		{context.Canceled, 503, "unavailable"},
		{fmt.Errorf("write policy file: %w", syscall.ENOSPC), 503, "unavailable"},
		{errors.New("boom"), 500, "internal"},
	}
	for _, tt := range tests {
		e := toAPIError(tt.err)
		if e.Status != tt.status || e.Code != tt.code || e.Message == "" {
			t.Errorf("%v: got %d %s %q, want %d %s", tt.err, e.Status, e.Code, e.Message, tt.status, tt.code)
		}
	}
	if e := toAPIError(fmt.Errorf("write policy file: %w", syscall.ENOSPC)); e.Hint != diskspace.Hint || !strings.HasPrefix(e.Message, diskspace.Message) {
		t.Errorf("a full disk: %+v", e)
	}
	if e := toAPIError(fmt.Errorf("x: %w", &policy.ConflictError{ID: "r-1a2b3c4d"})); e.Status != 409 || !strings.HasSuffix(e.Hint, "sandpit policy rm r-1a2b3c4d") {
		t.Errorf("a rule conflict: %+v", e)
	}
	for err, cmd := range map[error]string{
		policy.ErrRuleNotFound: "sandpit policy ls",
		approvals.ErrNotFound:  "sandpit approvals",
		secrets.ErrNotFound:    "sandpit secret ls",
	} {
		if e := toAPIError(fmt.Errorf("x: %w", err)); !strings.HasSuffix(e.Hint, cmd) {
			t.Errorf("%v: hint %q, want the command %q", err, e.Hint, cmd)
		}
	}
	e := toAPIError(&sandbox.Error{Code: sandbox.CodeNotFound, Message: "m", Hint: "h"})
	if e.Hint != "h" {
		t.Errorf("hint %q", e.Hint)
	}
}

func TestNoManager(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/sandboxes"},
		{"POST", "/v1/sandboxes"},
		{"GET", "/v1/sandboxes/x"},
		{"DELETE", "/v1/sandboxes/x"},
		{"POST", "/v1/sandboxes/x/start"},
		{"POST", "/v1/sandboxes/x/stop"},
		{"POST", "/v1/sandboxes/x/restart"},
		{"GET", "/v1/sandboxes/x/logs"},
		{"POST", "/v1/templates/prune"},
		{"PATCH", "/v1/sandboxes/x"},
		{"POST", "/v1/sandboxes/x/exec"},
		{"GET", "/v1/execs/x.y"},
		{"GET", "/v1/execs/x.y/attach"},
		{"GET", "/v1/sandboxes/x/files?path=/a"},
		{"PUT", "/v1/sandboxes/x/files?path=/a"},
		{"GET", "/v1/sandboxes/x/ports"},
		{"POST", "/v1/sandboxes/x/ports"},
		{"DELETE", "/v1/sandboxes/x/ports?host_port=8080"},
		{"GET", "/v1/operations/x"},
		{"GET", "/v1/templates"},
		{"POST", "/v1/templates/pull"},
		{"DELETE", "/v1/templates/x"},
		{"GET", "/v1/system/df"},
	} {
		h.expectError(http.StatusServiceUnavailable, "unavailable", c.method, c.path, nil)
	}
	// System info works with no manager.
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.SandboxesTotal != 0 {
		t.Errorf("total %d", info.SandboxesTotal)
	}
}

func TestPolicySettings(t *testing.T) {
	h := newHarness(t)
	var p api.Policy
	h.expect(http.StatusOK, "GET", "/v1/policy", nil, &p)
	if p.Default != "balanced" || p.PresetVersion == "" || p.Approvals.Enabled || p.Approvals.TimeoutSeconds != 30 {
		t.Errorf("policy %+v", p)
	}
	if p.File == nil || *p.File != h.paths.PolicyFile() {
		t.Errorf("file %v", p.File)
	}

	h.expect(http.StatusOK, "PUT", "/v1/policy", map[string]any{"default": "deny-all"}, &p)
	if p.Default != "deny-all" || h.pol.Preset() != policy.PresetDenyAll {
		t.Errorf("preset %s, engine %s", p.Default, h.pol.Preset())
	}
	h.expect(http.StatusOK, "PUT", "/v1/policy", map[string]any{"approvals": map[string]any{"enabled": true, "timeout_seconds": 45}}, &p)
	if !p.Approvals.Enabled || p.Approvals.TimeoutSeconds != 45 {
		t.Errorf("approvals %+v", p.Approvals)
	}
	if s := h.live.Get(); !s.Approvals.Enabled || s.Approvals.Timeout.D() != 45*time.Second {
		t.Errorf("settings %+v", s.Approvals)
	}
	if b, err := os.ReadFile(h.paths.SettingsFile()); err != nil || !strings.Contains(string(b), "enabled: true") {
		t.Errorf("settings file %q, %v", b, err)
	}
	h.expect(http.StatusOK, "PUT", "/v1/policy", map[string]any{}, &p)
	if p.Default != "deny-all" {
		t.Errorf("empty update changed the preset: %s", p.Default)
	}

	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/policy", map[string]any{"default": "open"})
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/policy", map[string]any{"approvals": map[string]any{"enabled": true, "timeout_seconds": 0}})
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/policy", map[string]any{"approvals": map[string]any{"enabled": true}})
}

func TestPolicyRules(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "claude-app"})

	var r1 api.PolicyRule
	h.expect(http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"api.stripe.com"}}, &r1)
	if r1.Id == "" || r1.Source != "user" || r1.Decision != "allow" || r1.Sandbox != nil {
		t.Errorf("rule %+v", r1)
	}
	// A sandbox ID becomes the sandbox name.
	var r2 api.PolicyRule
	h.expect(http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "http", "hosts": []string{"api.github.com"}, "methods": []string{"GET"}, "sandbox": "0123456789ab"}, &r2)
	if r2.Sandbox == nil || *r2.Sandbox != "claude-app" || r2.Methods == nil || (*r2.Methods)[0] != "GET" {
		t.Errorf("rule %+v", r2)
	}

	var list []api.PolicyRule
	h.expect(http.StatusOK, "GET", "/v1/policy/rules", nil, &list)
	if len(list) != 2 {
		t.Fatalf("rules %+v", list)
	}
	h.expect(http.StatusOK, "GET", "/v1/policy/rules?sandbox=other", nil, &list)
	if len(list) != 1 || list[0].Id != r1.Id {
		t.Errorf("rules of other %+v", list)
	}
	var withPreset []api.PolicyRule
	h.expect(http.StatusOK, "GET", "/v1/policy/rules?include_preset=true", nil, &withPreset)
	if len(withPreset) <= 2 {
		t.Errorf("include_preset gave %d rules", len(withPreset))
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/policy/rules?include_preset=maybe", nil)

	// Errors.
	h.expectError(http.StatusConflict, "conflict", "POST", "/v1/policy/rules", map[string]any{"decision": "deny", "kind": "network", "hosts": []string{"api.stripe.com"}})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"bad host!"}})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{}})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/rules", map[string]any{"decision": "maybe", "kind": "network", "hosts": []string{"a.com"}})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "dns", "hosts": []string{"a.com"}})

	// Remove one rule, with the wrong scope first.
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/policy/rules?id="+r2.Id+"&sandbox=other", nil)
	h.expect(http.StatusNoContent, "DELETE", "/v1/policy/rules?id="+r2.Id+"&sandbox=claude-app", nil, nil)
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/policy/rules?id="+r2.Id, nil)
	// Remove the global scope.
	h.expect(http.StatusNoContent, "DELETE", "/v1/policy/rules", nil, nil)
	h.expect(http.StatusOK, "GET", "/v1/policy/rules", nil, &list)
	if len(list) != 0 {
		t.Errorf("rules after scope removal %+v", list)
	}
}

func TestPolicyCheck(t *testing.T) {
	h := newHarness(t)
	h.expect(http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "network", "hosts": []string{"api.example.com"}}, nil)
	h.expect(http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"decision": "allow", "kind": "http", "hosts": []string{"api.example.com"}, "methods": []string{"GET"}}, nil)
	h.expect(http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"decision": "deny", "kind": "network", "hosts": []string{"bad.example.com"}}, nil)

	var res api.PolicyCheckResult
	h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"url": "https://api.example.com/v1/x"}, &res)
	if res.Decision != "allow" || res.Host != "api.example.com" || res.Port != 443 || !res.Intercept || res.RuleId == "" || res.Rule == nil {
		t.Errorf("GET check %+v", res)
	}
	h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"url": "https://api.example.com/v1/x", "method": "POST"}, &res)
	if res.Decision != "deny" {
		t.Errorf("POST check %+v", res)
	}
	h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": "bad.example.com:8443"}, &res)
	if res.Decision != "deny" || res.Port != 8443 || res.Rule == nil || res.Rule.Decision != "deny" {
		t.Errorf("deny check %+v", res)
	}
	h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": "10.0.0.1", "port": 22}, &res)
	if res.Decision != "deny" || res.RuleId != policy.RulePrivateAddress || res.Port != 22 {
		t.Errorf("private check %+v", res)
	}
	h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": "http://registry.npmjs.org/x"}, &res)
	if res.Port != 80 || res.Host != "registry.npmjs.org" {
		t.Errorf("URL in host %+v", res)
	}

	for _, body := range []map[string]any{
		{},
		{"url": "ftp://a.com/"},
		{"url": "https://"},
		{"url": "https://u:p@a.com/"},
		{"url": "https://a.com/", "host": "a.com"},
		{"host": "a.com:99999"},
		{"host": "a.com", "port": 0},
		{"host": "not a host"},
	} {
		h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/policy/check", body)
	}
}

// TestPolicyCheckOnlyInjected checks that a check tells about
// credentials.only_injected.
func TestPolicyCheckOnlyInjected(t *testing.T) {
	h := newHarness(t)
	check := func(host string) (out api.PolicyCheckResult) {
		t.Helper()
		h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": host}, &out)
		return out
	}
	if res := check("api.deepseek.com"); res.Decision != "allow" || res.Intercept || strings.Contains(res.Reason, "only_injected") {
		t.Errorf("the setting is off: %+v", res)
	}
	if err := os.WriteFile(h.paths.SettingsFile(), []byte("credentials:\n  only_injected: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.live.Reload(); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]string{
		"api.deepseek.com": "only with a credential that it writes.",
		"github.com":       "blocks a request to this host with a credential that it does not write.",
	} {
		if res := check(host); res.Decision != "allow" || !res.Intercept || !strings.HasSuffix(res.Reason, want) {
			t.Errorf("%s: %+v", host, res)
		}
	}
	if res := check("registry.npmjs.org"); res.Intercept || strings.Contains(res.Reason, "only_injected") {
		t.Errorf("another host: %+v", res)
	}
}

func TestPolicyLog(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "sb1"})
	base := time.Now().UTC().Add(-time.Hour)
	h.aud.Write(audit.Record{Time: base, Sandbox: "sb1", Host: "a.com", Port: 443, PathType: audit.PathForward, Decision: "allow", RuleID: "r-1"})
	h.aud.Write(audit.Record{Time: base.Add(time.Minute), Sandbox: "sb1", Host: "b.com", Port: 443, PathType: audit.PathTCP, Decision: "deny", RuleID: "preset:default-deny", Reason: "no rule"})
	h.aud.Write(audit.Record{Time: base.Add(2 * time.Minute), Sandbox: "sb2", Host: "c.com", Port: 80, PathType: audit.PathIntercepted, Decision: "allow", RuleID: "r-2", Method: "GET", Path: "/x", Status: 200})

	var recs []api.NetworkRecord
	h.expect(http.StatusOK, "GET", "/v1/policy/log", nil, &recs)
	if len(recs) != 3 || recs[0].Host != "a.com" || recs[2].Method == nil || *recs[2].Method != "GET" {
		t.Fatalf("records %+v", recs)
	}
	h.expect(http.StatusOK, "GET", "/v1/policy/log?sandbox=0123456789ab&decision=deny", nil, &recs)
	if len(recs) != 1 || recs[0].Host != "b.com" || recs[0].Reason == nil {
		t.Errorf("filtered records %+v", recs)
	}
	h.expect(http.StatusOK, "GET", "/v1/policy/log?limit=1", nil, &recs)
	if len(recs) != 1 || recs[0].Host != "c.com" {
		t.Errorf("limited records %+v", recs)
	}
	since := base.Add(90 * time.Second).Format(time.RFC3339)
	h.expect(http.StatusOK, "GET", "/v1/policy/log?since="+since, nil, &recs)
	if len(recs) != 1 || recs[0].Host != "c.com" {
		t.Errorf("since records %+v", recs)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/policy/log?decision=ask", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/policy/log?limit=-1", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/policy/log?since=yesterday", nil)
}

func TestApprovals(t *testing.T) {
	h := newHarness(t)
	if err := h.live.SetApprovals(true, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	type result struct {
		a  policy.Action
		id string
	}
	ask := func(port uint16) chan result {
		ch := make(chan result, 1)
		go func() {
			a, id := h.appr.Ask(context.Background(), approvals.Request{Sandbox: "sb1", Host: "new.example.com", IP: netip.MustParseAddr("93.184.216.34"), Port: port, PathType: "forward"})
			ch <- result{a, id}
		}()
		return ch
	}
	waitPending := func(n int) []api.Approval {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			var list []api.Approval
			h.expect(http.StatusOK, "GET", "/v1/approvals", nil, &list)
			if len(list) == n || time.Now().After(deadline) {
				if len(list) != n {
					t.Fatalf("approvals %+v, want %d", list, n)
				}
				return list
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	ch := ask(443)
	list := waitPending(1)
	p := list[0]
	if p.Host != "new.example.com" || p.Port != 443 || p.State != "pending" || p.Sandbox != "sb1" {
		t.Errorf("approval %+v", p)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "maybe"})
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "allow", "scope": "forever"})
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/approvals/nope", map[string]any{"decision": "deny"})
	// A deny adds no rule, so it takes no lasting scope.
	for _, sc := range []string{"sandbox", "always"} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "deny", "scope": sc})
		if !strings.Contains(e.Message, "its scope must be once") || e.Hint == nil || !strings.Contains(*e.Hint, "sandpit policy deny") {
			t.Errorf("deny %s: %+v", sc, e)
		}
	}
	if n := len(waitPending(1)); n != 1 {
		t.Fatalf("%d approvals wait after the refused deny", n)
	}
	var ans api.Approval
	h.expect(http.StatusOK, "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "allow", "scope": "sandbox"}, &ans)
	if ans.State != "allowed" {
		t.Errorf("answer %+v", ans)
	}
	r := <-ch
	if r.a != policy.Allow || !strings.HasPrefix(r.id, "r-") {
		t.Errorf("ask result %+v", r)
	}
	if rules := h.pol.Rules("sb1", false); len(rules) != 1 || rules[0].Source != policy.SourceApproval {
		t.Errorf("rules %+v", rules)
	}
	// A second answer finds nothing.
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "deny"})

	// No port: only "once" works.
	ch = ask(0)
	p = waitPending(1)[0]
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "allow", "scope": "always"})
	h.expect(http.StatusOK, "POST", "/v1/approvals/"+p.Id, map[string]any{"decision": "deny"}, &ans)
	if r := <-ch; r.a != policy.Deny || ans.State != "denied" {
		t.Errorf("deny result %+v, answer %+v", r, ans)
	}
}

func TestServices(t *testing.T) {
	h := newHarness(t)
	var list []api.Service
	h.expect(http.StatusOK, "GET", "/v1/services", nil, &list)
	found := map[string]api.Service{}
	for _, s := range list {
		found[s.Name] = s
	}
	a, ok := found["anthropic"]
	if !ok || len(a.Env) == 0 || a.Env[0] != "ANTHROPIC_API_KEY" || len(a.Hosts) == 0 || a.Injection == nil {
		t.Errorf("anthropic %+v", a)
	}
	if aws, ok := found["aws"]; !ok || aws.Available == nil || !*aws.Available {
		t.Errorf("aws %+v", aws)
	}
	if gh := found["github"]; gh.Injection == nil || !strings.Contains(*gh.Injection, "bearer") {
		t.Errorf("github %+v", gh)
	}
}

func TestSecrets(t *testing.T) {
	const value = "sk-ant-api03-VERYSECRETVALUE-0123456789"
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "claude-app"})

	var s api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": value}, &s)
	if s.Scope != "global" || s.Name != "anthropic" || s.Kind != "service" || s.Store == nil || *s.Store != secrets.BackendMemory || s.UpdatedAt == nil || s.Hosts == nil {
		t.Errorf("secret %+v", s)
	}
	if v, err := h.sec.Get("global", "anthropic"); err != nil || string(v) != value {
		t.Errorf("stored %q, %v", v, err)
	}
	// A sandbox ID is stored under the sandbox name.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/0123456789ab/github", map[string]any{"value": value + "-gh"}, &s)
	if s.Scope != "claude-app" {
		t.Errorf("scope %q", s.Scope)
	}
	var list []api.Secret
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
	if len(list) != 2 || list[0].Scope != "claude-app" || list[1].Scope != "global" {
		t.Errorf("list %+v", list)
	}
	// System secrets are never listed.
	if err := h.sec.Set(secrets.ScopeSystem, "ca-key", []byte("PRIVATEKEY")); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
	for _, e := range list {
		if e.Scope == "system" {
			t.Errorf("system secret listed: %+v", e)
		}
	}

	// Errors.
	// The aws value must be a complete AWS key.
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/aws", map[string]any{"value": value})
	// A custom secret name with no definition (see custom_secrets_test.go).
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/my-token", map[string]any{"value": value})
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit secret set-custom") {
		t.Errorf("custom secret error %+v", e)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/bad%20name", map[string]any{"value": value})
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/system/anthropic", map[string]any{"value": value})
	h.expectError(http.StatusNotFound, "not_found", "PUT", "/v1/secrets/nosuchbox/anthropic", map[string]any{"value": value})
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": ""})
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": "  \n"})
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/anthropic", map[string]any{})
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": value, "hosts": []string{"x"}})
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": strings.Repeat("x", secrets.MaxValueSize+1)})

	// Remove.
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/claude-app/github", nil, nil)
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/secrets/claude-app/github", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "DELETE", "/v1/secrets/system/ca-key", nil)
	// A scope of a removed sandbox can be cleaned up.
	if err := h.sec.Set("gone-box", "openai", []byte(value)); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/gone-box/openai", nil, nil)

	// No answer and no log line holds a value.
	for _, v := range []string{value, "PRIVATEKEY"} {
		if strings.Contains(string(h.allBodies()), v) {
			t.Errorf("an API answer holds the secret value %q", v)
		}
		if strings.Contains(h.logs.String(), v) {
			t.Errorf("the log holds the secret value %q", v)
		}
	}
}

func TestSecretsNeedManagerForSandboxScope(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "PUT", "/v1/secrets/somebox/anthropic", map[string]any{"value": "v"})
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": "v"}, nil)
}

func TestSystemInfo(t *testing.T) {
	h := newHarness(t, func(o *Options) {
		o.Drivers = map[string]backend.Driver{
			"gvisor": fakeDriver{check: backend.Check{Name: "gvisor", Available: true, Limited: []string{"docker"}, Details: map[string]string{"runsc": "/usr/local/bin/runsc"}}},
			"other":  fakeDriver{check: backend.Check{Name: "other", Reason: "not on this host"}},
		}
	})
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "a", State: sandbox.StateRunning})
	mgr.add(&sandbox.Sandbox{ID: "0123456789ac", Name: "b", State: sandbox.StateStopped})
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.Version == "" || info.Os == "" || info.Arch == "" || info.DefaultBackend != "gvisor" || info.Preset != "balanced" ||
		info.SecretStore != secrets.BackendMemory || info.SandboxesTotal != 2 || info.SandboxesRunning != 1 || info.Approvals.TimeoutSeconds != 30 {
		t.Errorf("info %+v", info)
	}
	if len(info.Backends) != 2 || info.Backends[0].Name != "gvisor" || !info.Backends[0].Available || info.Backends[0].Limited == nil ||
		info.Backends[1].Available || info.Backends[1].Reason == nil {
		t.Errorf("backends %+v", info.Backends)
	}
	if info.Paths["socket"] != h.paths.Socket() || info.Paths["config"] != h.paths.ConfigDir {
		t.Errorf("paths %+v", info.Paths)
	}

	var du api.DiskUsage
	h.expect(http.StatusOK, "GET", "/v1/system/df", nil, &du)
	if du.TemplatesBytes != 5000 || len(du.Sandboxes) != 2 || du.TotalBytes != 7000 {
		t.Errorf("df %+v", du)
	}
	if deref(du.LeftoverBytes) != 7 || du.Templates == nil || du.Volumes != nil {
		t.Errorf("df of the templates %+v", du)
	}
	if u := du.Sandboxes[1]; deref(u.LimitBytes) != 9000 || deref(u.State) != api.SandboxStateStopped {
		t.Errorf("df of a sandbox %+v", u)
	}
	newFakeTasks(t, h, t.TempDir())
	h.expect(http.StatusOK, "GET", "/v1/system/df", nil, &du)
	if deref(du.TaskBytes) != 2048 || du.TotalBytes != 7000+2048 {
		t.Errorf("df with tasks %+v", du)
	}
}

// TestSystemInfoCheckBackend checks that the default backend comes after the
// new checks of the manager.
func TestSystemInfoCheckBackend(t *testing.T) {
	var checked atomic.Bool
	h := newHarness(t, func(o *Options) {
		o.Drivers = map[string]backend.Driver{"libkrun": fakeDriver{check: backend.Check{Name: "libkrun", Reason: "from the driver"}}}
		o.CheckBackend = func(_ context.Context, n string) backend.Check {
			checked.Store(true)
			return backend.Check{Name: n, Available: true}
		}
		o.DefaultBackend = func() string {
			if !checked.Load() {
				return "gvisor"
			}
			return "libkrun"
		}
	})
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	if info.DefaultBackend != "libkrun" || len(info.Backends) != 1 || !info.Backends[0].Available {
		t.Errorf("info %+v", info)
	}
}

func TestRequestLog(t *testing.T) {
	h := newHarness(t)
	h.expect(http.StatusOK, "GET", "/v1/policy/log?sandbox=querysecret", nil, nil)
	// A bad token gives 401, and the log has no part of it.
	h.expect(http.StatusUnauthorized, "GET", "/v1/system/health", nil, nil, "Authorization", "Bearer headersecret")
	logs := h.logs.String()
	if !strings.Contains(logs, `"path":"/v1/policy/log"`) || !strings.Contains(logs, `"status":200`) || !strings.Contains(logs, `"method":"GET"`) {
		t.Errorf("no request log line: %s", logs)
	}
	for _, v := range []string{"querysecret", "headersecret"} {
		if strings.Contains(logs, v) {
			t.Errorf("the log holds %q: %s", v, logs)
		}
	}
}

func TestPanicIsInternalError(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.panics["Get"] = true
	h.expectError(http.StatusInternalServerError, "internal", "GET", "/v1/sandboxes/x", nil)
	if !strings.Contains(h.logs.String(), "panic in an API handler") {
		t.Error("the panic is not logged")
	}
	// The server still works.
	h.expect(http.StatusOK, "GET", "/v1/system/health", nil, nil)
}
