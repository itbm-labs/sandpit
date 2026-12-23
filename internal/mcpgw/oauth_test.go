package mcpgw

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// The fake authorisation server of the OAuth tests. One TLS server on
// 127.0.0.1 is the MCP server and the authorisation server. Each token,
// code, PKCE verifier, state value and client secret that it sees goes to
// a list, and no log line or error may have one of them.

// testASGrant is what a code or a refresh token was issued for.
type testASGrant struct {
	clientID, redirect, challenge, resource string
}

type testAS struct {
	t    *testing.T
	srv  *httptest.Server
	base string

	mu sync.Mutex
	// The settings of the server. Change them before a login.
	issuerPath    string // the path of the issuer, for example "/tenant"
	noChallenge   bool   // a 401 answer with no resource_metadata
	prmRoot       bool   // the metadata only at the root well-known URL
	prmResource   string // another resource in the metadata
	noPRM         bool
	noASM         bool
	issParam      bool
	cimd          bool
	noDCR         bool
	regAuth       string // token_endpoint_auth_method of a registration
	regSecret     bool   // a registration gets a client secret
	offline       bool
	noPKCE        bool
	wrongIssuer   bool
	noRefresh     bool // no refresh token
	expiresIn     int
	refreshError  string
	refreshStatus int
	// The state of the server.
	clients       map[string]string // client ID → client secret
	codes         map[string]testASGrant
	refreshTokens map[string]testASGrant
	accessTokens  map[string]bool
	secretValues  []string
	registrations int
	tokenForms    []url.Values
	revoked       []string
	asmHits       int
}

// newTestAS starts a fake server with discovery through the 401
// challenge, dynamic registration, the iss parameter and offline_access.
func newTestAS(t *testing.T) *testAS {
	t.Helper()
	a := &testAS{t: t, issParam: true, offline: true, expiresIn: 3600,
		clients: map[string]string{}, codes: map[string]testASGrant{}, refreshTokens: map[string]testASGrant{},
		accessTokens: map[string]bool{}}
	a.srv = httptest.NewTLSServer(http.HandlerFunc(a.serve))
	t.Cleanup(a.srv.Close)
	a.base = a.srv.URL
	return a
}

// set changes the settings under the lock.
func (a *testAS) set(fn func(a *testAS)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	fn(a)
}

func (a *testAS) issuer() string { return a.base + a.issuerPath }

// roots returns the CA of the server.
func (a *testAS) roots() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(a.srv.Certificate())
	return pool
}

// server returns an approved definition of the MCP server.
func (a *testAS) server(name string, auth mcpdef.Auth) mcpdef.Server {
	d := def(name)
	d.URL = a.base + "/mcp"
	auth.OAuth = true
	d.Auth = auth
	return d
}

// secrets returns the secret values that the server saw.
func (a *testAS) secrets() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.secretValues)
}

// newValue returns a new random value with a prefix, and adds it to the
// secret values.
func (a *testAS) newValue(prefix string) string {
	v := prefix + rand.Text()
	a.secretValues = append(a.secretValues, v)
	return v
}

func (a *testAS) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *testAS) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch p := r.URL.Path; {
	case p == "/mcp":
		a.serveMCP(w, r)
	case p == "/.well-known/oauth-protected-resource/mcp" && !a.prmRoot, p == "/.well-known/oauth-protected-resource" && a.prmRoot:
		if a.noPRM {
			http.NotFound(w, r)
			return
		}
		res := a.base + "/mcp"
		if a.prmResource != "" {
			res = a.prmResource
		}
		a.writeJSON(w, http.StatusOK, map[string]any{"resource": res, "authorization_servers": []string{a.issuer()},
			"scopes_supported": []string{"notes.read", "notes.write"}})
	case p == "/.well-known/oauth-authorization-server"+a.issuerPath:
		a.asmHits++
		if a.noASM {
			http.NotFound(w, r)
			return
		}
		a.serveMetadata(w)
	case p == a.issuerPath+"/token":
		a.serveToken(w, r)
	case p == a.issuerPath+"/register":
		a.serveRegister(w, r)
	case p == a.issuerPath+"/revoke":
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		a.revoked = append(a.revoked, r.PostForm.Get("token"))
	default:
		http.NotFound(w, r)
	}
}

// serveMCP answers 200 to a request with a valid access token, else 401
// with a challenge.
func (a *testAS) serveMCP(w http.ResponseWriter, r *http.Request) {
	if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok && a.accessTokens[tok] {
		a.writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{}})
		return
	}
	if a.noChallenge {
		w.Header().Set("WWW-Authenticate", `Bearer realm="notes"`)
	} else {
		w.Header().Set("WWW-Authenticate",
			`Bearer resource_metadata="`+a.base+`/.well-known/oauth-protected-resource/mcp", scope="notes.read"`)
	}
	w.WriteHeader(http.StatusUnauthorized)
}

func (a *testAS) serveMetadata(w http.ResponseWriter) {
	iss := a.issuer()
	scopes := []string{"notes.read", "notes.write"}
	if a.offline {
		scopes = append(scopes, "offline_access")
	}
	pkce := []string{"S256"}
	if a.noPKCE {
		pkce = []string{"plain"}
	}
	m := map[string]any{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + "/authorize",
		"token_endpoint":                                 iss + "/token",
		"revocation_endpoint":                            iss + "/revoke",
		"response_types_supported":                       []string{"code"},
		"code_challenge_methods_supported":               pkce,
		"scopes_supported":                               scopes,
		"client_id_metadata_document_supported":          a.cimd,
		"authorization_response_iss_parameter_supported": a.issParam,
	}
	if a.wrongIssuer {
		m["issuer"] = "https://other.example.test"
	}
	if !a.noDCR {
		m["registration_endpoint"] = iss + "/register"
	}
	a.writeJSON(w, http.StatusOK, m)
}

func (a *testAS) serveRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RedirectURIs []string `json:"redirect_uris"`
		GrantTypes   []string `json:"grant_types"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil || len(req.RedirectURIs) != 1 ||
		!strings.HasPrefix(req.RedirectURIs[0], "http://127.0.0.1:") || req.AuthMethod != "none" ||
		!slices.Contains(req.GrantTypes, "refresh_token") {
		a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	a.registrations++
	id := "dyn-" + strconv.Itoa(a.registrations)
	out := map[string]any{"client_id": id, "redirect_uris": req.RedirectURIs}
	secret := ""
	if a.regSecret {
		secret = a.newValue("client-secret-")
		out["client_secret"] = secret
	}
	if a.regAuth != "" {
		out["token_endpoint_auth_method"] = a.regAuth
	}
	a.clients[id] = secret
	a.writeJSON(w, http.StatusCreated, out)
}

// clientOf checks the client authentication of a token request, and
// returns the client ID.
func (a *testAS) clientOf(r *http.Request) (string, bool) {
	id, secret := r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	if u, p, ok := r.BasicAuth(); ok {
		var err1, err2 error
		id, err1 = url.QueryUnescape(u)
		secret, err2 = url.QueryUnescape(p)
		if err1 != nil || err2 != nil {
			return "", false
		}
	}
	if want, ok := a.clients[id]; ok && want != "" && want != secret {
		return "", false
	}
	return id, id != ""
}

func (a *testAS) serveToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	a.tokenForms = append(a.tokenForms, r.PostForm)
	client, ok := a.clientOf(r)
	if !ok {
		a.writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client"})
		return
	}
	var g testASGrant
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		code := r.PostForm.Get("code")
		g, ok = a.codes[code]
		delete(a.codes, code)
		verifier := r.PostForm.Get("code_verifier")
		a.secretValues = append(a.secretValues, verifier)
		sum := sha256.Sum256([]byte(verifier))
		if !ok || g.clientID != client || g.redirect != r.PostForm.Get("redirect_uri") ||
			g.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) || g.resource != r.PostForm.Get("resource") {
			a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
	case "refresh_token":
		if a.refreshStatus != 0 {
			a.writeJSON(w, a.refreshStatus, map[string]string{"error_description": "the server is down"})
			return
		}
		if a.refreshError != "" {
			a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": a.refreshError, "error_description": "no"})
			return
		}
		rt := r.PostForm.Get("refresh_token")
		g, ok = a.refreshTokens[rt]
		if !ok || g.clientID != client {
			a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		if g.resource != r.PostForm.Get("resource") {
			a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_target"})
			return
		}
		delete(a.refreshTokens, rt)
	default:
		a.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
		return
	}
	at := a.newValue("access-token-")
	a.accessTokens[at] = true
	out := map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": a.expiresIn}
	if !a.noRefresh {
		rt := a.newValue("refresh-token-")
		a.refreshTokens[rt] = g
		out["refresh_token"] = rt
	}
	a.writeJSON(w, http.StatusOK, out)
}

// authorize checks an authorize URL as the authorisation server would,
// and returns the redirect URI and the query of the answer: a new code,
// the state value and the issuer.
func (a *testAS) authorize(authURL string) (string, url.Values) {
	a.t.Helper()
	u, err := url.Parse(authURL)
	if err != nil || u.Scheme != "https" || u.Path != a.issuerPath+"/authorize" {
		a.t.Fatalf("authorize URL %q", authURL)
	}
	q := u.Query()
	a.mu.Lock()
	defer a.mu.Unlock()
	client := q.Get("client_id")
	_, dynamic := a.clients[client]
	switch {
	case q.Get("response_type") != "code", q.Get("code_challenge_method") != "S256", q.Get("code_challenge") == "",
		q.Get("state") == "", !strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:"):
		a.t.Fatalf("authorize query %v", q)
	case !dynamic && client != "pre-client" && !(a.cimd && client == testCIMD):
		a.t.Fatalf("unknown client %q", client)
	}
	a.secretValues = append(a.secretValues, q.Get("state"))
	code := a.newValue("code-")
	a.codes[code] = testASGrant{clientID: client, redirect: q.Get("redirect_uri"), challenge: q.Get("code_challenge"),
		resource: q.Get("resource")}
	ans := url.Values{"code": {code}, "state": {q.Get("state")}}
	if a.issParam {
		ans.Set("iss", a.issuer())
	}
	return q.Get("redirect_uri"), ans
}

// testCIMD is the client ID metadata document of the tests.
const testCIMD = "https://client.example.test/sandpit.json"

// testClock is a clock that the tests move.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// oauthTest is an OAuth with the fake server, a memory store, a clock and
// a log. At the end, the test checks that no secret value is in the log
// or in an error.
type oauthTest struct {
	t     *testing.T
	as    *testAS
	o     *OAuth
	store secrets.Store
	logs  *syncBuffer
	clock *testClock

	mu   sync.Mutex
	errs []string
}

func newOAuthTest(t *testing.T, as *testAS, edit func(*OAuthOptions)) *oauthTest {
	t.Helper()
	ot := &oauthTest{t: t, as: as, store: secrets.NewMemory(), logs: &syncBuffer{},
		clock: &testClock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}}
	opts := OAuthOptions{Secrets: ot.store, RootCAs: as.roots(), Logger: debugLogger(ot.logs)}
	if edit != nil {
		edit(&opts)
	}
	ot.o = NewOAuth(opts)
	ot.o.now = ot.clock.now
	t.Cleanup(func() {
		ot.mu.Lock()
		text := ot.logs.String() + "\n" + strings.Join(ot.errs, "\n")
		ot.mu.Unlock()
		for i, v := range as.secrets() {
			if strings.Contains(text, v) {
				t.Errorf("secret value %d (%.14s...) is in the log or in an error", i, v)
			}
		}
	})
	return ot
}

// note keeps the text of an error for the check at the end.
func (ot *oauthTest) note(err error) error {
	if err != nil {
		ot.mu.Lock()
		ot.errs = append(ot.errs, err.Error())
		ot.mu.Unlock()
	}
	return err
}

// record reads the record of srv.
func (ot *oauthTest) record(srv mcpdef.Server) *oauthRecord {
	ot.t.Helper()
	name, err := oauthSecretName(srv)
	if err != nil {
		ot.t.Fatal(err)
	}
	rec, err := ot.o.readRecord(name)
	if err != nil {
		ot.t.Fatal(err)
	}
	return rec
}

// start starts a login and fails the test on an error.
func (ot *oauthTest) start(srv mcpdef.Server, method oauth.LoginMethod, id string) (*oauth.HostLogin, <-chan oauth.LoginResult) {
	ot.t.Helper()
	info, results, err := ot.o.StartLogin(context.Background(), srv, method, id)
	if ot.note(err) != nil {
		ot.t.Fatalf("start %s: %v", id, err)
	}
	return info, results
}

// result waits for the result of a login.
func (ot *oauthTest) result(results <-chan oauth.LoginResult) error {
	ot.t.Helper()
	select {
	case res := <-results:
		return ot.note(res.Err)
	case <-time.After(30 * time.Second):
		ot.t.Fatal("no result of the login")
		return nil
	}
}

// login runs a browser login of srv that the user completes.
func (ot *oauthTest) login(srv mcpdef.Server, id string) error {
	ot.t.Helper()
	info, results := ot.start(srv, oauth.LoginBrowser, id)
	redirect, ans := ot.as.authorize(info.AuthorizeURL)
	if status, _ := callback(ot.t, redirect, ans, ""); status != http.StatusOK {
		ot.t.Errorf("callback status %d", status)
	}
	return ot.result(results)
}

// callback sends the answer to the loopback listener of a browser login,
// as the browser does. host, when set, replaces the Host header.
func callback(t *testing.T, redirect string, ans url.Values, host string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, redirect+"?"+ans.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	c := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 30 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("callback: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// stateOfToken returns the gateway state of an error of Token.
func stateOfToken(err error) State {
	var s StateError
	if errors.As(err, &s) {
		return s.State()
	}
	return ""
}

func TestOAuthLoginBrowser(t *testing.T) {
	as := newTestAS(t)
	ot := newOAuthTest(t, as, nil)
	srv := as.server("notes", mcpdef.Auth{})

	if got := ot.o.LoginState(srv); got != AuthLoginNeeded {
		t.Errorf("state before the login %q", got)
	}
	_, err := ot.o.Token(context.Background(), srv)
	if stateOfToken(ot.note(err)) != StateNeedsLogin {
		t.Errorf("token before the login: %v", err)
	}

	info, results := ot.start(srv, oauth.LoginBrowser, "op-1")
	if info.ID != "op-1" || info.Scope != "global" || info.Service != "notes" || info.Method != oauth.LoginBrowser ||
		!strings.HasPrefix(info.RedirectURI, "http://127.0.0.1:") || !strings.HasSuffix(info.RedirectURI, "/callback") ||
		info.ExpiresAt.Before(time.Now()) {
		t.Errorf("login %+v", info)
	}
	u, err := url.Parse(info.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("client_id") != "dyn-1" || q.Get("resource") != as.base+"/mcp" || q.Get("scope") != "notes.read offline_access" ||
		q.Get("redirect_uri") != info.RedirectURI || len(info.AuthorizeURL) > oauth.MaxBrowserURL {
		t.Errorf("authorize query %v", q)
	}
	redirect, ans := as.authorize(info.AuthorizeURL)
	status, page := callback(t, redirect, ans, "")
	if status != http.StatusOK || !strings.Contains(page, "The login is complete") {
		t.Errorf("callback %d %s", status, page)
	}
	if err := ot.result(results); err != nil {
		t.Fatal(err)
	}

	rec := ot.record(srv)
	if rec == nil || rec.Registration != oauthRegDynamic || rec.ClientID != "dyn-1" || rec.TokenAuth != oauthAuthNone ||
		rec.Resource != as.base+"/mcp" || rec.Issuer != as.issuer() || rec.RevocationEndpoint != as.issuer()+"/revoke" ||
		rec.RedirectURI != info.RedirectURI || rec.RefreshToken == "" || rec.ExpiresAt.IsZero() {
		t.Fatalf("record %#v", rec)
	}
	if got := ot.o.LoginState(srv); got != AuthOAuth {
		t.Errorf("state after the login %q", got)
	}
	tok, err := ot.o.Token(context.Background(), srv)
	if ot.note(err) != nil || tok != rec.AccessToken {
		t.Errorf("token: %v", err)
	}
	// The tokens are in the system scope only.
	entries, err := ot.store.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Scope != secrets.ScopeSystem || e.Name != "mcp-oauth.global.notes" {
			t.Errorf("entry %s/%s", e.Scope, e.Name)
		}
	}

	// A second login uses the registration and the port again.
	info2, results2 := ot.start(srv, oauth.LoginBrowser, "op-2")
	if info2.RedirectURI != info.RedirectURI {
		t.Errorf("redirect %s, then %s", info.RedirectURI, info2.RedirectURI)
	}
	redirect, ans = as.authorize(info2.AuthorizeURL)
	callback(t, redirect, ans, "")
	if err := ot.result(results2); err != nil {
		t.Fatal(err)
	}
	as.mu.Lock()
	regs := as.registrations
	as.mu.Unlock()
	if regs != 1 {
		t.Errorf("%d registrations", regs)
	}
	if got := ot.record(srv); got.AccessToken == rec.AccessToken {
		t.Error("the second login kept the old token")
	}
}

func TestOAuthLoginManual(t *testing.T) {
	as := newTestAS(t)
	as.set(func(a *testAS) { a.cimd = true })
	ot := newOAuthTest(t, as, nil)
	srv := as.server("notes", mcpdef.Auth{ClientID: testCIMD})

	info, results := ot.start(srv, oauth.LoginManual, "op-1")
	if info.Method != oauth.LoginManual || !strings.HasPrefix(info.RedirectURI, "http://127.0.0.1:") {
		t.Errorf("login %+v", info)
	}
	redirect, ans := as.authorize(info.AuthorizeURL)
	for _, bad := range []string{"", "no answer", "code=abc", "#" + ans.Get("state"), "?state=" + ans.Get("state"),
		strings.Repeat("a", oauth.MaxManualCode+1)} {
		if err := ot.note(ot.o.SubmitCode("op-1", bad)); !errors.Is(err, oauth.ErrManualCode) {
			t.Errorf("answer %.20q: %v", bad, err)
		}
	}
	other := url.Values{"code": {"code-x"}, "state": {"another-state"}}
	if err := ot.note(ot.o.SubmitCode("op-1", redirect+"?"+other.Encode())); !errors.Is(err, oauth.ErrStateMismatch) {
		t.Errorf("another state: %v", err)
	}
	if err := ot.note(ot.o.SubmitCode("op-x", redirect+"?"+ans.Encode())); !errors.Is(err, oauth.ErrHostLoginNotFound) {
		t.Errorf("unknown login: %v", err)
	}
	// The full address that the browser shows.
	if err := ot.note(ot.o.SubmitCode("op-1", "  "+redirect+"?"+ans.Encode()+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := ot.note(ot.o.SubmitCode("op-1", redirect+"?"+ans.Encode())); err == nil {
		t.Error("a second answer was taken")
	}
	if err := ot.result(results); err != nil {
		t.Fatal(err)
	}
	rec := ot.record(srv)
	as.mu.Lock()
	regs := as.registrations
	as.mu.Unlock()
	if rec == nil || rec.Registration != oauthRegDocument || rec.ClientID != testCIMD || regs != 0 {
		t.Fatalf("record %#v, %d registrations", rec, regs)
	}

	// The query alone and CODE#STATE also work.
	for i, form := range []func(url.Values) string{
		func(v url.Values) string { return "?" + v.Encode() },
		func(v url.Values) string { return v.Get("code") + "#" + v.Get("state") },
	} {
		as.set(func(a *testAS) { a.issParam = false })
		info, results := ot.start(srv, oauth.LoginManual, "op-form-"+strconv.Itoa(i))
		_, ans := as.authorize(info.AuthorizeURL)
		if err := ot.note(ot.o.SubmitCode(info.ID, form(ans))); err != nil {
			t.Fatalf("form %d: %v", i, err)
		}
		if err := ot.result(results); err != nil {
			t.Fatalf("form %d: %v", i, err)
		}
	}
}

func TestOAuthDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(a *testAS)
		auth  mcpdef.Auth
		scope string
		reg   string
	}{
		{name: "challenge", set: func(*testAS) {}, scope: "notes.read offline_access", reg: oauthRegDynamic},
		{name: "well-known path", set: func(a *testAS) { a.noChallenge = true }, scope: "notes.read notes.write offline_access",
			reg: oauthRegDynamic},
		{name: "well-known root", set: func(a *testAS) { a.noChallenge, a.prmRoot = true, true },
			scope: "notes.read notes.write offline_access", reg: oauthRegDynamic},
		{name: "issuer path", set: func(a *testAS) { a.issuerPath = "/tenant" }, scope: "notes.read offline_access",
			reg: oauthRegDynamic},
		{name: "scopes of the definition", set: func(*testAS) {}, auth: mcpdef.Auth{Scopes: []string{"notes.write"}},
			scope: "notes.write offline_access", reg: oauthRegDynamic},
		{name: "pre-registered client", set: func(a *testAS) { a.noDCR, a.offline = true, false },
			auth: mcpdef.Auth{ClientID: "pre-client"}, scope: "notes.read", reg: oauthRegPreregistered},
		{name: "a document with no support", set: func(*testAS) {}, auth: mcpdef.Auth{ClientID: testCIMD},
			scope: "notes.read offline_access", reg: oauthRegDynamic},
		{name: "no metadata", set: func(a *testAS) { a.noPRM, a.noASM, a.issParam, a.noChallenge = true, true, false, true },
			reg: oauthRegDynamic},
		{name: "resource of another server", set: func(a *testAS) {
			a.prmResource, a.noChallenge, a.noASM, a.issParam = "https://other.example.test/mcp", true, true, false
		}, reg: oauthRegDynamic},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as := newTestAS(t)
			as.set(tc.set)
			ot := newOAuthTest(t, as, nil)
			srv := as.server("notes", tc.auth)
			info, results := ot.start(srv, oauth.LoginBrowser, "op-1")
			u, err := url.Parse(info.AuthorizeURL)
			if err != nil {
				t.Fatal(err)
			}
			if got := u.Query().Get("scope"); got != tc.scope {
				t.Errorf("scope %q, want %q", got, tc.scope)
			}
			if got := u.Query().Get("resource"); got != as.base+"/mcp" {
				t.Errorf("resource %q", got)
			}
			redirect, ans := as.authorize(info.AuthorizeURL)
			callback(t, redirect, ans, "")
			if err := ot.result(results); err != nil {
				t.Fatal(err)
			}
			if rec := ot.record(srv); rec == nil || rec.Registration != tc.reg || rec.Issuer != as.issuer() {
				t.Errorf("record %#v", rec)
			}
		})
	}
}

func TestOAuthStartErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(a *testAS)
		auth mcpdef.Auth
		want string
	}{
		{"wrong issuer", func(a *testAS) { a.wrongIssuer = true }, mcpdef.Auth{}, errOAuthIssuer.Error()},
		{"no PKCE", func(a *testAS) { a.noPKCE = true }, mcpdef.Auth{}, errOAuthPKCE.Error()},
		{"no registration", func(a *testAS) { a.noDCR = true }, mcpdef.Auth{}, "no client registration"},
		{"no registration for a document", func(a *testAS) { a.noDCR = true }, mcpdef.Auth{ClientID: testCIMD},
			"no client registration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as := newTestAS(t)
			as.set(tc.set)
			ot := newOAuthTest(t, as, nil)
			_, _, err := ot.o.StartLogin(context.Background(), as.server("notes", tc.auth), oauth.LoginBrowser, "op-1")
			if ot.note(err) == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
			// The login ID is free again.
			ot.o.mu.Lock()
			n := len(ot.o.logins) + len(ot.o.servers)
			ot.o.mu.Unlock()
			if n != 0 {
				t.Errorf("%d logins left", n)
			}
		})
	}

	as := newTestAS(t)
	ot := newOAuthTest(t, as, nil)
	srv := as.server("notes", mcpdef.Auth{})
	ctx := context.Background()
	if _, _, err := ot.o.StartLogin(ctx, srv, oauth.LoginDevice, "op-1"); !errors.Is(err, oauth.ErrMethodNotSupported) {
		t.Errorf("device: %v", err)
	}
	for _, id := range []string{"", "op 1", strings.Repeat("a", maxOAuthLoginID+1)} {
		if _, _, err := ot.o.StartLogin(ctx, srv, oauth.LoginManual, id); !errors.Is(err, errOAuthLoginID) {
			t.Errorf("id %q: %v", id, err)
		}
	}
	plain := srv
	plain.Auth = mcpdef.Auth{Secret: "key"}
	if _, _, err := ot.o.StartLogin(ctx, plain, oauth.LoginManual, "op-1"); !errors.Is(err, mcpdef.ErrInvalid) {
		t.Errorf("no auth.oauth: %v", err)
	}
	insecure := srv
	insecure.URL = "http://127.0.0.1:1/mcp"
	if _, _, err := ot.o.StartLogin(ctx, insecure, oauth.LoginManual, "op-1"); !errors.Is(err, mcpdef.ErrInvalid) {
		t.Errorf("http URL: %v", err)
	}
	local := stdioServer("local", mcpdef.ScopeGlobal)
	local.Auth.OAuth = true
	if _, _, err := ot.o.StartLogin(ctx, local, oauth.LoginManual, "op-1"); !errors.Is(err, mcpdef.ErrInvalid) {
		t.Errorf("local server: %v", err)
	}
	nostore := NewOAuth(OAuthOptions{RootCAs: as.roots()})
	if _, _, err := nostore.StartLogin(ctx, srv, oauth.LoginManual, "op-1"); !errors.Is(err, errOAuthNoStore) {
		t.Errorf("no store: %v", err)
	}
	if got := nostore.LoginState(srv); got != AuthLoginNeeded {
		t.Errorf("state with no store %q", got)
	}

	// A running login keeps its ID.
	_, results := ot.start(srv, oauth.LoginManual, "op-1")
	other := as.server("other", mcpdef.Auth{})
	if _, _, err := ot.o.StartLogin(ctx, other, oauth.LoginManual, "op-1"); !errors.Is(err, errOAuthLoginID) {
		t.Errorf("same ID: %v", err)
	}
	if err := ot.o.SubmitCode("op-1", "x"); !errors.Is(err, oauth.ErrManualCode) {
		t.Errorf("bad code: %v", err)
	}
	if err := ot.o.RemoveLogin(ctx, srv); err != nil {
		t.Fatal(err)
	}
	if err := ot.result(results); !errors.Is(err, oauth.ErrLoginCancelled) {
		t.Errorf("removed login: %v", err)
	}
}

func TestOAuthLoginEnds(t *testing.T) {
	as := newTestAS(t)
	ot := newOAuthTest(t, as, func(o *OAuthOptions) { o.LoginTimeout = 2 * time.Second })
	srv := as.server("notes", mcpdef.Auth{})

	// The time limit.
	_, results := ot.start(srv, oauth.LoginBrowser, "op-1")
	if err := ot.result(results); !errors.Is(err, oauth.ErrLoginTimeout) {
		t.Errorf("timeout: %v", err)
	}

	ot2 := newOAuthTest(t, as, nil)
	// A new login of the same server replaces the old one.
	_, first := ot2.start(srv, oauth.LoginManual, "op-2")
	info, second := ot2.start(srv, oauth.LoginBrowser, "op-3")
	if err := ot2.result(first); !errors.Is(err, oauth.ErrLoginReplaced) {
		t.Errorf("replaced: %v", err)
	}
	// A browser login takes no manual answer.
	if err := ot2.o.SubmitCode("op-3", "c#s"); !errors.Is(err, oauth.ErrNoCodeWanted) {
		t.Errorf("code for a browser login: %v", err)
	}
	// The end of the context cancels a login.
	ctx, cancel := context.WithCancel(context.Background())
	_, third, err := ot2.o.StartLogin(ctx, as.server("other", mcpdef.Auth{}), oauth.LoginManual, "op-4")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := ot2.result(third); !errors.Is(err, oauth.ErrLoginCancelled) {
		t.Errorf("cancelled: %v", err)
	}
	// The answer of the authorisation server can be a refusal.
	redirect, ans := as.authorize(info.AuthorizeURL)
	ans = url.Values{"error": {"access_denied"}, "error_description": {"the user said no"}, "state": ans["state"]}
	status, page := callback(t, redirect, ans, "")
	if status != http.StatusOK || !strings.Contains(page, "did not complete") {
		t.Errorf("callback %d %s", status, page)
	}
	err = ot2.result(second)
	if !errors.Is(err, oauth.ErrProviderRefused) || !strings.Contains(err.Error(), "access_denied") ||
		strings.Contains(err.Error(), "said no") {
		t.Errorf("refused: %v", err)
	}
	if rec := ot2.record(srv); rec != nil {
		t.Errorf("record %#v", rec)
	}
}

func TestOAuthCallbackChecks(t *testing.T) {
	as := newTestAS(t)
	ot := newOAuthTest(t, as, nil)
	srv := as.server("notes", mcpdef.Auth{})
	info, results := ot.start(srv, oauth.LoginBrowser, "op-1")
	redirect, ans := as.authorize(info.AuthorizeURL)
	u, _ := url.Parse(redirect)

	if status, _ := callback(t, redirect, ans, "evil.example.test:"+u.Port()); status != http.StatusBadRequest {
		t.Errorf("other host: %d", status)
	}
	if status, _ := callback(t, redirect, ans, "127.0.0.1:1"); status != http.StatusBadRequest {
		t.Errorf("other port: %d", status)
	}
	if status, _ := callback(t, strings.TrimSuffix(redirect, "/callback")+"/other", ans, ""); status != http.StatusNotFound {
		t.Errorf("other path: %d", status)
	}
	resp, err := (&http.Client{Transport: &http.Transport{Proxy: nil}}).Post(redirect+"?"+ans.Encode(), "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Content-Security-Policy") == "" {
		t.Errorf("POST: %d %v", resp.StatusCode, resp.Header)
	}
	bad := url.Values{"code": ans["code"], "state": {"another-state"}}
	for range 5 {
		if status, _ := callback(t, redirect, bad, ""); status != http.StatusBadRequest {
			t.Errorf("another state: %d", status)
		}
	}
	twice := url.Values{"code": {"a", "b"}, "state": ans["state"]}
	if status, _ := callback(t, redirect, twice, ""); status != http.StatusBadRequest {
		t.Errorf("two codes: %d", status)
	}
	// The login still waits, and takes the right answer.
	if status, page := callback(t, redirect, ans, ""); status != http.StatusOK || !strings.Contains(page, "complete") {
		t.Errorf("answer: %d %s", status, page)
	}
	if err := ot.result(results); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(ot.logs.String(), "does not match; the login still waits"); n != maxOAuthLoggedMismatches {
		t.Errorf("%d info lines for the mismatches", n)
	}
	// The listener closes with the login.
	if _, err := net.DialTimeout("tcp", u.Host, time.Second); err == nil {
		t.Error("the listener is still open")
	}
}

func TestOAuthIss(t *testing.T) {
	for _, tc := range []struct {
		name     string
		issParam bool
		iss      func(as *testAS) string
		want     error
	}{
		{"missing", true, func(*testAS) string { return "" }, errOAuthIssMissing},
		{"another issuer", true, func(*testAS) string { return "https://evil.example.test" }, errOAuthIssMismatch},
		{"another issuer, not announced", false, func(*testAS) string { return "https://evil.example.test" }, errOAuthIssMismatch},
		{"same issuer with a slash", false, func(as *testAS) string { return as.issuer() + "/" }, nil},
		{"not announced, not sent", false, func(*testAS) string { return "" }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as := newTestAS(t)
			as.set(func(a *testAS) { a.issParam = tc.issParam })
			ot := newOAuthTest(t, as, nil)
			srv := as.server("notes", mcpdef.Auth{})
			info, results := ot.start(srv, oauth.LoginManual, "op-1")
			redirect, ans := as.authorize(info.AuthorizeURL)
			ans.Del("iss")
			if v := tc.iss(as); v != "" {
				ans.Set("iss", v)
			}
			if err := ot.note(ot.o.SubmitCode("op-1", redirect+"?"+ans.Encode())); err != nil {
				t.Fatal(err)
			}
			err := ot.result(results)
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("result %v, want %v", err, tc.want)
			}
			if rec := ot.record(srv); (rec != nil) != (tc.want == nil) {
				t.Errorf("record %#v", rec)
			}
			// No token request for a refused answer.
			as.mu.Lock()
			n := len(as.tokenForms)
			as.mu.Unlock()
			if (n == 0) != (tc.want != nil) {
				t.Errorf("%d token requests", n)
			}
		})
	}
}

func TestOAuthClientAuth(t *testing.T) {
	for _, tc := range []struct {
		name, method, want string
	}{
		{"none", "none", oauthAuthNone},
		{"secret with no method", "", oauthAuthBasic},
		{"basic", oauthAuthBasic, oauthAuthBasic},
		{"post", oauthAuthPost, oauthAuthPost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			as := newTestAS(t)
			as.set(func(a *testAS) { a.regSecret, a.regAuth = tc.method != "none", tc.method })
			ot := newOAuthTest(t, as, nil)
			srv := as.server("notes", mcpdef.Auth{})
			if err := ot.login(srv, "op-1"); err != nil {
				t.Fatal(err)
			}
			rec := ot.record(srv)
			if rec.TokenAuth != tc.want || (rec.ClientSecret != "") != (tc.want != oauthAuthNone) {
				t.Fatalf("record %#v", rec)
			}
			// The refresh authenticates in the same way.
			ot.clock.add(2 * time.Hour)
			if _, err := ot.o.Token(context.Background(), srv); ot.note(err) != nil {
				t.Fatal(err)
			}
			// A removal revokes the refresh token with the client.
			if err := ot.o.RemoveLogin(context.Background(), srv); err != nil {
				t.Fatal(err)
			}
			as.mu.Lock()
			revoked := slices.Clone(as.revoked)
			as.mu.Unlock()
			if len(revoked) != 1 || !strings.HasPrefix(revoked[0], "refresh-token-") {
				t.Errorf("revoked %d tokens", len(revoked))
			}
		})
	}
}

func TestOAuthRefresh(t *testing.T) {
	as := newTestAS(t)
	ot := newOAuthTest(t, as, nil)
	srv := as.server("notes", mcpdef.Auth{})
	ctx := context.Background()
	if err := ot.login(srv, "op-1"); err != nil {
		t.Fatal(err)
	}
	first := ot.record(srv)

	// A token that does not expire soon needs no refresh.
	ot.clock.add(30 * time.Minute)
	tok, err := ot.o.Token(ctx, srv)
	if ot.note(err) != nil || tok != first.AccessToken {
		t.Fatalf("token: %v", err)
	}
	// Within a minute of its expiry, the token gets a refresh with the
	// resource parameter, and the refresh token turns.
	ot.clock.add(29*time.Minute + 30*time.Second)
	tok, err = ot.o.Token(ctx, srv)
	if ot.note(err) != nil || tok == first.AccessToken || tok == "" {
		t.Fatalf("token after the expiry: %v", err)
	}
	as.mu.Lock()
	form := as.tokenForms[len(as.tokenForms)-1]
	as.mu.Unlock()
	if form.Get("grant_type") != "refresh_token" || form.Get("resource") != as.base+"/mcp" ||
		form.Get("refresh_token") != first.RefreshToken || form.Get("client_id") != "dyn-1" {
		t.Errorf("refresh form keys %v", slices.Sorted(maps.Keys(form)))
	}
	second := ot.record(srv)
	if second.AccessToken != tok || second.RefreshToken == first.RefreshToken || !second.ExpiresAt.After(first.ExpiresAt) {
		t.Errorf("record after the refresh %#v", second)
	}

	// A token that the server refused gets a refresh.
	ot.o.Rejected(srv, tok)
	if got := ot.o.LoginState(srv); got != AuthOAuth {
		t.Errorf("state after one refusal %q", got)
	}
	third, err := ot.o.Token(ctx, srv)
	if ot.note(err) != nil || third == tok {
		t.Fatalf("token after a refusal: %v", err)
	}
	// The same token refused again counts once.
	ot.o.Rejected(srv, tok)
	if got, err := ot.o.Token(ctx, srv); ot.note(err) != nil || got != third {
		t.Errorf("token after the same refusal: %v", err)
	}
	// A second token refused: the server needs a new login.
	ot.o.Rejected(srv, third)
	_, err = ot.o.Token(ctx, srv)
	if stateOfToken(ot.note(err)) != StateNeedsLogin {
		t.Errorf("token after two refusals: %v", err)
	}
	if got := ot.o.LoginState(srv); got != AuthLoginExpired {
		t.Errorf("state after two refusals %q", got)
	}
	if rec := ot.record(srv); !rec.NeedsLogin {
		t.Error("the record does not need a login")
	}
	// A new login clears it.
	if err := ot.login(srv, "op-2"); err != nil {
		t.Fatal(err)
	}
	if got := ot.o.LoginState(srv); got != AuthOAuth {
		t.Errorf("state after a new login %q", got)
	}
	if _, err := ot.o.Token(ctx, srv); ot.note(err) != nil {
		t.Errorf("token after a new login: %v", err)
	}
}

func TestOAuthRefreshErrors(t *testing.T) {
	ctx := context.Background()
	t.Run("invalid_grant", func(t *testing.T) {
		as := newTestAS(t)
		ot := newOAuthTest(t, as, nil)
		srv := as.server("notes", mcpdef.Auth{})
		if err := ot.login(srv, "op-1"); err != nil {
			t.Fatal(err)
		}
		as.set(func(a *testAS) { a.refreshError = "invalid_grant" })
		ot.clock.add(2 * time.Hour)
		_, err := ot.o.Token(ctx, srv)
		if stateOfToken(ot.note(err)) != StateNeedsLogin {
			t.Errorf("token: %v", err)
		}
		if got := ot.o.LoginState(srv); got != AuthLoginExpired {
			t.Errorf("state %q", got)
		}
		if !strings.Contains(ot.logs.String(), "invalid_grant") {
			t.Error("no log line with the error code")
		}
	})
	t.Run("server error", func(t *testing.T) {
		as := newTestAS(t)
		ot := newOAuthTest(t, as, nil)
		srv := as.server("notes", mcpdef.Auth{})
		if err := ot.login(srv, "op-1"); err != nil {
			t.Fatal(err)
		}
		as.set(func(a *testAS) { a.refreshStatus = http.StatusBadGateway })
		ot.clock.add(2 * time.Hour)
		_, err := ot.o.Token(ctx, srv)
		if stateOfToken(ot.note(err)) != StateFailed || !strings.Contains(err.Error(), "HTTP 502") {
			t.Errorf("token: %v", err)
		}
		as.mu.Lock()
		n := len(as.tokenForms)
		as.mu.Unlock()
		// The next call waits for oauthRetryWait, with no request.
		_, err = ot.o.Token(ctx, srv)
		if stateOfToken(ot.note(err)) != StateFailed || !strings.Contains(err.Error(), "short time ago") {
			t.Errorf("token again: %v", err)
		}
		as.mu.Lock()
		if len(as.tokenForms) != n {
			t.Errorf("%d more token requests", len(as.tokenForms)-n)
		}
		as.mu.Unlock()
		if got := ot.o.LoginState(srv); got != AuthOAuth {
			t.Errorf("state %q", got)
		}
	})
	t.Run("server error before the expiry", func(t *testing.T) {
		as := newTestAS(t)
		ot := newOAuthTest(t, as, nil)
		srv := as.server("notes", mcpdef.Auth{})
		if err := ot.login(srv, "op-1"); err != nil {
			t.Fatal(err)
		}
		first := ot.record(srv)
		as.set(func(a *testAS) { a.refreshStatus = http.StatusBadGateway })
		// The refresh fails, but the old token works for 30 seconds more.
		ot.clock.add(59*time.Minute + 30*time.Second)
		tok, err := ot.o.Token(ctx, srv)
		if ot.note(err) != nil || tok != first.AccessToken {
			t.Fatalf("token: %v", err)
		}
		as.mu.Lock()
		n := len(as.tokenForms)
		as.mu.Unlock()
		// Within oauthRetryWait, the old token comes with no request.
		tok, err = ot.o.Token(ctx, srv)
		if ot.note(err) != nil || tok != first.AccessToken {
			t.Errorf("token again: %v", err)
		}
		as.mu.Lock()
		if len(as.tokenForms) != n {
			t.Errorf("%d more token requests", len(as.tokenForms)-n)
		}
		as.mu.Unlock()
		// After the expiry, the error comes.
		ot.clock.add(time.Minute)
		_, err = ot.o.Token(ctx, srv)
		if stateOfToken(ot.note(err)) != StateFailed {
			t.Errorf("token after the expiry: %v", err)
		}
		// A token that the server refused does not come back.
		ot.clock.add(-time.Minute)
		ot.o.Rejected(srv, first.AccessToken)
		if _, err := ot.o.Token(ctx, srv); stateOfToken(ot.note(err)) != StateFailed {
			t.Errorf("refused token: %v", err)
		}
	})
	t.Run("no refresh token before the expiry", func(t *testing.T) {
		as := newTestAS(t)
		as.set(func(a *testAS) { a.noRefresh = true })
		ot := newOAuthTest(t, as, nil)
		srv := as.server("notes", mcpdef.Auth{})
		if err := ot.login(srv, "op-1"); err != nil {
			t.Fatal(err)
		}
		first := ot.record(srv)
		ot.clock.add(59*time.Minute + 30*time.Second)
		if tok, err := ot.o.Token(ctx, srv); ot.note(err) != nil || tok != first.AccessToken {
			t.Errorf("token: %v", err)
		}
		ot.clock.add(time.Minute)
		if _, err := ot.o.Token(ctx, srv); stateOfToken(ot.note(err)) != StateNeedsLogin {
			t.Errorf("token after the expiry: %v", err)
		}
	})
	t.Run("short life", func(t *testing.T) {
		as := newTestAS(t)
		as.set(func(a *testAS) { a.expiresIn = 30 })
		ot := newOAuthTest(t, as, nil)
		srv := as.server("notes", mcpdef.Auth{})
		if err := ot.login(srv, "op-1"); err != nil {
			t.Fatal(err)
		}
		first := ot.record(srv)
		as.mu.Lock()
		n := len(as.tokenForms)
		as.mu.Unlock()
		// A token that lives 30 seconds gets no refresh in the first half
		// of its life.
		ot.clock.add(5 * time.Second)
		for range 3 {
			if tok, err := ot.o.Token(ctx, srv); ot.note(err) != nil || tok != first.AccessToken {
				t.Fatalf("token: %v", err)
			}
		}
		as.mu.Lock()
		if len(as.tokenForms) != n {
			t.Errorf("%d token requests in the first half of the life", len(as.tokenForms)-n)
		}
		as.mu.Unlock()
		ot.clock.add(15 * time.Second)
		if tok, err := ot.o.Token(ctx, srv); ot.note(err) != nil || tok == first.AccessToken || tok == "" {
			t.Errorf("token in the second half of the life: %v", err)
		}
	})
	t.Run("no refresh token", func(t *testing.T) {
		as := newTestAS(t)
		as.set(func(a *testAS) { a.noRefresh = true })
		ot := newOAuthTest(t, as, nil)
		srv := as.server("notes", mcpdef.Auth{})
		if err := ot.login(srv, "op-1"); err != nil {
			t.Fatal(err)
		}
		ot.clock.add(2 * time.Hour)
		_, err := ot.o.Token(ctx, srv)
		if stateOfToken(ot.note(err)) != StateNeedsLogin {
			t.Errorf("token: %v", err)
		}
		if got := ot.o.LoginState(srv); got != AuthLoginExpired {
			t.Errorf("state %q", got)
		}
	})
	t.Run("short token", func(t *testing.T) {
		as := newTestAS(t)
		ot := newOAuthTest(t, as, nil)
		srv := as.server("notes", mcpdef.Auth{})
		info, results := ot.start(srv, oauth.LoginManual, "op-1")
		redirect, ans := as.authorize(info.AuthorizeURL)
		// Another token endpoint gives a token of 7 bytes.
		short := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"abc1234","token_type":"Bearer"}`)
		}))
		defer short.Close()
		ot.o.mu.Lock()
		ot.o.logins["op-1"].meta.token = short.URL + "/token"
		ot.o.logins["op-1"].client.endpoint = short.URL + "/token"
		ot.o.mu.Unlock()
		if err := ot.note(ot.o.SubmitCode("op-1", redirect+"?"+ans.Encode())); err != nil {
			t.Fatal(err)
		}
		if err := ot.result(results); !errors.Is(err, errOAuthShortToken) {
			t.Errorf("result %v", err)
		}
	})
}

func TestOAuthDefinitionChange(t *testing.T) {
	as := newTestAS(t)
	ot := newOAuthTest(t, as, nil)
	srv := as.server("notes", mcpdef.Auth{})
	if err := ot.login(srv, "op-1"); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*mcpdef.Server){
		"url":       func(d *mcpdef.Server) { d.URL += "/v2" },
		"client_id": func(d *mcpdef.Server) { d.Auth.ClientID = "pre-client" },
		"scopes":    func(d *mcpdef.Server) { d.Auth.Scopes = []string{"notes.write"} },
	} {
		d := srv.Clone()
		edit(&d)
		if got := ot.o.LoginState(d); got != AuthLoginNeeded {
			t.Errorf("%s: state %q", name, got)
		}
		if _, err := ot.o.Token(context.Background(), d); stateOfToken(ot.note(err)) != StateNeedsLogin {
			t.Errorf("%s: token %v", name, err)
		}
	}
	plain := srv.Clone()
	plain.Auth.OAuth = false
	if _, err := ot.o.Token(context.Background(), plain); stateOfToken(ot.note(err)) != StateNeedsLogin {
		t.Errorf("no auth.oauth: token %v", err)
	}
	if got := ot.o.LoginState(srv); got != AuthOAuth {
		t.Errorf("state %q", got)
	}
}

func TestOAuthRemoveLogin(t *testing.T) {
	as := newTestAS(t)
	ot := newOAuthTest(t, as, nil)
	srv := as.server("notes", mcpdef.Auth{})
	ctx := context.Background()
	// No login is not an error.
	if err := ot.o.RemoveLogin(ctx, srv); err != nil {
		t.Fatal(err)
	}
	if err := ot.login(srv, "op-1"); err != nil {
		t.Fatal(err)
	}
	rec := ot.record(srv)
	if err := ot.o.RemoveLogin(ctx, srv); err != nil {
		t.Fatal(err)
	}
	as.mu.Lock()
	revoked := slices.Clone(as.revoked)
	as.mu.Unlock()
	if !slices.Equal(revoked, []string{rec.RefreshToken}) {
		t.Errorf("revoked %d tokens", len(revoked))
	}
	if got := ot.record(srv); got != nil {
		t.Errorf("record after the removal %#v", got)
	}
	if got := ot.o.LoginState(srv); got != AuthLoginNeeded {
		t.Errorf("state %q", got)
	}
	// A record that is not valid also goes.
	name, _ := oauthSecretName(srv)
	if err := ot.store.Set(secrets.ScopeSystem, name, []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if got := ot.o.LoginState(srv); got != AuthLoginNeeded {
		t.Errorf("state of a bad record %q", got)
	}
	if err := ot.o.RemoveLogin(ctx, srv); err != nil {
		t.Fatal(err)
	}
	if _, err := ot.store.Get(secrets.ScopeSystem, name); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("bad record: %v", err)
	}
}

func TestOAuthNetworkGuard(t *testing.T) {
	as := newTestAS(t)
	o := NewOAuth(OAuthOptions{Secrets: secrets.NewMemory(), RootCAs: as.roots()})
	ctx := context.Background()
	for _, target := range []string{as.base + "/mcp", strings.Replace(as.base, "127.0.0.1", "localhost", 1) + "/mcp",
		"https://[::1]:1/", "https://169.254.169.254/latest"} {
		_, _, _, err := o.do(ctx, o.public, http.MethodGet, target, nil, "", nil, 1024)
		if err == nil || !strings.Contains(err.Error(), errOAuthPrivate.Error()) {
			t.Errorf("public client to %s: %v", target, err)
		}
	}
	if _, _, _, err := o.do(ctx, o.private, http.MethodGet, "http://127.0.0.1:1/", nil, "", nil, 1024); err == nil ||
		!strings.Contains(err.Error(), "https") {
		t.Errorf("http: %v", err)
	}
	if status, _, _, err := o.do(ctx, o.private, http.MethodPost, as.base+"/mcp", nil, "", nil, 1024); err != nil ||
		status != http.StatusUnauthorized {
		t.Errorf("private client: %d %v", status, err)
	}
	// The dialer of the public client checks the address after the DNS
	// lookup.
	tr := o.public.Transport.(*oauthTransport)
	u, _ := url.Parse(as.base)
	if _, err := tr.direct.DialContext(ctx, "tcp", u.Host); !errors.Is(err, errOAuthPrivate) {
		t.Errorf("dial: %v", err)
	}
	// The choice of the client.
	o.lookup = func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "public.example.test":
			return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
		case "mixed.example.test":
			return []netip.Addr{netip.MustParseAddr("8.8.8.8"), netip.MustParseAddr("10.1.2.3")}, nil
		}
		return nil, errors.New("no such host")
	}
	for raw, want := range map[string]bool{
		"https://public.example.test/mcp": false,
		"https://mixed.example.test/mcp":  true,
		"https://none.example.test/mcp":   false,
		"https://8.8.8.8/mcp":             false,
		"https://10.0.0.1/mcp":            true,
		"https://localhost:8443/mcp":      true,
		"https://a.localhost/mcp":         true,
	} {
		u, _ := url.Parse(raw)
		if got := o.privateAllowed(ctx, u); got != want {
			t.Errorf("private for %s: %v", raw, got)
		}
	}
	// Redirects: GET only, https only, at most three.
	get, _ := http.NewRequest(http.MethodGet, "https://a.example.test/", nil)
	post, _ := http.NewRequest(http.MethodPost, "https://a.example.test/", nil)
	next, _ := http.NewRequest(http.MethodGet, "https://b.example.test/", nil)
	plain, _ := http.NewRequest(http.MethodGet, "http://b.example.test/", nil)
	for _, tc := range []struct {
		req  *http.Request
		via  []*http.Request
		want bool
	}{
		{next, []*http.Request{get}, true},
		{next, []*http.Request{post}, false},
		{plain, []*http.Request{get}, false},
		{next, []*http.Request{get, get, get}, true},
		{next, []*http.Request{get, get, get, get}, false},
	} {
		if got := oauthCheckRedirect(tc.req, tc.via) == nil; got != tc.want {
			t.Errorf("redirect to %s after %d: %v", tc.req.URL, len(tc.via), got)
		}
	}
}

// testProxy is an HTTP proxy that takes CONNECT requests.
type testProxy struct {
	mu    sync.Mutex
	hosts []string
}

func (p *testProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
		return
	}
	p.mu.Lock()
	p.hosts = append(p.hosts, r.Host)
	p.mu.Unlock()
	dst, err := net.DialTimeout("tcp", r.Host, 5*time.Second)
	if err != nil {
		http.Error(w, "no connection", http.StatusBadGateway)
		return
	}
	conn, buf, err := w.(http.Hijacker).Hijack()
	if err != nil {
		_ = dst.Close()
		return
	}
	_, _ = conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
	go func(rd *bufio.Reader) {
		_, _ = io.Copy(dst, rd)
		_ = dst.Close()
	}(buf.Reader)
	_, _ = io.Copy(conn, dst)
	_ = conn.Close()
}

func TestOAuthProxy(t *testing.T) {
	as := newTestAS(t)
	p := &testProxy{}
	ps := httptest.NewServer(p)
	defer ps.Close()
	pu, _ := url.Parse(ps.URL)
	ot := newOAuthTest(t, as, func(o *OAuthOptions) {
		o.Proxy = func(*url.URL) (*url.URL, error) { return pu, nil }
	})
	srv := as.server("notes", mcpdef.Auth{})
	if err := ot.login(srv, "op-1"); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	hosts := slices.Clone(p.hosts)
	p.mu.Unlock()
	u, _ := url.Parse(as.base)
	if len(hosts) == 0 || slices.ContainsFunc(hosts, func(h string) bool { return h != u.Host }) {
		t.Errorf("proxy hosts %q", hosts)
	}

	// A proxy setting that is not valid stops the requests.
	bad := newOAuthTest(t, as, func(o *OAuthOptions) {
		o.Proxy = func(*url.URL) (*url.URL, error) { return nil, errors.New("bad proxy") }
	})
	_, _, err := bad.o.StartLogin(context.Background(), srv, oauth.LoginManual, "op-2")
	if bad.note(err) == nil || !strings.Contains(err.Error(), errOAuthProxy.Error()) {
		t.Errorf("bad proxy: %v", err)
	}
}

func TestOAuthRecordText(t *testing.T) {
	rec := oauthRecord{Registration: oauthRegDynamic, ClientID: "dyn-1", ClientSecret: "client-secret-value-1",
		AccessToken: "access-token-value-1", RefreshToken: "refresh-token-value-1"}
	buf := &syncBuffer{}
	debugLogger(buf).Info("record", "value", rec, "pointer", &rec)
	text := fmt.Sprintf("%v %+v %#v %s %q", rec, rec, rec, &rec, rec) + buf.String()
	for _, v := range []string{rec.ClientSecret, rec.AccessToken, rec.RefreshToken} {
		if strings.Contains(text, v) {
			t.Errorf("%s is in %s", v, text)
		}
	}
	a := oauthAnswer{code: "code-value-1", state: "state-value-1", iss: "https://as.example.test", errCode: "access_denied"}
	if s := fmt.Sprint(a); strings.Contains(s, a.code) || strings.Contains(s, a.state) {
		t.Errorf("answer %s", s)
	}
}

func TestParseOAuthRecord(t *testing.T) {
	good := oauthRecord{Version: 1, ServerURL: "https://mcp.example.test/mcp", Issuer: "https://as.example.test",
		TokenEndpoint: "https://as.example.test/token", Registration: oauthRegDynamic, ClientID: "dyn-1",
		TokenAuth: oauthAuthNone, RedirectURI: "http://127.0.0.1:4000/callback", AccessToken: "access-token-1"}
	b, _ := json.Marshal(good)
	if _, err := parseOAuthRecord(b); err != nil {
		t.Fatal(err)
	}
	// The client ID of a client ID metadata document is the URL of
	// auth.client_id, which can be longer than a registered client ID.
	long := good
	long.Registration = oauthRegDocument
	long.ConfigClientID = "https://client.example.test/" + strings.Repeat("a", mcpdef.MaxClientID-len("https://client.example.test/"))
	long.ClientID = long.ConfigClientID
	b, _ = json.Marshal(long)
	if _, err := parseOAuthRecord(b); err != nil {
		t.Errorf("long client ID: %v", err)
	}
	long.ClientID += "a"
	b, _ = json.Marshal(long)
	if _, err := parseOAuthRecord(b); !errors.Is(err, errOAuthRecord) {
		t.Errorf("too long client ID: %v", err)
	}
	for name, edit := range map[string]func(r *oauthRecord){
		"version":       func(r *oauthRecord) { r.Version = 2 },
		"server_url":    func(r *oauthRecord) { r.ServerURL = "" },
		"token":         func(r *oauthRecord) { r.TokenEndpoint = "http://as.example.test/token" },
		"revocation":    func(r *oauthRecord) { r.RevocationEndpoint = "ftp://as.example.test" },
		"registration":  func(r *oauthRecord) { r.Registration = "other" },
		"client_id":     func(r *oauthRecord) { r.ClientID = "" },
		"token_auth":    func(r *oauthRecord) { r.TokenAuth = "private_key_jwt" },
		"no secret":     func(r *oauthRecord) { r.TokenAuth = oauthAuthBasic },
		"access_token":  func(r *oauthRecord) { r.AccessToken = "" },
		"control":       func(r *oauthRecord) { r.AccessToken = "a\nb" },
		"scopes":        func(r *oauthRecord) { r.ConfigScopes = []string{"a b"} },
		"secret expiry": func(r *oauthRecord) { r.ClientSecretExpiresAt = -1 },
	} {
		r := good
		edit(&r)
		b, _ := json.Marshal(r)
		if _, err := parseOAuthRecord(b); !errors.Is(err, errOAuthRecord) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, b := range [][]byte{nil, []byte("{"), []byte(`"text"`), make([]byte, secrets.MaxValueSize+1)} {
		if _, err := parseOAuthRecord(b); !errors.Is(err, errOAuthRecord) {
			t.Errorf("%.10q: %v", b, err)
		}
	}
}

func TestParseChallenge(t *testing.T) {
	prm := "https://mcp.example.test/.well-known/oauth-protected-resource"
	for _, tc := range []struct {
		values   []string
		metadata string
		scopes   []string
	}{
		{[]string{`Bearer resource_metadata="` + prm + `", scope="a b a"`}, prm, []string{"a", "b"}},
		{[]string{`Basic realm="x"`, `Bearer scope="s"`}, "", []string{"s"}},
		{[]string{`Basic realm="x", Bearer resource_metadata="` + prm + `"`}, prm, nil},
		{[]string{`Bearer resource_metadata="http://mcp.example.test/prm"`}, "", nil},
		{[]string{`Bearer resource_metadata="`}, "", nil},
		{[]string{`Basic realm="x"`}, "", nil},
		{nil, "", nil},
	} {
		got := parseChallenge(tc.values)
		if got.metadata != tc.metadata || !slices.Equal(got.scopes, tc.scopes) {
			t.Errorf("%q: %+v", tc.values, got)
		}
	}
}

func TestParseResourceMetadata(t *testing.T) {
	server, _ := url.Parse("https://mcp.example.test/v1/mcp")
	doc := func(res string, servers ...string) []byte {
		b, _ := json.Marshal(map[string]any{"resource": res, "authorization_servers": servers, "scopes_supported": []string{"a", "a", "b c"}})
		return b
	}
	as := "https://as.example.test"
	for _, tc := range []struct {
		name string
		body []byte
		want string
	}{
		{"same URL", doc("https://mcp.example.test/v1/mcp", as), as},
		{"parent", doc("https://mcp.example.test/v1", as), as},
		{"root", doc("https://mcp.example.test", as), as},
		{"upper case host and port", doc("https://MCP.example.test:443/v1/mcp/", as), as},
		{"second server", doc("https://mcp.example.test/v1/mcp", "http://as.example.test", as+"?x=1", as+"/b"), as + "/b"},
		{"other origin", doc("https://other.example.test/v1/mcp", as), ""},
		{"other port", doc("https://mcp.example.test:8443/v1/mcp", as), ""},
		{"sibling", doc("https://mcp.example.test/v2", as), ""},
		{"prefix of a segment", doc("https://mcp.example.test/v1/mc", as), ""},
		{"query", doc("https://mcp.example.test/v1/mcp?x=1", as), ""},
		{"no server", doc("https://mcp.example.test/v1/mcp"), ""},
		{"not JSON", []byte("<html>"), ""},
	} {
		prm, err := parseResourceMetadata(tc.body, server)
		switch {
		case tc.want == "" && err == nil:
			t.Errorf("%s: no error", tc.name)
		case tc.want != "" && (err != nil || prm.authServer != tc.want || !slices.Equal(prm.scopes, []string{"a"})):
			t.Errorf("%s: %+v %v", tc.name, prm, err)
		}
	}
}

func TestParseServerMetadata(t *testing.T) {
	issuer := "https://as.example.test"
	base := func() map[string]any {
		return map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token",
			"code_challenge_methods_supported": []string{"S256"}}
	}
	errAny := errors.New("any error")
	for _, tc := range []struct {
		name string
		edit func(m map[string]any)
		want error
	}{
		{"minimal", func(map[string]any) {}, nil},
		{"issuer with a slash", func(m map[string]any) { m["issuer"] = issuer + "/" }, nil},
		{"other issuer", func(m map[string]any) { m["issuer"] = "https://evil.example.test" }, errOAuthIssuer},
		{"no issuer", func(m map[string]any) { delete(m, "issuer") }, errOAuthIssuer},
		{"plain PKCE", func(m map[string]any) { m["code_challenge_methods_supported"] = []string{"plain"} }, errOAuthPKCE},
		{"no PKCE", func(m map[string]any) { delete(m, "code_challenge_methods_supported") }, errOAuthPKCE},
		{"no code flow", func(m map[string]any) { m["response_types_supported"] = []string{"token"} }, errOAuthCodeFlow},
		{"http token endpoint", func(m map[string]any) { m["token_endpoint"] = "http://as.example.test/token" }, errAny},
		{"bad registration", func(m map[string]any) { m["registration_endpoint"] = "javascript:x" }, errAny},
		{"bad revocation", func(m map[string]any) { m["revocation_endpoint"] = "http://x" }, nil},
	} {
		m := base()
		tc.edit(m)
		b, _ := json.Marshal(m)
		meta, err := parseServerMetadata(b, issuer)
		switch {
		case tc.want == nil && err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.want == nil && (meta.token != issuer+"/token" || meta.revocation != ""):
			t.Errorf("%s: %+v", tc.name, meta)
		case tc.want == errAny && err == nil:
			t.Errorf("%s: no error", tc.name)
		case tc.want != nil && tc.want != errAny && !errors.Is(err, tc.want):
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
	m := base()
	m["scopes_supported"] = []string{"a", "offline_access"}
	m["authorization_response_iss_parameter_supported"] = true
	m["client_id_metadata_document_supported"] = true
	b, _ := json.Marshal(m)
	if meta, err := parseServerMetadata(b, issuer); err != nil || !meta.offline || !meta.issParam || !meta.document {
		t.Errorf("flags %+v %v", meta, err)
	}
}

func TestParseRegistration(t *testing.T) {
	for _, tc := range []struct {
		body   string
		auth   string
		secret bool
	}{
		{`{"client_id":"a"}`, oauthAuthNone, false},
		{`{"client_id":"a","token_endpoint_auth_method":"none","client_secret":"s"}`, oauthAuthNone, false},
		{`{"client_id":"a","client_secret":"s"}`, oauthAuthBasic, true},
		{`{"client_id":"a","client_secret":"s","token_endpoint_auth_method":"client_secret_post"}`, oauthAuthPost, true},
		{`{"client_id":"a","client_secret":"s","client_secret_expires_at":0}`, oauthAuthBasic, true},
		{`{"client_id":"a","token_endpoint_auth_method":"client_secret_basic"}`, "", false},
		{`{"client_id":"a","client_secret":"s","token_endpoint_auth_method":"private_key_jwt"}`, "", false},
		{`{"client_id":"a","client_secret":"s","client_secret_expires_at":-5}`, "", false},
		{`{"client_id":"a","client_secret":"s","client_secret_expires_at":1e300}`, "", false},
		{`{"client_id":""}`, "", false},
		{`{"client_id":"a b"}`, "", false},
		{`{"client_id":"a","client_secret":"s\u0000"}`, "", false},
		{`[]`, "", false},
	} {
		cl, err := parseRegistration([]byte(tc.body))
		switch {
		case tc.auth == "" && err == nil:
			t.Errorf("%s: no error", tc.body)
		case tc.auth != "" && (err != nil || cl.auth != tc.auth || (cl.secret != "") != tc.secret || cl.kind != oauthRegDynamic):
			t.Errorf("%s: %+v %v", tc.body, cl, err)
		}
	}
	if _, err := parseRegistration(make([]byte, maxOAuthRegistration+1)); err == nil {
		t.Error("a large answer was taken")
	}
}

func TestParseAnswers(t *testing.T) {
	for _, tc := range []struct {
		in          string
		code, state string
		iss, err    string
		ok          bool
	}{
		{"http://127.0.0.1:4000/callback?code=c1&state=s1", "c1", "s1", "", "", true},
		{"http://127.0.0.1:4000/callback?code=c1&state=s1&iss=https%3A%2F%2Fas.example.test", "c1", "s1", "https://as.example.test", "", true},
		{"?code=c1&state=s1", "c1", "s1", "", "", true},
		{"code=c1&state=s1&session_state=x", "c1", "s1", "", "", true},
		{"c1#s1", "c1", "s1", "", "", true},
		{"  c1#s1\r\n", "c1", "s1", "", "", true},
		{"error=access_denied&state=s1&error_description=no+way", "", "s1", "", "access_denied", true},
		{"c1#s1#s2", "", "", "", "", false},
		{"c1", "", "", "", "", false},
		{"#s1", "", "", "", "", false},
		{"code=c1", "", "", "", "", false},
		{"code=c1&code=c2&state=s1", "", "", "", "", false},
		{"code=c%0A1&state=s1", "", "", "", "", false},
		{"state=s1", "", "", "", "", false},
		{"http://[::1", "", "", "", "", false},
		{"c\xff#s1", "", "", "", "", false},
	} {
		a, err := parseManualAnswer(tc.in)
		if tc.ok != (err == nil) || a.code != tc.code || a.state != tc.state || a.iss != tc.iss || a.errCode != tc.err {
			t.Errorf("%q: %+v %v", tc.in, a, err)
		}
		if err != nil && !errors.Is(err, oauth.ErrManualCode) {
			t.Errorf("%q: error %v", tc.in, err)
		}
	}
	if _, err := parseCallbackQuery(strings.Repeat("a", oauth.MaxCallbackQuery+1)); !errors.Is(err, errOAuthQuery) {
		t.Errorf("long query: %v", err)
	}
	many := make([]string, maxOAuthParams+1)
	for i := range many {
		many[i] = "p" + strconv.Itoa(i) + "=1"
	}
	if _, err := parseCallbackQuery(strings.Join(many, "&")); !errors.Is(err, errOAuthQuery) {
		t.Errorf("many parameters: %v", err)
	}
}

func TestServiceLogin(t *testing.T) {
	as := newTestAS(t)
	ot := newOAuthTest(t, as, nil)
	h := newServiceHarness(t, func(opts *ServiceOptions) { opts.OAuth = ot.o })
	ctx := context.Background()
	notes := as.server("notes", mcpdef.Auth{})
	keyed := def("keyed")
	keyed.Auth = mcpdef.Auth{Secret: "key"}
	for _, d := range []mcpdef.Server{notes, keyed} {
		if _, err := h.svc.Put(d); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := h.svc.LoginServer("global", "none"); !errors.Is(err, mcpdef.ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := h.svc.LoginServer("global", "keyed"); !errors.Is(err, mcpdef.ErrInvalid) {
		t.Errorf("secret auth: %v", err)
	}
	if err := h.svc.DeleteLogin(ctx, "global", "none"); !errors.Is(err, mcpdef.ErrNotFound) {
		t.Errorf("delete unknown: %v", err)
	}
	if got, err := h.svc.LoginServer("global", "notes"); err != nil || got.Key() != "global/notes" {
		t.Errorf("login server %+v %v", got, err)
	}

	info, results, err := h.svc.StartLogin(ctx, "global", "notes", oauth.LoginManual, "op-1")
	if ot.note(err) != nil {
		t.Fatal(err)
	}
	redirect, ans := as.authorize(info.AuthorizeURL)
	if err := ot.note(h.svc.SubmitLoginCode("op-1", redirect+"?"+ans.Encode())); err != nil {
		t.Fatal(err)
	}
	if err := ot.result(results); err != nil {
		t.Fatal(err)
	}
	list, err := h.svc.List("global", "")
	if err != nil {
		t.Fatal(err)
	}
	states := h.svc.AuthStates(list)
	for i, d := range list {
		if d.Name == "notes" && states[i] != AuthOAuth {
			t.Errorf("auth state %q", states[i])
		}
	}
	// DELETE .../login removes the record.
	if err := h.svc.DeleteLogin(ctx, "global", "notes"); err != nil {
		t.Fatal(err)
	}
	if rec := ot.record(notes); rec != nil {
		t.Errorf("record %#v", rec)
	}
	// The removal of the definition removes its login.
	if err := ot.login(notes, "op-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.Remove(ctx, "global", "notes"); err != nil {
		t.Fatal(err)
	}
	if rec := ot.record(notes); rec != nil {
		t.Errorf("record after the removal %#v", rec)
	}

	// A definition that waits for approval has no login.
	waits := as.server("waits", mcpdef.Auth{})
	waits.Source = mcpdef.SourceEnv
	waits.Approved = false
	if _, err := h.svc.Put(waits); err != nil {
		t.Fatal(err)
	}
	if d, err := h.svc.Get("global", "waits"); err == nil && !d.Approved {
		if _, err := h.svc.LoginServer("global", "waits"); !errors.Is(err, ErrNotApproved) {
			t.Errorf("not approved: %v", err)
		}
	}

	// A Service with no OAuth.
	plain := newServiceHarness(t, nil)
	if _, err := plain.svc.Put(notes); err != nil {
		t.Fatal(err)
	}
	if _, _, err := plain.svc.StartLogin(ctx, "global", "notes", oauth.LoginBrowser, "op-3"); !errors.Is(err, ErrOAuthUnavailable) {
		t.Errorf("no OAuth: %v", err)
	}
	if err := plain.svc.SubmitLoginCode("op-3", "c#s"); !errors.Is(err, ErrOAuthUnavailable) {
		t.Errorf("no OAuth: %v", err)
	}
	if err := plain.svc.DeleteLogin(ctx, "global", "notes"); err != nil {
		t.Errorf("delete with no OAuth: %v", err)
	}
}

func FuzzOAuthChallenge(f *testing.F) {
	f.Add(`Bearer resource_metadata="https://mcp.example.test/.well-known/oauth-protected-resource", scope="a b"`)
	f.Add(`Basic realm="x", Bearer scope="s"`)
	f.Add(`Bearer resource_metadata="`)
	f.Fuzz(func(t *testing.T, s string) {
		ch := parseChallenge([]string{s})
		if ch.metadata != "" && !validOAuthURL(ch.metadata) {
			t.Errorf("metadata URL %q", ch.metadata)
		}
		if len(ch.scopes) > mcpdef.MaxOAuthScopes {
			t.Errorf("%d scopes", len(ch.scopes))
		}
		for _, sc := range ch.scopes {
			if !validScope(sc) {
				t.Errorf("scope %q", sc)
			}
		}
	})
}

func FuzzOAuthMetadata(f *testing.F) {
	f.Add([]byte(`{"resource":"https://mcp.example.test/mcp","authorization_servers":["https://as.example.test"]}`))
	f.Add([]byte(`{"issuer":"https://as.example.test","authorization_endpoint":"https://as.example.test/a",` +
		`"token_endpoint":"https://as.example.test/t","code_challenge_methods_supported":["S256"]}`))
	f.Add([]byte(`{"client_id":"a","client_secret":"s","token_endpoint_auth_method":"client_secret_post"}`))
	server, _ := url.Parse("https://mcp.example.test/mcp")
	f.Fuzz(func(t *testing.T, b []byte) {
		if prm, err := parseResourceMetadata(b, server); err == nil {
			res, err := url.Parse(prm.resource)
			if err != nil || !resourceMatches(res, server) || !validOAuthURL(prm.authServer) {
				t.Errorf("metadata %+v", prm)
			}
		}
		if meta, err := parseServerMetadata(b, "https://as.example.test"); err == nil {
			if !validOAuthURL(meta.authorize) || !validOAuthURL(meta.token) || !sameIssuer(meta.issuer, "https://as.example.test") ||
				(meta.registration != "" && !validOAuthURL(meta.registration)) {
				t.Errorf("metadata %+v", meta)
			}
		}
		if cl, err := parseRegistration(b); err == nil {
			if cl.id == "" || !oauthVisible(cl.id) || (cl.auth != oauthAuthNone && cl.secret == "") ||
				(cl.auth == oauthAuthNone && cl.secret != "") {
				t.Errorf("client %+v", cl)
			}
		}
	})
}

func FuzzOAuthAnswer(f *testing.F) {
	f.Add("http://127.0.0.1:4000/callback?code=c1&state=s1&iss=https%3A%2F%2Fas.example.test")
	f.Add("?code=c1&state=s1")
	f.Add("c1#s1")
	f.Add("error=access_denied&state=s1")
	f.Fuzz(func(t *testing.T, s string) {
		a, err := parseManualAnswer(s)
		if err != nil {
			if !errors.Is(err, oauth.ErrManualCode) || err.Error() != errOAuthManual.Error() {
				t.Errorf("error %v", err)
			}
		} else if a.state == "" || (a.code == "" && a.errCode == "") || !oauthVisible(a.code) || !oauthVisible(a.state) {
			t.Errorf("answer %+v", a)
		}
		if a, err := parseCallbackQuery(s); err == nil {
			if len(a.code) > maxOAuthCode || len(a.state) > maxOAuthState || !oauthVisible(a.code+a.state+a.iss+a.errCode) {
				t.Errorf("query answer %+v", a)
			}
		} else if !errors.Is(err, errOAuthQuery) {
			t.Errorf("query error %v", err)
		}
	})
}

func FuzzOAuthRecord(f *testing.F) {
	good, _ := json.Marshal(oauthRecord{Version: 1, ServerURL: "https://mcp.example.test/mcp", Issuer: "https://as.example.test",
		TokenEndpoint: "https://as.example.test/token", Registration: oauthRegDynamic, ClientID: "dyn-1",
		TokenAuth: oauthAuthNone, RedirectURI: "http://127.0.0.1:4000/callback", AccessToken: "access-token-1"})
	f.Add(good)
	f.Add([]byte(`{"version":1}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := parseOAuthRecord(b)
		if err != nil {
			if !errors.Is(err, errOAuthRecord) {
				t.Errorf("error %v", err)
			}
			return
		}
		out, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseOAuthRecord(out); err != nil {
			t.Errorf("round trip: %v", err)
		}
	})
}
