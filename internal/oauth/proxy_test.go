package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// The secrets of the proxy tests. Each test checks that no answer, log line
// or event shows one of them.
const (
	pxAccess   = "sk-ant-oat01-PXREALACCESSPXREALACCESSPXREAL"
	pxRefresh  = "sk-ant-ort01-PXREALREFRESHPXREALREFRESHPX"
	pxCode     = "PXCODEPXCODEPXCODEPXCODE"
	pxVerifier = "PXVERIFIERPXVERIFIERPXVERIFIERPXVERIFIERPXVE"
	pxState    = "PXSTATEPXSTATEPXSTATE"
	pxAPIKey   = "sk-ant-api03-PXMINTEDKEYPXMINTEDKEY"
	pxSandbox  = "box1"
)

// proxyUpstream is a fake provider behind an httptest TLS server: a token
// endpoint, a revoke endpoint and the blocked endpoint that makes an API
// key.
type proxyUpstream struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// codes are the codes of the code exchanges.
	codes []string
	// form tells that the last code exchange was a form.
	form bool
	// answer, when not nil, writes the answer of a code exchange.
	answer func(w http.ResponseWriter)
	// access, refresh and id are the tokens of a code exchange.
	access, refresh, id string
	// valid is the refresh token that a refresh takes now.
	valid string
	// revokes are the parameters of the revoke requests, and revokeURIs
	// their request URIs.
	revokes    []url.Values
	revokeURIs []string

	refreshes atomic.Int32
	minted    atomic.Int32
	// refreshStatus, when not zero, is the answer to each refresh.
	refreshStatus int
}

func newProxyUpstream(t *testing.T) *proxyUpstream {
	t.Helper()
	u := &proxyUpstream{t: t, access: pxAccess, refresh: pxRefresh, valid: pxRefresh}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/oauth/token", u.token)
	mux.HandleFunc("/oauth/token", u.token)
	mux.HandleFunc("/oauth/revoke", u.revoke)
	mux.HandleFunc("/api/oauth/claude_cli/create_api_key", func(w http.ResponseWriter, r *http.Request) {
		u.minted.Add(1)
		_, _ = io.WriteString(w, `{"raw_key":"`+pxAPIKey+`"}`)
	})
	u.srv = httptest.NewTLSServer(mux)
	t.Cleanup(u.srv.Close)
	return u
}

func (u *proxyUpstream) token(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, MaxTokenRequest))
	req, err := ParseTokenRequest(r.Header.Get("Content-Type"), body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(RenderTokenError("invalid_request", "bad request"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch req.GrantType {
	case GrantAuthorizationCode:
		u.mu.Lock()
		u.codes = append(u.codes, req.Code)
		u.form = req.Encoding == EncodingForm
		answer := u.answer
		out := map[string]any{
			"access_token":  u.access,
			"refresh_token": u.refresh,
			"token_type":    "Bearer",
			"expires_in":    28800,
			"scope":         "user:inference user:profile",
			"account":       map[string]any{"uuid": "acc-1", "email_address": "user@example.com"},
			"organization":  map[string]any{"uuid": "org-1", "name": "Example"},
		}
		if u.id != "" {
			out["id_token"] = u.id
		}
		u.mu.Unlock()
		if answer != nil {
			answer(w)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	case GrantRefreshToken:
		n := u.refreshes.Add(1)
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.refreshStatus != 0 {
			w.WriteHeader(u.refreshStatus)
			_, _ = io.WriteString(w, `{"error":"server_error"}`)
			return
		}
		if req.RefreshToken != u.valid {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(RenderTokenError("invalid_grant", "not valid"))
			return
		}
		u.valid = fmt.Sprintf("sk-ant-ort01-PXROTATED%04dXXXXXXXXXXXXXX", n)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  fmt.Sprintf("sk-ant-oat01-PXNEWACCESS%04dXXXXXXXXXXX", n),
			"refresh_token": u.valid,
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	default:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(RenderTokenError("unsupported_grant_type", "no"))
	}
}

func (u *proxyUpstream) revoke(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, MaxTokenRequest))
	v := url.Values{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), ContentTypeJSON) {
		var m map[string]string
		_ = json.Unmarshal(body, &m)
		for k, x := range m {
			v.Set(k, x)
		}
		v.Set("encoding", "json")
	} else {
		v, _ = url.ParseQuery(string(body))
		v.Set("encoding", "form")
	}
	u.mu.Lock()
	u.revokes = append(u.revokes, v)
	u.revokeURIs = append(u.revokeURIs, r.RequestURI)
	u.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

// anthropic returns the built-in anthropic provider at the fake server.
func (u *proxyUpstream) anthropic() Provider {
	p, _ := LookupProvider(ProviderAnthropic)
	p.TokenURLs = []string{u.srv.URL + "/v1/oauth/token"}
	p.APIHosts = []string{"127.0.0.1"}
	p.TokenHosts = []string{"127.0.0.1"}
	p.Blocked = []Endpoint{{Method: "POST", Host: "127.0.0.1", Path: "/api/oauth/claude_cli/create_api_key"}}
	return p
}

// openai returns the built-in openai provider at the fake server.
func (u *proxyUpstream) openai() Provider {
	p, _ := LookupProvider(ProviderOpenAI)
	p.TokenURLs = []string{u.srv.URL + "/oauth/token"}
	p.RevokeURL = u.srv.URL + "/oauth/revoke"
	p.APIHosts = []string{"127.0.0.1"}
	p.TokenHosts = []string{"127.0.0.1"}
	return p
}

// next sends a request to the fake server, as the gateway does.
func (u *proxyUpstream) next(r *http.Request) (*http.Response, error) {
	return u.srv.Client().Transport.RoundTrip(r)
}

// proxyFixture is a Proxy with a memory store, a memory state, an event bus
// and a log buffer.
type proxyFixture struct {
	up     *proxyUpstream
	prov   Provider
	store  secrets.Store
	state  *State
	ref    *Refresher
	bus    *events.Bus
	evs    <-chan events.Event
	logs   *logBuffer
	px     *Proxy
	logins chan GuestLogin
	sb     *Sandbox
}

func newProxyFixture(t *testing.T, openai bool) *proxyFixture {
	t.Helper()
	fx := &proxyFixture{
		up:     newProxyUpstream(t),
		store:  secrets.NewMemory(),
		bus:    events.NewBus(256),
		logs:   &logBuffer{},
		logins: make(chan GuestLogin, 8),
	}
	fx.prov = fx.up.anthropic()
	if openai {
		fx.prov = fx.up.openai()
	}
	var stop func()
	fx.evs, stop = fx.bus.Subscribe(events.Filter{})
	t.Cleanup(stop)
	logger := slog.New(slog.NewTextHandler(fx.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var err error
	fx.state, err = OpenState("")
	if err != nil {
		t.Fatal(err)
	}
	fx.ref, err = NewRefresher(RefresherOptions{
		Store:      fx.store,
		Providers:  ProviderList{fx.prov},
		HTTPClient: fx.up.srv.Client(),
		Bus:        fx.bus,
		Logger:     logger,
		Interval:   time.Nanosecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	fx.px, err = NewProxy(ProxyOptions{
		Refresher:    fx.ref,
		State:        fx.state,
		Bus:          fx.bus,
		Logger:       logger,
		OnGuestLogin: func(gl GuestLogin) { fx.logins <- gl },
	})
	if err != nil {
		t.Fatal(err)
	}
	fx.sb = &Sandbox{Name: pxSandbox, Services: []string{"github", fx.prov.Service}}
	return fx
}

// do sends a request through the proxy. It returns the answer and its
// body, or the error.
func (fx *proxyFixture) do(t *testing.T, sb *Sandbox, method, path, contentType, body string) (*http.Response, string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, fx.up.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := fx.px.RoundTrip(req, sb, req.URL.Host, fx.up.next)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b), nil
}

// codeExchange returns the body of a code exchange of the agent.
func (fx *proxyFixture) codeExchange(clientID string) (contentType, body string) {
	redirect := "http://localhost:45678/callback"
	if fx.prov.TokenEncoding == EncodingForm {
		v := url.Values{}
		v.Set("grant_type", GrantAuthorizationCode)
		v.Set("code", pxCode)
		v.Set("redirect_uri", "http://127.0.0.1:1455/auth/callback")
		v.Set("client_id", clientID)
		v.Set("code_verifier", pxVerifier)
		return ContentTypeForm, v.Encode()
	}
	b, _ := json.Marshal(map[string]string{
		"grant_type": GrantAuthorizationCode, "code": pxCode, "redirect_uri": redirect,
		"client_id": clientID, "code_verifier": pxVerifier, "state": pxState,
	})
	return ContentTypeJSON, string(b)
}

// tokenPath returns the path of the token endpoint.
func (fx *proxyFixture) tokenPath() string {
	u, _ := url.Parse(fx.prov.TokenURLs[0])
	return u.Path
}

// stored returns the record of the scope.
func (fx *proxyFixture) stored(t *testing.T, scope string) (Token, bool) {
	t.Helper()
	b, err := fx.store.Get(scope, fx.prov.Service)
	if errors.Is(err, secrets.ErrNotFound) {
		return Token{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	tok, err := ParseToken(b)
	if err != nil {
		t.Fatalf("stored record: %v", err)
	}
	return tok, true
}

// putRecord stores a record of the provider in the scope.
func (fx *proxyFixture) putRecord(t *testing.T, scope, origin string, expiresIn time.Duration) Token {
	t.Helper()
	tok := Token{
		Provider:     fx.prov.Name,
		ClientID:     fx.prov.ClientID,
		AccessToken:  fx.up.access,
		RefreshToken: fx.up.refresh,
		IDToken:      fx.up.id,
		ExpiresAt:    time.Now().Add(expiresIn).UTC(),
		Scopes:       []string{"user:inference"},
		Origin:       origin,
	}
	b, err := tok.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.store.Set(scope, fx.prov.Service, b); err != nil {
		t.Fatal(err)
	}
	return tok
}

// events returns the events that the bus has sent so far.
func (fx *proxyFixture) events() []events.Event {
	var out []events.Event
	for {
		select {
		case e := <-fx.evs:
			out = append(out, e)
		case <-time.After(50 * time.Millisecond):
			return out
		}
	}
}

// checkClean fails when a secret of the tests is in s.
func checkClean(t *testing.T, what, s string, extra ...string) {
	t.Helper()
	for _, v := range append([]string{pxAccess, pxRefresh, pxCode, pxVerifier, pxState, pxAPIKey, "PXNEWACCESS", "PXROTATED"}, extra...) {
		if v != "" && strings.Contains(s, v) {
			t.Errorf("%s shows a secret %q: %s", what, v, s)
		}
	}
}

func decodeAnswer(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("answer is not JSON: %v: %q", err, body)
	}
	return m
}

func TestNewProxyNeedsParts(t *testing.T) {
	ref, err := NewRefresher(RefresherOptions{Store: secrets.NewMemory()})
	if err != nil {
		t.Fatal(err)
	}
	st, _ := OpenState("")
	if _, err := NewProxy(ProxyOptions{State: st}); err == nil {
		t.Error("NewProxy took no Refresher")
	}
	if _, err := NewProxy(ProxyOptions{Refresher: ref}); err == nil {
		t.Error("NewProxy took no State")
	}
	if _, err := NewProxy(ProxyOptions{Refresher: ref, State: st, Providers: ProviderList{{Name: "Bad"}}}); err == nil {
		t.Error("NewProxy took a bad provider")
	}
	if _, err := NewProxy(ProxyOptions{Refresher: ref, State: st}); err != nil {
		t.Errorf("NewProxy with the built-in providers: %v", err)
	}
}

func TestProxyMatch(t *testing.T) {
	fx := newProxyFixture(t, false)
	host := strings.TrimPrefix(fx.up.srv.URL, "https://")
	cases := []struct {
		name   string
		sb     *Sandbox
		method string
		host   string
		path   string
		want   bool
	}{
		{"token endpoint", fx.sb, "POST", host, "/v1/oauth/token", true},
		{"token endpoint with GET", fx.sb, "GET", host, "/v1/oauth/token", true},
		{"token endpoint with no port", fx.sb, "POST", "127.0.0.1", "/v1/oauth/token", true},
		{"escaped token path", fx.sb, "POST", host, "/v1/oauth/%74oken", true},
		{"token path in another case", fx.sb, "POST", host, "/V1/OAUTH/TOKEN/", true},
		{"dot segments", fx.sb, "POST", host, "/v1/x/../oauth/token", true},
		{"blocked endpoint", fx.sb, "POST", host, "/api/oauth/claude_cli/create_api_key", true},
		{"blocked endpoint, escaped", fx.sb, "POST", host, "/api/oauth/claude_cli/create%5Fapi%5Fkey", true},
		{"blocked endpoint with GET", fx.sb, "GET", host, "/api/oauth/claude_cli/create_api_key", false},
		{"another path", fx.sb, "POST", host, "/v1/messages", false},
		{"another host", fx.sb, "POST", "example.com", "/v1/oauth/token", false},
		{"service not bound", &Sandbox{Name: pxSandbox, Services: []string{"github"}}, "POST", host, "/v1/oauth/token", false},
		{"no sandbox", nil, "POST", host, "/v1/oauth/token", false},
	}
	for _, c := range cases {
		req := &http.Request{Method: c.method, URL: &url.URL{Scheme: "https", Host: c.host, RawPath: c.path}}
		req.URL.Path, _ = url.PathUnescape(c.path)
		if got := fx.px.Match(c.sb, c.host, req); got != c.want {
			t.Errorf("%s: Match = %v, want %v", c.name, got, c.want)
		}
	}
	if fx.px.Match(fx.sb, host, nil) {
		t.Error("Match took a nil request")
	}

	// The revoke endpoint of openai.
	ofx := newProxyFixture(t, true)
	ohost := strings.TrimPrefix(ofx.up.srv.URL, "https://")
	req := &http.Request{Method: "POST", URL: &url.URL{Scheme: "https", Host: ohost, Path: "/oauth/revoke"}}
	if !ofx.px.Match(ofx.sb, ohost, req) {
		t.Error("Match did not take the revoke endpoint")
	}
}

func TestProxyPassThrough(t *testing.T) {
	fx := newProxyFixture(t, false)
	req, _ := http.NewRequest("GET", fx.up.srv.URL+"/other", nil)
	called := false
	_, err := fx.px.RoundTrip(req, fx.sb, req.URL.Host, func(r *http.Request) (*http.Response, error) {
		called = r == req
		return tokenAnswer(r, http.StatusTeapot, nil), nil
	})
	if err != nil || !called {
		t.Fatalf("a request that Match does not take did not go to next as it is: %v %v", called, err)
	}
}

func TestProxyCodeExchange(t *testing.T) {
	fx := newProxyFixture(t, false)
	ct, body := fx.codeExchange(fx.prov.ClientID)
	resp, out, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ct, body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status %d: %s", resp.StatusCode, out)
	}
	if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Content-Type") != ContentTypeJSON {
		t.Errorf("headers %v", resp.Header)
	}
	checkClean(t, "the answer", out)
	m := decodeAnswer(t, out)
	access, _ := m["access_token"].(string)
	refresh, _ := m["refresh_token"].(string)
	if !strings.HasPrefix(access, "sk-ant-oat01-"+PlaceholderMark) || !strings.HasPrefix(refresh, "sk-ant-ort01-"+PlaceholderMark) {
		t.Errorf("placeholders %q %q", access, refresh)
	}
	if m["expires_in"] != float64(28800) {
		t.Errorf("expires_in %v, want the lifetime of the provider", m["expires_in"])
	}
	if acc, _ := m["account"].(map[string]any); acc["email_address"] != "user@example.com" {
		t.Errorf("account %v", m["account"])
	}
	fx.up.mu.Lock()
	codes := append([]string(nil), fx.up.codes...)
	fx.up.mu.Unlock()
	if len(codes) != 1 || codes[0] != pxCode {
		t.Errorf("the provider got the codes %q", codes)
	}

	// The record is in the scope of the sandbox only.
	tok, ok := fx.stored(t, pxSandbox)
	if !ok || tok.AccessToken != pxAccess || tok.RefreshToken != pxRefresh || tok.Origin != OriginSandbox ||
		tok.Account.Email != "user@example.com" || tok.ExpiresAt.Before(time.Now().Add(7*time.Hour)) {
		t.Errorf("record %v %+v", ok, tok)
	}
	if _, ok := fx.stored(t, secrets.ScopeGlobal); ok {
		t.Error("a login of the guest went to the global scope")
	}
	cur, ok := fx.state.Current(pxSandbox, "anthropic")
	if !ok || cur.Access != access || cur.Refresh != refresh {
		t.Errorf("state %+v", cur)
	}

	select {
	case gl := <-fx.logins:
		if gl.Sandbox != pxSandbox || gl.Service != "anthropic" || gl.Provider != ProviderAnthropic ||
			gl.RedirectPort != 45678 || gl.Tokens.Access != access {
			t.Errorf("guest login %+v", gl)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnGuestLogin was not called")
	}
	var login *events.OAuthLogin
	for _, e := range fx.events() {
		b, _ := json.Marshal(e)
		checkClean(t, "an event", string(b))
		if d, ok := e.Data.(events.OAuthLogin); ok {
			login = &d
		}
	}
	if login == nil || login.State != events.OAuthLoginSucceeded || login.Origin != events.OAuthOriginSandbox ||
		login.Scope != pxSandbox || login.Service != "anthropic" || login.AccountEmail != "user@example.com" {
		t.Errorf("oauth.login event %+v", login)
	}
	checkClean(t, "the log", fx.logs.String())

	// The guest can refresh with the placeholder, and the host answers.
	b, _ := json.Marshal(map[string]string{"grant_type": GrantRefreshToken, "refresh_token": refresh, "client_id": fx.prov.ClientID})
	resp, out, err = fx.do(t, fx.sb, "POST", fx.tokenPath(), ContentTypeJSON, string(b))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("refresh: %v %v %s", err, resp, out)
	}
	checkClean(t, "the refresh answer", out)
	if fx.up.refreshes.Load() != 0 {
		t.Error("a refresh of a fresh token went to the provider")
	}
}

func TestProxyCodeExchangeOpenAI(t *testing.T) {
	fx := newProxyFixture(t, true)
	exp := time.Now().Add(time.Hour).Unix()
	fx.up.access = makeJWT(t, map[string]any{"exp": exp, "aud": "codex"})
	fx.up.id = makeJWT(t, map[string]any{"exp": exp, "email": "coder@example.com",
		"https://api.openai.com/auth": map[string]any{"chatgpt_account_id": "acct-1", "chatgpt_plan_type": "pro"}})
	fx.up.refresh = "rt_PXOPENAIREFRESHPXOPENAIREFRESH"
	fx.up.answer = func(w http.ResponseWriter) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fx.up.access, "refresh_token": fx.up.refresh, "id_token": fx.up.id,
		})
	}
	ct, body := fx.codeExchange(fx.prov.ClientID)
	resp, out, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ct, body)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v %s", err, resp, out)
	}
	checkClean(t, "the answer", out, fx.up.access, fx.up.id, fx.up.refresh)
	fx.up.mu.Lock()
	form := fx.up.form
	fx.up.mu.Unlock()
	if !form {
		t.Error("the code exchange did not go to the provider as a form")
	}
	m := decodeAnswer(t, out)
	access, _ := m["access_token"].(string)
	id, _ := m["id_token"].(string)
	refresh, _ := m["refresh_token"].(string)
	if !IsPlaceholderJWT(access) || !IsPlaceholderJWT(id) || !strings.HasPrefix(refresh, PlaceholderMark) {
		t.Fatalf("placeholders %q %q %q", access, id, refresh)
	}
	if got, ok := JWTExpiry(access); !ok || got.Unix() != exp {
		t.Errorf("the access placeholder has the expiry %v, want %d", got, exp)
	}
	if got := AccountFromIDToken(id); got.ID != "acct-1" {
		t.Errorf("the ID placeholder has the account %+v", got)
	}
	if v, ok := m["expires_in"].(float64); !ok || v < 3500 || v > 3600 {
		t.Errorf("expires_in %v", m["expires_in"])
	}
	tok, ok := fx.stored(t, pxSandbox)
	if !ok || tok.IDToken != fx.up.id || tok.Account.Email != "coder@example.com" {
		t.Errorf("record %+v", tok)
	}
	if gl := <-fx.logins; gl.RedirectPort != 1455 {
		t.Errorf("redirect port %d", gl.RedirectPort)
	}
}

func TestProxyCodeExchangeErrors(t *testing.T) {
	big := `{"access_token":"x","pad":"` + strings.Repeat("a", MaxTokenResponse) + `"}`
	cases := []struct {
		name   string
		answer func(w http.ResponseWriter)
		status int
		error  string // the error code of the answer, or "" for no body
		desc   string
	}{
		{"provider refuses", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"the code is old\u0000","extra":"`+pxAccess+`"}`)
		}, 400, "invalid_grant", "the code is old"},
		{"not JSON", func(w http.ResponseWriter) { _, _ = io.WriteString(w, "<html>ok</html>") }, 502, "", ""},
		{"no access token", func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"token_type":"Bearer"}`) }, 502, "", ""},
		{"too large", func(w http.ResponseWriter) { _, _ = io.WriteString(w, big) }, 502, "", ""},
		{"server error page", func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "<html>"+pxAccess+"</html>")
		}, 500, "server_error", ""},
		{"redirect", func(w http.ResponseWriter) {
			w.Header().Set("Location", "https://example.com/")
			w.WriteHeader(http.StatusFound)
		}, 502, "server_error", ""},
		{"error with status 200", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, `{"error":"access_denied"}`)
		}, 400, "access_denied", ""},
		{"bad token", func(w http.ResponseWriter) {
			_, _ = io.WriteString(w, `{"access_token":"has space"}`)
		}, 502, "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newProxyFixture(t, false)
			fx.up.answer = c.answer
			ct, body := fx.codeExchange(fx.prov.ClientID)
			resp, out, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ct, body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != c.status {
				t.Errorf("status %d, want %d: %s", resp.StatusCode, c.status, out)
			}
			if c.error == "" {
				if out != "" {
					t.Errorf("body %q, want none", out)
				}
			} else {
				m := decodeAnswer(t, out)
				if m["error"] != c.error || len(m) > 2 || (c.desc != "" && m["error_description"] != c.desc) {
					t.Errorf("answer %v", m)
				}
			}
			checkClean(t, "the answer", out)
			if _, ok := fx.stored(t, pxSandbox); ok {
				t.Error("a failed login was saved")
			}
			var failed bool
			for _, e := range fx.events() {
				if d, ok := e.Data.(events.OAuthLogin); ok && d.State == events.OAuthLoginFailed && d.Error != "" {
					failed = true
					checkClean(t, "the event", d.Error)
				}
			}
			if !failed {
				t.Error("no oauth.login event with the state failed")
			}
			select {
			case gl := <-fx.logins:
				t.Errorf("OnGuestLogin was called for a failed login: %+v", gl)
			default:
			}
		})
	}
}

func TestProxyRefusesRequests(t *testing.T) {
	fx := newProxyFixture(t, false)
	ct, body := fx.codeExchange("another-client")
	if _, _, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ct, body); !isBlocked(err, 400, "invalid_client") {
		t.Errorf("code exchange of another client: %v", err)
	}
	ct, body = fx.codeExchange("")
	if _, _, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ct, body); !isBlocked(err, 400, "invalid_client") {
		t.Errorf("code exchange with no client: %v", err)
	}
	if _, _, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ContentTypeForm, "grant_type=client_credentials&client_id=x"); !isBlocked(err, 400, "unsupported_grant_type") {
		t.Errorf("another grant: %v", err)
	}
	if _, _, err := fx.do(t, fx.sb, "POST", "/api/oauth/claude_cli/create_api_key", ContentTypeJSON, `{"name":"k"}`); !isBlocked(err, 403, "access_denied") {
		t.Errorf("blocked endpoint: %v", err)
	}
	if n := fx.up.minted.Load(); n != 0 {
		t.Errorf("the blocked endpoint got %d requests", n)
	}

	// A refused request does not reach the provider.
	fx.up.mu.Lock()
	n := len(fx.up.codes)
	fx.up.mu.Unlock()
	if n != 0 {
		t.Errorf("the provider got %d code exchanges", n)
	}

	for _, c := range []struct {
		name, method, ct, body string
		status                 int
	}{
		{"GET", "GET", "", "", 405},
		{"text body", "POST", "text/plain", "grant_type=refresh_token", 400},
		{"no content type", "POST", "", `{"grant_type":"refresh_token"}`, 400},
		{"duplicate keys", "POST", ContentTypeJSON, `{"grant_type":"refresh_token","grant_type":"authorization_code"}`, 400},
		{"too large", "POST", ContentTypeJSON, `{"grant_type":"refresh_token","x":"` + strings.Repeat("a", MaxTokenRequest) + `"}`, 400},
	} {
		resp, out, err := fx.do(t, fx.sb, c.method, fx.tokenPath(), c.ct, c.body)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if resp.StatusCode != c.status || decodeAnswer(t, out)["error"] != "invalid_request" {
			t.Errorf("%s: %d %s", c.name, resp.StatusCode, out)
		}
	}
}

// TestProxyOnlyInjected checks that credentials.only_injected refuses a login
// of the guest, and that credentials.own_key_hosts lets it pass.
func TestProxyOnlyInjected(t *testing.T) {
	fx := newProxyFixture(t, false)
	keys := config.Credentials{OnlyInjected: true}
	fx.px.settings = func() config.Settings { return config.Settings{Credentials: keys} }
	ct, body := fx.codeExchange(fx.prov.ClientID)
	_, _, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ct, body)
	var be *BlockedError
	if !isBlocked(err, 400, "access_denied") || !errors.As(err, &be) || !strings.Contains(string(be.Body), `sandpit secret login anthropic`) {
		t.Errorf("login: %v", err)
	}
	fx.up.mu.Lock()
	n := len(fx.up.codes)
	fx.up.mu.Unlock()
	if _, err := fx.store.Get(pxSandbox, "anthropic"); n != 0 || !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the provider got %d code exchanges, and the record gives %v", n, err)
	}
	keys.OwnKeyHosts = []string{"127.0.0.1", "localhost"}
	if resp, out, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ct, body); err != nil || resp.StatusCode != 200 {
		t.Errorf("login at a host of own_key_hosts: %v %s", err, out)
	}
}

// isBlocked tells if err is a *BlockedError with the status and the error
// code in its body.
func isBlocked(err error, status int, code string) bool {
	var be *BlockedError
	if !errors.As(err, &be) || be.Status != status || be.Reason == "" {
		return false
	}
	var m map[string]string
	if json.Unmarshal(be.Body, &m) != nil {
		return false
	}
	return m["error"] == code && be.Error() == be.Reason
}

func TestProxyKeepsSandboxAPIKey(t *testing.T) {
	fx := newProxyFixture(t, false)
	if err := fx.store.Set(pxSandbox, "anthropic", []byte("sk-ant-api03-USERKEYUSERKEY")); err != nil {
		t.Fatal(err)
	}
	ct, body := fx.codeExchange(fx.prov.ClientID)
	if _, _, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ct, body); !isBlocked(err, 400, "access_denied") {
		t.Fatalf("code exchange over an API key: %v", err)
	}
	if v, _ := fx.store.Get(pxSandbox, "anthropic"); string(v) != "sk-ant-api03-USERKEYUSERKEY" {
		t.Errorf("the API key changed to %q", v)
	}
	fx.up.mu.Lock()
	defer fx.up.mu.Unlock()
	if len(fx.up.codes) != 0 {
		t.Error("the code exchange went to the provider")
	}
}

// accountStore is a store in which each sandbox has the account work.
type accountStore struct{ secrets.Store }

func (accountStore) Account(string, string) string { return "work" }

// TestProxyRecordScopeAccount checks that a sandbox with an account uses the
// login of the account, and never the global login.
func TestProxyRecordScopeAccount(t *testing.T) {
	fx := newProxyFixture(t, false)
	fx.putRecord(t, secrets.ScopeGlobal, OriginHost, time.Hour)
	p := &Proxy{store: accountStore{fx.store}}
	if scope, err := p.recordScope(pxSandbox, "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("scope %q, %v; want no record", scope, err)
	}
	fx.putRecord(t, secrets.AccountScope("work"), OriginHost, time.Hour)
	if scope, err := p.recordScope(pxSandbox, "anthropic"); err != nil || scope != secrets.AccountScope("work") {
		t.Errorf("scope %q, %v", scope, err)
	}
	if scope, err := (&Proxy{store: fx.store}).recordScope(pxSandbox, "anthropic"); err != nil || scope != secrets.ScopeGlobal {
		t.Errorf("with no account: scope %q, %v", scope, err)
	}
}

func TestProxyCodeExchangeAfterHostLogin(t *testing.T) {
	// A login of the guest replaces a record of the sandbox scope, but not
	// the record of the global scope.
	fx := newProxyFixture(t, false)
	fx.up.access, fx.up.refresh = "sk-ant-oat01-PXHOSTACCESSXXXXXXXXXXXX", "sk-ant-ort01-PXHOSTREFRESHXXXXXXXXXX"
	host := fx.putRecord(t, secrets.ScopeGlobal, OriginHost, time.Hour)
	fx.putRecord(t, pxSandbox, OriginHost, time.Hour)
	fx.up.access, fx.up.refresh = pxAccess, pxRefresh
	ct, body := fx.codeExchange(fx.prov.ClientID)
	if resp, out, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ct, body); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v %s", err, resp, out)
	}
	if tok, _ := fx.stored(t, pxSandbox); tok.AccessToken != pxAccess || tok.Origin != OriginSandbox {
		t.Errorf("sandbox record %+v", tok)
	}
	if tok, _ := fx.stored(t, secrets.ScopeGlobal); tok.AccessToken != host.AccessToken {
		t.Error("the global record changed")
	}
}

func TestProxyRefresh(t *testing.T) {
	refresh := func(fx *proxyFixture, sb *Sandbox, token, clientID string) (*http.Response, string, error) {
		b, _ := json.Marshal(map[string]string{"grant_type": GrantRefreshToken, "refresh_token": token,
			"client_id": clientID, "scope": "user:inference"})
		return fx.do(t, sb, "POST", fx.tokenPath(), ContentTypeJSON, string(b))
	}
	mint := func(t *testing.T, fx *proxyFixture, scope string, expiresIn time.Duration) GuestTokens {
		t.Helper()
		tok := fx.putRecord(t, scope, OriginHost, expiresIn)
		gt, err := fx.state.Mint(pxSandbox, "anthropic", tok, fx.prov)
		if err != nil {
			t.Fatal(err)
		}
		return gt
	}

	t.Run("fresh token", func(t *testing.T) {
		fx := newProxyFixture(t, false)
		gt := mint(t, fx, secrets.ScopeGlobal, time.Hour)
		resp, out, err := refresh(fx, fx.sb, gt.Refresh, fx.prov.ClientID)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%v %v %s", err, resp, out)
		}
		checkClean(t, "the answer", out)
		m := decodeAnswer(t, out)
		if m["access_token"] == gt.Access || m["refresh_token"] == gt.Refresh {
			t.Error("a refresh did not give new placeholders")
		}
		if v, _ := m["expires_in"].(float64); v < 3500 || v > 3600 {
			t.Errorf("expires_in %v", m["expires_in"])
		}
		if fx.up.refreshes.Load() != 0 {
			t.Error("the host refreshed a fresh token at the provider")
		}
		// The earlier placeholder still works, for a guest that did not
		// read the answer.
		if kind, ok := fx.state.Lookup(pxSandbox, "anthropic", gt.Refresh); !ok || kind != TokenRefresh {
			t.Error("the earlier generation is gone")
		}
		cur, _ := fx.state.Current(pxSandbox, "anthropic")
		if cur.Access != m["access_token"] {
			t.Error("the answer does not have the current placeholders")
		}
	})

	t.Run("expiring token", func(t *testing.T) {
		fx := newProxyFixture(t, false)
		gt := mint(t, fx, secrets.ScopeGlobal, time.Minute)
		resp, out, err := refresh(fx, fx.sb, gt.Refresh, "")
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%v %v %s", err, resp, out)
		}
		checkClean(t, "the answer", out)
		if n := fx.up.refreshes.Load(); n != 1 {
			t.Fatalf("%d upstream refreshes, want 1", n)
		}
		tok, _ := fx.stored(t, secrets.ScopeGlobal)
		if !strings.Contains(tok.AccessToken, "PXNEWACCESS") || !strings.Contains(tok.RefreshToken, "PXROTATED") {
			t.Errorf("the record did not change: %+v", tok)
		}
		if v, _ := decodeAnswer(t, out)["expires_in"].(float64); v < 3500 {
			t.Errorf("expires_in %v", v)
		}
		checkClean(t, "the log", fx.logs.String())
	})

	t.Run("sandbox scope first", func(t *testing.T) {
		fx := newProxyFixture(t, false)
		mint(t, fx, secrets.ScopeGlobal, time.Minute)
		gt := mint(t, fx, pxSandbox, time.Hour)
		if resp, out, err := refresh(fx, fx.sb, gt.Refresh, ""); err != nil || resp.StatusCode != 200 {
			t.Fatalf("%v %v %s", err, resp, out)
		}
		if fx.up.refreshes.Load() != 0 {
			t.Error("the refresh used the global record")
		}
	})

	t.Run("refused", func(t *testing.T) {
		fx := newProxyFixture(t, false)
		gt := mint(t, fx, secrets.ScopeGlobal, time.Hour)
		other := &Sandbox{Name: "box2", Services: []string{"anthropic"}}
		for name, c := range map[string]struct {
			sb    *Sandbox
			token string
		}{
			"unknown token":      {fx.sb, "sk-ant-ort01-sandpitUNKNOWN"},
			"real token":         {fx.sb, pxRefresh},
			"access placeholder": {fx.sb, gt.Access},
			"other sandbox":      {other, gt.Refresh},
			"empty":              {fx.sb, ""},
		} {
			resp, out, err := refresh(fx, c.sb, c.token, "")
			if err != nil || resp.StatusCode != 400 || decodeAnswer(t, out)["error"] != "invalid_grant" {
				t.Errorf("%s: %v %v %s", name, err, resp, out)
			}
		}
		if _, _, err := refresh(fx, fx.sb, gt.Refresh, "another-client"); !isBlocked(err, 400, "invalid_client") {
			t.Errorf("another client: %v", err)
		}
		if fx.up.refreshes.Load() != 0 {
			t.Error("a refused refresh went to the provider")
		}
	})

	t.Run("no login now", func(t *testing.T) {
		fx := newProxyFixture(t, false)
		gt := mint(t, fx, secrets.ScopeGlobal, time.Hour)
		if err := fx.store.Delete(secrets.ScopeGlobal, "anthropic"); err != nil {
			t.Fatal(err)
		}
		resp, out, _ := refresh(fx, fx.sb, gt.Refresh, "")
		if resp == nil || resp.StatusCode != 400 || decodeAnswer(t, out)["error"] != "invalid_grant" {
			t.Errorf("record gone: %v %s", resp, out)
		}
		if err := fx.store.Set(secrets.ScopeGlobal, "anthropic", []byte("sk-ant-api03-NOWANAPIKEYXXXX")); err != nil {
			t.Fatal(err)
		}
		resp, out, _ = refresh(fx, fx.sb, gt.Refresh, "")
		if resp == nil || resp.StatusCode != 400 || decodeAnswer(t, out)["error"] != "invalid_grant" {
			t.Errorf("API key: %v %s", resp, out)
		}
	})

	t.Run("needs login", func(t *testing.T) {
		fx := newProxyFixture(t, false)
		gt := mint(t, fx, secrets.ScopeGlobal, time.Minute)
		fx.up.mu.Lock()
		fx.up.valid = "another"
		fx.up.mu.Unlock()
		resp, out, _ := refresh(fx, fx.sb, gt.Refresh, "")
		if resp == nil || resp.StatusCode != 400 || decodeAnswer(t, out)["error"] != "invalid_grant" {
			t.Errorf("%v %s", resp, out)
		}
		if tok, _ := fx.stored(t, secrets.ScopeGlobal); !tok.NeedsLogin {
			t.Error("the record has no NeedsLogin")
		}
	})

	t.Run("provider down", func(t *testing.T) {
		fx := newProxyFixture(t, false)
		gt := mint(t, fx, secrets.ScopeGlobal, -time.Minute)
		fx.up.mu.Lock()
		fx.up.refreshStatus = http.StatusBadGateway
		fx.up.mu.Unlock()
		resp, out, _ := refresh(fx, fx.sb, gt.Refresh, "")
		if resp == nil || resp.StatusCode != 503 || decodeAnswer(t, out)["error"] != "temporarily_unavailable" {
			t.Errorf("expired token: %v %s", resp, out)
		}
		// A token that still works comes back, also when the refresh
		// fails.
		gt = mint(t, fx, secrets.ScopeGlobal, time.Minute)
		resp, out, _ = refresh(fx, fx.sb, gt.Refresh, "")
		if resp == nil || resp.StatusCode != 200 {
			t.Errorf("token that works: %v %s", resp, out)
		}
	})
}

func TestProxyTokenExchangeBlocked(t *testing.T) {
	fx := newProxyFixture(t, true)
	exp := time.Now().Add(time.Hour).Unix()
	fx.up.id = makeJWT(t, map[string]any{"exp": exp, "email": "coder@example.com"})
	tok := fx.putRecord(t, pxSandbox, OriginSandbox, time.Hour)
	gt, err := fx.state.Mint(pxSandbox, "openai", tok, fx.prov)
	if err != nil {
		t.Fatal(err)
	}
	v := url.Values{}
	v.Set("grant_type", GrantTokenExchange)
	v.Set("client_id", fx.prov.ClientID)
	v.Set("requested_token", "openai-api-key")
	v.Set("subject_token", gt.ID)
	v.Set("subject_token_type", "urn:ietf:params:oauth:token-type:id_token")
	if _, _, err := fx.do(t, fx.sb, "POST", fx.tokenPath(), ContentTypeForm, v.Encode()); !isBlocked(err, 400, "unsupported_grant_type") {
		t.Fatalf("token exchange: %v", err)
	}
}

func TestProxyRevoke(t *testing.T) {
	revoke := func(fx *proxyFixture, ct, body string) (*http.Response, string) {
		t.Helper()
		resp, out, err := fx.do(t, fx.sb, "POST", "/oauth/revoke", ct, body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, out
	}
	setup := func(t *testing.T, scope, origin string) (*proxyFixture, GuestTokens) {
		fx := newProxyFixture(t, true)
		fx.up.refresh = "rt_PXOPENAIREFRESHPXOPENAIREFRESH"
		tok := fx.putRecord(t, scope, origin, time.Hour)
		gt, err := fx.state.Mint(pxSandbox, "openai", tok, fx.prov)
		if err != nil {
			t.Fatal(err)
		}
		return fx, gt
	}
	revokes := func(fx *proxyFixture) []url.Values {
		fx.up.mu.Lock()
		defer fx.up.mu.Unlock()
		return append([]url.Values(nil), fx.up.revokes...)
	}

	t.Run("login of the guest", func(t *testing.T) {
		fx, gt := setup(t, pxSandbox, OriginSandbox)
		resp, out := revoke(fx, ContentTypeForm, "token="+url.QueryEscape(gt.Refresh)+"&token_type_hint=refresh_token")
		if resp.StatusCode != 200 || out != "{}" {
			t.Fatalf("%d %s", resp.StatusCode, out)
		}
		got := revokes(fx)
		if len(got) != 1 || got[0].Get("token") != fx.up.refresh || got[0].Get("token_type_hint") != "refresh_token" ||
			got[0].Get("client_id") != fx.prov.ClientID || got[0].Get("encoding") != "form" {
			t.Errorf("upstream revokes %v", got)
		}
		if _, ok := fx.stored(t, pxSandbox); ok {
			t.Error("the record of the guest login stays")
		}
		if len(fx.state.Known(pxSandbox, "openai")) != 0 {
			t.Error("the placeholders stay")
		}
		checkClean(t, "the log", fx.logs.String(), fx.up.refresh)
	})

	t.Run("JSON with the access placeholder", func(t *testing.T) {
		fx, gt := setup(t, pxSandbox, OriginSandbox)
		b, _ := json.Marshal(map[string]string{"token": gt.Access})
		if resp, _ := revoke(fx, ContentTypeJSON, string(b)); resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
		got := revokes(fx)
		if len(got) != 1 || got[0].Get("token") != fx.up.refresh || got[0].Get("encoding") != "json" {
			t.Errorf("upstream revokes %v", got)
		}
		if _, ok := fx.stored(t, pxSandbox); ok {
			t.Error("the record of the guest login stays")
		}
	})

	t.Run("login on the host", func(t *testing.T) {
		for _, scope := range []string{secrets.ScopeGlobal, pxSandbox} {
			fx, gt := setup(t, scope, OriginHost)
			if resp, _ := revoke(fx, ContentTypeForm, "token="+url.QueryEscape(gt.Refresh)); resp.StatusCode != 200 {
				t.Fatalf("status %d", resp.StatusCode)
			}
			if got := revokes(fx); len(got) != 0 {
				t.Errorf("%s: a guest revoked a login of the host: %v", scope, got)
			}
			if _, ok := fx.stored(t, scope); !ok {
				t.Errorf("%s: a guest removed a login of the host", scope)
			}
			if len(fx.state.Known(pxSandbox, "openai")) != 0 {
				t.Errorf("%s: the placeholders stay", scope)
			}
		}
	})

	t.Run("unknown token", func(t *testing.T) {
		fx, gt := setup(t, pxSandbox, OriginSandbox)
		for _, body := range []string{"token=" + url.QueryEscape(fx.up.refresh), "token=x", "%%%", ""} {
			if resp, out := revoke(fx, ContentTypeForm, body); resp.StatusCode != 200 || out != "{}" {
				t.Errorf("%q: %d %s", body, resp.StatusCode, out)
			}
		}
		if resp, _ := revoke(fx, "text/plain", "token="+gt.Refresh); resp.StatusCode != 200 {
			t.Errorf("text body: %d", resp.StatusCode)
		}
		if got := revokes(fx); len(got) != 0 {
			t.Errorf("upstream revokes %v", got)
		}
		if _, ok := fx.stored(t, pxSandbox); !ok {
			t.Error("the record went")
		}
		if len(fx.state.Known(pxSandbox, "openai")) == 0 {
			t.Error("the placeholders went")
		}
	})

	t.Run("upstream fails", func(t *testing.T) {
		fx, gt := setup(t, pxSandbox, OriginSandbox)
		req := mustRequest(t, "POST", fx.up.srv.URL+"/oauth/revoke", ContentTypeForm, "token="+url.QueryEscape(gt.Refresh))
		resp, err := fx.px.RoundTrip(req, fx.sb, req.URL.Host, func(*http.Request) (*http.Response, error) {
			return nil, errors.New("no route")
		})
		if err != nil || resp == nil || resp.StatusCode != 200 {
			t.Fatalf("%v %v", resp, err)
		}
		if _, ok := fx.stored(t, pxSandbox); ok {
			t.Error("the record stays after a failed upstream revoke")
		}
	})

	t.Run("GET", func(t *testing.T) {
		fx, _ := setup(t, pxSandbox, OriginSandbox)
		resp, _, err := fx.do(t, fx.sb, "GET", "/oauth/revoke", "", "")
		if err != nil || resp.StatusCode != 405 {
			t.Errorf("%v %v", resp, err)
		}
	})
}

func TestProxyRefreshLoop(t *testing.T) {
	// A guest that sends refresh requests in a loop gets the same
	// placeholders until guestMintInterval ends or the record changes, so
	// that it cannot make the host write the state file for each request.
	fx := newProxyFixture(t, false)
	tok := fx.putRecord(t, secrets.ScopeGlobal, OriginHost, time.Hour)
	g0, err := fx.state.Mint(pxSandbox, "anthropic", tok, fx.prov)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}
	px, err := NewProxy(ProxyOptions{Refresher: fx.ref, State: fx.state, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	refresh := func(token string) map[string]any {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"grant_type": GrantRefreshToken, "refresh_token": token})
		req := mustRequest(t, "POST", fx.up.srv.URL+fx.tokenPath(), ContentTypeJSON, string(b))
		resp, err := px.RoundTrip(req, fx.sb, req.URL.Host, fx.up.next)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d: %s", resp.StatusCode, out)
		}
		checkClean(t, "the answer", string(out))
		return decodeAnswer(t, string(out))
	}

	first := refresh(g0.Refresh)
	if first["access_token"] == g0.Access {
		t.Fatal("the first refresh did not give new placeholders")
	}
	for range 10 {
		m := refresh(first["refresh_token"].(string))
		if m["access_token"] != first["access_token"] || m["refresh_token"] != first["refresh_token"] {
			t.Fatal("a refresh in the interval made a new generation")
		}
	}
	// Only one generation is new, so the placeholders of g0 still work.
	if _, ok := fx.state.Lookup(pxSandbox, "anthropic", g0.Refresh); !ok {
		t.Error("the refresh loop removed an earlier generation")
	}

	// After the interval, a refresh makes a new generation again.
	advance(guestMintInterval)
	second := refresh(first["refresh_token"].(string))
	if second["access_token"] == first["access_token"] {
		t.Error("a refresh after the interval did not give new placeholders")
	}

	// A new record also makes a new generation at once.
	fx.up.access, fx.up.refresh = "sk-ant-oat01-PXNEWACCESSLOOPXXXXXXXXX", "sk-ant-ort01-PXROTATEDLOOPXXXXXXXXXX"
	fx.putRecord(t, secrets.ScopeGlobal, OriginHost, 2*time.Hour)
	third := refresh(second["refresh_token"].(string))
	if third["access_token"] == second["access_token"] {
		t.Error("a refresh after a new record did not give new placeholders")
	}

	// After a revoke, the state has no current placeholders, and nothing
	// comes from the mark.
	if err := fx.state.ForgetService(pxSandbox, "anthropic"); err != nil {
		t.Fatal(err)
	}
	px.mintMu.Lock()
	_, ok := px.recentTokens(pxSandbox, "anthropic", tok)
	px.mintMu.Unlock()
	if ok {
		t.Error("recentTokens gave placeholders that the state forgot")
	}
}

func TestProxyRefreshKeepsRefreshPlaceholder(t *testing.T) {
	// Google does not rotate the refresh token, and the client of Gemini
	// CLI keeps its first refresh token for all refreshes. So each guest
	// refresh of a provider with NoRefreshRotation keeps the refresh
	// placeholder, also after more refreshes than Generations.
	fx := newProxyFixture(t, false)
	google := fx.prov.Clone()
	google.NoRefreshRotation = true
	tok := fx.putRecord(t, secrets.ScopeGlobal, OriginHost, time.Hour)
	g0, err := fx.state.Mint(pxSandbox, "anthropic", tok, google)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	px, err := NewProxy(ProxyOptions{Refresher: fx.ref, State: fx.state, Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	px.providers["anthropic"] = google
	refresh := func(token string) map[string]any {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"grant_type": GrantRefreshToken, "refresh_token": token})
		req := mustRequest(t, "POST", fx.up.srv.URL+fx.tokenPath(), ContentTypeJSON, string(b))
		resp, err := px.RoundTrip(req, fx.sb, req.URL.Host, fx.up.next)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("status %d: %s", resp.StatusCode, out)
		}
		checkClean(t, "the answer", string(out))
		return decodeAnswer(t, string(out))
	}
	last := g0.Access
	for i := range Generations + 2 {
		mu.Lock()
		now = now.Add(guestMintInterval)
		mu.Unlock()
		m := refresh(g0.Refresh)
		if m["refresh_token"] != g0.Refresh {
			t.Fatalf("refresh %d changed the refresh placeholder", i+1)
		}
		if m["access_token"] == last {
			t.Fatalf("refresh %d did not give a new access placeholder", i+1)
		}
		last, _ = m["access_token"].(string)
	}
	if _, ok := fx.state.Lookup(pxSandbox, "anthropic", g0.Access); ok {
		t.Error("the first access placeholder is still known after more refreshes than Generations")
	}
	if kind, ok := fx.state.Lookup(pxSandbox, "anthropic", g0.Refresh); !ok || kind != TokenRefresh {
		t.Error("the first refresh placeholder is gone")
	}
}

func TestProxyRefreshBurst(t *testing.T) {
	// Many refresh requests at the same time make one new generation.
	fx := newProxyFixture(t, false)
	tok := fx.putRecord(t, secrets.ScopeGlobal, OriginHost, time.Hour)
	g0, err := fx.state.Mint(pxSandbox, "anthropic", tok, fx.prov)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]string{"grant_type": GrantRefreshToken, "refresh_token": g0.Refresh})
	var wg sync.WaitGroup
	answers := make([]string, 16)
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := mustRequest(t, "POST", fx.up.srv.URL+fx.tokenPath(), ContentTypeJSON, string(b))
			resp, err := fx.px.RoundTrip(req, fx.sb, req.URL.Host, fx.up.next)
			if err != nil {
				t.Error(err)
				return
			}
			defer resp.Body.Close()
			out, _ := io.ReadAll(resp.Body)
			var m map[string]any
			if resp.StatusCode != 200 || json.Unmarshal(out, &m) != nil {
				t.Errorf("status %d: %s", resp.StatusCode, out)
				return
			}
			answers[i], _ = m["access_token"].(string)
		}()
	}
	wg.Wait()
	for _, a := range answers {
		if a == "" || a == g0.Access || a != answers[0] {
			t.Fatalf("the answers have more than one new generation: %q", answers)
		}
	}
	if _, ok := fx.state.Lookup(pxSandbox, "anthropic", g0.Refresh); !ok {
		t.Error("the burst removed the earlier generation")
	}
}

func TestProxyMintMarksLimit(t *testing.T) {
	fx := newProxyFixture(t, false)
	tok := Token{Provider: fx.prov.Name, AccessToken: "a", ExpiresAt: time.Now()}
	fx.px.mintMu.Lock()
	for i := range maxMintMarks + 10 {
		fx.px.markMinted(fmt.Sprintf("box%d", i), "anthropic", tok, GuestTokens{Access: "x"})
	}
	n := len(fx.px.minted)
	fx.px.mintMu.Unlock()
	if n > maxMintMarks {
		t.Errorf("the proxy keeps %d marks, more than %d", n, maxMintMarks)
	}
}

func TestProxyRevokeCanonicalURL(t *testing.T) {
	// The real token goes only to the path of the revoke URL, with no
	// query, also when the guest writes the path in another form.
	fx := newProxyFixture(t, true)
	fx.up.refresh = "rt_PXOPENAIREFRESHPXOPENAIREFRESH"
	tok := fx.putRecord(t, pxSandbox, OriginSandbox, time.Hour)
	gt, err := fx.state.Mint(pxSandbox, "openai", tok, fx.prov)
	if err != nil {
		t.Fatal(err)
	}
	resp, out, err := fx.do(t, fx.sb, "POST", "/oauth/%72evoke/?x=1", ContentTypeForm, "token="+url.QueryEscape(gt.Refresh))
	if err != nil || resp.StatusCode != 200 || out != "{}" {
		t.Fatalf("%v %v %s", err, resp, out)
	}
	fx.up.mu.Lock()
	uris := append([]string(nil), fx.up.revokeURIs...)
	fx.up.mu.Unlock()
	if len(uris) != 1 || uris[0] != "/oauth/revoke" {
		t.Errorf("upstream revoke URIs %q", uris)
	}
}

func TestProxyCodeExchangeEncoding(t *testing.T) {
	// The proxy reads the answer of the provider itself, so the guest
	// cannot ask for an encoding that it cannot read.
	fx := newProxyFixture(t, false)
	ct, body := fx.codeExchange(fx.prov.ClientID)
	req := mustRequest(t, "POST", fx.up.srv.URL+fx.tokenPath(), ct, body)
	req.Header.Set("Accept-Encoding", "br")
	var got []string
	resp, err := fx.px.RoundTrip(req, fx.sb, req.URL.Host, func(r *http.Request) (*http.Response, error) {
		got = r.Header.Values("Accept-Encoding")
		return fx.up.next(r)
	})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", resp, err)
	}
	resp.Body.Close()
	if len(got) != 0 {
		t.Errorf("the code exchange went upstream with Accept-Encoding %q", got)
	}
}

func TestNilProxy(t *testing.T) {
	var px *Proxy
	req := mustRequest(t, "POST", "https://platform.claude.com/v1/oauth/token", ContentTypeJSON, "{}")
	sb := &Sandbox{Name: pxSandbox, Services: []string{"anthropic"}}
	if px.Match(sb, "platform.claude.com", req) {
		t.Error("a nil Proxy matched a request")
	}
	called := false
	_, err := px.RoundTrip(req, sb, "platform.claude.com", func(r *http.Request) (*http.Response, error) {
		called = r == req
		return tokenAnswer(r, http.StatusTeapot, nil), nil
	})
	if err != nil || !called {
		t.Errorf("a nil Proxy did not send the request to next: %v %v", called, err)
	}
}

func mustRequest(t *testing.T, method, rawURL, contentType, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	return req
}

// errReader fails each read.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestProxyBodyReadError(t *testing.T) {
	fx := newProxyFixture(t, false)
	misuse := errors.New("credential misuse in the body")
	for _, path := range []string{fx.tokenPath()} {
		req, _ := http.NewRequest("POST", fx.up.srv.URL+path, io.NopCloser(errReader{misuse}))
		req.Header.Set("Content-Type", ContentTypeJSON)
		_, err := fx.px.RoundTrip(req, fx.sb, req.URL.Host, fx.up.next)
		if !errors.Is(err, misuse) {
			t.Errorf("%s: error %v, want the read error", path, err)
		}
	}
	ofx := newProxyFixture(t, true)
	req, _ := http.NewRequest("POST", ofx.up.srv.URL+"/oauth/revoke", io.NopCloser(errReader{misuse}))
	req.Header.Set("Content-Type", ContentTypeForm)
	if _, err := ofx.px.RoundTrip(req, ofx.sb, req.URL.Host, ofx.up.next); !errors.Is(err, misuse) {
		t.Errorf("revoke: error %v, want the read error", err)
	}
}

func TestProxyBadSandboxName(t *testing.T) {
	fx := newProxyFixture(t, false)
	ct, body := fx.codeExchange(fx.prov.ClientID)
	for _, name := range []string{secrets.ScopeGlobal, secrets.ScopeSystem, "", "../x"} {
		sb := &Sandbox{Name: name, Services: []string{"anthropic"}}
		if _, _, err := fx.do(t, sb, "POST", fx.tokenPath(), ct, body); err == nil {
			t.Errorf("sandbox name %q: no error", name)
		}
	}
	if _, ok := fx.stored(t, secrets.ScopeGlobal); ok {
		t.Error("a login went to the global scope")
	}
}

func TestLoopbackPort(t *testing.T) {
	for in, want := range map[string]uint16{
		"http://localhost:45678/callback":         45678,
		"http://127.0.0.1:1455/auth/callback":     1455,
		"http://[::1]:2000/cb":                    2000,
		"http://localhost:80/callback":            0,
		"https://localhost:4000/callback":         0,
		"http://example.com:4000/callback":        0,
		"https://platform.claude.com/oauth/code/": 0,
		"%%": 0,
	} {
		if got := loopbackPort(in); got != want {
			t.Errorf("loopbackPort(%q) = %d, want %d", in, got, want)
		}
	}
}

// FuzzProxyRoundTrip sends token and revoke requests with any body through
// the proxy. The fake provider answers each code exchange with real
// tokens. The proxy must never panic, and no answer may hold a real token.
// "{{REFRESH}}" and "{{ACCESS}}" in the body become placeholders of the
// sandbox, so that the fuzzer also reaches the refresh and revoke paths.
func FuzzProxyRoundTrip(f *testing.F) {
	f.Add(true, ContentTypeJSON, []byte(`{"grant_type":"authorization_code","code":"c","client_id":"9d1c250a-e61b-44d9-88ed-5944d1962f5e","redirect_uri":"http://localhost:5000/callback"}`))
	f.Add(true, ContentTypeJSON, []byte(`{"grant_type":"refresh_token","refresh_token":"{{REFRESH}}"}`))
	f.Add(true, ContentTypeForm, []byte(`grant_type=refresh_token&refresh_token={{REFRESH}}&client_id=9d1c250a-e61b-44d9-88ed-5944d1962f5e`))
	f.Add(true, ContentTypeForm, []byte(`grant_type=urn:ietf:params:oauth:grant-type:token-exchange&subject_token={{ACCESS}}`))
	f.Add(false, ContentTypeForm, []byte(`token={{REFRESH}}&token_type_hint=refresh_token`))
	f.Add(false, ContentTypeJSON, []byte(`{"token":"{{ACCESS}}"}`))
	f.Add(true, "text/plain", []byte("x"))
	f.Add(false, ContentTypeJSON, []byte(`{"token":1,"token":2}`))

	store := secrets.NewMemory()
	prov, _ := LookupProvider(ProviderAnthropic)
	prov.TokenURLs = []string{"https://token.test/v1/oauth/token"}
	prov.RevokeURL = "https://token.test/oauth/revoke"
	prov.TokenHosts = []string{"token.test"}
	ref, err := NewRefresher(RefresherOptions{Store: store, Providers: ProviderList{prov},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("no network in the fuzz test")
		})}})
	if err != nil {
		f.Fatal(err)
	}
	state, _ := OpenState("")
	px, err := NewProxy(ProxyOptions{Refresher: ref, State: state})
	if err != nil {
		f.Fatal(err)
	}
	sb := &Sandbox{Name: pxSandbox, Services: []string{"anthropic"}}
	realAnswer := `{"access_token":"` + pxAccess + `","refresh_token":"` + pxRefresh + `","expires_in":3600,"echo":"` + pxAccess + `x","account":{"uuid":"a","token":"` + pxRefresh + `"}}`
	next := func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_, _ = io.Copy(io.Discard, r.Body)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(realAnswer))}, nil
	}
	f.Fuzz(func(t *testing.T, token bool, contentType string, body []byte) {
		tok := Token{Provider: prov.Name, AccessToken: pxAccess, RefreshToken: pxRefresh,
			ExpiresAt: time.Now().Add(time.Hour), Origin: OriginSandbox}
		b, _ := tok.Encode()
		if err := store.Set(pxSandbox, "anthropic", b); err != nil {
			t.Fatal(err)
		}
		gt, err := state.Mint(pxSandbox, "anthropic", tok, prov)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.ReplaceAll(body, []byte("{{REFRESH}}"), []byte(gt.Refresh))
		body = bytes.ReplaceAll(body, []byte("{{ACCESS}}"), []byte(gt.Access))
		path := "/oauth/revoke"
		if token {
			path = "/v1/oauth/token"
		}
		req, err := http.NewRequest("POST", "https://token.test"+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", contentType)
		resp, err := px.RoundTrip(req, sb, "token.test", next)
		var out []byte
		var be *BlockedError
		switch {
		case errors.As(err, &be):
			out = be.Body
			if !json.Valid(be.Body) {
				t.Fatalf("the body of a block is not JSON: %q", be.Body)
			}
		case err != nil:
			t.Fatalf("error %v", err)
		default:
			out, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
		}
		for _, s := range []string{pxAccess, pxRefresh} {
			if bytes.Contains(out, []byte(s)) {
				t.Fatalf("the answer has a real token: %q", out)
			}
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
