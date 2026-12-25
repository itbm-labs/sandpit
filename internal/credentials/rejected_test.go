package credentials

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/itbm-labs/sandpit/internal/credhelper"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// memCustom returns a store of custom secrets in memory with c.
func memCustom(t *testing.T, c Custom) *CustomStore {
	t.Helper()
	cs, err := OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cs.Put(c); err != nil {
		t.Fatal(err)
	}
	return cs
}

func answer(status int, body string, hdr ...string) *http.Response {
	r := &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	return r
}

// TestRefusedAnswer checks which answers refuse a key of each service, and
// that the body stays complete.
func TestRefusedAnswer(t *testing.T) {
	long := strings.Repeat("x", maxErrorPeek+100)
	for _, tt := range []struct {
		name, service string
		resp          *http.Response
		body          string
		want          bool
	}{
		{"401", "anthropic", answer(401, "no"), "no", true},
		{"403 is a permission", "github", answer(403, "no"), "no", false},
		{"404", "openai", answer(404, "no"), "no", false},
		{"200", "openai", answer(200, "ok"), "ok", false},
		{"google bad key", "google", answer(400, `{"reason":"API_KEY_INVALID"}`), `{"reason":"API_KEY_INVALID"}`, true},
		{"google bad request", "google", answer(400, `{"reason":"BAD"}`), `{"reason":"BAD"}`, false},
		{"google long body", "google", answer(400, long), long, false},
		{"other service with the text", "groq", answer(400, "API_KEY_INVALID"), "API_KEY_INVALID", false},
		{"xai bad key", "xai", answer(400, `{"error":"Incorrect API key provided"}`), `{"error":"Incorrect API key provided"}`, true},
		{"aws bad key", "aws", answer(403, "{}", "X-Amzn-Errortype", "UnrecognizedClientException:http://x/"), "{}", true},
		{"aws no permission", "aws", answer(403, "{}", "X-Amzn-Errortype", "AccessDeniedException"), "{}", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := refusedAnswer(tt.resp, tt.service); got != tt.want {
				t.Errorf("refused %v, want %v", got, tt.want)
			}
			if b, err := io.ReadAll(tt.resp.Body); err != nil || string(b) != tt.body {
				t.Errorf("body of %d bytes, %v; want %d bytes", len(b), err, len(tt.body))
			}
		})
	}
	// An error of the body comes back after the bytes that were read.
	resp := answer(400, "")
	resp.Body = io.NopCloser(io.MultiReader(strings.NewReader("part"), iotest.ErrReader(io.ErrUnexpectedEOF)))
	refusedAnswer(resp, "google")
	if b, err := io.ReadAll(resp.Body); string(b) != "part" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("broken body: %q, %v", b, err)
	}
}

// TestRejections checks the alerts, the age of a mark and the order of the
// answers.
func TestRejections(t *testing.T) {
	bus := events.NewBus(16)
	x := NewRejections(RejectionOptions{Bus: bus, Helper: func(scope, name string) string {
		if name == "openai" {
			return "vault"
		}
		return ""
	}})
	now := time.Now()
	x.now = func() time.Time { return now }
	sub, cancel := bus.Subscribe(events.Filter{})
	defer cancel()
	alert := func() string {
		select {
		case ev := <-sub:
			return ev.Data.(events.Alert).Message
		default:
			return ""
		}
	}
	rej := func(name, scope string, loaded time.Time, sum byte) Rejection {
		return Rejection{Scope: scope, Name: name, Host: "api.example:443", Status: 401, Sandbox: "box", Time: now, loaded: loaded, sum: [32]byte{sum}}
	}

	x.refused(rej("anthropic", "box", now, 1))
	if got := alert(); !strings.Contains(got, "(scope box)") || !strings.Contains(got, "sandpit secret set anthropic --sandbox box") {
		t.Errorf("alert %q", got)
	}
	x.refused(rej("anthropic", "box", now, 1))
	if got := alert(); got != "" {
		t.Errorf("the same value gave a second alert %q", got)
	}
	x.refused(rej("anthropic", "box", now, 2))
	if got := alert(); got == "" {
		t.Error("a new value that is refused gave no alert")
	}
	now = now.Add(rejectedAlertEvery)
	x.refused(rej("anthropic", "box", now, 2))
	if got := alert(); got == "" {
		t.Error("no alert after the time")
	}
	x.refused(rej("openai", secrets.ScopeGlobal, now, 3))
	if got := alert(); !strings.Contains(got, "The credential helper vault gives this value.") {
		t.Errorf("alert of a helper secret %q", got)
	}
	login := rej("google", secrets.ScopeGlobal, now, 4)
	login.Login = true
	x.refused(login)
	if got := alert(); got != "" {
		t.Errorf("a login gave the alert %q", got)
	}
	if r, ok := x.Get(secrets.ScopeGlobal, "google", time.Time{}); !ok || r.Advice("") != "To log in again, run: sandpit secret login google" {
		t.Errorf("login: %+v %v", r, ok)
	}

	if _, ok := x.Get("box", "anthropic", now.Add(time.Second)); ok {
		t.Error("the mark counts for a newer value")
	}
	if _, ok := x.Get("box", "anthropic", now.Add(-time.Second)); !ok {
		t.Error("no mark")
	}
	// A late answer to a request with the old value does not remove the
	// mark of the new value, and does not replace it.
	x.accepted("box", "anthropic", now.Add(-time.Minute))
	x.refused(rej("anthropic", "box", now.Add(-time.Minute), 1))
	if r, ok := x.Get("box", "anthropic", time.Time{}); !ok || r.sum != ([32]byte{2}) {
		t.Errorf("late answers: %+v %v", r, ok)
	}
	x.accepted("box", "anthropic", now)
	if _, ok := x.Get("box", "anthropic", time.Time{}); ok {
		t.Error("the mark stays after an accepted value")
	}

	var none *Rejections
	if _, ok := none.Get("box", "anthropic", time.Time{}); ok || none.refuses(Use{}) {
		t.Error("a nil Rejections has a mark")
	}
}

// TestAnsweredUses checks which secrets get the mark: only those whose value
// is in the request.
func TestAnsweredUses(t *testing.T) {
	custom := memCustom(t, Custom{Scope: secrets.ScopeGlobal, Name: "stripe", Hosts: []string{"api.stripe.com"}, Env: []string{"STRIPE"}, Prefix: DefaultCustomPrefix})
	store := newTestStore(t, map[string]string{"anthropic": realAnthropic, "stripe": "sk_live_REALREALREAL"})
	x := NewRejections(RejectionOptions{})
	inj := NewInjectorOptions(InjectorOptions{Store: store, Custom: custom, Rejections: x})
	sb := newTestSandbox(t)
	sb.EnsureCustom(custom)
	send := func(method, url, host, body string, hdr ...string) string {
		t.Helper()
		r := newRequest(t, method, url, body)
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		v, err := inj.Load(sb)
		if err != nil {
			t.Fatal(err)
		}
		if m, err := v.Prepare(r, host, true); m != nil || err != nil {
			t.Fatalf("Prepare: %v, %v", m, err)
		}
		return v.Answered(answer(401, "no"), host)
	}
	if got := send("GET", "https://api.stripe.com/v1/balance", "api.stripe.com:443", ""); got != "" {
		t.Errorf("a request with no placeholder: %q", got)
	}
	if got := send("POST", "https://api.stripe.com/v1/balance", "api.stripe.com:443", "x=1"); got != "" {
		t.Errorf("a request with a body and no placeholder: %q", got)
	}
	if got := send("GET", "https://api.stripe.com/v1/balance", "api.stripe.com:443", "", "Authorization", "Bearer "+placeholder(sb, "stripe")); !strings.Contains(got, "refused the secret stripe") {
		t.Errorf("a request with the custom secret: %q", got)
	}
	if _, ok := x.Get(secrets.ScopeGlobal, "stripe", time.Time{}); !ok {
		t.Error("no mark for the custom secret")
	}
	// A service with no secret writes nothing.
	if got := send("GET", "https://api.openai.com/v1/models", "api.openai.com:443", ""); got != "" {
		t.Errorf("a service with no secret: %q", got)
	}
	if got := send("GET", "https://api.anthropic.com/v1/models", "api.anthropic.com:443", ""); !strings.Contains(got, "refused the secret anthropic") || strings.Contains(got, realAnthropic) {
		t.Errorf("a service: %q", got)
	}
}

// helperStore fails the reads of one secret with an error of a credential
// helper.
type helperStore struct {
	secrets.Store
	name string
	err  error
}

func (s helperStore) Get(scope, name string) ([]byte, error) {
	if name == s.name && scope == secrets.ScopeGlobal {
		return nil, &secrets.HelperError{Scope: scope, Name: name, Helper: "vault", Err: s.err}
	}
	return s.Store.Get(scope, name)
}

// TestFailedHelper checks that a guest keeps the placeholder of a secret
// whose helper failed, and that only the requests to its hosts fail.
func TestFailedHelper(t *testing.T) {
	custom := memCustom(t, Custom{Scope: secrets.ScopeGlobal, Name: "stripe", Hosts: []string{"api.stripe.com"}, Env: []string{"STRIPE"}, Prefix: DefaultCustomPrefix})
	base := newTestStore(t, map[string]string{"github": realGitHub})
	failed := &credhelper.Error{Helper: "vault", Err: credhelper.ErrFailed, Code: 1}
	for _, tt := range []struct {
		name, env, url, host string
	}{
		{"anthropic", "ANTHROPIC_API_KEY", "https://api.anthropic.com/", "api.anthropic.com"},
		{"stripe", "STRIPE", "https://api.stripe.com/", "api.stripe.com"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := helperStore{Store: base, name: tt.name, err: failed}
			sb := newTestSandbox(t)
			sb.EnsureCustom(custom)
			env := sb.EnvWith(store, custom)
			if env[tt.env] == "" || env[tt.env] != placeholder(sb, tt.name) {
				t.Errorf("%s = %q", tt.env, env[tt.env])
			}
			inj := NewInjectorWith(store, custom)
			var se *SecretError
			r := newRequest(t, "GET", tt.url, "")
			r.Header.Set("X-Api-Key", env[tt.env])
			if _, err := inj.Prepare(r, sb, tt.host, true); !errors.As(err, &se) || se.Name != tt.name || se.Helper != "vault" {
				t.Errorf("host of the secret: %v", err)
			}
			r = newRequest(t, "GET", "https://api.github.com/", "")
			if m, err := inj.Prepare(r, sb, "api.github.com", true); m != nil || err != nil || !strings.Contains(r.Header.Get("Authorization"), realGitHub) {
				t.Errorf("other host: %v, %v, %q", m, err, r.Header.Get("Authorization"))
			}

			// The helper has no value for the key: the secret is missing.
			store.err = &credhelper.Error{Helper: "vault", Err: credhelper.ErrNotFound, Code: 2}
			if env := sb.EnvWith(store, custom); env[tt.env] != "" {
				t.Errorf("no value: %s = %q", tt.env, env[tt.env])
			}
		})
	}
}
