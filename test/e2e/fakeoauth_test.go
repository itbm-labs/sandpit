//go:build e2e

package e2e

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/oauth"
)

// The accounts of the logins that FakeOAuth gives.
const (
	fakeClaudeEmail   = "e2e-claude@example.com"
	fakeClaudeAccount = "e2e-claude-account-uuid"
	fakeClaudeOrg     = "e2e-claude-org-uuid"
	fakeClaudeOrgName = "E2E Organisation"
	fakeCodexEmail    = "e2e-codex@example.com"
	fakeCodexAccount  = "e2e-chatgpt-account-id"
	fakeCodexUser     = "e2e-chatgpt-user-id"
	fakeCodexPlan     = "plus"
	fakeGeminiEmail   = "e2e-gemini@example.com"
)

// googleTokenInfoURL is the token information endpoint of Google. Gemini
// CLI sends its access token there to check it.
const googleTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo"

// The counters of FakeOAuth (see FakeOAuth.Count).
const (
	// countAuthorize: authorize requests that got a code.
	countAuthorize = "authorize"
	// countExchange: code exchanges that got tokens.
	countExchange = "exchange"
	// countRefresh: refreshes that got new tokens.
	countRefresh = "refresh"
	// countTokenExchange: token exchanges (RFC 8693). The gateway refuses
	// them, so this counter must stay at zero.
	countTokenExchange = "token-exchange"
	// countDeviceCode: device logins that got a user code.
	countDeviceCode = "device-code"
	// countRevoke: revoke requests.
	countRevoke = "revoke"
	// countProfile: profile requests with a valid access token.
	countProfile = "profile"
	// countAPI: API requests with a valid access token.
	countAPI = "api"
	// countTokenInfo: token information requests of Google with a valid
	// access token.
	countTokenInfo = "tokeninfo"
	// countUnauthorised: API and profile requests with no valid access
	// token.
	countUnauthorised = "api-unauthorised"
	// countCreateKey: requests to the endpoint that makes an API key. The
	// gateway blocks them, so this counter must stay at zero.
	countCreateKey = "create-key"
)

// FakeOAuth is a fake of the OAuth servers and the API hosts of the
// providers anthropic, openai and google. It serves the hosts of the
// built-in providers of package oauth on a FakeNet (see FakeNet.Handle),
// so that the logins of the daemon and of the guests go to it:
//
//   - The authorize endpoints check the parameters strictly: the client
//     ID, response_type, the S256 code challenge, the state value, the
//     scopes, the extra parameters of the agent and the redirect URI. They
//     answer with a redirect to the redirect URI with a new code.
//   - The manual redirect page of anthropic shows CODE#STATE. The manual
//     page of google is not on FakeNet: a test reads the code from the
//     redirect.
//   - The token endpoints take only the encodings and the client secret
//     of the provider. A code works one time, with the same redirect URI
//     and the right PKCE verifier. An anthropic code exchange must send
//     the state value. A refresh rotates the tokens: the old refresh token
//     and the old access token stop working, and a second use of the old
//     refresh token gets invalid_grant. A google refresh gives only a new
//     access token: the refresh token stays the same, as at Google.
//   - The device endpoints of openai give a user code. The token poll
//     answers 403 until the test calls ApproveDevice.
//   - The revoke endpoint of openai ends the login of the token.
//   - The profile endpoint, the token information endpoint of google and
//     the API hosts (api.anthropic.com, chatgpt.com, cloudcode-pa and
//     oauth2.googleapis.com) take only a current access token.
//
// FakeOAuth keeps the tokens, the codes and the PKCE verifiers that it
// saw (see Secrets), and the state values and user codes (see Shown). A
// test must not write them to the test log. The error messages of
// FakeOAuth (see Errors) have no secret value.
type FakeOAuth struct {
	providers map[string]oauth.Provider

	mu        sync.Mutex
	expiresIn int64
	codes     map[string]*fakeCode
	access    map[string]*fakeLogin
	refresh   map[string]*fakeLogin
	devices   map[string]*fakeDevice
	logins    []*fakeLogin
	counts    map[string]int
	secrets   []string
	shown     []string
	states    []string
	errs      []string
	uses      []fakeUse
	revokes   []fakeRevoke
}

// fakeCode is an authorisation code that the fake gave.
type fakeCode struct {
	provider    string
	challenge   string
	redirectURI string
	state       string
	scopes      []string
	used        bool
}

// fakeLogin is one login: its current tokens and its generation. The
// first tokens are generation 1, and each refresh adds 1.
type fakeLogin struct {
	n        int
	provider string
	scopes   []string
	gen      int
	access   string
	refresh  string
	ended    bool
}

// fakeDevice is a device login of openai.
type fakeDevice struct {
	id       string
	userCode string
	approved bool
	done     bool
}

// fakeUse is an API or profile request with a valid access token: the
// provider, the number of the login (from 1) and the generation of the
// token.
type fakeUse struct {
	Provider string
	Login    int
	Gen      int
	Host     string
	Path     string
}

// fakeRevoke is a revoke request.
type fakeRevoke struct {
	// Kind is "refresh" or "access" for a current token of a login, and
	// "unknown" for another value.
	Kind string
	// Login is the number of the login of the token, or 0.
	Login    int
	Hint     string
	ClientID string
	Encoding string
}

// NewFakeOAuth makes a FakeOAuth and serves its hosts on f. The access
// tokens expire after expiresIn seconds.
func NewFakeOAuth(t testing.TB, f *FakeNet, expiresIn int64) *FakeOAuth {
	t.Helper()
	o := &FakeOAuth{
		providers: map[string]oauth.Provider{},
		expiresIn: expiresIn,
		codes:     map[string]*fakeCode{},
		access:    map[string]*fakeLogin{},
		refresh:   map[string]*fakeLogin{},
		devices:   map[string]*fakeDevice{},
		counts:    map[string]int{},
	}
	for _, name := range []string{oauth.ProviderAnthropic, oauth.ProviderOpenAI, oauth.ProviderGoogle} {
		p, ok := oauth.LookupProvider(name)
		if !ok {
			t.Fatalf("package oauth has no provider %s", name)
		}
		o.providers[name] = p
	}
	for _, h := range []string{
		"claude.com", "platform.claude.com", "console.anthropic.com", "auth.openai.com", "api.anthropic.com", "chatgpt.com",
		"accounts.google.com", "oauth2.googleapis.com", "cloudcode-pa.googleapis.com",
	} {
		f.Handle(h, http.HandlerFunc(o.serve))
	}
	return o
}

// SetExpiresIn sets the lifetime in seconds of the next access tokens.
func (o *FakeOAuth) SetExpiresIn(s int64) {
	o.mu.Lock()
	o.expiresIn = s
	o.mu.Unlock()
}

// Count returns the value of a counter (countAuthorize and the others).
func (o *FakeOAuth) Count(name string) int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.counts[name]
}

// Secrets returns the tokens, the codes, the PKCE verifiers and the device
// IDs that the fake gave or got. No output, log, record or event of
// Sandpit may contain one, and no guest may get a token.
func (o *FakeOAuth) Secrets() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.secrets)
}

// Shown returns the state values and the user codes. The CLI shows them
// to the user, but no log, record or event of the daemon may contain one.
func (o *FakeOAuth) Shown() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.shown)
}

// States returns the state values of the authorize requests that got a
// code. The CLI shows them only in a login URL.
func (o *FakeOAuth) States() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.states)
}

// Errors returns the protocol errors that the fake found, for example a
// code exchange in the wrong encoding. The texts have no secret value.
func (o *FakeOAuth) Errors() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.errs)
}

// Uses returns the API and profile requests with a valid access token.
func (o *FakeOAuth) Uses() []fakeUse {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.uses)
}

// Revokes returns the revoke requests.
func (o *FakeOAuth) Revokes() []fakeRevoke {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.revokes)
}

// LastLogin returns the number and the current generation of the last
// login of the provider, or zeros.
func (o *FakeOAuth) LastLogin(provider string) (n, gen int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i := len(o.logins) - 1; i >= 0; i-- {
		if l := o.logins[i]; l.provider == provider {
			return l.n, l.gen
		}
	}
	return 0, 0
}

// ApproveDevice approves the device login with the user code, as a user
// who types the code on the page. It returns false when no device login
// has the code.
func (o *FakeOAuth) ApproveDevice(userCode string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, d := range o.devices {
		if d.userCode == userCode && !d.done {
			d.approved = true
			return true
		}
	}
	return false
}

// fail records a protocol error. msg must have no secret value.
func (o *FakeOAuth) fail(msg string) {
	o.mu.Lock()
	o.errs = append(o.errs, msg)
	o.mu.Unlock()
}

// newValue returns prefix and n random bytes in hex.
func newValue(prefix string, n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// serve sends a request to the handler of its host and path.
func (o *FakeOAuth) serve(w http.ResponseWriter, r *http.Request) {
	host, path := requestHost(r), r.URL.Path
	ant, oai := o.providers[oauth.ProviderAnthropic], o.providers[oauth.ProviderOpenAI]
	goo := o.providers[oauth.ProviderGoogle]
	full := "https://" + host + path
	switch {
	case r.Method == http.MethodGet && slices.Contains(ant.AuthorizeURLs, full):
		o.authorize(w, r, ant)
	case r.Method == http.MethodGet && slices.Contains(oai.AuthorizeURLs, full):
		o.authorize(w, r, oai)
	case r.Method == http.MethodGet && slices.Contains(goo.AuthorizeURLs, full):
		o.authorize(w, r, goo)
	case r.Method == http.MethodGet && full == ant.ManualRedirectURL:
		o.manualPage(w, r)
	case slices.Contains(ant.TokenURLs, full):
		o.token(w, r, ant)
	case slices.Contains(oai.TokenURLs, full):
		o.token(w, r, oai)
	case slices.Contains(goo.TokenURLs, full):
		o.token(w, r, goo)
	case full == googleTokenInfoURL:
		o.tokenInfo(w, r, goo)
	case full == oai.Device.UserCodeURL:
		o.deviceCode(w, r, oai)
	case full == oai.Device.TokenURL:
		o.devicePoll(w, r)
	case r.Method == http.MethodGet && full == oai.Device.VerificationURL:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, "<html><body>Type the code that the CLI shows.</body></html>")
	case full == oai.RevokeURL:
		o.revoke(w, r, oai)
	case full == ant.ProfileURL:
		o.api(w, r, ant, true)
	case slices.ContainsFunc(ant.Blocked, func(e oauth.Endpoint) bool { return e.Match(r.Method, host, path) }):
		o.mu.Lock()
		o.counts[countCreateKey]++
		o.mu.Unlock()
		o.fail("the endpoint that makes an API key got a request: the gateway must block it")
		jsonAnswer(w, http.StatusInternalServerError, map[string]any{"error": "e2e: this request must not reach the provider"})
	case slices.Contains(ant.APIHosts, host):
		o.api(w, r, ant, false)
	case slices.Contains(oai.APIHosts, host):
		o.api(w, r, oai, false)
	case slices.Contains(goo.APIHosts, host):
		o.api(w, r, goo, false)
	default:
		jsonAnswer(w, http.StatusNotFound, map[string]any{"error": "not_found"})
	}
}

// jsonAnswer writes v as a JSON answer.
func jsonAnswer(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// tokenError writes an OAuth error answer.
func tokenError(w http.ResponseWriter, status int, code, desc string) {
	jsonAnswer(w, status, map[string]any{"error": code, "error_description": desc})
}

// authorize serves an authorize endpoint of p. It answers a request that
// breaks a rule with status 400 and records the error.
func (o *FakeOAuth) authorize(w http.ResponseWriter, r *http.Request, p oauth.Provider) {
	bad := func(what string) {
		o.fail(p.Name + " authorize: " + what)
		http.Error(w, "e2e: the authorize request is not valid: "+what, http.StatusBadRequest)
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		bad("the query does not parse")
		return
	}
	for k, v := range q {
		switch {
		case !slices.Contains(p.AuthorizeParams, k):
			bad("unknown parameter " + strconv.Quote(cleanName(k)))
			return
		case len(v) != 1:
			bad("parameter " + k + " comes more than one time")
			return
		}
	}
	for k, v := range p.AuthorizeExtra {
		if q.Get(k) != v {
			bad("parameter " + k + " does not have the value of the agent")
			return
		}
	}
	switch {
	case q.Get("client_id") != p.ClientID:
		bad("client_id is not the client of the agent")
		return
	case q.Get("response_type") != "code":
		bad("response_type is not code")
		return
	case q.Get("code_challenge_method") != "S256":
		bad("code_challenge_method is not S256")
		return
	case len(q.Get("code_challenge")) != 43:
		bad("code_challenge is not an S256 challenge")
		return
	case q.Get("state") == "":
		bad("state is missing")
		return
	}
	scopes := strings.Fields(q.Get("scope"))
	if len(scopes) == 0 {
		bad("scope is missing")
		return
	}
	for _, s := range scopes {
		if !slices.Contains(p.Scopes, s) {
			bad("scope " + strconv.Quote(cleanName(s)) + " is not a scope of the agent")
			return
		}
	}
	redirect := q.Get("redirect_uri")
	if !(p.ManualRedirectURL != "" && redirect == p.ManualRedirectURL) && !loopbackRedirect(p, redirect) {
		bad("redirect_uri is not the manual URL or a loopback URL of the agent")
		return
	}
	code := newValue("e2e-code-", 24)
	o.mu.Lock()
	o.codes[code] = &fakeCode{
		provider:    p.Name,
		challenge:   q.Get("code_challenge"),
		redirectURI: redirect,
		state:       q.Get("state"),
		scopes:      scopes,
	}
	o.counts[countAuthorize]++
	o.secrets = append(o.secrets, code)
	o.shown = append(o.shown, q.Get("state"))
	o.states = append(o.states, q.Get("state"))
	o.mu.Unlock()
	back := url.Values{"code": {code}, "state": {q.Get("state")}}
	http.Redirect(w, r, redirect+"?"+back.Encode(), http.StatusFound)
}

// loopbackRedirect tells if s is a loopback redirect URI of p:
// http://HOST:PORT/PATH with a loopback host and a redirect path of p.
func loopbackRedirect(p oauth.Provider, s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" || u.RawQuery != "" || u.User != nil {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
	default:
		return false
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return false
	}
	if len(p.LoopbackPorts) > 0 && !slices.Contains(p.LoopbackPorts, uint16(port)) {
		return false
	}
	return slices.Contains(p.RedirectPaths, u.Path)
}

// cleanName returns s with at most 40 characters, for an error message.
func cleanName(s string) string {
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

// manualPage serves the manual redirect page of anthropic: it shows the
// code and the state value as CODE#STATE.
func (o *FakeOAuth) manualPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("code") == "" || q.Get("state") == "" {
		o.fail("anthropic manual page: the redirect has no code or no state")
		http.Error(w, "e2e: no code", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprint(w, q.Get("code")+"#"+q.Get("state"))
}

// token serves a token endpoint of p.
func (o *FakeOAuth) token(w http.ResponseWriter, r *http.Request, p oauth.Provider) {
	if r.Method != http.MethodPost {
		o.fail(p.Name + " token: the method is not POST")
		tokenError(w, http.StatusMethodNotAllowed, "invalid_request", "POST only")
		return
	}
	body, err := readBody(r)
	if err != nil {
		o.fail(p.Name + " token: the body is too large")
		tokenError(w, http.StatusBadRequest, "invalid_request", "the body is too large")
		return
	}
	req, err := oauth.ParseTokenRequest(r.Header.Get("Content-Type"), body)
	if err != nil {
		o.fail(p.Name + " token: " + err.Error())
		tokenError(w, http.StatusBadRequest, "invalid_request", "the body is not valid")
		return
	}
	if req.CodeVerifier != "" {
		o.mu.Lock()
		o.secrets = append(o.secrets, req.CodeVerifier)
		o.mu.Unlock()
	}
	switch req.GrantType {
	case oauth.GrantAuthorizationCode:
		o.exchange(w, p, req)
	case oauth.GrantRefreshToken:
		o.refreshTokens(w, p, req)
	case oauth.GrantTokenExchange:
		o.mu.Lock()
		o.counts[countTokenExchange]++
		o.mu.Unlock()
		o.fail(p.Name + " token: a token exchange reached the provider: the gateway must refuse it")
		tokenError(w, http.StatusBadRequest, "invalid_request", "e2e: a token exchange must not reach the provider")
	default:
		o.fail(p.Name + " token: unknown grant type")
		tokenError(w, http.StatusBadRequest, "unsupported_grant_type", "unknown grant type")
	}
}

// readBody reads a request body of at most oauth.MaxTokenRequest bytes.
// FakeNet read the whole body before it called the handler.
func readBody(r *http.Request) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, oauth.MaxTokenRequest+1))
	if err != nil || len(b) > oauth.MaxTokenRequest {
		return nil, oauth.ErrTooLarge
	}
	return b, nil
}

// exchange answers a code exchange.
func (o *FakeOAuth) exchange(w http.ResponseWriter, p oauth.Provider, req oauth.TokenRequest) {
	bad := func(status int, code, what string) {
		o.fail(p.Name + " code exchange: " + what)
		tokenError(w, status, code, what)
	}
	if req.Encoding != p.TokenEncoding {
		bad(http.StatusBadRequest, "invalid_request", "the encoding is "+req.Encoding+", want "+p.TokenEncoding)
		return
	}
	if req.ClientID != p.ClientID {
		bad(http.StatusUnauthorized, "invalid_client", "client_id is not the client of the agent")
		return
	}
	if req.ClientSecret != p.ClientSecret {
		bad(http.StatusUnauthorized, "invalid_client", "client_secret is not the secret of the client of the agent")
		return
	}
	o.mu.Lock()
	c := o.codes[req.Code]
	used := c != nil && c.used
	if c != nil {
		c.used = true
	}
	o.mu.Unlock()
	switch {
	case c == nil || c.provider != p.Name:
		bad(http.StatusBadRequest, "invalid_grant", "the code is not a code of the provider")
		return
	case used:
		bad(http.StatusBadRequest, "invalid_grant", "the code was used before")
		return
	case req.RedirectURI != c.redirectURI:
		bad(http.StatusBadRequest, "invalid_grant", "redirect_uri is not the redirect URI of the authorize request")
		return
	case !oauth.CheckPKCE(req.CodeVerifier, c.challenge):
		bad(http.StatusBadRequest, "invalid_grant", "the PKCE verifier does not match the challenge")
		return
	case p.Name == oauth.ProviderAnthropic && c.state != "" &&
		subtle.ConstantTimeCompare([]byte(req.State), []byte(c.state)) != 1:
		bad(http.StatusBadRequest, "invalid_grant", "the state value is not the state of the authorize request")
		return
	}
	o.mu.Lock()
	l := &fakeLogin{n: len(o.logins) + 1, provider: p.Name, scopes: c.scopes}
	o.logins = append(o.logins, l)
	o.counts[countExchange]++
	ans := o.issueLocked(p, l)
	o.mu.Unlock()
	jsonAnswer(w, http.StatusOK, ans)
}

// refreshTokens answers a refresh: it rotates the tokens of the login. A
// provider with NoRefreshRotation (google) keeps the refresh token.
func (o *FakeOAuth) refreshTokens(w http.ResponseWriter, p oauth.Provider, req oauth.TokenRequest) {
	bad := func(status int, code, what string) {
		o.fail(p.Name + " refresh: " + what)
		tokenError(w, status, code, what)
	}
	if req.Encoding != p.RefreshEncoding {
		bad(http.StatusBadRequest, "invalid_request", "the encoding is "+req.Encoding+", want "+p.RefreshEncoding)
		return
	}
	if req.ClientID != p.ClientID {
		bad(http.StatusUnauthorized, "invalid_client", "client_id is not the client of the agent")
		return
	}
	if req.ClientSecret != p.ClientSecret {
		bad(http.StatusUnauthorized, "invalid_client", "client_secret is not the secret of the client of the agent")
		return
	}
	for _, s := range strings.Fields(req.Scope) {
		if !slices.Contains(p.Scopes, s) && !slices.Contains(p.RefreshScopes, s) {
			bad(http.StatusBadRequest, "invalid_scope", "a scope is not a scope of the agent")
			return
		}
	}
	o.mu.Lock()
	l := o.refresh[req.RefreshToken]
	if l == nil || l.provider != p.Name || l.ended {
		o.mu.Unlock()
		bad(http.StatusBadRequest, "invalid_grant", "the refresh token is not a current refresh token")
		return
	}
	o.counts[countRefresh]++
	ans := o.issueLocked(p, l)
	o.mu.Unlock()
	jsonAnswer(w, http.StatusOK, ans)
}

// issueLocked gives the login l new tokens, and returns the answer of the
// token endpoint. The old tokens of l stop working. For a provider with
// NoRefreshRotation, a refresh keeps the refresh token, and the answer
// has no refresh token. The caller holds o.mu.
func (o *FakeOAuth) issueLocked(p oauth.Provider, l *fakeLogin) map[string]any {
	keep := p.NoRefreshRotation && l.refresh != ""
	delete(o.access, l.access)
	if !keep {
		delete(o.refresh, l.refresh)
	}
	l.gen++
	now := time.Now()
	ans := map[string]any{
		"token_type": "Bearer",
		"expires_in": o.expiresIn,
		"scope":      strings.Join(l.scopes, " "),
	}
	switch p.Name {
	case oauth.ProviderAnthropic:
		l.access = newValue("sk-ant-oat01-e2e", 32)
		l.refresh = newValue("sk-ant-ort01-e2e", 32)
		ans["account"] = map[string]any{"uuid": fakeClaudeAccount, "email_address": fakeClaudeEmail}
		ans["organization"] = map[string]any{"uuid": fakeClaudeOrg, "name": fakeClaudeOrgName}
	case oauth.ProviderGoogle:
		l.access = newValue("ya29.e2e", 32)
		if !keep {
			l.refresh = newValue("1//e2e", 32)
		}
		id, idSig := signJWT(map[string]any{
			"iss":            "https://accounts.google.com",
			"azp":            p.ClientID,
			"aud":            p.ClientID,
			"sub":            "e2e-google-user",
			"email":          fakeGeminiEmail,
			"email_verified": true,
			"iat":            now.Unix(),
			"exp":            now.Unix() + o.expiresIn,
		})
		o.secrets = append(o.secrets, id, idSig)
		ans["id_token"] = id
	default:
		var sig string
		l.access, sig = fakeJWT(p, now, o.expiresIn)
		o.secrets = append(o.secrets, sig)
		id, idSig := fakeJWT(p, now, o.expiresIn)
		o.secrets = append(o.secrets, id, idSig)
		l.refresh = newValue("rt_e2e", 32)
		ans["id_token"] = id
	}
	ans["access_token"] = l.access
	o.access[l.access] = l
	o.secrets = append(o.secrets, l.access)
	if !keep {
		ans["refresh_token"] = l.refresh
		o.refresh[l.refresh] = l
		o.secrets = append(o.secrets, l.refresh)
	}
	return ans
}

// fakeJWT returns a JSON Web Token of openai with the claims that Codex
// reads, and its signature part. The signature is random: no one checks
// it.
func fakeJWT(p oauth.Provider, now time.Time, expiresIn int64) (token, sig string) {
	return signJWT(map[string]any{
		"iss":   "https://auth.openai.com",
		"aud":   []string{p.ClientID},
		"sub":   "e2e-user",
		"iat":   now.Unix(),
		"exp":   now.Unix() + expiresIn,
		"jti":   newValue("", 16),
		"email": fakeCodexEmail,
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": fakeCodexAccount,
			"chatgpt_plan_type":  fakeCodexPlan,
			// Codex compares the user after a refresh. With no user, each
			// refresh counts as a change of the account, and Codex then
			// stops the requests that it makes while it starts.
			"chatgpt_user_id": fakeCodexUser,
		},
	})
}

// signJWT returns a JSON Web Token with the claims, and its signature
// part. The signature is random: no one checks it.
func signJWT(claims map[string]any) (token, sig string) {
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	header := enc(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "e2e"})
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	sig = base64.RawURLEncoding.EncodeToString(b)
	return header + "." + enc(claims) + "." + sig, sig
}

// deviceCode serves the user code endpoint of the device login.
func (o *FakeOAuth) deviceCode(w http.ResponseWriter, r *http.Request, p oauth.Provider) {
	var in struct {
		ClientID string `json:"client_id"`
	}
	if !jsonRequest(r) || json.NewDecoder(r.Body).Decode(&in) != nil {
		o.fail("openai device code: the request is not a JSON object")
		jsonAnswer(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	if in.ClientID != p.ClientID {
		o.fail("openai device code: client_id is not the client of the agent")
		jsonAnswer(w, http.StatusBadRequest, map[string]any{"error": "invalid_client"})
		return
	}
	d := &fakeDevice{id: newValue("e2e-device-", 16), userCode: strings.ToUpper(newValue("", 2) + "-" + newValue("", 2))}
	o.mu.Lock()
	o.devices[d.id] = d
	o.counts[countDeviceCode]++
	o.secrets = append(o.secrets, d.id)
	o.shown = append(o.shown, d.userCode)
	o.mu.Unlock()
	// Codex reads interval as a string. One second makes the test fast.
	jsonAnswer(w, http.StatusOK, map[string]any{"device_auth_id": d.id, "user_code": d.userCode, "interval": "1"})
}

// devicePoll serves the token poll of the device login.
func (o *FakeOAuth) devicePoll(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID       string `json:"device_auth_id"`
		UserCode string `json:"user_code"`
	}
	if !jsonRequest(r) || json.NewDecoder(r.Body).Decode(&in) != nil {
		o.fail("openai device poll: the request is not a JSON object")
		jsonAnswer(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	o.mu.Lock()
	d := o.devices[in.ID]
	switch {
	case d == nil || d.userCode != in.UserCode || d.done:
		o.mu.Unlock()
		o.fail("openai device poll: the device ID and the user code do not match a device login")
		jsonAnswer(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
		return
	case !d.approved:
		o.mu.Unlock()
		jsonAnswer(w, http.StatusForbidden, map[string]any{"error": "authorization_pending"})
		return
	}
	d.done = true
	p := o.providers[oauth.ProviderOpenAI]
	verifier, challenge := oauth.NewPKCE()
	code := newValue("e2e-code-", 24)
	o.codes[code] = &fakeCode{provider: p.Name, challenge: challenge, redirectURI: p.Device.RedirectURI, scopes: p.Scopes}
	o.secrets = append(o.secrets, code, verifier)
	o.mu.Unlock()
	jsonAnswer(w, http.StatusOK, map[string]any{"authorization_code": code, "code_challenge": challenge, "code_verifier": verifier})
}

// jsonRequest tells if the request has the content type application/json.
func jsonRequest(r *http.Request) bool {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mt == "application/json"
}

// revoke serves the revoke endpoint of openai: it ends the login of the
// token.
func (o *FakeOAuth) revoke(w http.ResponseWriter, r *http.Request, p oauth.Provider) {
	body, err := readBody(r)
	if err != nil {
		o.fail("openai revoke: the body is too large")
		jsonAnswer(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	params := map[string]string{}
	enc := ""
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	switch mt {
	case "application/json":
		enc = oauth.EncodingJSON
		var m map[string]any
		if json.Unmarshal(body, &m) == nil {
			for k, v := range m {
				if s, ok := v.(string); ok {
					params[k] = s
				}
			}
		}
	case "application/x-www-form-urlencoded":
		enc = oauth.EncodingForm
		if q, err := url.ParseQuery(string(body)); err == nil {
			for k := range q {
				params[k] = q.Get(k)
			}
		}
	default:
		o.fail("openai revoke: the content type is not JSON or a form")
	}
	for k := range params {
		if k != "token" && k != "token_type_hint" && k != "client_id" {
			o.fail("openai revoke: the request has the parameter " + strconv.Quote(cleanName(k)))
		}
	}
	rv := fakeRevoke{Kind: "unknown", Hint: params["token_type_hint"], ClientID: params["client_id"], Encoding: enc}
	o.mu.Lock()
	tok := params["token"]
	if l := o.refresh[tok]; l != nil {
		rv.Kind, rv.Login = "refresh", l.n
	} else if l := o.access[tok]; l != nil {
		rv.Kind, rv.Login = "access", l.n
	}
	if rv.Login > 0 {
		l := o.logins[rv.Login-1]
		l.ended = true
		delete(o.access, l.access)
		delete(o.refresh, l.refresh)
	}
	o.counts[countRevoke]++
	o.revokes = append(o.revokes, rv)
	o.mu.Unlock()
	jsonAnswer(w, http.StatusOK, map[string]any{})
}

// api serves an API host or the profile endpoint of p. Only a current
// access token of p works. The Anthropic API also wants the anthropic-beta
// value of an OAuth token.
func (o *FakeOAuth) api(w http.ResponseWriter, r *http.Request, p oauth.Provider, profile bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	o.mu.Lock()
	l := o.access[tok]
	if !ok || l == nil || l.provider != p.Name || l.ended {
		o.counts[countUnauthorised]++
		o.mu.Unlock()
		jsonAnswer(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"type": "authentication_error", "message": "invalid token"}})
		return
	}
	if p.Name == oauth.ProviderAnthropic && !slices.Contains(strings.Split(r.Header.Get("anthropic-beta"), ","), oauth.AnthropicBeta) {
		o.counts[countUnauthorised]++
		o.mu.Unlock()
		jsonAnswer(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"type": "authentication_error", "message": "OAuth authentication is currently not supported."}})
		return
	}
	if profile {
		o.counts[countProfile]++
	} else {
		o.counts[countAPI]++
	}
	o.uses = append(o.uses, fakeUse{Provider: p.Name, Login: l.n, Gen: l.gen, Host: requestHost(r), Path: r.URL.Path})
	o.mu.Unlock()
	if profile {
		jsonAnswer(w, http.StatusOK, map[string]any{
			"account":      map[string]any{"uuid": fakeClaudeAccount, "email": fakeClaudeEmail},
			"organization": map[string]any{"uuid": fakeClaudeOrg, "name": fakeClaudeOrgName},
		})
		return
	}
	jsonAnswer(w, http.StatusOK, map[string]any{"ok": true, "provider": p.Name})
}

// tokenInfo serves the token information endpoint of google, as Gemini
// CLI uses it: a POST with the access token in the Authorization header.
// Only a current access token of google works.
func (o *FakeOAuth) tokenInfo(w http.ResponseWriter, r *http.Request, p oauth.Provider) {
	if r.Method != http.MethodPost {
		o.fail("google tokeninfo: the method is not POST")
		jsonAnswer(w, http.StatusMethodNotAllowed, map[string]any{"error": "invalid_request"})
		return
	}
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	o.mu.Lock()
	l := o.access[tok]
	if !ok || l == nil || l.provider != p.Name || l.ended {
		o.counts[countUnauthorised]++
		o.mu.Unlock()
		jsonAnswer(w, http.StatusBadRequest, map[string]any{"error": "invalid_token", "error_description": "Invalid Value"})
		return
	}
	o.counts[countTokenInfo]++
	o.uses = append(o.uses, fakeUse{Provider: p.Name, Login: l.n, Gen: l.gen, Host: requestHost(r), Path: r.URL.Path})
	scopes := strings.Join(l.scopes, " ")
	expiresIn := o.expiresIn
	o.mu.Unlock()
	jsonAnswer(w, http.StatusOK, map[string]any{
		"azp":            p.ClientID,
		"aud":            p.ClientID,
		"sub":            "e2e-google-user",
		"scope":          scopes,
		"expires_in":     strconv.FormatInt(expiresIn, 10),
		"email":          fakeGeminiEmail,
		"email_verified": "true",
		"access_type":    "offline",
	})
}
