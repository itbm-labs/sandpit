package gateway

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Addresses of the fake OAuth hosts.
const (
	ipPlatform = "34.100.0.40"
	ipOpenAI   = "34.100.0.41"
	ipChatGPT  = "34.100.0.42"
)

// The secrets of the OAuth tests. No answer to the guest, audit record,
// event or log line may show one of them.
const (
	oaAccess   = "sk-ant-oat01-GWREALACCESSGWREALACCESSGW"
	oaRefresh  = "sk-ant-ort01-GWREALREFRESHGWREALREFRESH"
	oaCode     = "GWCODEGWCODEGWCODEGWCODE"
	oaVerifier = "GWVERIFIERGWVERIFIERGWVERIFIERGWVERIFIERGWV"
	oaState    = "GWSTATEGWSTATEGWSTATE"
	oaAPIKey   = "sk-ant-api03-GWMINTEDKEYGWMINTEDKEY"
	oaCodexRT  = "rt_GWCODEXREFRESHGWCODEXREFRESH"
	oaCodexKey = "sk-proj-GWEXCHANGEDKEYGWEXCHANGEDKEY"
)

const oauthPolicy = `default: deny-all
rules:
  - allow: network
    id: main
    hosts: ["api.anthropic.com", "platform.claude.com", "console.anthropic.com", "auth.openai.com", "chatgpt.com", "api.github.com"]
`

// fakeJWT returns a JWT with the claims and a fake signature that holds
// the mark, so that a test can find the real token.
func fakeJWT(claims map[string]any, mark string) string {
	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	b, _ := json.Marshal(claims)
	return h + "." + base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString([]byte(mark+strings.Repeat("s", 64)))
}

// oauthProvider is the fake upstream of the OAuth hosts: the token
// endpoints of anthropic and openai, the API hosts, the blocked endpoint
// and the revoke endpoint.
type oauthProvider struct {
	mu        sync.Mutex
	codes     []string
	revokes   []url.Values
	apiAuth   []string
	codexAT   string
	codexID   string
	valid     string
	exchanges atomic.Int32
	refreshes atomic.Int32
	minted    atomic.Int32
}

func (p *oauthProvider) serve(w http.ResponseWriter, r *http.Request) {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	switch {
	case host == "api.anthropic.com" && r.URL.Path == "/api/oauth/claude_cli/create_api_key":
		p.minted.Add(1)
		_, _ = io.WriteString(w, `{"raw_key":"`+oaAPIKey+`"}`)
	case host == "api.anthropic.com" || host == "chatgpt.com":
		p.mu.Lock()
		p.apiAuth = append(p.apiAuth, r.Header.Get("Authorization"))
		p.mu.Unlock()
		fmt.Fprintf(w, "auth=%s", r.Header.Get("Authorization"))
	case host == "platform.claude.com" && r.URL.Path == "/v1/oauth/token":
		req, err := oauth.ParseTokenRequest(r.Header.Get("Content-Type"), body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.GrantType {
		case oauth.GrantAuthorizationCode:
			p.mu.Lock()
			p.codes = append(p.codes, req.Code)
			p.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": oaAccess, "refresh_token": oaRefresh, "token_type": "Bearer",
				"expires_in": 28800, "scope": "user:inference user:profile",
				"account": map[string]any{"uuid": "acc-1", "email_address": "user@example.com"},
			})
		case oauth.GrantRefreshToken:
			n := p.refreshes.Add(1)
			p.mu.Lock()
			defer p.mu.Unlock()
			if req.RefreshToken != p.valid {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write(oauth.RenderTokenError("invalid_grant", "no"))
				return
			}
			p.valid = fmt.Sprintf("sk-ant-ort01-GWROTATED%04dXXXXXXXXXXXXX", n)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  fmt.Sprintf("sk-ant-oat01-GWNEWACCESS%04dXXXXXXXXXX", n),
				"refresh_token": p.valid, "expires_in": 3600,
			})
		}
	case host == "auth.openai.com" && r.URL.Path == "/oauth/token":
		req, err := oauth.ParseTokenRequest(r.Header.Get("Content-Type"), body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.GrantType == oauth.GrantTokenExchange {
			p.exchanges.Add(1)
			_, _ = io.WriteString(w, `{"access_token":"`+oaCodexKey+`"}`)
			return
		}
		p.mu.Lock()
		p.codes = append(p.codes, req.Code)
		at, id := p.codexAT, p.codexID
		p.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": at, "refresh_token": oaCodexRT, "id_token": id})
	case host == "auth.openai.com" && r.URL.Path == "/oauth/revoke":
		v, _ := url.ParseQuery(string(body))
		p.mu.Lock()
		p.revokes = append(p.revokes, v)
		p.mu.Unlock()
	default:
		fmt.Fprintf(w, "host=%s path=%s", host, r.URL.Path)
	}
}

// oauthHarness is a harness whose sandbox binds anthropic, openai and
// github with no secret, and whose gateway has the OAuth endpoints.
type oauthHarness struct {
	*harness
	logs   *safeBuffer
	state  *oauth.State
	ref    *oauth.Refresher
	inj    *credentials.Injector
	up     *oauthProvider
	logins chan oauth.GuestLogin
}

// oauthHooks give the injector the OAuth state, as the OAuth manager of
// the daemon does.
type oauthHooks struct {
	st  *oauth.State
	ref *oauth.Refresher
}

func (h oauthHooks) Placeholders(sb, svc string) []string { return h.st.Known(sb, svc) }
func (h oauthHooks) Current(sb, svc string) (oauth.GuestTokens, bool) {
	return h.st.Current(sb, svc)
}
func (h oauthHooks) Lookup(sb, svc, ph string) (oauth.TokenKind, bool) {
	return h.st.Lookup(sb, svc, ph)
}
func (h oauthHooks) Fresh(ctx context.Context, scope, svc string, margin time.Duration) (oauth.Token, error) {
	return h.ref.Fresh(ctx, scope, svc, margin)
}

func newOAuthHarness(t *testing.T, endpoints bool) *oauthHarness {
	t.Helper()
	oh := &oauthHarness{logs: &safeBuffer{}, up: &oauthProvider{valid: oaRefresh}, logins: make(chan oauth.GuestLogin, 8)}
	oh.harness = newHarness(t, oauthPolicy, func(h *harness, o *Options) {
		if err := h.store.Delete(secrets.ScopeGlobal, "anthropic"); err != nil {
			t.Fatal(err)
		}
		creds, err := credentials.NewSandbox(sandboxName, []string{"anthropic", "openai", "github"})
		if err != nil {
			t.Fatal(err)
		}
		h.sb.Creds = creds
		logger := newTestLogger(oh.logs)
		oh.state, err = oauth.OpenState("")
		if err != nil {
			t.Fatal(err)
		}
		oh.ref, err = oauth.NewRefresher(oauth.RefresherOptions{
			Store: h.store, HTTPClient: hostClient(h), Bus: h.bus, Logger: logger, Interval: time.Nanosecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		oh.inj = credentials.NewInjectorOptions(credentials.InjectorOptions{Store: h.store, OAuth: oauthHooks{oh.state, oh.ref}})
		o.Injector = oh.inj
		o.Logger = logger
		if endpoints {
			px, err := oauth.NewProxy(oauth.ProxyOptions{
				Refresher: oh.ref, State: oh.state, Bus: h.bus, Logger: logger,
				OnGuestLogin: func(gl oauth.GuestLogin) { oh.logins <- gl },
			})
			if err != nil {
				t.Fatal(err)
			}
			o.OAuth = px
		}
	})
	handler := http.HandlerFunc(oh.up.serve)
	oh.upstreamTLS(ipAnthropic, handler, "api.anthropic.com")
	oh.upstreamTLS(ipPlatform, handler, "platform.claude.com", "console.anthropic.com")
	oh.upstreamTLS(ipOpenAI, handler, "auth.openai.com")
	oh.upstreamTLS(ipChatGPT, handler, "chatgpt.com")
	return oh
}

// hostClient returns an HTTP client of the host that reaches the fake
// upstream servers of the harness, for the refresh on the host.
func hostClient(h *harness) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			h.res.mu.Lock()
			ips := h.res.m[host]
			h.res.mu.Unlock()
			if len(ips) == 0 {
				return nil, fmt.Errorf("test: no address for %s", host)
			}
			h.mu.Lock()
			target := h.routes[net.JoinHostPort(ips[0].String(), port)]
			h.mu.Unlock()
			var d net.Dialer
			return d.DialContext(ctx, network, target)
		},
		TLSClientConfig: &tls.Config{RootCAs: h.upRoots},
	}}
}

// codeExchange returns a code exchange of Claude Code.
func codeExchange() string {
	p, _ := oauth.LookupProvider(oauth.ProviderAnthropic)
	b, _ := json.Marshal(map[string]string{
		"grant_type": oauth.GrantAuthorizationCode, "code": oaCode, "redirect_uri": "http://localhost:45678/callback",
		"client_id": p.ClientID, "code_verifier": oaVerifier, "state": oaState,
	})
	return string(b)
}

// checkNoOAuthSecret fails when s has a secret of the OAuth tests.
func checkNoOAuthSecret(t *testing.T, what, s string, extra ...string) {
	t.Helper()
	for _, v := range append([]string{oaAccess, oaRefresh, oaCode, oaVerifier, oaState, oaAPIKey, oaCodexRT, oaCodexKey,
		"GWNEWACCESS", "GWROTATED"}, extra...) {
		if v != "" && strings.Contains(s, v) {
			t.Errorf("%s shows the secret %q", what, v)
		}
	}
}

// checkNoSecretAnywhere checks the audit file, the events and the log.
func (oh *oauthHarness) checkNoSecretAnywhere(t *testing.T, evs []string, extra ...string) {
	t.Helper()
	file, err := os.ReadFile(filepath.Join(oh.dir, "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	checkNoOAuthSecret(t, "the audit file", string(file), extra...)
	for _, e := range evs {
		checkNoOAuthSecret(t, "an event", e, extra...)
	}
	checkNoOAuthSecret(t, "the log", oh.logs.String(), extra...)
}

// collect subscribes to the bus and returns a function that gives the
// events so far as JSON.
func collect(t *testing.T, bus *events.Bus) func() []string {
	const end = "test.end"
	sub := bus.SubscribeBuffered(events.Filter{}, 4096)
	t.Cleanup(sub.Close)
	var out []string
	return func() []string {
		// The bus keeps the order, so the subscription has all the events
		// before this one.
		last := bus.Publish(events.Event{Type: end}).Seq
		for e := range sub.C {
			if e.Seq == last {
				break
			}
			if e.Type != end {
				b, _ := json.Marshal(e)
				out = append(out, string(b))
			}
		}
		if n := sub.Dropped(); n != 0 {
			t.Errorf("the test lost %d events", n)
		}
		return append([]string(nil), out...)
	}
}

func TestOAuthBoundWithNoSecret(t *testing.T) {
	oh := newOAuthHarness(t, true)
	if _, err := oh.store.Get(secrets.ScopeGlobal, "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
		t.Fatalf("the test needs no anthropic secret: %v", err)
	}
	for host, want := range map[string]bool{
		"platform.claude.com:443":   true,
		"console.anthropic.com:443": true,
		"api.anthropic.com:443":     true,
		"auth.openai.com:443":       true,
		"chatgpt.com:443":           true,
		"example.com:443":           false,
	} {
		if got := oh.inj.Bound(oh.sb.Creds, host); got != want {
			t.Errorf("Bound(%s) = %v, want %v", host, got, want)
		}
	}
	other, err := credentials.NewSandbox("other-box", []string{"github"})
	if err != nil {
		t.Fatal(err)
	}
	if oh.inj.Bound(other, "platform.claude.com:443") {
		t.Error("a sandbox with no anthropic binding has platform.claude.com bound")
	}

	// The gateway decrypts TLS to the token host before the first login,
	// and other paths of the host go upstream.
	c := oh.client(false)
	resp, body := get(t, c, "GET", "https://platform.claude.com/oauth/code/callback", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/oauth/code/callback") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if !signedBy(resp, oh.gwRoots) {
		t.Fatal("the gateway did not decrypt TLS to the token host of a binding with no secret")
	}
	// The token endpoint is the gateway's.
	resp, body = get(t, c, "GET", "https://platform.claude.com/v1/oauth/token", nil, nil)
	if resp.StatusCode != http.StatusMethodNotAllowed || !strings.Contains(body, "invalid_request") {
		t.Fatalf("GET of the token endpoint: %d %s", resp.StatusCode, body)
	}
}

func TestOAuthGuestLoginThroughGateway(t *testing.T) {
	oh := newOAuthHarness(t, true)
	evs := collect(t, oh.bus)
	for _, h2 := range []bool{true, false} {
		c := oh.client(h2)
		resp, body := get(t, c, "POST", "https://platform.claude.com/v1/oauth/token", strings.NewReader(codeExchange()),
			map[string]string{"Content-Type": "application/json"})
		if resp.StatusCode != 200 || !signedBy(resp, oh.gwRoots) {
			t.Fatalf("h2=%v: %d %s", h2, resp.StatusCode, body)
		}
		checkNoOAuthSecret(t, "the answer", body)
		var tr struct {
			Access    string `json:"access_token"`
			Refresh   string `json:"refresh_token"`
			ExpiresIn int64  `json:"expires_in"`
		}
		if err := json.Unmarshal([]byte(body), &tr); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(tr.Access, "sk-ant-oat01-sandpit") || !strings.HasPrefix(tr.Refresh, "sk-ant-ort01-sandpit") || tr.ExpiresIn != 28800 {
			t.Fatalf("answer %+v", tr)
		}
		select {
		case gl := <-oh.logins:
			if gl.Sandbox != sandboxName || gl.Service != "anthropic" || gl.RedirectPort != 45678 || gl.Tokens.Access != tr.Access {
				t.Errorf("guest login %+v", gl)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("OnGuestLogin was not called")
		}

		// The record is in the scope of the sandbox.
		v, err := oh.store.Get(sandboxName, "anthropic")
		if err != nil {
			t.Fatal(err)
		}
		tok, err := oauth.ParseToken(v)
		if err != nil || tok.AccessToken != oaAccess || tok.Origin != oauth.OriginSandbox {
			t.Fatalf("record %v %+v", err, tok)
		}
		if _, err := oh.store.Get(secrets.ScopeGlobal, "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
			t.Error("the login went to the global scope")
		}

		// The API host gets the real token for the placeholder, and the
		// guest sees only the placeholder.
		resp, body = get(t, c, "POST", "https://api.anthropic.com/v1/messages", strings.NewReader("{}"),
			map[string]string{"Authorization": "Bearer " + tr.Access})
		if resp.StatusCode != 200 || body != "auth=Bearer "+tr.Access {
			t.Fatalf("API call: %d %q", resp.StatusCode, body)
		}
		oh.up.mu.Lock()
		last := oh.up.apiAuth[len(oh.up.apiAuth)-1]
		oh.up.mu.Unlock()
		if last != "Bearer "+oaAccess {
			t.Fatalf("the API host got %q", last)
		}

		// The host answers the refresh.
		rb, _ := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": tr.Refresh})
		resp, body = get(t, c, "POST", "https://platform.claude.com/v1/oauth/token", strings.NewReader(string(rb)),
			map[string]string{"Content-Type": "application/json"})
		if resp.StatusCode != 200 || !strings.Contains(body, "sk-ant-oat01-sandpit") || strings.Contains(body, tr.Access) {
			t.Fatalf("refresh: %d %s", resp.StatusCode, body)
		}
		checkNoOAuthSecret(t, "the refresh answer", body)
	}
	if n := oh.up.refreshes.Load(); n != 0 {
		t.Errorf("the provider got %d refreshes for a fresh token", n)
	}
	oh.up.mu.Lock()
	codes := len(oh.up.codes)
	oh.up.mu.Unlock()
	if codes != 2 {
		t.Errorf("the provider got %d code exchanges, want 2", codes)
	}

	r := oh.waitRecord("token endpoint", func(r audit.Record) bool {
		return r.Host == "platform.claude.com" && r.Path == "/v1/oauth/token" && r.Method == "POST"
	})
	if r.Decision != "allow" || r.RuleID != "main" || r.Status != 200 || r.PathType != audit.PathIntercepted ||
		!strings.Contains(r.Reason, "handled the OAuth endpoint") {
		t.Errorf("record %+v", r)
	}
	var sawLogin bool
	all := evs()
	for _, e := range all {
		if strings.Contains(e, `"type":"oauth.login"`) && strings.Contains(e, `"state":"succeeded"`) &&
			strings.Contains(e, `"origin":"sandbox"`) && strings.Contains(e, `"scope":"`+sandboxName+`"`) {
			sawLogin = true
		}
	}
	if !sawLogin {
		t.Error("no oauth.login event")
	}
	oh.checkNoSecretAnywhere(t, all)
}

func TestOAuthRefreshOnHostThroughGateway(t *testing.T) {
	oh := newOAuthHarness(t, true)
	// A login on the host that expires in one minute.
	p, _ := oauth.LookupProvider(oauth.ProviderAnthropic)
	tok := oauth.Token{Provider: p.Name, ClientID: p.ClientID, AccessToken: oaAccess, RefreshToken: oaRefresh,
		ExpiresAt: time.Now().Add(time.Minute), Origin: oauth.OriginHost}
	b, err := tok.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := oh.store.Set(secrets.ScopeGlobal, "anthropic", b); err != nil {
		t.Fatal(err)
	}
	gt, err := oh.state.Mint(sandboxName, "anthropic", tok, p)
	if err != nil {
		t.Fatal(err)
	}
	c := oh.proxyClient()
	rb, _ := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": gt.Refresh, "client_id": p.ClientID})
	resp, body := get(t, c, "POST", "https://platform.claude.com/v1/oauth/token", strings.NewReader(string(rb)),
		map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	checkNoOAuthSecret(t, "the answer", body)
	if n := oh.up.refreshes.Load(); n != 1 {
		t.Fatalf("%d upstream refreshes, want 1", n)
	}
	var tr struct {
		Access string `json:"access_token"`
	}
	if err := json.Unmarshal([]byte(body), &tr); err != nil || tr.Access == gt.Access {
		t.Fatalf("answer %s", body)
	}
	// The API host gets the new real token for the new placeholder.
	resp, body = get(t, c, "GET", "https://api.anthropic.com/v1/models", nil, map[string]string{"Authorization": "Bearer " + tr.Access})
	if resp.StatusCode != 200 || body != "auth=Bearer "+tr.Access {
		t.Fatalf("API call: %d %q", resp.StatusCode, body)
	}
	oh.up.mu.Lock()
	last := oh.up.apiAuth[len(oh.up.apiAuth)-1]
	oh.up.mu.Unlock()
	if !strings.HasPrefix(last, "Bearer sk-ant-oat01-GWNEWACCESS") {
		t.Fatalf("the API host got %q", last)
	}

	// An unknown refresh token gets invalid_grant, and the provider sees
	// nothing.
	rb, _ = json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": oaRefresh})
	resp, body = get(t, c, "POST", "https://platform.claude.com/v1/oauth/token", strings.NewReader(string(rb)),
		map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != 400 || !strings.Contains(body, "invalid_grant") {
		t.Fatalf("real refresh token: %d %s", resp.StatusCode, body)
	}
	if n := oh.up.refreshes.Load(); n != 1 {
		t.Fatalf("%d upstream refreshes, want 1", n)
	}
	oh.checkNoSecretAnywhere(t, nil)
}

func TestOAuthBlockedThroughGateway(t *testing.T) {
	oh := newOAuthHarness(t, true)
	evs := collect(t, oh.bus)
	c := oh.client(true)

	// Claude Code makes an API key with the OAuth token after a Console
	// login. The gateway refuses it, and the API host sees nothing.
	resp, body := get(t, c, "POST", "https://api.anthropic.com/api/oauth/claude_cli/create_api_key", strings.NewReader("{}"),
		map[string]string{"Content-Type": "application/json", "Authorization": "Bearer sk-ant-oat01-sandpitXXXX"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"error":"access_denied"`) ||
		resp.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("create_api_key: %d %v %s", resp.StatusCode, resp.Header, body)
	}
	if n := oh.up.minted.Load(); n != 0 {
		t.Fatalf("the API host got %d requests to make a key", n)
	}
	r := oh.waitRecord("blocked endpoint", func(r audit.Record) bool {
		return r.Host == "api.anthropic.com" && r.Path == "/api/oauth/claude_cli/create_api_key"
	})
	if r.Decision != "deny" || r.RuleID != policy.RuleOAuthBlocked || r.Status != http.StatusForbidden || r.Reason == "" {
		t.Errorf("record %+v", r)
	}

	// Codex: a login, then the token exchange for an API key, which the
	// gateway refuses.
	exp := time.Now().Add(time.Hour).Unix()
	oh.up.mu.Lock()
	oh.up.codexAT = fakeJWT(map[string]any{"exp": exp}, "GWCODEXSIGAT")
	oh.up.codexID = fakeJWT(map[string]any{"exp": exp, "email": "coder@example.com"}, "GWCODEXSIGID")
	oh.up.mu.Unlock()
	p, _ := oauth.LookupProvider(oauth.ProviderOpenAI)
	v := url.Values{}
	v.Set("grant_type", oauth.GrantAuthorizationCode)
	v.Set("code", oaCode)
	v.Set("redirect_uri", "http://127.0.0.1:1455/auth/callback")
	v.Set("client_id", p.ClientID)
	v.Set("code_verifier", oaVerifier)
	form := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	resp, body = get(t, c, "POST", "https://auth.openai.com/oauth/token", strings.NewReader(v.Encode()), form)
	if resp.StatusCode != 200 {
		t.Fatalf("codex login: %d %s", resp.StatusCode, body)
	}
	checkNoOAuthSecret(t, "the answer", body, oh.up.codexAT, oh.up.codexID)
	var tr struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		ID      string `json:"id_token"`
	}
	if err := json.Unmarshal([]byte(body), &tr); err != nil || !oauth.IsPlaceholderJWT(tr.ID) || !oauth.IsPlaceholderJWT(tr.Access) {
		t.Fatalf("answer %s", body)
	}
	<-oh.logins

	// The ChatGPT API host gets the real access token.
	resp, body = get(t, c, "GET", "https://chatgpt.com/backend-api/codex/models", nil, map[string]string{"Authorization": "Bearer " + tr.Access})
	if resp.StatusCode != 200 || body != "auth=Bearer "+tr.Access {
		t.Fatalf("API call: %d %q", resp.StatusCode, body)
	}

	x := url.Values{}
	x.Set("grant_type", oauth.GrantTokenExchange)
	x.Set("client_id", p.ClientID)
	x.Set("requested_token", "openai-api-key")
	x.Set("subject_token", tr.ID)
	x.Set("subject_token_type", "urn:ietf:params:oauth:token-type:id_token")
	resp, body = get(t, c, "POST", "https://auth.openai.com/oauth/token", strings.NewReader(x.Encode()), form)
	if resp.StatusCode != 400 || !strings.Contains(body, "unsupported_grant_type") {
		t.Fatalf("token exchange: %d %s", resp.StatusCode, body)
	}
	if n := oh.up.exchanges.Load(); n != 0 {
		t.Fatalf("the provider got %d token exchanges", n)
	}
	oh.waitRecord("token exchange", func(r audit.Record) bool {
		return r.Host == "auth.openai.com" && r.RuleID == policy.RuleOAuthBlocked && r.Decision == "deny" && r.Status == 400
	})

	// Codex logs out: the gateway answers, revokes the login of the guest
	// at the provider, and removes it.
	resp, body = get(t, c, "POST", "https://auth.openai.com/oauth/revoke",
		strings.NewReader("token="+url.QueryEscape(tr.Refresh)+"&token_type_hint=refresh_token"), form)
	if resp.StatusCode != 200 || body != "{}" {
		t.Fatalf("revoke: %d %s", resp.StatusCode, body)
	}
	oh.up.mu.Lock()
	revokes := append([]url.Values(nil), oh.up.revokes...)
	oh.up.mu.Unlock()
	if len(revokes) != 1 || revokes[0].Get("token") != oaCodexRT || revokes[0].Get("client_id") != p.ClientID {
		t.Fatalf("upstream revokes %v", revokes)
	}
	if _, err := oh.store.Get(sandboxName, "openai"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the login of the guest stays: %v", err)
	}
	if len(oh.state.Known(sandboxName, "openai")) != 0 {
		t.Error("the placeholders stay")
	}
	oh.checkNoSecretAnywhere(t, evs(), oh.up.codexAT, oh.up.codexID)
}

func TestOAuthMisuseBeforeEndpoint(t *testing.T) {
	// The credential check runs before the OAuth endpoints: a real value
	// of another binding in a token request is a misuse, and the request
	// does not reach the proxy or the provider.
	oh := newOAuthHarness(t, true)
	c := oh.client(false)
	body := `{"grant_type":"refresh_token","refresh_token":"` + realGitHub + `"}`
	resp, out := get(t, c, "POST", "https://platform.claude.com/v1/oauth/token", strings.NewReader(body),
		map[string]string{"Content-Type": "application/json"})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(out, ruleCredentialMisuse) {
		t.Fatalf("%d %s", resp.StatusCode, out)
	}
	oh.waitRecord("misuse", func(r audit.Record) bool {
		return r.Kind == audit.KindCredentialMisuse && r.Host == "platform.claude.com"
	})
}

// TestCredentialHostOfProvider: Codex with an API key asks chatgpt.com for
// its models, when the refresh of its model list is on. The gateway blocks
// the request with a usual deny record and with no alert.
func TestCredentialHostOfProvider(t *testing.T) {
	oh := newOAuthHarness(t, true)
	if err := oh.store.Set(secrets.ScopeGlobal, "openai", []byte("sk-real-openai-0123456789")); err != nil {
		t.Fatal(err)
	}
	alerts, stop := oh.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer stop()
	c := oh.client(false)
	resp, out := get(t, c, "GET", "https://chatgpt.com/backend-api/codex/models", nil,
		map[string]string{"Authorization": "Bearer " + placeholder(oh.sb, "openai")})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(out, policy.RuleCredentialHost) || strings.Contains(out, "misuse") {
		t.Fatalf("%d %s", resp.StatusCode, out)
	}
	// The page tells what Sandpit does. It does not tell that the host
	// refuses the credential, because Sandpit did not ask the host.
	if !strings.Contains(out, "Sandpit does not send the credential of the sandbox to this host.") || strings.Contains(out, "sandpit policy allow") {
		t.Errorf("page:\n%s", out)
	}
	r := oh.waitRecord("deny", func(r audit.Record) bool { return r.Host == "chatgpt.com" && r.Method == "GET" })
	if r.Kind != audit.KindNetwork || r.RuleID != policy.RuleCredentialHost || r.Decision != "deny" || r.Status != http.StatusForbidden ||
		!strings.Contains(r.Reason, "openai") {
		t.Errorf("record %+v", r)
	}

	// The first alert is the one of a real misuse.
	resp, _ = get(t, c, "GET", "https://chatgpt.com/backend-api/codex/models", nil,
		map[string]string{"X-Other": placeholder(oh.sb, "anthropic")})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("misuse: %d", resp.StatusCode)
	}
	select {
	case e := <-alerts:
		if a := e.Data.(events.Alert); a.Details["service"] != "anthropic" {
			t.Errorf("alert %+v", a)
		}
	case <-time.After(5 * time.Second):
		t.Error("no alert for the misuse")
	}
}

func TestOAuthEndpointsOff(t *testing.T) {
	// With no OAuth endpoints, the gateway sends the requests upstream as
	// before.
	oh := newOAuthHarness(t, false)
	c := oh.client(false)
	resp, body := get(t, c, "POST", "https://api.anthropic.com/api/oauth/claude_cli/create_api_key", strings.NewReader("{}"), nil)
	if resp.StatusCode != 200 || oh.up.minted.Load() != 1 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	r := oh.waitRecord("create_api_key", func(r audit.Record) bool {
		return r.Host == "api.anthropic.com" && r.Path == "/api/oauth/claude_cli/create_api_key"
	})
	if r.RuleID != "main" || strings.Contains(r.Reason, "OAuth") {
		t.Errorf("record %+v", r)
	}
}

func TestOAuthPlainHTTPGoesUpstream(t *testing.T) {
	// The gateway gives the OAuth endpoints only TLS requests. A plain
	// request never gets a real value, so it goes upstream as it is.
	oh := newOAuthHarness(t, true)
	oh.upstreamHTTP(ipPlatform, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "plain %s %s", r.Method, r.URL.Path)
	}), "platform.claude.com")
	resp, body := get(t, oh.proxyClient(), "GET", "http://platform.claude.com/v1/oauth/token", nil, nil)
	if resp.StatusCode != 200 || body != "plain GET /v1/oauth/token" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if !oh.dialed(ipPlatform + ":80") {
		t.Error("the plain request did not go upstream")
	}
}

func TestOAuthSandboxServices(t *testing.T) {
	// The OAuth endpoints get the bound services with an OAuth provider,
	// and only when the gateway has the endpoints and an injector.
	creds, err := credentials.NewSandbox(sandboxName, []string{"github", "anthropic", "openai"})
	if err != nil {
		t.Fatal(err)
	}
	creds.Bindings = append(creds.Bindings, credentials.Binding{Service: "anthropic", Custom: true, Placeholder: "x"})
	st, err := oauth.OpenState("")
	if err != nil {
		t.Fatal(err)
	}
	ref, err := oauth.NewRefresher(oauth.RefresherOptions{Store: secrets.NewMemory()})
	if err != nil {
		t.Fatal(err)
	}
	px, err := oauth.NewProxy(oauth.ProxyOptions{Refresher: ref, State: st})
	if err != nil {
		t.Fatal(err)
	}
	inj := credentials.NewInjectorOptions(credentials.InjectorOptions{Store: secrets.NewMemory()})
	f := func(o Options, c *credentials.Sandbox) *flow {
		return &flow{g: &gw{opts: o}, sb: &Sandbox{Name: sandboxName, Creds: c}, creds: c}
	}

	got := f(Options{OAuth: px, Injector: inj}, creds).oauthSandbox()
	if got == nil || got.Name != sandboxName || strings.Join(got.Services, ",") != "anthropic,openai" {
		t.Errorf("oauthSandbox = %+v", got)
	}
	// The agent of the sandbox makes its own login with the provider of a
	// binding that takes only an API key, so the endpoints do not get it.
	creds.SetKeyOnly([]string{"openai"})
	if got := f(Options{OAuth: px, Injector: inj}, creds).oauthSandbox(); got == nil || strings.Join(got.Services, ",") != "anthropic" {
		t.Errorf("with an openai binding for a key only: oauthSandbox = %+v", got)
	}
	github, err := credentials.NewSandbox(sandboxName, []string{"github"})
	if err != nil {
		t.Fatal(err)
	}
	for name, fl := range map[string]*flow{
		"no endpoints":     f(Options{Injector: inj}, creds),
		"no injector":      f(Options{OAuth: px}, creds),
		"no bindings":      f(Options{OAuth: px, Injector: inj}, nil),
		"no OAuth service": f(Options{OAuth: px, Injector: inj}, github),
	} {
		if got := fl.oauthSandbox(); got != nil {
			t.Errorf("%s: oauthSandbox = %+v, want nil", name, got)
		}
	}
}
