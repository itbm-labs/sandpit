package mcpgw

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// rateSettings gives settings with a credentials.rate_limits map that a
// test can change while the upstream runs.
type rateSettings struct {
	mu     sync.Mutex
	limits map[string]config.RateLimit
}

func (s *rateSettings) set(t *testing.T, limits map[string]string) {
	t.Helper()
	m := map[string]config.RateLimit{}
	for k, v := range limits {
		r, err := config.ParseRateLimit(v)
		if err != nil {
			t.Fatal(err)
		}
		m[k] = r
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits = m
}

func (s *rateSettings) get() config.Settings {
	st := config.Defaults()
	s.mu.Lock()
	defer s.mu.Unlock()
	st.Credentials.RateLimits = s.limits
	return st
}

// checkRateRecord checks the one deny record of the rate limit of binding.
func checkRateRecord(t *testing.T, rlog *recordLog, binding string) {
	t.Helper()
	var recs []audit.Record
	for _, r := range rlog.all() {
		if r.RuleID == policy.RuleCredentialRateLimit {
			recs = append(recs, r)
		}
	}
	if len(recs) != 1 {
		t.Fatalf("%d rate limit records, want 1: %+v", len(recs), rlog.all())
	}
	r := recs[0]
	if r.Decision != string(policy.Deny) || r.Kind != audit.KindMCPCall || r.PathType != audit.PathMCP ||
		r.Status != CodeRateLimited || r.Host != testMCPHost || r.Port != 443 || r.Sandbox != "box" ||
		r.MCPServer != "global/remote" || r.MCPMethod != "tools/call" || r.MCPTool != "echo" ||
		!strings.Contains(r.Reason, binding) {
		t.Errorf("record = %+v", r)
	}
}

// checkRateAlert checks the one credential-rate alert of binding. The
// scrub of an answer can send other alerts.
func checkRateAlert(t *testing.T, alerts *alertLog, binding, limit string) {
	t.Helper()
	var all []sentAlert
	for _, a := range alerts.all() {
		if a.Alert.Kind == events.AlertCredentialRate {
			all = append(all, a)
		}
	}
	if len(all) != 1 {
		t.Fatalf("%d alerts, want 1: %+v", len(all), all)
	}
	a := all[0]
	if a.Sandbox != "box" || a.Alert.Details["binding"] != binding ||
		a.Alert.Details["limit"] != limit || a.Alert.Details["host"] != testMCPHost+":443" {
		t.Errorf("alert = %+v", a)
	}
}

// TestHTTPUpstreamRateLimit checks the rate limit of the credential of an
// MCP server (binding "mcp:<server>"): each message to the server takes
// one request. Over the limit, the guest gets CodeRateLimited, the server
// gets nothing, and the audit log gets one deny record.
func TestHTTPUpstreamRateLimit(t *testing.T) {
	e := newEchoServer(t)
	store := memStore(t, map[string]string{"mcpkey": testAuthValue})
	rlog := &recordLog{}
	alerts := &alertLog{}
	settings := &rateSettings{}
	opts := e.options(store)
	opts.Injector = credentials.NewInjectorOptions(credentials.InjectorOptions{
		Store:      store,
		RateLimits: credentials.NewRateLimiter(credentials.RateLimitOptions{Settings: settings.get, Alerts: alerts}),
	})
	opts.Auditor = NewAuditor(AuditOptions{Log: rlog, Alerts: alerts})
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), opts)
	ctx := testCtx(t)

	// The session starts with no limit. The limit then has an effect at
	// the next message.
	if text := callText(t, u, "echo", map[string]string{"text": "start"}); text != "echo:start" {
		t.Fatalf("result = %q", text)
	}
	settings.set(t, map[string]string{"mcp:remote": "2/m"})
	for _, s := range []string{"a", "b"} {
		if text := callText(t, u, "echo", map[string]string{"text": s}); text != "echo:"+s {
			t.Fatalf("result = %q", text)
		}
	}
	_, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]string{"text": "c"}})
	assertRPCError(t, err, CodeRateLimited, policy.RuleCredentialRateLimit)
	if refused := (*refusedError)(nil); !errors.As(err, &refused) {
		t.Errorf("the error %T does not tell that the gateway refused the call", err)
	}
	if !strings.Contains(err.Error(), "mcp:remote") || !strings.Contains(err.Error(), "2/m") {
		t.Errorf("error = %v", err)
	}
	if calls := e.echoCalls(); !slices.Equal(calls, []string{"start", "a", "b"}) {
		t.Errorf("the server got the calls %q", calls)
	}
	checkRateRecord(t, rlog, "mcp:remote")
	checkRateAlert(t, alerts, "mcp:remote", "2/m")
	for _, s := range []string{rlog.json(t), alerts.json(t), err.Error()} {
		if strings.Contains(s, testAuthValue) {
			t.Errorf("the auth value is in %s", s)
		}
	}

	// A larger limit lets the session go on. The bucket keeps its used
	// requests.
	settings.set(t, map[string]string{"mcp:remote": "3/m"})
	if text := callText(t, u, "echo", map[string]string{"text": "d"}); text != "echo:d" {
		t.Errorf("result = %q", text)
	}
	_, err = u.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]string{"text": "e"}})
	assertRPCError(t, err, CodeRateLimited, policy.RuleCredentialRateLimit)
	// A server with no auth has no credential to count.
	e2 := newEchoServer(t)
	opts2 := e2.options(store)
	opts2.Injector = opts.Injector
	u2 := e2.upstream(remoteDef(mcpdef.Auth{}), opts2)
	for _, s := range []string{"x", "y", "z", "w"} {
		if text := callText(t, u2, "echo", map[string]string{"text": s}); text != "echo:"+s {
			t.Errorf("no auth: result = %q", text)
		}
	}
}

// TestHTTPUpstreamCustomRateLimit checks the rate limit of a custom
// secret of the sandbox that the MCP gateway writes into a request to a
// server.
func TestHTTPUpstreamCustomRateLimit(t *testing.T) {
	e := newEchoServer(t)
	store := memStore(t, map[string]string{"mcptok": testCustomValue})
	cs, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "mcptok", Hosts: []string{testMCPHost}, Places: credentials.CustomPlaces(),
		Env: []string{"MCPTOK"}, Prefix: credentials.DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewSandbox("box", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !creds.EnsureCustom(cs) {
		t.Fatal("EnsureCustom added no binding")
	}
	var ph string
	for _, b := range creds.Bindings {
		if b.Custom && b.Service == "mcptok" {
			ph = b.Placeholder
		}
	}
	rlog := &recordLog{}
	alerts := &alertLog{}
	settings := &rateSettings{}
	opts := e.options(store)
	opts.Injector = credentials.NewInjectorOptions(credentials.InjectorOptions{
		Store:      store,
		Custom:     cs,
		RateLimits: credentials.NewRateLimiter(credentials.RateLimitOptions{Settings: settings.get, Alerts: alerts}),
	})
	opts.Credentials = func(Sandbox) *credentials.Sandbox { return creds }
	opts.Auditor = NewAuditor(AuditOptions{Log: rlog, Alerts: alerts, Redact: func(_, s string) string {
		return opts.Injector.Redact(creds, s)
	}})
	u := e.upstream(remoteDef(mcpdef.Auth{}), opts)
	ctx := testCtx(t)

	if text := callText(t, u, "echo", map[string]string{"text": "start"}); text != "echo:start" {
		t.Fatalf("result = %q", text)
	}
	settings.set(t, map[string]string{"mcptok": "1/h"})
	if text := callText(t, u, "echo", map[string]string{"text": ph}); text != "echo:"+ph {
		t.Fatalf("result = %q", text)
	}
	_, err = u.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]string{"text": ph}})
	assertRPCError(t, err, CodeRateLimited, policy.RuleCredentialRateLimit)
	if calls := e.echoCalls(); !slices.Equal(calls, []string{"start", testCustomValue}) {
		t.Errorf("the server got the calls %q", calls)
	}
	checkRateRecord(t, rlog, "mcptok")
	checkRateAlert(t, alerts, "mcptok", "1/h")
	for _, s := range []string{rlog.json(t), alerts.json(t), err.Error()} {
		if strings.Contains(s, testCustomValue) || strings.Contains(s, ph) {
			t.Errorf("a value is in %s", s)
		}
	}
}

// TestHTTPUpstreamRateLimitAllOrNothing checks a message that gets the
// credential of the server and a custom secret of the sandbox: it goes
// only when both bindings have a request left, and a refused message
// takes nothing from the other binding.
func TestHTTPUpstreamRateLimitAllOrNothing(t *testing.T) {
	e := newEchoServer(t)
	store := memStore(t, map[string]string{"mcpkey": testAuthValue, "mcptok": testCustomValue})
	cs, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "mcptok", Hosts: []string{testMCPHost}, Places: credentials.CustomPlaces(),
		Env: []string{"MCPTOK"}, Prefix: credentials.DefaultCustomPrefix}); err != nil {
		t.Fatal(err)
	}
	creds, err := credentials.NewSandbox("box", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !creds.EnsureCustom(cs) {
		t.Fatal("EnsureCustom added no binding")
	}
	settings := &rateSettings{}
	opts := e.options(store)
	opts.Injector = credentials.NewInjectorOptions(credentials.InjectorOptions{
		Store:      store,
		Custom:     cs,
		RateLimits: credentials.NewRateLimiter(credentials.RateLimitOptions{Settings: settings.get}),
	})
	opts.Credentials = func(Sandbox) *credentials.Sandbox { return creds }
	u := e.upstream(remoteDef(mcpdef.Auth{Secret: "mcpkey"}), opts)
	ctx := testCtx(t)

	if text := callText(t, u, "echo", map[string]string{"text": "start"}); text != "echo:start" {
		t.Fatalf("result = %q", text)
	}
	// Each message has a body, so it counts for the custom secret of the
	// host too.
	settings.set(t, map[string]string{"mcp:remote": "1/h", "mcptok": "2/h"})
	if text := callText(t, u, "echo", map[string]string{"text": "a"}); text != "echo:a" {
		t.Fatalf("result = %q", text)
	}
	for range 3 {
		_, err := u.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]string{"text": "b"}})
		assertRPCError(t, err, CodeRateLimited, "mcp:remote")
	}
	// mcptok still has one request: the refused messages took nothing.
	settings.set(t, map[string]string{"mcptok": "2/h"})
	if text := callText(t, u, "echo", map[string]string{"text": "c"}); text != "echo:c" {
		t.Fatalf("mcptok lost a request to a refused message: result = %q", text)
	}
	_, err = u.CallTool(ctx, &mcp.CallToolParams{Name: "echo", Arguments: map[string]string{"text": "d"}})
	assertRPCError(t, err, CodeRateLimited, "mcptok")
	if calls := e.echoCalls(); !slices.Equal(calls, []string{"start", "a", "c"}) {
		t.Errorf("the server got the calls %q", calls)
	}
}
