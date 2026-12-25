package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// testHelperKey is the helper key of the tests. It must never be in a
// log or an answer.
const testHelperKey = "kv/ZQXJ-private/token"

// fakeHelperRunner is a secrets.HelperRunner in memory.
type fakeHelperRunner struct {
	mu      sync.Mutex
	gets    int
	getErr  error
	findErr error
	listErr error
	helpers []credhelper.Helper
	keys    []credhelper.Key
}

func (f *fakeHelperRunner) Get(_ context.Context, _, key string) (credhelper.Value, error) {
	f.mu.Lock()
	f.gets++
	err := f.getErr
	f.mu.Unlock()
	if err != nil {
		return credhelper.Value{}, err
	}
	return credhelper.Value{Data: []byte("value-of-" + key)}, nil
}

func (f *fakeHelperRunner) List(context.Context, string) ([]credhelper.Key, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.keys), f.listErr
}

func (f *fakeHelperRunner) Check(string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.findErr
}

func (f *fakeHelperRunner) Helpers(context.Context) []credhelper.Helper {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.helpers)
}

func (f *fakeHelperRunner) getCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gets
}

func (f *fakeHelperRunner) set(fn func(*fakeHelperRunner)) {
	f.mu.Lock()
	fn(f)
	f.mu.Unlock()
}

// helperHarness is a harness whose secret store has credential helpers.
// The organisation policy does not allow the helper "blocked".
type helperHarness struct {
	*harness
	run    *fakeHelperRunner
	store  *secrets.HelperStore
	base   secrets.Store
	custom *credentials.CustomStore
}

func newHelperHarness(t *testing.T) *helperHarness {
	t.Helper()
	custom, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	run := &fakeHelperRunner{}
	base := secrets.NewMemory()
	store := secrets.NewHelperStore(base, secrets.HelperOptions{
		Runner:  run,
		Allowed: func(h string) bool { return h != "blocked" },
	})
	h := newHarness(t, func(o *Options) {
		o.Secrets = store
		o.CustomSecrets = custom
	})
	return &helperHarness{harness: h, run: run, store: store, base: base, custom: custom}
}

// checkNoKey fails when the logs or the answers have the helper key.
func (h *helperHarness) checkNoKey(t *testing.T) {
	t.Helper()
	if strings.Contains(h.logs.String(), testHelperKey) {
		t.Errorf("the log has the helper key:\n%s", h.logs.String())
	}
	if bytes.Contains(h.allBodies(), []byte(testHelperKey)) {
		t.Errorf("an answer has the helper key:\n%s", h.allBodies())
	}
}

func TestHelpersNotAvailable(t *testing.T) {
	h := newHarness(t)
	for _, r := range []struct{ method, path string }{
		{"PUT", "/v1/secrets/global/github/helper"},
		{"GET", "/v1/secret-helpers"},
		{"GET", "/v1/secret-helpers/vault/keys"},
	} {
		var body any
		if r.method == "PUT" {
			body = map[string]any{"helper": "vault", "key": testHelperKey}
		}
		e := h.expectError(http.StatusNotImplemented, sandbox.CodeNotImplemented, r.method, r.path, body)
		if !strings.Contains(e.Message, "credential helpers") {
			t.Errorf("%s %s: message %q", r.method, r.path, e.Message)
		}
	}
	if strings.Contains(h.logs.String(), testHelperKey) {
		t.Error("the log has the helper key")
	}
}

func TestPutSecretHelper(t *testing.T) {
	h := newHelperHarness(t)
	if err := h.base.Set("global", "github", []byte("ghp_OLDVALUE0123456789")); err != nil {
		t.Fatal(err)
	}
	var sec api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/github/helper",
		map[string]any{"helper": "vault", "key": testHelperKey, "cache_seconds": 60}, &sec, "Idempotency-Key", "k1")
	if sec.Scope != "global" || sec.Name != "github" || sec.Kind != secretKindService ||
		sec.Helper == nil || *sec.Helper != "vault" || sec.Store == nil || *sec.Store != "helper:vault" ||
		sec.UpdatedAt == nil || sec.Hosts == nil {
		t.Fatalf("secret %+v", sec)
	}
	ref, ok := h.store.HelperRef("global", "github")
	if !ok || ref.Key != testHelperKey || ref.CacheTTL.Seconds() != 60 {
		t.Fatalf("reference %+v %v", ref, ok)
	}
	// The old value is gone from the wrapped store.
	if _, err := h.base.Get("global", "github"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("old value: %v", err)
	}

	var list []api.Secret
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
	if len(list) != 1 || list[0].Helper == nil || *list[0].Helper != "vault" || *list[0].Store != "helper:vault" {
		t.Fatalf("list %+v", list)
	}
	// The put runs the helper one time, to show its error. The list does
	// not run it.
	if n := h.run.getCount(); n != 1 {
		t.Errorf("the helper ran %d times for the put and the list, want 1", n)
	}

	// A new reference replaces the old one. A cache of 0 uses the setting.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/github/helper",
		map[string]any{"helper": "pass", "key": testHelperKey + "2", "cache_seconds": 0}, &sec)
	if ref, _ := h.store.HelperRef("global", "github"); ref.Helper != "pass" || ref.CacheTTL != 0 {
		t.Fatalf("reference %+v", ref)
	}

	// The value comes from the helper.
	v, err := h.store.Get("global", "github")
	if err != nil || string(v) != "value-of-"+testHelperKey+"2" {
		t.Fatalf("value %q %v", v, err)
	}

	// The removal removes the reference.
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/global/github", nil, nil)
	if _, ok := h.store.HelperRef("global", "github"); ok {
		t.Fatal("the reference stays after the removal")
	}
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
	if len(list) != 0 {
		t.Fatalf("list %+v", list)
	}
	h.checkNoKey(t)
	if !strings.Contains(h.logs.String(), `"msg":"secret helper set"`) {
		t.Errorf("no log line for the change:\n%s", h.logs.String())
	}
}

func TestPutSecretHelperSandboxScope(t *testing.T) {
	h := newHelperHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "claude-app"})
	var sec api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/0123456789ab/github/helper",
		map[string]any{"helper": "vault", "key": testHelperKey}, &sec)
	if sec.Scope != "claude-app" {
		t.Fatalf("scope %q", sec.Scope)
	}
	if _, ok := h.store.HelperRef("claude-app", "github"); !ok {
		t.Fatal("no reference in the sandbox scope")
	}
	e := h.expectError(http.StatusNotFound, "not_found", "PUT", "/v1/secrets/no-such-box/github/helper",
		map[string]any{"helper": "vault", "key": testHelperKey})
	if e.Hint == nil {
		t.Errorf("no hint: %+v", e)
	}
	// A value write in the sandbox scope gives the --sandbox option in
	// the hint.
	e = h.expectError(http.StatusConflict, "conflict", "PUT", "/v1/secrets/claude-app/github",
		map[string]any{"value": "ghp_NEWVALUE0123456789"})
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit secret rm github --sandbox claude-app") {
		t.Errorf("hint %+v", e.Hint)
	}
	h.checkNoKey(t)
}

func TestPutSecretHelperCustom(t *testing.T) {
	h := newHelperHarness(t)
	// A custom secret needs a definition first.
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/MY_TOKEN/helper",
		map[string]any{"helper": "vault", "key": testHelperKey})
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit secret set-custom MY_TOKEN --host HOST --helper vault --key KEY") {
		t.Fatalf("hint %+v", e.Hint)
	}

	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/MY_TOKEN",
		map[string]any{"value": "temporary-value-0123456789", "custom": map[string]any{"host": "api.example.com"}}, nil)
	var sec api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/MY_TOKEN/helper",
		map[string]any{"helper": "vault", "key": testHelperKey}, &sec)
	if sec.Kind != secretKindCustom || sec.Hosts == nil || (*sec.Hosts)[0] != "api.example.com" ||
		sec.Helper == nil || *sec.Helper != "vault" {
		t.Fatalf("secret %+v", sec)
	}
	if _, err := h.base.Get("global", "MY_TOKEN"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("the temporary value stays: %v", err)
	}
	if _, ok := h.custom.Get("global", "MY_TOKEN"); !ok {
		t.Fatal("the definition is gone")
	}

	// The removal removes the definition and the reference.
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/global/MY_TOKEN", nil, nil)
	if _, ok := h.store.HelperRef("global", "MY_TOKEN"); ok {
		t.Fatal("the reference stays")
	}
	if _, ok := h.custom.Get("global", "MY_TOKEN"); ok {
		t.Fatal("the definition stays")
	}
	h.checkNoKey(t)
}

func TestPutSecretHelperInvalid(t *testing.T) {
	h := newHelperHarness(t)
	for _, tc := range []struct {
		name string
		path string
		body any
		code string
	}{
		{"bad helper", "/v1/secrets/global/github/helper", map[string]any{"helper": "Vault", "key": testHelperKey}, "invalid_argument"},
		{"long helper", "/v1/secrets/global/github/helper", map[string]any{"helper": strings.Repeat("a", 33), "key": testHelperKey}, "invalid_argument"},
		{"no key", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": ""}, "invalid_argument"},
		{"control key", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": testHelperKey + "\n"}, "invalid_argument"},
		{"long key", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": testHelperKey + strings.Repeat("x", 4096)}, "invalid_argument"},
		{"short cache", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": testHelperKey, "cache_seconds": 5}, "invalid_argument"},
		{"long cache", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": testHelperKey, "cache_seconds": 86401}, "invalid_argument"},
		{"negative cache", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": testHelperKey, "cache_seconds": -1}, "invalid_argument"},
		{"unknown field", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": testHelperKey, "value": "x"}, "invalid_argument"},
		{"bad name", "/v1/secrets/global/.bad/helper", map[string]any{"helper": "vault", "key": testHelperKey}, "invalid_argument"},
		{"system scope", "/v1/secrets/system/github/helper", map[string]any{"helper": "vault", "key": testHelperKey}, "invalid_argument"},
		{"no manager", "/v1/secrets/claude-app/github/helper", map[string]any{"helper": "vault", "key": testHelperKey}, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := http.StatusBadRequest
			if tc.code == "unavailable" {
				status = http.StatusServiceUnavailable
			}
			e := h.expectError(status, tc.code, "PUT", tc.path, tc.body)
			if strings.Contains(e.Message, testHelperKey) || (e.Hint != nil && strings.Contains(*e.Hint, testHelperKey)) {
				t.Errorf("the error has the key: %+v", e)
			}
		})
	}
	if refs, _ := h.store.List(); len(refs) != 0 {
		t.Fatalf("entries %+v", refs)
	}
	h.checkNoKey(t)
}

func TestPutSecretHelperErrors(t *testing.T) {
	h := newHelperHarness(t)
	body := map[string]any{"helper": "vault", "key": testHelperKey}

	// The organisation policy does not allow the helper.
	e := h.expectError(http.StatusForbidden, "forbidden", "PUT", "/v1/secrets/global/github/helper",
		map[string]any{"helper": "blocked", "key": testHelperKey})
	if e.Reason == nil || *e.Reason != sandbox.ReasonOrgLocked || e.Hint == nil || *e.Hint != orgLockedHint {
		t.Errorf("org error %+v", e)
	}

	// The daemon does not find the program.
	h.run.set(func(f *fakeHelperRunner) {
		f.findErr = &credhelper.Error{Helper: "vault", Code: -1, Err: credhelper.ErrNoHelper, Hint: "Put the program sandpit-credential-vault in a folder."}
	})
	e = h.expectError(http.StatusNotFound, "not_found", "PUT", "/v1/secrets/global/github/helper", body)
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit-credential-vault") {
		t.Errorf("hint %+v", e.Hint)
	}

	// The program is not safe.
	h.run.set(func(f *fakeHelperRunner) {
		f.findErr = &credhelper.Error{Helper: "vault", Code: -1, Err: credhelper.ErrUnsafe, Hint: "Make the program safe."}
	})
	h.expectError(http.StatusConflict, "conflict", "PUT", "/v1/secrets/global/github/helper", body)
	h.run.set(func(f *fakeHelperRunner) { f.findErr = nil })

	if _, ok := h.store.HelperRef("global", "github"); ok {
		t.Fatal("a failed put made a reference")
	}

	// An OAuth login stays until the user removes it.
	tok, err := oauth.Token{Provider: "anthropic", AccessToken: "sk-ant-oat01-LOGINSECRET"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.base.Set("global", "anthropic", tok); err != nil {
		t.Fatal(err)
	}
	e = h.expectError(http.StatusConflict, "conflict", "PUT", "/v1/secrets/global/anthropic/helper", body)
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit secret rm anthropic") {
		t.Errorf("hint %+v", e.Hint)
	}
	if _, err := h.base.Get("global", "anthropic"); err != nil {
		t.Fatalf("the login is gone: %v", err)
	}
	// An API key is no login.
	if err := h.base.Set("global", "openai", []byte("sk-proj-APIKEY0123456789")); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/openai/helper", body, nil)
	// A helper secret of an OAuth service can change its reference.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/openai/helper", body, nil)
	if bytes.Contains(h.allBodies(), []byte("LOGINSECRET")) || strings.Contains(h.logs.String(), "LOGINSECRET") {
		t.Error("an answer or the log has the token")
	}
	h.checkNoKey(t)
}

func TestRefuseHelperSecret(t *testing.T) {
	h := newHelperHarness(t)
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/MY_TOKEN",
		map[string]any{"value": "temporary-value-0123456789", "custom": map[string]any{"host": "api.example.com"}}, nil)
	for _, name := range []string{"github", "MY_TOKEN"} {
		h.expect(http.StatusOK, "PUT", "/v1/secrets/global/"+name+"/helper", map[string]any{"helper": "vault", "key": testHelperKey}, nil)
	}
	for _, tc := range []struct {
		name string
		path string
		body any
	}{
		{"service value", "/v1/secrets/global/github", map[string]any{"value": "ghp_NEWVALUE0123456789"}},
		{"custom value", "/v1/secrets/global/MY_TOKEN", map[string]any{"value": "new-value-0123456789"}},
		{"custom definition", "/v1/secrets/global/MY_TOKEN", map[string]any{"value": "new-value-0123456789", "custom": map[string]any{"host": "api.example.com"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := h.expectError(http.StatusConflict, "conflict", "PUT", tc.path, tc.body)
			if !strings.Contains(e.Message, "credential helper vault") || e.Hint == nil || !strings.Contains(*e.Hint, "sandpit secret rm") {
				t.Errorf("error %+v", e)
			}
		})
	}
	for _, name := range []string{"github", "MY_TOKEN"} {
		if _, ok := h.store.HelperRef("global", name); !ok {
			t.Errorf("%s: the reference is gone", name)
		}
		if _, err := h.base.Get("global", name); !errors.Is(err, secrets.ErrNotFound) {
			t.Errorf("%s: a value is in the store: %v", name, err)
		}
	}
	// One time for each of the two references.
	if n := h.run.getCount(); n != 2 {
		t.Errorf("the helper ran %d times, want 2", n)
	}
	if bytes.Contains(h.allBodies(), []byte("NEWVALUE")) || strings.Contains(h.logs.String(), "NEWVALUE") {
		t.Error("an answer or the log has the value")
	}
	h.checkNoKey(t)
}

func TestListSecretHelpers(t *testing.T) {
	h := newHelperHarness(t)
	var out api.SecretHelperList
	h.expect(http.StatusOK, "GET", "/v1/secret-helpers", nil, &out)
	if out.Items == nil || len(out.Items) != 0 {
		t.Fatalf("items %+v", out.Items)
	}
	h.run.set(func(f *fakeHelperRunner) {
		f.helpers = []credhelper.Helper{
			{Name: "bad", Path: "/opt/helpers/sandpit-credential-bad", Problem: "the folder can be written by other users\x1b[2J"},
			{Name: "blocked", Path: "/opt/helpers/sandpit-credential-blocked", Version: "1.0"},
			{Name: "pass", Path: "/opt/helpers/sandpit-credential-pass", VersionError: "credential helper \"pass\": the helper failed"},
			{Name: "vault", Path: "/opt/helpers/sandpit-credential-vault", Version: "2.1.0"},
		}
	})
	h.expect(http.StatusOK, "GET", "/v1/secret-helpers", nil, &out)
	var names []string
	for _, it := range out.Items {
		names = append(names, it.Name)
	}
	if !slices.Equal(names, []string{"bad", "pass", "vault"}) {
		t.Fatalf("names %v", names)
	}
	if out.Items[0].Version != nil || out.Items[1].Version != nil || out.Items[2].Version == nil || *out.Items[2].Version != "2.1.0" ||
		out.Items[2].Path != "/opt/helpers/sandpit-credential-vault" {
		t.Fatalf("items %+v", out.Items)
	}
	// The answer tells why the daemon does not run a program, with no
	// control characters. The reason also goes to the daemon log. The error
	// of the verb version goes only to the log.
	if got := deref(out.Items[0].Problem); got != "the folder can be written by other users [2J" {
		t.Errorf("problem %q", got)
	}
	if out.Items[1].Problem != nil || out.Items[2].Problem != nil {
		t.Errorf("items %+v", out.Items)
	}
	if !strings.Contains(h.logs.String(), "the folder can be written by other users") {
		t.Errorf("no log of the problem:\n%s", h.logs.String())
	}
	if bytes.Contains(h.allBodies(), []byte("the helper failed")) {
		t.Error("the answer has the error of the verb version")
	}
}

// Only an admin gets the problem with the paths of the host.
func TestListSecretHelpersScope(t *testing.T) {
	h := newHelperHarness(t)
	h.run.set(func(f *fakeHelperRunner) {
		f.helpers = []credhelper.Helper{
			{Name: "bad", Path: "/opt/h/bad", Problem: "the folder /home/me/private belongs to user 7", Reason: "the folder belongs to user 7"},
			{Name: "worse", Path: "/opt/h/worse", Problem: "/home/me/private is not a folder"},
		}
	})
	for scope, want := range map[string][]string{
		"admin": {"the folder /home/me/private belongs to user 7", "/home/me/private is not a folder"},
		"run":   {"the folder belongs to user 7", "the program or its folder is not safe"},
		"read":  {"the folder belongs to user 7", "the program or its folder is not safe"},
	} {
		w, r := scoped(scope, "GET", "/v1/secret-helpers", nil)
		h.srv.ListSecretHelpers(w, r)
		var out api.SecretHelperList
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Items) != 2 {
			t.Fatalf("%s: %d %s", scope, w.Code, w.Body)
		}
		if got := []string{deref(out.Items[0].Problem), deref(out.Items[1].Problem)}; !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", scope, got, want)
		}
	}
}

func TestListSecretHelperKeys(t *testing.T) {
	h := newHelperHarness(t)
	h.run.set(func(f *fakeHelperRunner) {
		f.keys = []credhelper.Key{{Key: testHelperKey, Description: "The token"}, {Key: "kv/other"}}
	})
	var out api.SecretHelperKeyList
	h.expect(http.StatusOK, "GET", "/v1/secret-helpers/vault/keys", nil, &out)
	if len(out.Items) != 2 || out.Items[0].Key != testHelperKey || out.Items[0].Description == nil ||
		*out.Items[0].Description != "The token" || out.Items[1].Description != nil {
		t.Fatalf("items %+v", out.Items)
	}
	if strings.Contains(h.logs.String(), testHelperKey) {
		t.Errorf("the log has a key:\n%s", h.logs.String())
	}

	h.run.set(func(f *fakeHelperRunner) { f.keys = nil })
	h.expect(http.StatusOK, "GET", "/v1/secret-helpers/vault/keys", nil, &out)
	if out.Items == nil || len(out.Items) != 0 {
		t.Fatalf("items %+v", out.Items)
	}

	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/secret-helpers/Vault/keys", nil)
	e := h.expectError(http.StatusForbidden, "forbidden", "GET", "/v1/secret-helpers/blocked/keys", nil)
	if e.Reason == nil || *e.Reason != sandbox.ReasonOrgLocked {
		t.Errorf("error %+v", e)
	}
	for _, tc := range []struct {
		class  error
		status int
		code   string
	}{
		{credhelper.ErrNoHelper, http.StatusNotFound, "not_found"},
		{credhelper.ErrNeedsLogin, http.StatusConflict, "conflict"},
		{credhelper.ErrUnsafe, http.StatusConflict, "conflict"},
		{credhelper.ErrBadRequest, http.StatusBadRequest, "invalid_argument"},
		{credhelper.ErrTimeout, http.StatusServiceUnavailable, "unavailable"},
		{credhelper.ErrFailed, http.StatusServiceUnavailable, "unavailable"},
		{credhelper.ErrBadOutput, http.StatusServiceUnavailable, "unavailable"},
	} {
		h.run.set(func(f *fakeHelperRunner) {
			f.listErr = &credhelper.Error{Helper: "vault", Verb: "list", Code: 3, Err: tc.class, Hint: "Do this."}
		})
		e := h.expectError(tc.status, tc.code, "GET", "/v1/secret-helpers/vault/keys", nil)
		if e.Hint == nil || *e.Hint != "Do this." || !strings.Contains(e.Message, `credential helper "vault"`) {
			t.Errorf("%v: error %+v", tc.class, e)
		}
	}
}

func TestHelperAPIError(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{&secrets.HelperError{Scope: "global", Name: "github", Helper: "vault", Err: secrets.ErrHelperNotAllowed}, http.StatusForbidden},
		{&secrets.HelperError{Scope: "global", Name: "github", Helper: "vault",
			Err: &credhelper.Error{Helper: "vault", Err: credhelper.ErrNotFound, Hint: "Check the key."}}, http.StatusNotFound},
		{&credhelper.Error{Helper: "vault", Err: credhelper.ErrInvalid}, http.StatusBadRequest},
		{invalid("x"), http.StatusBadRequest},
		{errors.New("disk full"), http.StatusInternalServerError},
		{context.DeadlineExceeded, http.StatusServiceUnavailable},
	} {
		if got := helperAPIError(tc.err); got.Status != tc.status {
			t.Errorf("%v: status %d, want %d", tc.err, got.Status, tc.status)
		}
	}
	e := helperAPIError(&secrets.HelperError{Scope: "global", Name: "github", Helper: "vault",
		Err: &credhelper.Error{Helper: "vault", Err: credhelper.ErrNotFound, Hint: "Check the key."}})
	if e.Hint != "Check the key." {
		t.Errorf("hint %q", e.Hint)
	}
}

func TestHelpersHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	rec.expect(t, "refuseHelperSecret", func() {
		var sec api.Secret
		h.expect(http.StatusOK, "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": "sk-test-value"}, &sec)
		if sec.Helper != nil || sec.Name != "anthropic" {
			t.Errorf("secret %+v", sec)
		}
	})
	rec.expect(t, "fillSecretHelper", func() {
		var list []api.Secret
		h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
		if len(list) != 1 || list[0].Helper != nil {
			t.Errorf("secrets %+v", list)
		}
	})
	rec.expect(t, "fillSecretHelper", func() {
		out := h.srv.apiSecret(secrets.Entry{Scope: "global", Name: "anthropic"})
		if out.Helper != nil {
			t.Errorf("helper %+v", out.Helper)
		}
	})
	rec.expect(t, "fillSecretHelper", func() {
		out := h.srv.apiSecret(secrets.Entry{Scope: "global", Name: "github", Helper: "vault"})
		if out.Helper == nil || *out.Helper != "vault" || out.Store == nil || *out.Store != "helper:vault" {
			t.Errorf("secret %+v", out)
		}
	})
}

// TestListSecretsOAuthHelper checks that the list of the secrets does not
// run the helper of a service with an OAuth login.
func TestListSecretsOAuthHelper(t *testing.T) {
	h := newHelperHarness(t)
	var sec api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/anthropic/helper",
		map[string]any{"helper": "vault", "key": testHelperKey}, &sec)
	if sec.Oauth != nil || sec.Helper == nil || *sec.Helper != "vault" {
		t.Fatalf("secret %+v", sec)
	}
	var list []api.Secret
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
	if len(list) != 1 || list[0].Name != "anthropic" || list[0].Oauth != nil ||
		list[0].Helper == nil || *list[0].Helper != "vault" {
		t.Fatalf("list %+v", list)
	}
	if n := h.run.getCount(); n != 1 {
		t.Errorf("the helper ran %d times for the put and the list, want 1", n)
	}
	h.checkNoKey(t)
}

// TestDeleteHelperSecretOAuth checks that the removal of a helper secret
// of a service with an OAuth login runs no helper and no OAuth revoke, also
// when the helper fails.
func TestDeleteHelperSecretOAuth(t *testing.T) {
	h := newHelperHarness(t)
	fl := &fakeLogins{logins: map[string]*fakeLogin{}, store: h.store}
	h.srv.logins = fl
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/anthropic/helper",
		map[string]any{"helper": "vault", "key": testHelperKey}, nil)
	h.run.set(func(f *fakeHelperRunner) {
		f.getErr = &credhelper.Error{Helper: "vault", Verb: "get", Code: 3, Err: credhelper.ErrNeedsLogin}
	})
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/global/anthropic", nil, nil)
	if _, ok := h.store.HelperRef("global", "anthropic"); ok {
		t.Fatal("the reference stays after the removal")
	}
	if n := h.run.getCount(); n != 1 {
		t.Errorf("the helper ran %d times for the put and the removal, want 1", n)
	}
	fl.mu.Lock()
	removes := slices.Clone(fl.removes)
	fl.mu.Unlock()
	if len(removes) != 0 {
		t.Errorf("OAuth removals %v, want none", removes)
	}

	// A secret with a value still goes through the OAuth removal.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": "sk-ant-api03-plain-value"}, nil)
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/global/anthropic", nil, nil)
	fl.mu.Lock()
	removes = slices.Clone(fl.removes)
	fl.mu.Unlock()
	if !slices.Equal(removes, []string{"global/anthropic"}) {
		t.Errorf("OAuth removals %v", removes)
	}
	h.checkNoKey(t)
}

// TestPutSecretHelperLimit checks the answer when the daemon has the
// largest number of helper secrets.
func TestPutSecretHelperLimit(t *testing.T) {
	h := newHelperHarness(t)
	for i := range secrets.MaxHelperRefs {
		if _, err := h.custom.Put(credentials.Custom{Scope: "global", Name: fmt.Sprintf("s%d", i), Hosts: []string{fmt.Sprintf("h%d.example.com", i)}, Env: []string{fmt.Sprintf("S%d", i)}}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.store.SetHelper(secrets.HelperRef{Scope: "global", Name: fmt.Sprintf("s%d", i), Helper: "vault", Key: testHelperKey}); err != nil {
			t.Fatal(err)
		}
	}
	e := h.expectError(http.StatusConflict, sandbox.CodeConflict, "PUT", "/v1/secrets/global/github/helper",
		map[string]any{"helper": "vault", "key": testHelperKey})
	if !strings.Contains(e.Message, "limit") {
		t.Errorf("message %q", e.Message)
	}
	// A secret that is a helper secret already can change its reference.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/s0/helper", map[string]any{"helper": "pass", "key": testHelperKey}, nil)
	h.checkNoKey(t)
}
