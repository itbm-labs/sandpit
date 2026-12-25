package server

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeVerify answers the requests of a check with a status.
type fakeVerify struct {
	mu     sync.Mutex
	status int
	err    error
	auth   []string
}

func (f *fakeVerify) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	if f.err != nil {
		return nil, f.err
	}
	return &http.Response{StatusCode: f.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: r}, nil
}

func (f *fakeVerify) set(status int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.err = status, err
}

// newVerifyHarness returns a helper harness with refusals and a check.
func newVerifyHarness(t *testing.T) (*helperHarness, *fakeVerify) {
	t.Helper()
	h, fv := newHelperHarness(t), &fakeVerify{status: http.StatusOK}
	h.srv.opts.Rejections = credentials.NewRejections(credentials.RejectionOptions{})
	h.srv.opts.VerifyClient = &http.Client{Transport: fv}
	return h, fv
}

// status returns the state of the secret name in the list.
func (h *helperHarness) status(t *testing.T, scope, name string) *api.SecretStatus {
	t.Helper()
	var list []api.Secret
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
	i := slices.IndexFunc(list, func(s api.Secret) bool { return s.Scope == scope && s.Name == name })
	if i < 0 {
		t.Fatalf("the list has no %s/%s", scope, name)
	}
	return list[i].Status
}

func TestVerifySecret(t *testing.T) {
	const value = "ghp_REALVALUE0123456789"
	h, fv := newVerifyHarness(t)
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/github", map[string]any{"value": value}, nil)
	if st := h.status(t, "global", "github"); st != nil {
		t.Errorf("a new secret has the state %+v", st)
	}

	var res api.SecretVerification
	h.expect(http.StatusOK, "POST", "/v1/secrets/global/github/verify", nil, &res)
	if res.Result != api.SecretVerificationAccepted || res.Host == nil || *res.Host != "api.github.com" || res.Hint != nil {
		t.Errorf("accepted: %+v", res)
	}
	if st := h.status(t, "global", "github"); st == nil || st.State != api.SecretStateOk || st.Time == nil {
		t.Errorf("state after an accepted value: %+v", st)
	}

	fv.set(http.StatusUnauthorized, nil)
	h.expect(http.StatusOK, "POST", "/v1/secrets/global/github/verify", nil, &res)
	if res.Result != api.SecretVerificationRefused || res.HttpStatus == nil || *res.HttpStatus != 401 || res.Hint == nil || !strings.Contains(*res.Hint, "sandpit secret set github") {
		t.Errorf("refused: %+v", res)
	}
	if st := h.status(t, "global", "github"); st == nil || st.State != api.SecretStateRejected || st.Hint == nil || st.HttpStatus == nil || *st.HttpStatus != 401 {
		t.Errorf("state after a refused value: %+v", st)
	}
	// A server that does not answer does not change the state.
	fv.set(0, errors.New("no route"))
	res = api.SecretVerification{}
	h.expect(http.StatusOK, "POST", "/v1/secrets/global/github/verify", nil, &res)
	if res.Result != api.SecretVerificationUnknown || res.HttpStatus != nil {
		t.Errorf("unknown: %+v", res)
	}
	if st := h.status(t, "global", "github"); st == nil || st.State != api.SecretStateRejected {
		t.Errorf("state after no answer: %+v", st)
	}
	// A new value removes the mark.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/github", map[string]any{"value": value + "2"}, nil)
	if st := h.status(t, "global", "github"); st != nil {
		t.Errorf("state after a new value: %+v", st)
	}

	// The errors.
	h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/secrets/global/openai/verify", nil)
	h.expectError(http.StatusNotImplemented, "not_implemented", "POST", "/v1/secrets/global/aws/verify", nil)
	h.expectError(http.StatusNotImplemented, "not_implemented", "POST", "/v1/secrets/global/mytoken/verify", nil)
	h.expectError(http.StatusBadRequest, "invalid_argument", "POST", "/v1/secrets/system/github/verify", nil)

	fv.mu.Lock()
	for _, a := range fv.auth {
		if a != "Bearer "+value && a != "token "+value {
			t.Errorf("Authorization %q", a)
		}
	}
	fv.mu.Unlock()
	if strings.Contains(string(h.allBodies()), value) || strings.Contains(h.logs.String(), value) {
		t.Error("an answer or the log has the value")
	}
}

// TestHelperStatusAnswer checks that the PUT of a reference shows the error
// of the helper, that the list shows a short form, and that a working helper
// removes the state.
func TestHelperStatusAnswer(t *testing.T) {
	h, _ := newVerifyHarness(t)
	h.run.set(func(f *fakeHelperRunner) {
		f.getErr = &credhelper.Error{Helper: "vault", Verb: "get", Code: 1, Err: credhelper.ErrFailed, Stderr: "vault: server is sealed", Hint: "Run the helper yourself."}
	})
	var sec api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": testHelperKey}, &sec)
	if sec.Status == nil || sec.Status.State != api.SecretStateHelperFailed || !strings.Contains(sec.Status.Message, "Its error text: vault: server is sealed") || sec.Status.Hint == nil {
		t.Fatalf("answer %+v", sec.Status)
	}
	if _, ok := h.store.HelperRef("global", "github"); !ok {
		t.Fatal("the reference is not set")
	}
	// The list is for each client, so it does not have the text of the
	// helper.
	if st := h.status(t, "global", "github"); st == nil || st.State != api.SecretStateHelperFailed || strings.Contains(st.Message, "sealed") {
		t.Errorf("state in the list: %+v", st)
	}

	// A helper that works, but whose value does not look like a key.
	h.run.set(func(f *fakeHelperRunner) { f.getErr = nil })
	sec = api.Secret{}
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": testHelperKey}, &sec)
	if sec.Status == nil || sec.Status.State != api.SecretStateOk {
		t.Errorf("answer %+v", sec.Status)
	}
	if sec.Warnings == nil || len(*sec.Warnings) != 1 || !strings.Contains((*sec.Warnings)[0], "does not look like a key of github") {
		t.Errorf("warnings %+v", sec.Warnings)
	}
	h.checkNoKey(t)
}

// TestCheckSecret checks PUT with dry_run: it finds the errors and changes
// nothing.
func TestCheckSecret(t *testing.T) {
	h := newHelperHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "claude-app"})
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/openai/helper", map[string]any{"helper": "vault", "key": testHelperKey}, nil)
	const value = "sk-proj-DRYRUNVALUE0123456789"
	for _, tc := range []struct {
		name, path string
		body       map[string]any
		status     int
		code, text string
	}{
		{"service", "/v1/secrets/global/github", map[string]any{"value": ""}, 200, "", ""},
		{"sandbox", "/v1/secrets/claude-app/github", map[string]any{"value": ""}, 200, "", ""},
		{"account", "/v1/secrets/account_work/github", map[string]any{"value": ""}, 200, "", ""},
		{"custom", "/v1/secrets/global/tok", map[string]any{"value": "", "custom": map[string]any{"host": "api.example.com"}}, 200, "", ""},
		{"value", "/v1/secrets/global/github", map[string]any{"value": value}, 200, "", ""},
		{"near name", "/v1/secrets/global/antropic", map[string]any{"value": ""}, 400, "invalid_argument", "Did you mean the service anthropic?"},
		{"near name with a value", "/v1/secrets/global/antropic", map[string]any{"value": value}, 400, "invalid_argument", "Did you mean the service anthropic?"},
		{"helper secret", "/v1/secrets/global/openai", map[string]any{"value": ""}, 409, "conflict", "sandpit secret rm openai"},
		{"unknown sandbox", "/v1/secrets/nosuch/github", map[string]any{"value": ""}, 404, "not_found", ""},
		{"bad host", "/v1/secrets/global/tok", map[string]any{"value": "", "custom": map[string]any{"host": "*.com"}}, 400, "invalid_argument", ""},
		{"placeholder", "/v1/secrets/global/github", map[string]any{"value": "ghp_sandpit0123456789abcdefghijklmnopqrstuv"}, 400, "invalid_argument", "placeholder"},
	} {
		if tc.status == http.StatusOK {
			var sec api.Secret
			h.expect(tc.status, "PUT", tc.path+"?dry_run=true", tc.body, &sec)
			if warned := sec.Warnings != nil; warned != (tc.name == "value") {
				t.Errorf("%s: warnings %+v", tc.name, sec.Warnings)
			}
			continue
		}
		e := h.expectError(tc.status, tc.code, "PUT", tc.path+"?dry_run=true", tc.body)
		if text := e.Message + " " + deref(e.Hint); !strings.Contains(text, tc.text) || strings.Contains(text, value) {
			t.Errorf("%s: %q", tc.name, text)
		}
	}
	var list []api.Secret
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
	if len(list) != 1 || len(h.custom.List()) != 0 {
		t.Errorf("the checks changed the secrets: %+v", list)
	}
	if strings.Contains(h.logs.String(), value) {
		t.Error("the log has the value")
	}
}

// TestAccountSecrets checks the secrets of an account.
func TestAccountSecrets(t *testing.T) {
	h := newHelperHarness(t)
	h.withFakeManager()
	var sec api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/account_work/github", map[string]any{"value": "ghp_WORK0123456789"}, &sec)
	if sec.Scope != secrets.AccountScope("work") || sec.Kind != secretKindService {
		t.Errorf("secret %+v", sec)
	}
	h.expect(http.StatusOK, "PUT", "/v1/secrets/account_work/openai/helper", map[string]any{"helper": "vault", "key": testHelperKey}, &sec)
	for _, path := range []string{"/v1/secrets/account_Work/github", "/v1/secrets/account_/github"} {
		h.expectError(http.StatusNotFound, "not_found", "PUT", path, map[string]any{"value": "ghp_WORK0123456789"})
	}
	// Only the built-in services have accounts.
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/account_work/tok", map[string]any{"value": "tok-0123456789"})
	if !strings.Contains(e.Message, "the account work can have only the secrets of the built-in services") {
		t.Errorf("error %+v", e)
	}
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/account_work/tok/helper", map[string]any{"helper": "vault", "key": testHelperKey})
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/account_work/github", nil, nil)
	if _, err := h.store.Get("account_work", "github"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the secret stays: %v", err)
	}
}

// TestCustomDefinition checks the places of a custom secret, keep_value, and
// the warning when a value goes in fewer places.
func TestCustomDefinition(t *testing.T) {
	const value = "tok-REALVALUE0123456789"
	h := newHelperHarness(t)
	put := func(body map[string]any) api.Secret {
		t.Helper()
		var sec api.Secret
		h.expect(http.StatusOK, "PUT", "/v1/secrets/global/tok", body, &sec)
		return sec
	}
	sec := put(map[string]any{"value": value, "custom": map[string]any{
		"host": "api.example.com", "hosts": []string{"*.example.net", "API.example.com"}, "places": []string{"body", "header"}, "env": []string{"TOK_A"}, "prefix": "tk_"}})
	if sec.Hosts == nil || !slices.Equal(*sec.Hosts, []string{"api.example.com", "*.example.net"}) ||
		sec.Places == nil || !slices.Equal(*sec.Places, []api.SecretPlace{"header", "body"}) || sec.Warnings != nil {
		t.Errorf("secret %+v", sec)
	}
	// Only the places change.
	sec = put(map[string]any{"value": "", "keep_value": true, "custom": map[string]any{"places": []string{"header", "query", "body"}}})
	def, _ := h.custom.Get("global", "tok")
	if !slices.Equal(def.Hosts, []string{"api.example.com", "*.example.net"}) || !slices.Equal(def.Env, []string{"TOK_A"}) || def.Prefix != "tk_" || len(def.Places) != 3 || sec.Warnings != nil {
		t.Errorf("definition %+v, warnings %+v", def, sec.Warnings)
	}
	if v, err := h.store.Get("global", "tok"); err != nil || string(v) != value {
		t.Errorf("value %v", err)
	}
	// The default is the header only: a warning when the old definition
	// had more.
	sec = put(map[string]any{"value": value, "custom": map[string]any{"host": "api.example.com"}})
	if sec.Warnings == nil || len(*sec.Warnings) != 1 || !strings.Contains((*sec.Warnings)[0], "no longer writes the value in the query and the body") || !strings.Contains((*sec.Warnings)[0], "--in header,query,body") {
		t.Errorf("warnings %+v", sec.Warnings)
	}

	// A helper secret: its definition can change, and the helper stays.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/tok/helper", map[string]any{"helper": "vault", "key": testHelperKey}, nil)
	h.expectError(http.StatusConflict, "conflict", "PUT", "/v1/secrets/global/tok", map[string]any{"value": value, "custom": map[string]any{"host": "b.example.com"}})
	sec = put(map[string]any{"value": "", "keep_value": true, "custom": map[string]any{"places": []string{"body"}}})
	if sec.Helper == nil || *sec.Helper != "vault" || sec.Places == nil || !slices.Equal(*sec.Places, []api.SecretPlace{"body"}) {
		t.Errorf("helper secret %+v", sec)
	}
	if _, ok := h.store.HelperRef("global", "tok"); !ok {
		t.Error("the reference is gone")
	}
	if strings.Contains(string(h.allBodies()), value) || strings.Contains(h.logs.String(), value) {
		t.Error("an answer or the log has the value")
	}
}
