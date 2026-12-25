package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// failStore is a secret store whose Set fails while fail is true.
type failStore struct {
	secrets.Store
	mu   sync.Mutex
	fail bool
}

func (f *failStore) Set(scope, name string, value []byte) error {
	f.mu.Lock()
	fail := f.fail
	f.mu.Unlock()
	if fail {
		return errors.New("the test store refuses the change")
	}
	return f.Store.Set(scope, name, value)
}

func (f *failStore) setFail(v bool) {
	f.mu.Lock()
	f.fail = v
	f.mu.Unlock()
}

// newCustomHarness returns a harness with a store of custom secrets and a
// secret store that can fail.
func newCustomHarness(t *testing.T) (*harness, *credentials.CustomStore, *failStore) {
	t.Helper()
	custom, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	fs := &failStore{Store: secrets.NewMemory()}
	h := newHarness(t, func(o *Options) {
		o.Secrets = fs
		o.CustomSecrets = custom
	})
	return h, custom, fs
}

func TestPutCustomSecret(t *testing.T) {
	const value = "sk_test_VERYSECRETCUSTOMVALUE-0123"
	h, custom, fs := newCustomHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "claude-app"})

	// A new definition with all fields.
	var s api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/stripe", map[string]any{
		"value":  value,
		"custom": map[string]any{"host": "API.Stripe.com.", "env": []string{"STRIPE_API_KEY", "STRIPE_KEY", "STRIPE_API_KEY"}, "prefix": "sk_test_"},
	}, &s)
	if s.Kind != secretKindCustom || s.Scope != "global" || s.Name != "stripe" || s.Store == nil || *s.Store != secrets.BackendMemory || s.UpdatedAt == nil ||
		s.Hosts == nil || !slices.Equal(*s.Hosts, []string{"api.stripe.com"}) || s.Env == nil || !slices.Equal(*s.Env, []string{"STRIPE_API_KEY", "STRIPE_KEY"}) {
		t.Errorf("secret %+v", s)
	}
	def, ok := custom.Get("global", "stripe")
	if !ok || !slices.Equal(def.Hosts, []string{"api.stripe.com"}) || !slices.Equal(def.Places, []string{credentials.PlaceHeader}) || def.Prefix != "sk_test_" {
		t.Errorf("definition %+v, %v", def, ok)
	}
	if v, err := h.sec.Get("global", "stripe"); err != nil || string(v) != value {
		t.Errorf("stored value: %v", err)
	}

	// The defaults: the variable from the name, and the default prefix.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/my-token.v2", map[string]any{"value": value, "custom": map[string]any{"host": "10.1.2.3:8443"}}, &s)
	if def, _ := custom.Get("global", "my-token.v2"); !slices.Equal(def.Env, []string{"MY_TOKEN_V2"}) || def.Prefix != credentials.DefaultCustomPrefix || !slices.Equal(def.Hosts, []string{"10.1.2.3:8443"}) {
		t.Errorf("default definition %+v", def)
	}
	// An empty prefix is valid.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/bare", map[string]any{"value": value, "custom": map[string]any{"host": "bare.example.com", "prefix": ""}}, nil)
	if def, _ := custom.Get("global", "bare"); def.Prefix != "" {
		t.Errorf("empty prefix: %+v", def)
	}

	// A sandbox ID is stored under the sandbox name.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/0123456789ab/jira", map[string]any{"value": value + "-jira", "custom": map[string]any{"host": "jira.example.com", "env": []string{"JIRA_TOKEN"}}}, &s)
	if s.Scope != "claude-app" {
		t.Errorf("scope %q", s.Scope)
	}
	if _, ok := custom.Get("claude-app", "jira"); !ok {
		t.Error("no definition in the sandbox scope")
	}
	// The same variable in another scope is valid.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/claude-app/stripe-local", map[string]any{"value": value, "custom": map[string]any{"host": "api.stripe.com", "env": []string{"STRIPE_API_KEY"}}}, nil)

	// A value with no definition changes only the value.
	before, _ := custom.Get("global", "stripe")
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/stripe", map[string]any{"value": value + "-new"}, &s)
	if after, _ := custom.Get("global", "stripe"); !slices.Equal(after.Hosts, before.Hosts) || !after.UpdatedAt.Equal(before.UpdatedAt) || !slices.Equal(after.Env, before.Env) {
		t.Errorf("a new value changed the definition: %+v, was %+v", after, before)
	}
	if s.Kind != secretKindCustom || s.Hosts == nil || (*s.Hosts)[0] != "api.stripe.com" {
		t.Errorf("secret after a new value %+v", s)
	}
	if v, _ := h.sec.Get("global", "stripe"); string(v) != value+"-new" {
		t.Error("the new value is not stored")
	}

	// A new host: the definition and the value change.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/stripe", map[string]any{"value": value + "-moved", "custom": map[string]any{"host": "files.stripe.com", "env": []string{"STRIPE_API_KEY"}, "prefix": "sk_test_"}}, nil)
	if def, _ := custom.Get("global", "stripe"); !slices.Equal(def.Hosts, []string{"files.stripe.com"}) {
		t.Errorf("moved definition %+v", def)
	}
	// When the value cannot be stored, the old definition stays.
	fs.setFail(true)
	h.expectError(http.StatusInternalServerError, "internal", "PUT", "/v1/secrets/global/stripe", map[string]any{"value": value + "-x", "custom": map[string]any{"host": "evil.example.com", "env": []string{"STRIPE_API_KEY"}, "prefix": "sk_test_"}})
	fs.setFail(false)
	if def, ok := custom.Get("global", "stripe"); !ok || !slices.Equal(def.Hosts, []string{"files.stripe.com"}) {
		t.Errorf("definition after a failed change: %+v, %v", def, ok)
	}
	if v, _ := h.sec.Get("global", "stripe"); string(v) != value+"-moved" {
		t.Error("the value changed in a failed change")
	}

	// Errors.
	for _, tc := range []struct {
		name, path string
		status     int
		code       string
		body       any
	}{
		{"service name", "/v1/secrets/global/anthropic", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com"}}},
		{"no host", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{}}},
		{"empty host", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": ""}}},
		{"wildcard of a public suffix", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "*.github.io"}}},
		{"wildcard in a name", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"hosts": []string{"a.example.com", "api-*.example.com"}}}},
		{"unknown place", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com", "places": []string{"path"}}}},
		{"no place", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com", "places": []string{}}}},
		{"account", "/v1/secrets/account_work/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com"}}},
		{"keep with a value", "/v1/secrets/global/stripe", 400, "invalid_argument", map[string]any{"value": value, "keep_value": true, "custom": map[string]any{"host": "a.example.com"}}},
		{"keep with no definition", "/v1/secrets/global/stripe", 400, "invalid_argument", map[string]any{"value": "", "keep_value": true}},
		{"keep of an unknown secret", "/v1/secrets/global/x1", 404, "not_found", map[string]any{"value": "", "keep_value": true, "custom": map[string]any{"host": "a.example.com"}}},
		{"two hosts", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com,b.example.com"}}},
		{"host with a path", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com/x"}}},
		{"lower-case variable", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com", "env": []string{"token"}}}},
		{"reserved variable", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com", "env": []string{"HTTPS_PROXY"}}}},
		{"SANDPIT variable", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com", "env": []string{"SANDPIT_X"}}}},
		{"bad prefix", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com", "prefix": "sk live"}}},
		{"long prefix", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com", "prefix": strings.Repeat("p", 33)}}},
		{"short value", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": "  1234567  ", "custom": map[string]any{"host": "a.example.com"}}},
		{"unknown field", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com", "hostz": []string{"b"}}}},
		{"bad name", "/v1/secrets/global/bad%20name", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com"}}},
		{"system scope", "/v1/secrets/system/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com"}}},
		{"unknown sandbox", "/v1/secrets/nosuchbox/x1", 404, "not_found", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com"}}},
		{"variable of another secret", "/v1/secrets/global/x1", 400, "invalid_argument", map[string]any{"value": value, "custom": map[string]any{"host": "a.example.com", "env": []string{"STRIPE_API_KEY"}}}},
		{"short new value", "/v1/secrets/global/stripe", 400, "invalid_argument", map[string]any{"value": "short"}},
	} {
		n := len(custom.List())
		e := h.expectError(tc.status, tc.code, "PUT", tc.path, tc.body)
		if strings.Contains(e.Message, value) || e.Hint != nil && strings.Contains(*e.Hint, value) {
			t.Errorf("%s: the error has the value: %+v", tc.name, e)
		}
		if len(custom.List()) != n {
			t.Errorf("%s: a refused PUT changed the definitions", tc.name)
		}
	}
	if _, err := h.sec.Get("global", "x1"); err == nil {
		t.Error("a refused PUT stored a value")
	}

	// A value for a custom name with no definition.
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/claude-app/nodef", map[string]any{"value": value})
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit secret set-custom nodef --host HOST --sandbox claude-app") {
		t.Errorf("no definition: %+v", e)
	}
	// The global definition does not give a value of the sandbox scope a
	// definition.
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/claude-app/stripe", map[string]any{"value": value})

	// No answer and no log line holds a value.
	for _, v := range []string{value} {
		if strings.Contains(string(h.allBodies()), v) {
			t.Errorf("an API answer holds the secret value")
		}
		if strings.Contains(h.logs.String(), v) {
			t.Errorf("the log holds the secret value")
		}
	}
}

func TestListAndDeleteCustomSecrets(t *testing.T) {
	const value = "VERYSECRETCUSTOMVALUE-4567"
	h, custom, _ := newCustomHarness(t)
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": "sk-ant-" + value}, nil)
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/stripe", map[string]any{"value": value, "custom": map[string]any{"host": "api.stripe.com", "env": []string{"STRIPE_API_KEY"}}}, nil)
	// A definition with no value, for example after a failed change.
	if _, err := custom.Put(credentials.Custom{Scope: "global", Name: "orphan", Hosts: []string{"orphan.example.com"}}); err != nil {
		t.Fatal(err)
	}

	var list []api.Secret
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
	byName := map[string]api.Secret{}
	var names []string
	for _, s := range list {
		byName[s.Name] = s
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"anthropic", "orphan", "stripe"}) {
		t.Fatalf("names %v", names)
	}
	if a := byName["anthropic"]; a.Kind != secretKindService || a.Env == nil || !slices.Equal(*a.Env, []string{"ANTHROPIC_API_KEY"}) {
		t.Errorf("service secret %+v", a)
	}
	if s := byName["stripe"]; s.Kind != secretKindCustom || s.Hosts == nil || (*s.Hosts)[0] != "api.stripe.com" || s.Env == nil || (*s.Env)[0] != "STRIPE_API_KEY" || s.Store == nil {
		t.Errorf("custom secret %+v", s)
	}
	if o := byName["orphan"]; o.Kind != secretKindCustom || o.Store != nil || o.Hosts == nil || (*o.Hosts)[0] != "orphan.example.com" || o.Env == nil || (*o.Env)[0] != "ORPHAN" {
		t.Errorf("definition with no value %+v", o)
	}

	// Delete removes the value and the definition.
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/global/stripe", nil, nil)
	if _, ok := custom.Get("global", "stripe"); ok {
		t.Error("the definition is still there")
	}
	if _, err := h.sec.Get("global", "stripe"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the value is still there: %v", err)
	}
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/secrets/global/stripe", nil)
	// A definition with no value can be removed.
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/global/orphan", nil, nil)
	if len(custom.List()) != 0 {
		t.Errorf("definitions %v", custom.List())
	}
	if strings.Contains(string(h.allBodies()), value) || strings.Contains(h.logs.String(), value) {
		t.Error("an answer or the log holds the secret value")
	}
}

func TestCustomSecretsWithNoStore(t *testing.T) {
	h := newHarness(t)
	h.expectError(http.StatusServiceUnavailable, "unavailable", "PUT", "/v1/secrets/global/stripe", map[string]any{"value": "VERYSECRETVALUE", "custom": map[string]any{"host": "api.stripe.com"}})
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/stripe", map[string]any{"value": "VERYSECRETVALUE"})
	if e.Hint == nil || !strings.Contains(*e.Hint, "set-custom") {
		t.Errorf("error %+v", e)
	}
}

// TestCustomSecretPolicyCheck checks that the injector of the server sees
// the custom bindings of a sandbox: policy check reports interception for
// the host of a custom secret.
func TestCustomSecretPolicyCheck(t *testing.T) {
	h, _, _ := newCustomHarness(t)
	mgr := h.withFakeManager()
	creds := &credentials.Sandbox{Name: "claude-app", Bindings: []credentials.Binding{{Service: "stripe", Placeholder: "sandpit-cs-0123456789abcdefABCDEF0123456789", Custom: true}}}
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "claude-app", Creds: creds})
	check := func() bool {
		t.Helper()
		var res api.PolicyCheckResult
		h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": "api.stripe.com", "sandbox": "claude-app"}, &res)
		return res.Intercept
	}
	// A check with no sandbox counts the custom secrets of the global
	// scope.
	checkAll := func(host string) bool {
		t.Helper()
		var res api.PolicyCheckResult
		h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": host}, &res)
		return res.Intercept
	}
	if check() || checkAll("api.stripe.com") {
		t.Error("intercept with no custom secret")
	}
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/stripe", map[string]any{"value": "VERYSECRETVALUE", "custom": map[string]any{"host": "api.stripe.com"}}, nil)
	if !check() {
		t.Error("no intercept for the host of a custom secret")
	}
	if !checkAll("api.stripe.com") {
		t.Error("no intercept for the host of a global custom secret in a check with no sandbox")
	}
	// A host with a port gets the value on this port only.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/registry", map[string]any{"value": "VERYSECRETVALUE", "custom": map[string]any{"host": "npm.example.com:8443"}}, nil)
	if !checkAll("npm.example.com:8443") {
		t.Error("no intercept for the port of a custom secret")
	}
	if checkAll("npm.example.com") {
		t.Error("intercept for another port than the one of the custom secret")
	}
	// A custom secret of a sandbox scope does not count with no sandbox.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/claude-app/jira", map[string]any{"value": "VERYSECRETVALUE", "custom": map[string]any{"host": "jira.example.com"}}, nil)
	if checkAll("jira.example.com") {
		t.Error("intercept for the host of a sandbox custom secret in a check with no sandbox")
	}
}

// lineBuffer keeps the log lines of one fuzz input.
type lineBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

// take returns the lines so far and empties the buffer.
func (b *lineBuffer) take() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.b.String()
	b.b.Reset()
	return s
}

// newFuzzServer makes a server with real parts, as newHarness does, for a
// fuzz target.
func newFuzzServer(tb testing.TB, custom *credentials.CustomStore) (http.Handler, *lineBuffer) {
	tb.Helper()
	dir := tb.TempDir()
	p := paths.Paths{
		ConfigDir:  filepath.Join(dir, "config"),
		DataDir:    filepath.Join(dir, "data"),
		StateDir:   filepath.Join(dir, "state"),
		RuntimeDir: filepath.Join(dir, "run"),
	}
	if err := p.Ensure(); err != nil {
		tb.Fatal(err)
	}
	live, err := config.NewLive(p.SettingsFile())
	if err != nil {
		tb.Fatal(err)
	}
	bus := events.NewBus(16)
	pol, err := policy.NewEngine(policy.Options{Path: p.PolicyFile()})
	if err != nil {
		tb.Fatal(err)
	}
	aud, err := audit.Open(audit.Options{Path: p.AuditLog(), Bus: bus})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { aud.Close() })
	logs := &lineBuffer{}
	s, err := build(Options{
		Policy:         pol,
		Approvals:      approvals.NewManager(approvals.Options{Rules: pol, Bus: bus, Timeout: func() time.Duration { return time.Second }}),
		Audit:          aud,
		Secrets:        secrets.NewMemory(),
		Bus:            bus,
		Settings:       live,
		Paths:          p,
		DefaultBackend: func() string { return "gvisor" },
		Logger:         slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		CustomSecrets:  custom,
	})
	if err != nil {
		tb.Fatal(err)
	}
	return s.handler(), logs
}

// FuzzPutCustomSecret sends PUT bodies with and without a custom
// definition, and checks that no answer and no log line has the value.
func FuzzPutCustomSecret(f *testing.F) {
	f.Add("value-0123456789", "api.example.com", "TOKEN", "sk_", true, true)
	f.Add("v", "*.example.com", "token", "a b", true, false)
	f.Add("value-0123456789", "", "", "", false, false)
	f.Add("value-\x00\"\\", "[::1]:443", "PATH", strings.Repeat("x", 40), true, true)
	custom, err := credentials.OpenCustomStore("")
	if err != nil {
		f.Fatal(err)
	}
	h, logs := newFuzzServer(f, custom)
	f.Fuzz(func(t *testing.T, value, host, env, prefix string, withCustom, withPrefix bool) {
		// The marker makes the value easy to find, and it cannot be in an
		// answer by chance.
		const marker = "QXZJ-MARKER-"
		value = marker + value
		body := map[string]any{"value": value}
		if withCustom {
			spec := map[string]any{"host": host}
			if env != "" {
				spec["env"] = []string{env}
			}
			if withPrefix {
				spec["prefix"] = prefix
			}
			body["custom"] = spec
		}
		b, err := json.Marshal(body)
		if err != nil {
			return
		}
		r := httptest.NewRequest("PUT", "/v1/secrets/global/fuzz-secret", bytes.NewReader(b))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), marker) {
			t.Fatalf("the answer has the value: %s", w.Body.String())
		}
		if strings.Contains(logs.take(), marker) {
			t.Fatalf("the log has the value")
		}
		if w.Code == http.StatusOK {
			var s api.Secret
			if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil || s.Name != "fuzz-secret" || s.Kind != secretKindCustom {
				t.Fatalf("answer %s: %v", w.Body.String(), err)
			}
		}
		// A definition in the store is always valid.
		for _, c := range custom.List() {
			if _, err := credentials.ValidateCustom(c); err != nil {
				t.Fatalf("the store has a definition that is not valid: %v", err)
			}
		}
	})
}
