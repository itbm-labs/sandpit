package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// hookLimit is the time limit of the hooks in the tests that do not test the
// limit. A busy computer can need more than the default of 2 seconds to
// start a script.
const hookLimit = time.Minute

// writeScript writes an executable shell script.
func writeScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts need a Unix host")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	path := filepath.Join(t.TempDir(), "hook")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExecHook(t *testing.T) {
	t.Setenv("SANDPIT_TEST_SECRET", "sk-very-secret")
	dir := t.TempDir()
	in := filepath.Join(dir, "in.json")
	env := filepath.Join(dir, "env.txt")
	allow := writeScript(t, "cat > "+in+"\nenv > "+env+"\necho '{\"decision\":\"allow\",\"reason\":\"company \\u0001rule\"}'\n")
	req := Request{Sandbox: "box", Host: "git.corp.example", IP: ip("8.8.8.8"), Port: 443, Method: "GET", Path: "/a?token=x", Phase: PhaseHTTP}

	h := NewExecHook(allow, hookLimit)
	if h.Name() != "hook" {
		t.Errorf("Name() = %q", h.Name())
	}
	a, err := h.Decide(context.Background(), req)
	if err != nil || a != Allow {
		t.Fatalf("Decide = %q, %v", a, err)
	}
	var got HookInput
	if err := json.Unmarshal([]byte(readFile(t, in)), &got); err != nil {
		t.Fatal(err)
	}
	want := HookInput{Sandbox: "box", Phase: "http", Host: "git.corp.example", IP: "8.8.8.8", Port: 443, Method: "GET", Path: "/a"}
	if got != want {
		t.Errorf("hook input %+v, want %+v", got, want)
	}
	if strings.Contains(readFile(t, env), "sk-very-secret") {
		t.Error("the hook got a secret from the environment of the daemon")
	}
	if !strings.Contains(readFile(t, env), "SANDPIT_HOOK=decision") {
		t.Error("no SANDPIT_HOOK variable")
	}

	// The reason goes into the decision, with no control characters.
	e := newTestEngine(t, "default: deny-all\n", Options{Hooks: []DecisionHook{h}})
	d := e.Decide(context.Background(), conn("box", "x.example", 443))
	if d.Action != Allow || d.RuleID != "hook:hook" || !strings.Contains(d.Reason, "company ?rule") {
		t.Errorf("decision %+v", d)
	}

	tests := []struct {
		name, body string
		want       Action
		wantErr    bool
	}{
		{"deny", "echo '{\"decision\":\"deny\"}'", Deny, false},
		{"abstain", "echo '{\"decision\":\"\"}'", "", false},
		{"bad decision", "echo '{\"decision\":\"ask\"}'", "", true},
		{"bad json", "echo 'allow'", "", true},
		{"no output", "true", "", true},
		{"exit code", "echo '{\"decision\":\"allow\"}'; exit 3", "", true},
		{"too much output", "yes '{\"decision\":\"allow\"}' | head -c 200000", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := NewExecHook(writeScript(t, tt.body), hookLimit)
			a, err := h.Decide(context.Background(), req)
			if a != tt.want || (err != nil) != tt.wantErr {
				t.Errorf("Decide = %q, %v; want %q, error %v", a, err, tt.want, tt.wantErr)
			}
		})
	}

	t.Run("timeout", func(t *testing.T) {
		h := NewExecHook(writeScript(t, "sleep 5\necho '{\"decision\":\"allow\"}'"), 100*time.Millisecond)
		start := time.Now()
		a, err := h.Decide(context.Background(), req)
		if a != "" || err == nil {
			t.Errorf("Decide = %q, %v; want abstain", a, err)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("the timeout took %v", d)
		}
	})
	t.Run("missing", func(t *testing.T) {
		h := NewExecHook(filepath.Join(t.TempDir(), "none"), 0)
		if a, err := h.Decide(context.Background(), req); a != "" || err == nil {
			t.Errorf("Decide = %q, %v", a, err)
		}
	})
}

func TestHTTPHook(t *testing.T) {
	var gotIn HookInput
	var gotType string
	mux := http.NewServeMux()
	mux.HandleFunc("/allow", func(w http.ResponseWriter, r *http.Request) {
		gotType = r.Header.Get("Content-Type")
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &gotIn) //nolint:errcheck // The test checks gotIn.
		w.Write([]byte(`{"decision":"allow","reason":"ok"}`))
	})
	mux.HandleFunc("/deny", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"decision":"deny"}`)) })
	mux.HandleFunc("/abstain", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) })
	mux.HandleFunc("/error", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"decision":"allow"}`, http.StatusInternalServerError)
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/allow", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body) //nolint:errcheck // Read the body, so that the server sees the client go.
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
		w.Write([]byte(`{"decision":"allow"}`))
	})
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"decision":"allow","reason":"` + strings.Repeat("x", 100000) + `"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	req := Request{Sandbox: "box", Host: "a.example", Port: 443}
	h := NewHTTPHook(srv.URL+"/allow?token=secret", 0)
	if strings.Contains(h.Name(), "secret") || !strings.HasPrefix(h.Name(), "127.0.0.1:") {
		t.Errorf("Name() = %q", h.Name())
	}
	if a, err := h.Decide(context.Background(), req); a != Allow || err != nil {
		t.Fatalf("allow: %q, %v", a, err)
	}
	if gotIn.Host != "a.example" || gotIn.Sandbox != "box" || gotIn.Port != 443 || gotType != "application/json" {
		t.Errorf("input %+v, type %q", gotIn, gotType)
	}
	tests := []struct {
		path    string
		want    Action
		wantErr bool
	}{
		{"/deny", Deny, false},
		{"/abstain", "", false},
		{"/error", "", true},
		{"/redirect", "", true},
		{"/big", "", true},
		{"/missing", "", true},
	}
	for _, tt := range tests {
		h := NewHTTPHook(srv.URL+tt.path, 0)
		a, err := h.Decide(context.Background(), req)
		if a != tt.want || (err != nil) != tt.wantErr {
			t.Errorf("%s: %q, %v; want %q, error %v", tt.path, a, err, tt.want, tt.wantErr)
		}
	}
	start := time.Now()
	if a, err := NewHTTPHook(srv.URL+"/slow", 100*time.Millisecond).Decide(context.Background(), req); a != "" || err == nil {
		t.Errorf("slow: %q, %v", a, err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the timeout took %v", d)
	}
	if a, err := NewHTTPHook("://bad", 0).Decide(context.Background(), req); a != "" || err == nil {
		t.Errorf("bad URL: %q, %v", a, err)
	}
}

// TestHookInputPhase checks the phase field of the hook input.
func TestHookInputPhase(t *testing.T) {
	tests := []struct {
		req  Request
		want string
	}{
		{Request{Sandbox: "box", Host: "a.example", Port: 443}, `{"sandbox":"box","phase":"connection","host":"a.example","port":443}`},
		{Request{Sandbox: "box", Host: "a.example", Port: 443, Phase: PhaseHTTP, Method: "GET", Path: "/x?q=1"},
			`{"sandbox":"box","phase":"http","host":"a.example","port":443,"method":"GET","path":"/x"}`},
		{Request{Sandbox: "box", Host: "a.example", Phase: PhaseDNS}, `{"sandbox":"box","phase":"dns","host":"a.example","port":0}`},
		{Request{Sandbox: "box", IP: ip("8.8.8.8"), Port: 22, Phase: Phase(9)}, `{"sandbox":"box","phase":"connection","host":"","ip":"8.8.8.8","port":22}`},
	}
	for _, tt := range tests {
		b, err := json.Marshal(hookInput(tt.req))
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != tt.want {
			t.Errorf("hook input of %+v:\n got %s\nwant %s", tt.req, b, tt.want)
		}
	}
}

// TestHookEnv checks the allow-list of the hook environment.
func TestHookEnv(t *testing.T) {
	t.Setenv("SANDPIT_TEST_SECRET", "sk-very-secret")
	t.Setenv("SANDPIT_CONFIG_DIR", "/secret/config")
	t.Setenv("HTTPS_PROXY", "http://user:pass@proxy.example:3128")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")
	t.Setenv("LANG", "en_GB.UTF-8")
	t.Setenv("TZ", "Europe/London")
	env := HookEnv("SANDPIT_HOOK=test", "SANDPIT_EVENT=start")
	allowed := map[string]bool{"SANDPIT_HOOK": true, "SANDPIT_EVENT": true}
	for _, k := range hookEnvNames {
		allowed[k] = true
	}
	if runtime.GOOS == "windows" {
		for _, k := range hookEnvWindows {
			allowed[k] = true
		}
	}
	got := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !allowed[k] {
			t.Errorf("the hook environment has %q", kv)
		}
		got[k] = v
	}
	for k, want := range map[string]string{"LANG": "en_GB.UTF-8", "TZ": "Europe/London", "SANDPIT_HOOK": "test", "SANDPIT_EVENT": "start", "PATH": os.Getenv("PATH")} {
		if got[k] != want {
			t.Errorf("%s=%q, want %q", k, got[k], want)
		}
	}
	if n := len(env); env[n-2] != "SANDPIT_HOOK=test" || env[n-1] != "SANDPIT_EVENT=start" {
		t.Errorf("the variables of the caller are not last: %q", env)
	}
}

// TestExecHookUnsafe checks that an exec hook whose program is not safe
// never runs, and abstains.
func TestExecHookUnsafe(t *testing.T) {
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	script := writeScript(t, "touch "+ran+"\necho '{\"decision\":\"allow\"}'\n")
	if err := os.Chmod(script, 0o777); err != nil {
		t.Fatal(err)
	}
	h := NewExecHook(script, hookLimit)
	a, err := h.Decide(context.Background(), conn("box", "x.example", 443))
	if a != "" || err == nil || !errors.Is(err, errUnsafeHook) {
		t.Errorf("Decide = %q, %v; want abstain with an unsafe hook error", a, err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("the unsafe hook ran")
	}
	e := newTestEngine(t, "default: deny-all\n", Options{Hooks: []DecisionHook{h}})
	if d := e.Decide(context.Background(), conn("box", "x.example", 443)); d.Action != Deny || d.RuleID != RulePresetDefault {
		t.Errorf("decision with an unsafe hook: %+v", d)
	}
	if d := e.DecideDNS(context.Background(), "box", "x.example"); d.Allowed {
		t.Errorf("DNS decision with an unsafe hook: %+v", d)
	}
}

// TestLogHook checks that the log tells the failures of a hook, one time in
// a minute, with no secret of its URL. A hook that decides or abstains, and
// a connection that ends, write nothing.
func TestLogHook(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/allow" {
			_, _ = w.Write([]byte(`{"decision":"allow"}`))
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer srv.Close()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	now := time.Unix(1000, 0)
	newHook := func(h DecisionHook) DecisionHook {
		lh := newLogHook(h, log)
		lh.now = func() time.Time { return now }
		return lh
	}
	ctx := context.Background()
	req := conn("box", "x.example", 443)

	h := newHook(NewHTTPHook(srv.URL+"/allow", 0))
	if a, err := h.Decide(ctx, req); a != Allow || err != nil || buf.Len() != 0 {
		t.Errorf("Decide = %q, %v, log %q", a, err, buf.String())
	}
	h = newHook(NewHTTPHook(srv.URL+"/slow?token=secret", 20*time.Millisecond))
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := h.Decide(ended, req); err == nil || buf.Len() != 0 {
		t.Errorf("ended connection: %v, log %q", err, buf.String())
	}
	for range 3 {
		if a, err := h.Decide(ctx, req); a != "" || err == nil {
			t.Errorf("Decide = %q, %v", a, err)
		}
	}
	if got := buf.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "no decision in 20ms") || !strings.Contains(got, "failures=1") || strings.Contains(got, "secret") {
		t.Errorf("log %q", got)
	}
	buf.Reset()
	now = now.Add(hookLogEvery)
	e := newTestEngine(t, "default: deny-all\n", Options{Hooks: []DecisionHook{h}})
	if d := e.Decide(ctx, req); d.RuleID != RulePresetDefault || !strings.Contains(buf.String(), "failures=3") {
		t.Errorf("decision %+v, log %q", d, buf.String())
	}
	buf.Reset()
	if _, err := newHook(NewExecHook(filepath.Join(t.TempDir(), "missing"), 0)).Decide(ctx, req); err == nil || !strings.Contains(buf.String(), HookFileHint) {
		t.Errorf("a missing program: %v, log %q", err, buf.String())
	}
}

// dnsHook is a decision hook for the DNS tests. It allows
// hooked.example, denies hook-denied.example and blocked.example, and
// abstains for other names. It denies each request with port 0 for
// strict.example.
func dnsHook(name string) *fakeHook {
	return &fakeHook{name: name, fn: func(r Request) (Action, error) {
		switch {
		case r.Host == "hooked.example" || strings.HasSuffix(r.Host, ".corp.example"):
			return Allow, nil
		case r.Host == "hook-denied.example" || r.Host == "blocked.example":
			return Deny, nil
		case r.Port == 0 && (r.Host == "allowed.example" || r.Host == "api.anthropic.com"):
			// A strict hook that refuses port 0: it must never refuse a
			// name that a rule allows.
			return Deny, nil
		}
		return "", nil
	}}
}

// TestDecideDNS checks the decision hooks at the DNS phase.
func TestDecideDNS(t *testing.T) {
	ctx := context.Background()
	const policy = `default: balanced
rules:
  - allow: network
    hosts: ["allowed.example:443"]
    id: user-allow
  - deny: network
    hosts: ["blocked.example"]
    id: user-deny
`
	var on atomic.Bool
	h := dnsHook("company")
	panicking := &fakeHook{name: "panicking", fn: func(Request) (Action, error) { panic("boom") }}
	e := newTestEngine(t, policy, Options{Approvals: on.Load, Hooks: []DecisionHook{panicking, h}})
	all := newTestEngine(t, "default: allow-all\n", Options{Hooks: []DecisionHook{h}})
	none := newTestEngine(t, policy, Options{})

	tests := []struct {
		name     string
		e        *Engine
		approval bool
		host     string
		allowed  bool
		ruleID   string
		hookRuns bool
	}{
		{name: "hook allows", e: e, host: "hooked.example", allowed: true, ruleID: "hook:company", hookRuns: true},
		{name: "hook allows a normalised name", e: e, host: "Hooked.Example.", allowed: true, ruleID: "hook:company", hookRuns: true},
		{name: "hook denies", e: e, host: "hook-denied.example", ruleID: "hook:company", hookRuns: true},
		{name: "hooks abstain", e: e, host: "unknown.example", hookRuns: true},
		{name: "rule allows, strict hook", e: e, host: "allowed.example", allowed: true},
		{name: "preset rule allows, strict hook", e: e, host: "api.anthropic.com", allowed: true},
		{name: "deny rule for all ports", e: e, host: "blocked.example"},
		{name: "localhost", e: e, host: "localhost"},
		{name: "address", e: e, host: "8.8.8.8"},
		{name: "not a name", e: e, host: "a b"},
		{name: "host services", e: e, host: "host.sandpit.internal", allowed: true},
		{name: "approvals on", e: e, approval: true, host: "unknown.example", allowed: true},
		{name: "allow-all preset", e: all, host: "unknown.example", allowed: true},
		{name: "no hooks", e: none, host: "hooked.example"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			on.Store(tt.approval)
			h.calls.Store(0)
			h.last.Store(nil)
			d := tt.e.DecideDNS(ctx, "s1", tt.host)
			if d.Allowed != tt.allowed || d.RuleID != tt.ruleID {
				t.Errorf("DecideDNS(%q) = %+v; want allowed %v, rule %q", tt.host, d, tt.allowed, tt.ruleID)
			}
			if (d.Reason != "") != (tt.ruleID != "") {
				t.Errorf("reason %q", d.Reason)
			}
			if ran := h.calls.Load() > 0; ran != tt.hookRuns {
				t.Errorf("the hook ran: %v, want %v", ran, tt.hookRuns)
			}
			if tt.hookRuns {
				got := h.last.Load()
				if got.Phase != PhaseDNS || got.Port != 0 || got.IP.IsValid() || got.Sandbox != "s1" || got.Host != strings.ToLower(strings.TrimSuffix(tt.host, ".")) {
					t.Errorf("hook request %+v", got)
				}
			}
			// DNSAllowed asks no hook.
			h.calls.Store(0)
			if got := tt.e.DNSAllowed("s1", tt.host); got != (tt.allowed && !tt.hookRuns) {
				t.Errorf("DNSAllowed(%q) = %v", tt.host, got)
			}
			if n := h.calls.Load(); n != 0 {
				t.Errorf("DNSAllowed ran the hook %d times", n)
			}
		})
	}
	on.Store(false)
	d := e.DecideDNS(ctx, "s1", "hooked.example")
	if !strings.Contains(d.Reason, "The decision hook company allowed the name hooked.example.") {
		t.Errorf("reason %q", d.Reason)
	}
	// The hook that allowed the name still decides each connection.
	if c := e.Decide(ctx, conn("s1", "hooked.example", 443)); c.Action != Allow || c.RuleID != "hook:company" {
		t.Errorf("connection: %+v", c)
	}
	if got := h.last.Load(); got.Phase != PhaseConnection || got.Port != 443 {
		t.Errorf("connection hook request %+v", got)
	}
}

// TestDecideDNSHookReason checks that the reason of a hook is cleaned.
func TestDecideDNSHookReason(t *testing.T) {
	script := writeScript(t, "cat > /dev/null\necho '{\"decision\":\"deny\",\"reason\":\"no \\u001b[31mway\"}'\n")
	e := newTestEngine(t, "default: deny-all\n", Options{Hooks: []DecisionHook{NewExecHook(script, hookLimit)}})
	d := e.DecideDNS(context.Background(), "s1", "x.example")
	if d.Allowed || d.RuleID != "hook:hook" || !strings.HasSuffix(d.Reason, "denied the name x.example. no ?[31mway") {
		t.Errorf("DecideDNS = %+v", d)
	}
}

// TestDecideDNSOrg checks the order of the organisation hooks and the
// hooks of the settings at the DNS phase.
func TestDecideDNSOrg(t *testing.T) {
	ctx := context.Background()
	const policy = `default: deny-all
rules:
  - allow: network
    hosts: ["user-only.example"]
    id: user-allow
`
	user := dnsHook("user")

	t.Run("open", func(t *testing.T) {
		opa := orgHook()
		o := testOrg(OrgModeOpen)
		o.DecisionHooks = []DecisionHook{opa}
		e := newOrgEngine(t, policy, Options{Hooks: []DecisionHook{user}}, o)
		tests := []struct {
			host    string
			allowed bool
			ruleID  string
			org     bool
			user    bool
		}{
			{"build.corp.example", true, "org:hook:opa", true, false},
			{"blocked.example", false, "org:hook:opa", true, false},
			{"hooked.example", true, "hook:user", true, true},
			{"hook-denied.example", false, "hook:user", true, true},
			{"unknown.example", false, "", true, true},
			{"user-only.example", true, "", false, false},
			{"api.anthropic.com", true, "", false, false},
			{"pastebin.com", false, "", false, false},
		}
		for _, tt := range tests {
			opa.calls.Store(0)
			user.calls.Store(0)
			d := e.DecideDNS(ctx, "s1", tt.host)
			if d.Allowed != tt.allowed || d.RuleID != tt.ruleID {
				t.Errorf("DecideDNS(%q) = %+v; want allowed %v, rule %q", tt.host, d, tt.allowed, tt.ruleID)
			}
			if got := opa.calls.Load() > 0; got != tt.org {
				t.Errorf("%s: the org hook ran: %v", tt.host, got)
			}
			if got := user.calls.Load() > 0; got != tt.user {
				t.Errorf("%s: the user hook ran: %v", tt.host, got)
			}
		}
		d := e.DecideDNS(ctx, "s1", "build.corp.example")
		if !strings.Contains(d.Reason, "The decision hook opa of the organisation policy allowed the name build.corp.example.") {
			t.Errorf("reason %q", d.Reason)
		}
	})

	t.Run("closed", func(t *testing.T) {
		opa := orgHook()
		o := testOrg(OrgModeClosed)
		o.DecisionHooks = []DecisionHook{opa}
		e := newOrgEngine(t, policy, Options{Hooks: []DecisionHook{user}}, o)
		user.calls.Store(0)
		if d := e.DecideDNS(ctx, "s1", "build.corp.example"); !d.Allowed || d.RuleID != "org:hook:opa" {
			t.Errorf("org hook allows: %+v", d)
		}
		if d := e.DecideDNS(ctx, "s1", "hooked.example"); d.Allowed || d.RuleID != RuleOrgNotAllowed {
			t.Errorf("org hooks abstain in the closed mode: %+v", d)
		}
		if n := user.calls.Load(); n != 0 {
			t.Errorf("the user hook ran %d times for a name that the organisation does not allow", n)
		}
		// An organisation HTTP rule can match the name, so the user
		// hook can widen the DNS filter.
		user.fn = func(r Request) (Action, error) {
			if r.Host == "api.github.com" {
				return Allow, nil
			}
			return "", nil
		}
		defer func() { user.fn = dnsHook("user").fn }()
		opa.calls.Store(0)
		if d := e.DecideDNS(ctx, "s1", "api.github.com"); !d.Allowed || d.RuleID != "hook:user" {
			t.Errorf("user hook in the closed mode: %+v", d)
		}
		if n := opa.calls.Load(); n != 0 {
			t.Errorf("the org hook ran %d times for a name that an org rule matches", n)
		}
	})

	t.Run("closed with no org hooks", func(t *testing.T) {
		e := newOrgEngine(t, policy, Options{Hooks: []DecisionHook{user}}, testOrg(OrgModeClosed))
		user.calls.Store(0)
		if d := e.DecideDNS(ctx, "s1", "hooked.example"); d.Allowed || d.RuleID != "" {
			t.Errorf("closed mode: %+v", d)
		}
		if n := user.calls.Load(); n != 0 {
			t.Errorf("the user hook ran %d times", n)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		opa := orgHook()
		e := newOrgEngine(t, policy, Options{Hooks: []DecisionHook{user}}, &Org{State: OrgInvalid})
		user.calls.Store(0)
		if d := e.DecideDNS(ctx, "s1", "hooked.example"); d.Allowed {
			t.Errorf("invalid organisation policy: %+v", d)
		}
		if n := user.calls.Load() + opa.calls.Load(); n != 0 {
			t.Errorf("a hook ran %d times with an invalid organisation policy", n)
		}
	})
}

// TestDecideDNSKit checks the hooks at the DNS phase for a sandbox with
// kit rules.
func TestDecideDNSKit(t *testing.T) {
	ctx := context.Background()
	h := dnsHook("company")
	e := newKitEngine(t, Options{Hooks: []DecisionHook{h}})
	if d := e.DecideDNS(ctx, kitBox, "hooked.example"); !d.Allowed || d.RuleID != "hook:company" {
		t.Errorf("install phase, hook allows: %+v", d)
	}
	if d := e.DecideDNS(ctx, kitBox, "unknown.example"); d.Allowed || d.RuleID != "" {
		t.Errorf("install phase, hook abstains: %+v", d)
	}
}
