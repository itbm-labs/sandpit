package credentials

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http/httpguts"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// Real OAuth tokens of the tests. They are long enough for minRealLen.
const (
	oauthAccess  = "sk-ant-oat01-REALOAUTHACCESSREALOAUTHACCESS"
	oauthRefresh = "sk-ant-ort01-REALOAUTHREFRESHREALOAUTHREFRESH"
	oauthSandbox = "my-sandbox"
)

// stateHooks implements OAuthHooks with an oauth.State. fresh, when set,
// answers Fresh.
type stateHooks struct {
	state *oauth.State
	fresh func(ctx context.Context, scope, service string, margin time.Duration) (oauth.Token, error)

	mu     sync.Mutex
	scopes []string
	// waited tells, for each Fresh call, if its context had not ended.
	waited []bool
	calls  atomic.Int32
}

func (h *stateHooks) Placeholders(sandbox, service string) []string {
	return h.state.Known(sandbox, service)
}

func (h *stateHooks) Current(sandbox, service string) (oauth.GuestTokens, bool) {
	return h.state.Current(sandbox, service)
}

func (h *stateHooks) Lookup(sandbox, service, placeholder string) (oauth.TokenKind, bool) {
	return h.state.Lookup(sandbox, service, placeholder)
}

func (h *stateHooks) Fresh(ctx context.Context, scope, service string, margin time.Duration) (oauth.Token, error) {
	h.calls.Add(1)
	h.mu.Lock()
	h.scopes = append(h.scopes, scope+"/"+service+"/"+margin.String())
	h.waited = append(h.waited, ctx.Err() == nil)
	h.mu.Unlock()
	if h.fresh == nil {
		return oauth.Token{}, errors.New("no refresh in this test")
	}
	return h.fresh(ctx, scope, service, margin)
}

func anthropicToken(expires time.Time) oauth.Token {
	return oauth.Token{
		Provider:     oauth.ProviderAnthropic,
		ClientID:     "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
		AccessToken:  oauthAccess,
		RefreshToken: oauthRefresh,
		ExpiresAt:    expires,
		Scopes:       []string{"user:inference"},
		Account:      oauth.Account{Email: "dev@example.com"},
		Origin:       oauth.OriginHost,
	}
}

func encodeToken(t testing.TB, tok oauth.Token) []byte {
	t.Helper()
	b, err := tok.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fakeJWT returns a JWT with an exp claim and a fake signature that has
// mark in it.
func fakeJWT(t testing.TB, exp time.Time, mark string) string {
	t.Helper()
	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"exp":                         exp.Unix(),
		"email":                       "dev@example.com",
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acc-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	sig := base64.RawURLEncoding.EncodeToString([]byte("signature-" + mark + strings.Repeat("x", 64)))
	return h + "." + base64.RawURLEncoding.EncodeToString(claims) + "." + sig
}

type oauthFixture struct {
	sb    *Sandbox
	store secrets.Store
	state *oauth.State
	hooks *stateHooks
	inj   *Injector
	// gens are the two generations of anthropic placeholders. gens[1] is
	// the current one.
	gens [2]oauth.GuestTokens
	// codex is the current generation of openai placeholders, when the
	// fixture has a Codex login.
	codex                 oauth.GuestTokens
	codexAccess, codexID  string
	codexRefresh          string
	anthropicPH, openaiPH string
}

// newOAuthFixture makes a sandbox with the anthropic, openai and github
// services, an anthropic OAuth record in the global scope and two
// generations of placeholders. With codex, openai has a Codex OAuth
// record, else an API key.
func newOAuthFixture(t *testing.T, codex bool) *oauthFixture {
	t.Helper()
	sb, err := NewSandbox(oauthSandbox, []string{"anthropic", "openai", "github"})
	if err != nil {
		t.Fatal(err)
	}
	fx := &oauthFixture{sb: sb, store: secrets.NewMemory()}
	fx.anthropicPH, fx.openaiPH = placeholder(sb, "anthropic"), placeholder(sb, "openai")
	tok := anthropicToken(time.Now().Add(8 * time.Hour))
	if err := fx.store.Set(secrets.ScopeGlobal, "anthropic", encodeToken(t, tok)); err != nil {
		t.Fatal(err)
	}
	_ = fx.store.Set(secrets.ScopeGlobal, "github", []byte(realGitHub))
	if fx.state, err = oauth.OpenState(""); err != nil {
		t.Fatal(err)
	}
	p, _ := oauth.LookupProvider(oauth.ProviderAnthropic)
	for i := range fx.gens {
		if fx.gens[i], err = fx.state.Mint(oauthSandbox, "anthropic", tok, p); err != nil {
			t.Fatal(err)
		}
	}
	if codex {
		exp := time.Now().Add(time.Hour)
		fx.codexAccess, fx.codexID = fakeJWT(t, exp, "access"), fakeJWT(t, exp, "id")
		fx.codexRefresh = "rt_REALCODEXREFRESHREALCODEXREFRESH"
		ct := oauth.Token{
			Provider: oauth.ProviderOpenAI, ClientID: "app_EMoamEEZ73f0CkXaXp7hrann",
			AccessToken: fx.codexAccess, RefreshToken: fx.codexRefresh, IDToken: fx.codexID,
			ExpiresAt: exp, Origin: oauth.OriginSandbox,
		}
		if err := fx.store.Set(oauthSandbox, "openai", encodeToken(t, ct)); err != nil {
			t.Fatal(err)
		}
		op, _ := oauth.LookupProvider(oauth.ProviderOpenAI)
		if fx.codex, err = fx.state.Mint(oauthSandbox, "openai", ct, op); err != nil {
			t.Fatal(err)
		}
	} else {
		_ = fx.store.Set(secrets.ScopeGlobal, "openai", []byte(realOpenAI))
	}
	fx.hooks = &stateHooks{state: fx.state}
	fx.inj = NewInjectorOptions(InjectorOptions{Store: fx.store, OAuth: fx.hooks})
	return fx
}

// prepare runs Prepare for a TLS request to host and fails on an error or
// a misuse.
func (fx *oauthFixture) prepare(t *testing.T, r *http.Request, host string) {
	t.Helper()
	m, err := fx.inj.Prepare(r, fx.sb, host, true)
	if err != nil || m != nil {
		t.Fatalf("Prepare for %s: misuse %v, error %v", host, m, err)
	}
}

func TestOAuthServices(t *testing.T) {
	for _, s := range Services() {
		want := ""
		if s.Name == "anthropic" || s.Name == "openai" || s.Name == "google" {
			want = s.Name
		}
		if s.OAuth != want {
			t.Errorf("%s: OAuth = %q, want %q", s.Name, s.OAuth, want)
		}
		if s.OAuth == "" {
			continue
		}
		p, ok := oauth.LookupProvider(s.OAuth)
		if !ok || p.Service != s.Name {
			t.Errorf("%s: OAuth provider %q does not exist or is for service %q", s.Name, s.OAuth, p.Service)
		}
		if defaultProviders[s.OAuth] == nil {
			t.Errorf("%s: no compiled provider", s.Name)
		}
	}
}

func TestValueFormatOf(t *testing.T) {
	anthropic, _ := LookupService("anthropic")
	aws, _ := LookupService("aws")
	groq, _ := LookupService("groq")
	rec := encodeToken(t, anthropicToken(time.Now()))
	cases := []struct {
		svc   Service
		value []byte
		want  string
	}{
		{anthropic, rec, ValueOAuth},
		{anthropic, []byte(realAnthropic), ValueText},
		{anthropic, []byte(`{"sandpit_oauth":2}`), ValueText},
		{groq, rec, ValueText},
		{aws, rec, ValueAWS},
	}
	for _, tc := range cases {
		if got := ValueFormatOf(tc.svc, tc.value); got != tc.want {
			t.Errorf("ValueFormatOf(%s, %.20q) = %q, want %q", tc.svc.Name, tc.value, got, tc.want)
		}
	}
}

// TestOAuthPlaceholderReplacement: a known access placeholder in the
// Authorization header becomes the real access token.
func TestOAuthPlaceholderReplacement(t *testing.T) {
	fx := newOAuthFixture(t, true)
	for i, g := range fx.gens {
		r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", `{"model":"x"}`)
		r.Header.Set("Authorization", "Bearer "+g.Access)
		r.Header.Set("X-Api-Key", fx.anthropicPH)
		fx.prepare(t, r, "api.anthropic.com:443")
		if got := r.Header.Get("Authorization"); got != "Bearer "+oauthAccess {
			t.Errorf("generation %d: Authorization has %d characters, want Bearer and the real token", i, len(got))
		}
		if r.Header.Get("X-Api-Key") != "" || r.Header.Get("Anthropic-Beta") != "" {
			t.Errorf("generation %d: x-api-key %q, anthropic-beta %q", i, r.Header.Get("X-Api-Key"), r.Header.Get("Anthropic-Beta"))
		}
		if b := readBody(t, r); b != `{"model":"x"}` {
			t.Errorf("generation %d: body changed: %q", i, b)
		}
	}

	// The agent sends its own beta header: it stays as it is.
	r := newRequest(t, "GET", "https://api.anthropic.com/api/oauth/profile", "")
	r.Header.Set("authorization", "bearer  "+fx.gens[1].Access)
	r.Header.Set("Anthropic-Beta", "oauth-2025-04-20,tools-1")
	fx.prepare(t, r, "api.anthropic.com:443")
	if r.Header.Get("Authorization") != "Bearer "+oauthAccess || r.Header.Get("Anthropic-Beta") != "oauth-2025-04-20,tools-1" {
		t.Errorf("profile request: Authorization of %d characters, anthropic-beta %q", len(r.Header.Get("Authorization")), r.Header.Get("Anthropic-Beta"))
	}

	// A refresh placeholder is not an access placeholder: the request gets
	// the access token and the beta header.
	r = newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "")
	r.Header.Set("Authorization", "Bearer "+fx.gens[1].Refresh)
	fx.prepare(t, r, "api.anthropic.com:443")
	if r.Header.Get("Authorization") != "Bearer "+oauthAccess || r.Header.Get("Anthropic-Beta") != oauth.AnthropicBeta {
		t.Errorf("refresh placeholder as bearer: anthropic-beta %q", r.Header.Get("Anthropic-Beta"))
	}

	// Codex: a JWT placeholder becomes the real JWT at chatgpt.com, with
	// no beta header.
	for _, ph := range []string{fx.codex.Access, ""} {
		r = newRequest(t, "POST", "https://chatgpt.com/backend-api/codex/responses", `{}`)
		if ph != "" {
			r.Header.Set("Authorization", "Bearer "+ph)
		}
		r.Header.Set("ChatGPT-Account-Id", "acc-1")
		fx.prepare(t, r, "chatgpt.com:443")
		if r.Header.Get("Authorization") != "Bearer "+fx.codexAccess {
			t.Errorf("codex (placeholder %t): Authorization has %d characters", ph != "", len(r.Header.Get("Authorization")))
		}
		if r.Header.Get("Anthropic-Beta") != "" || r.Header.Get("ChatGPT-Account-Id") != "acc-1" {
			t.Errorf("codex: headers %v", r.Header)
		}
	}
}

// TestOAuthGoogle: a Google login of Gemini CLI. The Code Assist API and
// the tokeninfo endpoint get the real access token. The token endpoint is
// on the same host, and it gets no token: the gateway answers or forwards
// it. The guest gets no API key variable, and the access placeholder must
// not go to another Google host.
func TestOAuthGoogle(t *testing.T) {
	const (
		access  = "ya29.REALGOOGLEACCESSREALGOOGLEACCESS"
		refresh = "1//REALGOOGLEREFRESHREALGOOGLEREFRESH"
	)
	sb, err := NewSandbox(oauthSandbox, []string{"google", "github"})
	if err != nil {
		t.Fatal(err)
	}
	store := secrets.NewMemory()
	p, _ := oauth.LookupProvider(oauth.ProviderGoogle)
	tok := oauth.Token{
		Provider: oauth.ProviderGoogle, ClientID: p.ClientID, AccessToken: access, RefreshToken: refresh,
		ExpiresAt: time.Now().Add(time.Hour), Origin: oauth.OriginHost,
	}
	if err := store.Set(secrets.ScopeGlobal, "google", encodeToken(t, tok)); err != nil {
		t.Fatal(err)
	}
	state, err := oauth.OpenState("")
	if err != nil {
		t.Fatal(err)
	}
	gt, err := state.Mint(oauthSandbox, "google", tok, p)
	if err != nil {
		t.Fatal(err)
	}
	fx := &oauthFixture{sb: sb, store: store, state: state, hooks: &stateHooks{state: state}}
	fx.inj = NewInjectorOptions(InjectorOptions{Store: store, OAuth: fx.hooks})

	if env := sb.Env(store); env["GEMINI_API_KEY"] != "" || env["GOOGLE_API_KEY"] != "" {
		t.Errorf("an OAuth record gave API key variables: %v", env)
	}
	for _, u := range []string{
		"https://cloudcode-pa.googleapis.com/v1internal:loadCodeAssist",
		"https://oauth2.googleapis.com/tokeninfo",
	} {
		r := newRequest(t, "POST", u, "{}")
		r.Header.Set("Authorization", "Bearer "+gt.Access)
		fx.prepare(t, r, r.URL.Host+":443")
		if r.Header.Get("Authorization") != "Bearer "+access {
			t.Errorf("%s: Authorization has %d characters, want Bearer and the real token", u, len(r.Header.Get("Authorization")))
		}
	}
	// The refresh of the guest goes to the token endpoint with the refresh
	// placeholder. The injector writes no token, also for another form of
	// the path.
	for _, path := range []string{"/token", "/Token/", "/x/../token"} {
		body := "grant_type=refresh_token&refresh_token=" + gt.Refresh
		r := newRequest(t, "POST", "https://oauth2.googleapis.com"+path, body)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		fx.prepare(t, r, "oauth2.googleapis.com:443")
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("%s: the token endpoint got an Authorization header of %d characters", path, len(got))
		}
		if b := readBody(t, r); b != body {
			t.Errorf("%s: the body changed", path)
		}
	}
	// Other Google hosts are not bound: the access placeholder is a misuse
	// there.
	r := newRequest(t, "GET", "https://www.googleapis.com/oauth2/v2/userinfo", "")
	r.Header.Set("Authorization", "Bearer "+gt.Access)
	if m, err := fx.inj.Prepare(r, sb, "www.googleapis.com:443", true); err != nil || m == nil {
		t.Errorf("the access placeholder at www.googleapis.com: misuse %v, error %v", m, err)
	}
}

// TestOAuthAPIKeyPath: a request with no access placeholder, for example
// with the API key placeholder of ANTHROPIC_API_KEY, gets the access token
// and the beta header.
func TestOAuthAPIKeyPath(t *testing.T) {
	fx := newOAuthFixture(t, false)
	cases := []struct{ beta, want string }{
		{"", oauth.AnthropicBeta},
		{"tools-2024-04-04", "tools-2024-04-04," + oauth.AnthropicBeta},
		{"a, b", "a,b," + oauth.AnthropicBeta},
		{"OAUTH-2025-04-20", "OAUTH-2025-04-20"},
	}
	for _, tc := range cases {
		r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
		r.Header.Set("X-Api-Key", fx.anthropicPH)
		if tc.beta != "" {
			r.Header.Set("anthropic-beta", tc.beta)
		}
		fx.prepare(t, r, "api.anthropic.com:443")
		if r.Header.Get("Authorization") != "Bearer "+oauthAccess || r.Header.Get("X-Api-Key") != "" {
			t.Errorf("beta %q: Authorization of %d characters, x-api-key of %d", tc.beta, len(r.Header.Get("Authorization")), len(r.Header.Get("X-Api-Key")))
		}
		if got := r.Header.Values("Anthropic-Beta"); len(got) != 1 || got[0] != tc.want {
			t.Errorf("beta %q: anthropic-beta = %q, want %q", tc.beta, got, tc.want)
		}
	}

	// With no OAuth hooks, the injector still injects the record.
	inj := NewInjectorWith(fx.store, nil)
	r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "{}")
	r.Header.Set("Authorization", "Bearer "+fx.gens[1].Access)
	if m, err := inj.Prepare(r, fx.sb, "api.anthropic.com:443", true); m != nil || err != nil {
		t.Fatalf("Prepare with no hooks: %v, %v", m, err)
	}
	if r.Header.Get("Authorization") != "Bearer "+oauthAccess || r.Header.Get("Anthropic-Beta") != oauth.AnthropicBeta {
		t.Errorf("no hooks: anthropic-beta %q", r.Header.Get("Anthropic-Beta"))
	}

	// The API key of openai still works on its own host.
	r = newRequest(t, "POST", "https://api.openai.com/v1/responses", "{}")
	r.Header.Set("Authorization", "Bearer "+fx.openaiPH)
	fx.prepare(t, r, "api.openai.com:443")
	if r.Header.Get("Authorization") != "Bearer "+realOpenAI {
		t.Error("the openai API key was not injected")
	}
}

// TestAddAnthropicBeta: the beta value joins the values of all forms of
// the header name, and a header that has it does not change.
func TestAddAnthropicBeta(t *testing.T) {
	h := http.Header{"anthropic-beta": {"b"}, "Anthropic-Beta": {"a"}}
	addAnthropicBeta(h)
	if got := h["Anthropic-Beta"]; len(h) != 1 || len(got) != 1 || got[0] != "a,b,"+oauth.AnthropicBeta {
		t.Errorf("two forms of the name: %v", h)
	}
	for range 20 {
		h = http.Header{"anthropic-beta": {"x"}, "Anthropic-Beta": {"y, " + oauth.AnthropicBeta}}
		addAnthropicBeta(h)
		//lint:ignore SA1008 the test looks for the form of the name that is not canonical.
		if len(h) != 2 || h.Get("Anthropic-Beta") != "y, "+oauth.AnthropicBeta || h["anthropic-beta"][0] != "x" {
			t.Fatalf("a header with the value changed: %v", h)
		}
	}
}

// TestOAuthBlockedEndpoint: a request to a blocked endpoint gets no token,
// and the gateway removes the owned headers.
func TestOAuthBlockedEndpoint(t *testing.T) {
	fx := newOAuthFixture(t, false)
	for _, path := range []string{"/api/oauth/claude_cli/create_api_key", "/api/oauth/claude_cli/create%5Fapi_key", "//api/oauth/claude_cli/create_api_key/"} {
		r := newRequest(t, "POST", "https://api.anthropic.com"+path, "{}")
		r.Header.Set("Authorization", "Bearer "+fx.gens[1].Access)
		r.Header.Set("X-Api-Key", fx.anthropicPH)
		fx.prepare(t, r, "api.anthropic.com:443")
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Errorf("%s: the request kept or got a token", path)
		}
	}

	// An API key, also one in the form of an OAuth access token, is not
	// written to a blocked endpoint either.
	// With no secret, the request loses the headers that the guest set.
	for _, key := range []string{"sk-ant-api03-REALAPIKEYREALAPIKEY", "sk-ant-oat01-REALTOKENREALTOKEN", ""} {
		if key == "" {
			if err := fx.store.Delete(secrets.ScopeGlobal, "anthropic"); err != nil {
				t.Fatal(err)
			}
		} else if err := fx.store.Set(secrets.ScopeGlobal, "anthropic", []byte(key)); err != nil {
			t.Fatal(err)
		}
		r := newRequest(t, "POST", "https://api.anthropic.com/Api/OAuth/Claude_CLI/Create_API_Key", "{}")
		r.Header.Set("X-Api-Key", fx.anthropicPH)
		r.Header.Set("Authorization", "Bearer guest-token")
		fx.prepare(t, r, "api.anthropic.com:443")
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Errorf("API key %.13q: the request kept or got a token", key)
		}
	}
}

// TestOAuthTokenHost: a request to a token host is not a misuse, and the
// injector writes no token.
func TestOAuthTokenHost(t *testing.T) {
	fx := newOAuthFixture(t, true)
	body := `{"grant_type":"refresh_token","refresh_token":"` + fx.gens[0].Refresh + `"}`
	r := newRequest(t, "POST", "https://platform.claude.com/v1/oauth/token", body)
	r.Header.Set("Content-Type", "application/json")
	fx.prepare(t, r, "platform.claude.com:443")
	if r.Header.Get("Authorization") != "" {
		t.Error("the token host got an Authorization header")
	}
	if got := readBody(t, r); got != body {
		t.Errorf("body = %q", got)
	}
	r = newRequest(t, "POST", "https://auth.openai.com/oauth/token", "grant_type=refresh_token&refresh_token="+fx.codex.Refresh)
	r.Header.Set("Authorization", "Bearer "+fx.codex.Access)
	fx.prepare(t, r, "auth.openai.com:443")
	if r.Header.Get("Authorization") != "Bearer "+fx.codex.Access {
		t.Error("the injector changed the Authorization header of a token host")
	}
	readBody(t, r)
}

func TestOAuthMisuse(t *testing.T) {
	fx := newOAuthFixture(t, true)
	type needleCase struct {
		name, service, value string
		real                 bool
	}
	var cases []needleCase
	for i, g := range fx.gens {
		cases = append(cases,
			needleCase{fmt.Sprintf("access %d", i), "anthropic", g.Access, false},
			needleCase{fmt.Sprintf("refresh %d", i), "anthropic", g.Refresh, false})
	}
	cases = append(cases,
		needleCase{"real access", "anthropic", oauthAccess, true},
		needleCase{"real refresh", "anthropic", oauthRefresh, true},
		needleCase{"codex access", "openai", fx.codex.Access, false},
		needleCase{"codex id", "openai", fx.codex.ID, false},
		needleCase{"codex refresh", "openai", fx.codex.Refresh, false},
		needleCase{"codex real id", "openai", fx.codexID, true},
		needleCase{"codex real refresh", "openai", fx.codexRefresh, true},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Header.
			r := newRequest(t, "GET", "https://example.com/", "")
			r.Header.Set("Authorization", "Bearer "+tc.value)
			m, err := fx.inj.Prepare(r, fx.sb, "example.com:443", true)
			if err != nil || m == nil || m.Service != tc.service || m.Real != tc.real || m.Where != "header" {
				t.Fatalf("header: misuse %+v, error %v", m, err)
			}
			if strings.Contains(m.Error(), tc.value) {
				t.Error("the misuse text shows the value")
			}
			// Query.
			r = newRequest(t, "GET", "https://example.com/?t="+tc.value, "")
			if m, _ := fx.inj.Prepare(r, fx.sb, "example.com:443", true); m == nil || m.Where != "query" {
				t.Errorf("query: misuse %+v", m)
			}
			// Body.
			r = newRequest(t, "POST", "https://example.com/", "x="+tc.value)
			if m, err := fx.inj.Prepare(r, fx.sb, "example.com:443", true); m != nil || err != nil {
				t.Fatalf("body: %v, %v", m, err)
			}
			if _, err := io.ReadAll(r.Body); !errors.Is(err, ErrMisuse) {
				t.Errorf("body read: %v", err)
			}
			// Plain HTTP to the API host.
			r = newRequest(t, "GET", "http://api.anthropic.com/", "")
			r.Header.Set("Authorization", "Bearer "+tc.value)
			if m, _ := fx.inj.Prepare(r, fx.sb, "api.anthropic.com:80", false); m == nil {
				t.Error("plain HTTP: no misuse")
			}
		})
	}

	// With a Codex record, api.openai.com is not a host of the value: the
	// API key placeholder and the OAuth placeholders are a misuse there.
	for _, v := range []string{fx.openaiPH, fx.codex.Access} {
		r := newRequest(t, "POST", "https://api.openai.com/v1/responses", "")
		r.Header.Set("Authorization", "Bearer "+v)
		if m, _ := fx.inj.Prepare(r, fx.sb, "api.openai.com:443", true); m == nil || m.Service != "openai" {
			t.Errorf("api.openai.com with a Codex record: misuse %+v", m)
		}
	}
	// The placeholders of one provider are a misuse at the hosts of the
	// other.
	r := newRequest(t, "POST", "https://chatgpt.com/backend-api/codex/responses", "")
	r.Header.Set("X-Other", fx.gens[1].Access)
	if m, _ := fx.inj.Prepare(r, fx.sb, "chatgpt.com:443", true); m == nil || m.Service != "anthropic" {
		t.Errorf("anthropic placeholder at chatgpt.com: misuse %+v", m)
	}
}

// TestMisuseSameProvider: a placeholder in the URL or a header of a request
// to another host of its own provider is blocked, but it is not a security
// alert. A value that has another binding, a real value and a value in the
// body always are.
func TestMisuseSameProvider(t *testing.T) {
	fx := newOAuthFixture(t, false)
	const realOpenAI = "sk-real-openai-0123456789"
	_ = fx.store.Set(secrets.ScopeGlobal, "openai", []byte(realOpenAI))
	_ = fx.store.Set(secrets.ScopeGlobal, "anthropic", []byte(realAnthropic))
	for _, tc := range []struct {
		name, host string
		header     map[string]string
		service    string
		same       bool
	}{
		{"API key to the ChatGPT host", "chatgpt.com", map[string]string{"Authorization": "Bearer " + fx.openaiPH}, "openai", true},
		{"API key to the token host", "platform.claude.com", map[string]string{"X-Api-Key": fx.anthropicPH}, "anthropic", true},
		{"another provider", "chatgpt.com", map[string]string{"X-Api-Key": fx.anthropicPH}, "anthropic", false},
		{"another host", "example.com", map[string]string{"Authorization": "Bearer " + fx.openaiPH}, "openai", false},
		{"the real value", "chatgpt.com", map[string]string{"Authorization": "Bearer " + realOpenAI}, "openai", false},
		{"with another misuse", "chatgpt.com", map[string]string{"Authorization": "Bearer " + fx.openaiPH, "X-Other": fx.anthropicPH}, "anthropic", false},
	} {
		r := newRequest(t, "GET", "https://"+tc.host+"/backend-api/codex/models", "")
		for k, v := range tc.header {
			r.Header.Set(k, v)
		}
		m, err := fx.inj.Prepare(r, fx.sb, tc.host+":443", true)
		if err != nil || m == nil || m.Service != tc.service || m.SameProvider != tc.same {
			t.Errorf("%s: misuse %+v, error %v", tc.name, m, err)
			continue
		}
		if tc.same == strings.Contains(m.Error(), "credential misuse") {
			t.Errorf("%s: the text is %q", tc.name, m.Error())
		}
	}

	// Plain HTTP can show the placeholder to others on the network.
	r := newRequest(t, "GET", "http://chatgpt.com/", "")
	r.Header.Set("Authorization", "Bearer "+fx.openaiPH)
	if m, _ := fx.inj.Prepare(r, fx.sb, "chatgpt.com:80", false); m == nil || m.SameProvider {
		t.Errorf("plain HTTP: misuse %+v", m)
	}

	r = newRequest(t, "POST", "https://chatgpt.com/", "x="+fx.openaiPH)
	if m, err := fx.inj.Prepare(r, fx.sb, "chatgpt.com:443", true); m != nil || err != nil {
		t.Fatalf("body: %v, %v", m, err)
	}
	var m *Misuse
	if _, err := io.ReadAll(r.Body); !errors.As(err, &m) || m.SameProvider {
		t.Errorf("body: %+v, %v", m, err)
	}
}

// TestOAuthPlaceholdersAfterAPIKey: the OAuth placeholders of an earlier
// login stay values that must not leave the sandbox, also when the secret
// is now an API key or does not exist. They can still go to the hosts of
// the provider.
func TestOAuthPlaceholdersAfterAPIKey(t *testing.T) {
	for _, value := range []string{realAnthropic, ""} {
		fx := newOAuthFixture(t, false)
		if value == "" {
			_ = fx.store.Delete(secrets.ScopeGlobal, "anthropic")
		} else {
			_ = fx.store.Set(secrets.ScopeGlobal, "anthropic", []byte(value))
		}
		r := newRequest(t, "GET", "https://example.com/", "")
		r.Header.Set("Authorization", "Bearer "+fx.gens[0].Refresh)
		if m, _ := fx.inj.Prepare(r, fx.sb, "example.com:443", true); m == nil || m.Service != "anthropic" {
			t.Errorf("value %q: OAuth placeholder to example.com: misuse %+v", value, m)
		}
		r = newRequest(t, "POST", "https://platform.claude.com/v1/oauth/token", `{"refresh_token":"`+fx.gens[0].Refresh+`"}`)
		fx.prepare(t, r, "platform.claude.com:443")
		readBody(t, r)
		r = newRequest(t, "POST", "https://platform.claude.com/v1/oauth/token", "")
		r.Header.Set("X-Api-Key", fx.anthropicPH)
		m, _ := fx.inj.Prepare(r, fx.sb, "platform.claude.com:443", true)
		if value != "" && m == nil {
			t.Errorf("value %q: the API key placeholder at the token host is not a misuse", value)
		}
		if value == "" && m != nil {
			t.Errorf("no value: the placeholder at the token host is a misuse: %v", m)
		}
	}
}

func TestOAuthScrub(t *testing.T) {
	fx := newOAuthFixture(t, true)
	cur := fx.gens[1]
	resp := &http.Response{
		StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{"X-Echo": {oauthAccess}},
		Body:   io.NopCloser(strings.NewReader("a=" + oauthAccess + " r=" + oauthRefresh + " id=" + fx.codexID + " ca=" + fx.codexAccess)),
	}
	fx.inj.ScrubResponse(resp, fx.sb)
	b, _ := io.ReadAll(resp.Body)
	want := "a=" + cur.Access + " r=" + cur.Refresh + " id=" + fx.codex.ID + " ca=" + fx.codex.Access
	if string(b) != want {
		t.Errorf("scrubbed body:\n%s\nwant\n%s", b, want)
	}
	if resp.Header.Get("X-Echo") != cur.Access {
		t.Errorf("scrubbed header: %q", resp.Header.Get("X-Echo"))
	}

	// With no hooks, the guest has no known placeholder: the values go.
	inj := NewInjectorWith(fx.store, nil)
	resp = &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(oauthRefresh))}
	inj.ScrubResponse(resp, fx.sb)
	if b, _ := io.ReadAll(resp.Body); string(b) != Redacted {
		t.Errorf("scrub with no hooks: %q", b)
	}
	if fx.hooks.calls.Load() != 0 {
		t.Errorf("ScrubResponse refreshed a record")
	}
}

func TestOAuthRedact(t *testing.T) {
	fx := newOAuthFixture(t, true)
	in := "a " + oauthAccess + " b " + fx.gens[0].Refresh + " c " + fx.codex.ID + " d " + fx.codexRefresh
	want := "a " + Redacted + " b " + Redacted + " c " + Redacted + " d " + Redacted
	if got := fx.inj.Redact(fx.sb, in); got != want {
		t.Errorf("Redact = %q", got)
	}
}

// TestOAuthEffectiveHosts checks the hosts that each kind of value binds.
func TestOAuthEffectiveHosts(t *testing.T) {
	// No secret at all: the hosts of the providers are bound.
	sb, _ := NewSandbox(oauthSandbox, []string{"anthropic", "openai", "github"})
	inj := NewInjectorOptions(InjectorOptions{Store: secrets.NewMemory()})
	bound := map[string]bool{
		"api.anthropic.com:443": true, "platform.claude.com:443": true, "console.anthropic.com:443": true,
		"chatgpt.com:443": true, "auth.openai.com:443": true,
		"api.openai.com:443": false, "api.github.com:443": false, "example.com:443": false, "claude.com:443": false,
	}
	for host, want := range bound {
		if got := inj.Bound(sb, host); got != want {
			t.Errorf("no secret: Bound(%s) = %v, want %v", host, got, want)
		}
	}
	// A sandbox with no binding of the service binds no host of its
	// provider.
	gh, _ := NewSandbox(oauthSandbox, []string{"github"})
	if inj.Bound(gh, "chatgpt.com:443") {
		t.Error("a sandbox with only github binds chatgpt.com")
	}

	// A Codex record binds chatgpt.com and auth.openai.com, but does not
	// inject at api.openai.com.
	fx := newOAuthFixture(t, true)
	if !fx.inj.Bound(fx.sb, "api.openai.com:443") {
		t.Error("api.openai.com is not bound with an openai record")
	}
	r := newRequest(t, "GET", "https://api.openai.com/v1/models", "")
	fx.prepare(t, r, "api.openai.com:443")
	if r.Header.Get("Authorization") != "" {
		t.Error("the Codex token went to api.openai.com")
	}
	// An API key of openai is not injected at chatgpt.com.
	fx = newOAuthFixture(t, false)
	r = newRequest(t, "GET", "https://chatgpt.com/backend-api/codex/models", "")
	fx.prepare(t, r, "chatgpt.com:443")
	if r.Header.Get("Authorization") != "" {
		t.Error("the openai API key went to chatgpt.com")
	}
	// The anthropic record is not injected at a token host or at another
	// host.
	for _, host := range []string{"console.anthropic.com", "example.com"} {
		r = newRequest(t, "GET", "https://"+host+"/", "")
		fx.prepare(t, r, host+":443")
		if r.Header.Get("Authorization") != "" {
			t.Errorf("%s got a token", host)
		}
	}
}

func TestOAuthEnv(t *testing.T) {
	fx := newOAuthFixture(t, true)
	env := fx.sb.Env(fx.store)
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Error("an OAuth record gave ANTHROPIC_API_KEY")
	}
	if _, ok := env["OPENAI_API_KEY"]; ok {
		t.Error("a Codex record gave OPENAI_API_KEY")
	}
	if env["GH_TOKEN"] == "" {
		t.Error("github lost its variable")
	}
	if env := fx.sb.EnvWith(fx.store, nil); env["ANTHROPIC_API_KEY"] != "" || env["OPENAI_API_KEY"] != "" {
		t.Errorf("EnvWith gave an API key variable for an OAuth record")
	}
	if got := strings.Join(fx.sb.Services(fx.store), ","); got != "anthropic,github,openai" {
		t.Errorf("Services = %s", got)
	}
	fx = newOAuthFixture(t, false)
	if env := fx.sb.Env(fx.store); env["OPENAI_API_KEY"] != fx.openaiPH || env["ANTHROPIC_API_KEY"] != "" {
		t.Errorf("Env with an openai API key: %v", env)
	}
}

func TestOAuthBadRecord(t *testing.T) {
	other := anthropicToken(time.Now().Add(time.Hour))
	other.Provider = oauth.ProviderOpenAI
	for name, value := range map[string][]byte{
		"no access token": []byte(`{"sandpit_oauth":1,"provider":"anthropic","refresh_token":"` + oauthRefresh + `"}`),
		"other provider":  encodeToken(t, other),
	} {
		t.Run(name, func(t *testing.T) {
			fx := newOAuthFixture(t, false)
			_ = fx.store.Set(secrets.ScopeGlobal, "anthropic", value)
			r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "")
			r.Header.Set("Authorization", "Bearer "+fx.gens[1].Access)
			_, err := fx.inj.Prepare(r, fx.sb, "api.anthropic.com:443", true)
			if err == nil || strings.Contains(err.Error(), oauthRefresh) || strings.Contains(err.Error(), oauthAccess) {
				t.Fatalf("Prepare with a bad record: %v", err)
			}
			if r.Header.Get("Authorization") != "Bearer "+fx.gens[1].Access {
				t.Error("the request changed")
			}
			// The agent can still log in again at the token host.
			body := `{"grant_type":"authorization_code","code":"abc"}`
			r = newRequest(t, "POST", "https://platform.claude.com/v1/oauth/token", body)
			fx.prepare(t, r, "platform.claude.com:443")
			if got := readBody(t, r); got != body || r.Header.Get("Authorization") != "" {
				t.Errorf("token host with a bad record: body %q, Authorization of %d characters", got, len(r.Header.Get("Authorization")))
			}
			// The record is still a value that must not leave the sandbox.
			r = newRequest(t, "GET", "https://example.com/", "")
			r.Header.Set("X-Leak", string(value))
			if m, _ := fx.inj.Prepare(r, fx.sb, "example.com:443", true); m == nil {
				t.Error("the bad record at example.com is not a misuse")
			}
			if _, ok := fx.sb.Env(fx.store)["ANTHROPIC_API_KEY"]; ok {
				t.Error("a bad record gave ANTHROPIC_API_KEY")
			}
		})
	}
}

// TestOAuthRefreshHook: LoadContext and Prepare refresh a record that
// expires within OAuthRefreshMargin, with the scope of the record. Other
// reads never refresh.
func TestOAuthRefreshHook(t *testing.T) {
	fx := newOAuthFixture(t, false)
	soon := anthropicToken(time.Now().Add(30 * time.Second))
	_ = fx.store.Set(oauthSandbox, "anthropic", encodeToken(t, soon))
	fresh := anthropicToken(time.Now().Add(time.Hour))
	fresh.AccessToken = "sk-ant-oat01-FRESHACCESSFRESHACCESS"
	fx.hooks.fresh = func(_ context.Context, scope, service string, _ time.Duration) (oauth.Token, error) {
		return fresh, nil
	}

	fx.inj.Redact(fx.sb, "text")
	fx.inj.ScrubResponse(&http.Response{StatusCode: 200, Header: http.Header{}, Body: http.NoBody}, fx.sb)
	if _, err := fx.inj.Load(fx.sb); err != nil {
		t.Fatal(err)
	}
	if fx.hooks.calls.Load() != 0 {
		t.Fatal("Redact, ScrubResponse or Load refreshed a record")
	}

	v, err := fx.inj.LoadContext(context.Background(), fx.sb)
	if err != nil {
		t.Fatal(err)
	}
	if got := fx.hooks.scopes; len(got) != 1 || got[0] != oauthSandbox+"/anthropic/1m0s" {
		t.Errorf("Fresh calls: %v", got)
	}
	// The access token still works, so the request does not wait.
	if fx.hooks.waited[0] {
		t.Error("LoadContext waited for the refresh of a token that still works")
	}
	r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "")
	if m, err := v.Prepare(r, "api.anthropic.com:443", true); m != nil || err != nil {
		t.Fatal(m, err)
	}
	if r.Header.Get("Authorization") != "Bearer "+fresh.AccessToken {
		t.Error("the request did not get the refreshed token")
	}
	// The response is scrubbed of the token that the request got.
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(fresh.AccessToken))}
	v.ScrubResponse(resp)
	if b, _ := io.ReadAll(resp.Body); string(b) != fx.gens[1].Access {
		t.Errorf("scrub of the refreshed token: %q", b)
	}

	// A failed refresh with no record: the old token goes on.
	fx.hooks.fresh = func(context.Context, string, string, time.Duration) (oauth.Token, error) {
		return oauth.Token{}, errors.New("provider down")
	}
	r = newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "")
	fx.prepare(t, r, "api.anthropic.com:443")
	if r.Header.Get("Authorization") != "Bearer "+oauthAccess {
		t.Error("a failed refresh did not keep the old token")
	}

	// An access token that has expired: the request waits for the refresh.
	_ = fx.store.Set(oauthSandbox, "anthropic", encodeToken(t, anthropicToken(time.Now().Add(-time.Second))))
	fx.hooks.fresh = func(context.Context, string, string, time.Duration) (oauth.Token, error) {
		return fresh, nil
	}
	r = newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "")
	fx.prepare(t, r, "api.anthropic.com:443")
	if r.Header.Get("Authorization") != "Bearer "+fresh.AccessToken {
		t.Error("the request with an expired token did not get the refreshed token")
	}
	if w := fx.hooks.waited; !w[len(w)-1] {
		t.Error("Prepare did not wait for the refresh of an expired token")
	}

	// No refresh for a record that does not expire soon, that needs a
	// login, or that has no refresh token.
	n := fx.hooks.calls.Load()
	for _, tok := range []oauth.Token{
		anthropicToken(time.Now().Add(2 * time.Minute)),
		func() oauth.Token { t := soon; t.NeedsLogin = true; return t }(),
		func() oauth.Token { t := soon; t.RefreshToken = ""; return t }(),
		func() oauth.Token { t := soon; t.ExpiresAt = time.Time{}; return t }(),
	} {
		_ = fx.store.Set(oauthSandbox, "anthropic", encodeToken(t, tok))
		if _, err := fx.inj.LoadContext(context.Background(), fx.sb); err != nil {
			t.Fatal(err)
		}
	}
	if fx.hooks.calls.Load() != n {
		t.Errorf("Fresh calls for records that need no refresh: %d", fx.hooks.calls.Load()-n)
	}
}

// TestOAuthConcurrentRefresh: 100 requests at the same time with an
// expired record make one upstream refresh through the real Refresher, and
// all get the new token. With a token that still works, a request does not
// wait for the refresh.
func TestOAuthConcurrentRefresh(t *testing.T) {
	var calls atomic.Int32
	var background atomic.Bool
	release, release2 := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if background.Load() {
			<-release2
			_, _ = io.WriteString(w, `{"access_token":"sk-ant-oat01-BACKGROUNDBACKGROUND","expires_in":3600}`)
			return
		}
		<-release
		body, _ := io.ReadAll(r.Body)
		req, err := oauth.ParseTokenRequest(r.Header.Get("Content-Type"), body)
		if err != nil || req.RefreshToken != oauthRefresh {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(oauth.RenderTokenError("invalid_grant", ""))
			return
		}
		_, _ = io.WriteString(w, `{"access_token":"sk-ant-oat01-NEWNEWNEWNEWNEW","refresh_token":"sk-ant-ort01-ROTATEDROTATED","expires_in":3600}`)
	}))
	defer srv.Close()
	// Free a handler that waits, so that Close does not wait when the test
	// fails.
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	defer func() {
		select {
		case <-release2:
		default:
			close(release2)
		}
	}()
	p, _ := oauth.LookupProvider(oauth.ProviderAnthropic)
	p.TokenURLs = []string{srv.URL + "/v1/oauth/token"}

	fx := newOAuthFixture(t, false)
	_ = fx.store.Set(secrets.ScopeGlobal, "anthropic", encodeToken(t, anthropicToken(time.Now().Add(-time.Second))))
	ref, err := oauth.NewRefresher(oauth.RefresherOptions{Store: fx.store, Providers: oauth.ProviderList{p}})
	if err != nil {
		t.Fatal(err)
	}
	fx.hooks.fresh = ref.Fresh

	const n = 100
	var wg sync.WaitGroup
	auth := make([]string, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "")
			r.Header.Set("Authorization", "Bearer "+fx.gens[1].Access)
			m, err := fx.inj.Prepare(r, fx.sb, "api.anthropic.com:443", true)
			if m != nil {
				err = m
			}
			auth[i], errs[i] = r.Header.Get("Authorization"), err
		}()
	}
	waittest.Until(t, "the refresh runs", func() bool { return calls.Load() != 0 })
	waittest.Blocked(t, n, "oauth.wait")
	unblock()
	wg.Wait()
	if c := calls.Load(); c != 1 {
		t.Fatalf("upstream refreshes: %d, want 1", c)
	}
	for i := range n {
		if errs[i] != nil || auth[i] != "Bearer sk-ant-oat01-NEWNEWNEWNEWNEW" {
			t.Fatalf("request %d: %v, Authorization of %d characters", i, errs[i], len(auth[i]))
		}
	}
	b, _ := fx.store.Get(secrets.ScopeGlobal, "anthropic")
	if tok, err := oauth.ParseToken(b); err != nil || tok.RefreshToken != "sk-ant-ort01-ROTATEDROTATED" {
		t.Errorf("the store does not have the rotated refresh token: %v", err)
	}

	// A token that still works: the request goes on at once with it, and
	// the refresh ends in the background.
	background.Store(true)
	// Save also lets the next refresh start at once.
	if err := ref.Save(secrets.ScopeGlobal, "anthropic", anthropicToken(time.Now().Add(20*time.Second))); err != nil {
		t.Fatal(err)
	}
	r := newRequest(t, "POST", "https://api.anthropic.com/v1/messages", "")
	fx.prepare(t, r, "api.anthropic.com:443")
	if r.Header.Get("Authorization") != "Bearer "+oauthAccess {
		t.Error("the request did not get the token that still works")
	}
	close(release2)
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := fx.store.Get(secrets.ScopeGlobal, "anthropic")
		if tok, err := oauth.ParseToken(b); err == nil && tok.AccessToken == "sk-ant-oat01-BACKGROUNDBACKGROUND" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the background refresh did not save the new record")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// FuzzPrepareOAuth sends requests with data from the fuzzer through
// Prepare, with an OAuth record that the fuzzer can also change. Prepare
// must never panic, never write a bad header value, write the access token
// only to an API host, and block a known placeholder or a real token in the
// URL or a header of a request to another host.
func FuzzPrepareOAuth(f *testing.F) {
	f.Add([]byte(nil), uint8(0), "POST", "/v1/messages", "", "Authorization", "Bearer PH0", "{}")
	f.Add([]byte(nil), uint8(1), "POST", "/v1/oauth/token", "", "Content-Type", "application/json", `{"refresh_token":"PH1"}`)
	f.Add([]byte(nil), uint8(2), "GET", "/x", "q=PH1", "X-A", "v", "")
	f.Add([]byte(nil), uint8(3), "GET", "/", "", "Authorization", "Bearer PH2", "")
	f.Add([]byte(nil), uint8(0), "POST", "/api/oauth/claude_cli/create_api_key", "", "X-Api-Key", "APIKEYPH", "")
	f.Add([]byte("sk-ant-api03-FUZZFUZZFUZZ"), uint8(0), "POST", "/Api/OAuth/Claude_CLI/Create_API_Key", "", "X-A", "v", "")
	f.Add([]byte(`{"sandpit_oauth":1,"provider":"anthropic","access_token":"a\u0000b"}`), uint8(0), "GET", "/", "", "A", "B", "")
	f.Add([]byte(`{"sandpit_oauth":1,"provider":"anthropic","access_token":"sk-ant-oat01-FUZZFUZZFUZZ"}`), uint8(0), "GET", "/", "", "Anthropic-Beta", "x,,y", "")
	hosts := []string{"api.anthropic.com", "platform.claude.com", "example.com", "chatgpt.com", "api.openai.com"}

	sb, err := NewSandbox(oauthSandbox, []string{"anthropic", "openai"})
	if err != nil {
		f.Fatal(err)
	}
	state, _ := oauth.OpenState("")
	p, _ := oauth.LookupProvider(oauth.ProviderAnthropic)
	base := anthropicToken(time.Now().Add(time.Hour))
	gens := make([]oauth.GuestTokens, 2)
	for i := range gens {
		gens[i], _ = state.Mint(oauthSandbox, "anthropic", base, p)
	}
	hooks := &stateHooks{state: state}
	known := state.Known(oauthSandbox, "anthropic")

	f.Fuzz(func(t *testing.T, record []byte, hostIdx uint8, method, path, query, hname, hvalue, body string) {
		host := hosts[int(hostIdx)%len(hosts)]
		store := secrets.NewMemory()
		tok := base
		if len(record) > 0 {
			_ = store.Set(secrets.ScopeGlobal, "anthropic", record)
			parsed, perr := oauth.ParseToken(record)
			if perr == nil && parsed.Provider == oauth.ProviderAnthropic {
				tok = parsed
			} else {
				tok = oauth.Token{}
			}
		} else {
			_ = store.Set(secrets.ScopeGlobal, "anthropic", encodeToken(t, base))
		}
		inj := NewInjectorOptions(InjectorOptions{Store: store, OAuth: hooks})
		// Replace the markers with the known placeholders, so that the
		// fuzzer reaches them.
		expand := func(s string) string {
			s = strings.ReplaceAll(s, "PH0", gens[1].Access)
			s = strings.ReplaceAll(s, "PH1", gens[0].Refresh)
			s = strings.ReplaceAll(s, "PH2", gens[0].Access)
			return strings.ReplaceAll(s, "APIKEYPH", placeholder(sb, "anthropic"))
		}
		hvalue, query, body = expand(hvalue), expand(query), expand(body)
		if !httpguts.ValidHeaderFieldName(hname) || !httpguts.ValidHeaderFieldValue(hvalue) {
			return
		}
		if method == "" || !httpguts.ValidHeaderFieldName(method) {
			method = "GET"
		}
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		r, err := http.NewRequest(method, "https://"+host+"/", strings.NewReader(body))
		if err != nil {
			return
		}
		r.URL.Path = path
		r.URL.RawQuery = query
		r.Header.Set(hname, hvalue)
		inText := r.URL.String() + "\n" + headerText(r.Header)

		m, err := inj.Prepare(r, sb, host+":443", true)
		if err != nil {
			if tok.AccessToken != "" && strings.Contains(err.Error(), tok.AccessToken) {
				t.Fatalf("the error shows the access token: %v", err)
			}
			return
		}
		for k, vs := range r.Header {
			for _, v := range vs {
				if !httpguts.ValidHeaderFieldName(k) || !httpguts.ValidHeaderFieldValue(v) {
					t.Fatalf("Prepare wrote a bad header %q", k)
				}
			}
		}
		apiHost := host == "api.anthropic.com"
		ownHost := apiHost || host == "platform.claude.com"
		if m == nil && !ownHost {
			// A known placeholder or the real token in the URL or a
			// header of a request to another host is a misuse.
			for _, n := range append(append([]string(nil), known...), tok.AccessToken, tok.RefreshToken) {
				if len(n) >= minRealLen && strings.Contains(inText, n) {
					t.Fatalf("no misuse for a value at %s", host)
				}
			}
		}
		if m != nil {
			return
		}
		out := headerText(r.Header)
		if tok.AccessToken != "" && len(tok.AccessToken) >= minRealLen &&
			strings.Contains(out, tok.AccessToken) && !strings.Contains(inText, tok.AccessToken) && !apiHost {
			t.Fatalf("Prepare wrote the access token to %s", host)
		}
		blocked := p.IsBlocked(r.Method, host, r.URL.EscapedPath())
		if apiHost && tok.AccessToken != "" && !blocked && r.Header.Get("Authorization") != "Bearer "+tok.AccessToken {
			t.Fatalf("Prepare did not write the access token to the API host")
		}
		if apiHost && blocked && (r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "") {
			t.Fatalf("a blocked endpoint kept an owned header")
		}
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
		}
	})
}

// headerText returns the header as text, for the checks of the fuzz test.
func headerText(h http.Header) string {
	var b strings.Builder
	for k, vs := range h {
		for _, v := range vs {
			b.WriteString(k + ": " + v + "\n")
		}
	}
	return b.String()
}
