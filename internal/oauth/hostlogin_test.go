package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// The secrets of the host login tests. No log line, error text or page
// may show one of them.
const (
	hlAccess   = "sk-ant-oat01-HLREALACCESSHLREALACCESSHL"
	hlRefresh  = "sk-ant-ort01-HLREALREFRESHHLREALREFRESH"
	hlCodeMark = "HLCODE"
	hlDeviceID = "HLDEVICEIDHLDEVICEIDHLDEVICEID"
	hlUserCode = "HLUC-7Q2X"
)

// loginGrant is a code that the fake provider gave.
type loginGrant struct {
	challenge string
	redirect  string
	state     string
	used      bool
}

// loginServer is a fake OAuth provider: an authorize endpoint that sends
// the browser back to the redirect URI, a manual code page, a token
// endpoint that checks the code, the redirect URI, the PKCE verifier and
// the state value, and the device endpoints.
type loginServer struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	grants map[string]*loginGrant
	n      int
	// exchanges are the parameters of the code exchanges.
	exchanges []map[string]string
	encodings []string
	// tokenErr, when set, is the error code of each code exchange.
	tokenErr string
	// idToken, when set, is the ID token of the answer.
	idToken string
	// userCodeStatus, when set, is the status of the user code endpoint.
	userCodeStatus int
	// pollStatus are the statuses of the next polls of the device token
	// endpoint, before the user typed the code.
	pollStatus []int
	// approved tells that the user typed the user code.
	approved bool

	polls atomic.Int32
	// tokenGate, when not nil, holds each code exchange until it is
	// closed. tokenEntered gets a value when a code exchange comes.
	tokenGate    chan struct{}
	tokenEntered chan struct{}
}

func newLoginServer(t *testing.T) *loginServer {
	t.Helper()
	s := &loginServer{t: t, grants: map[string]*loginGrant{}, tokenEntered: make(chan struct{}, 16)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /oauth/authorize", s.authorize)
	mux.HandleFunc("GET /oauth/code/callback", s.manualPage)
	mux.HandleFunc("GET /authcode", s.codeOnlyPage)
	mux.HandleFunc("POST /v1/oauth/token", s.token)
	mux.HandleFunc("POST /oauth/token", s.token)
	mux.HandleFunc("POST /api/accounts/deviceauth/usercode", s.userCode)
	mux.HandleFunc("POST /api/accounts/deviceauth/token", s.devicePoll)
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// newCode returns a new code for the grant.
func (s *loginServer) newCode(g *loginGrant) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	code := fmt.Sprintf("%s%04dXXXXXXXXXXXX", hlCodeMark, s.n)
	s.grants[code] = g
	return code
}

func (s *loginServer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 ||
		q.Get("state") == "" || q.Get("redirect_uri") == "" || q.Get("client_id") == "" {
		http.Error(w, "bad authorize request", http.StatusBadRequest)
		return
	}
	code := s.newCode(&loginGrant{challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri"), state: q.Get("state")})
	u, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "bad redirect", http.StatusBadRequest)
		return
	}
	v := url.Values{"code": {code}, "state": {q.Get("state")}}
	u.RawQuery = v.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// manualPage shows the code of a manual login as CODE#STATE.
func (s *loginServer) manualPage(w http.ResponseWriter, r *http.Request) {
	_, _ = io.WriteString(w, r.URL.Query().Get("code")+"#"+r.URL.Query().Get("state")+"\n")
}

// codeOnlyPage shows only the code of a manual login, as the page of
// Google does.
func (s *loginServer) codeOnlyPage(w http.ResponseWriter, r *http.Request) {
	_, _ = io.WriteString(w, r.URL.Query().Get("code")+"\n")
}

func (s *loginServer) token(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, MaxTokenRequest))
	req, err := ParseTokenRequest(r.Header.Get("Content-Type"), body)
	w.Header().Set("Content-Type", ContentTypeJSON)
	if err != nil || req.GrantType != GrantAuthorizationCode {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(RenderTokenError("invalid_request", "bad request"))
		return
	}
	s.tokenEntered <- struct{}{}
	if s.tokenGate != nil {
		<-s.tokenGate
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exchanges = append(s.exchanges, req.Params)
	s.encodings = append(s.encodings, req.Encoding)
	g := s.grants[req.Code]
	switch {
	case s.tokenErr != "":
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(RenderTokenError(s.tokenErr, "the code "+req.Code+" is not valid"))
		return
	case g == nil || g.used || g.redirect != req.RedirectURI || !CheckPKCE(req.CodeVerifier, g.challenge):
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(RenderTokenError("invalid_grant", "bad code, redirect or verifier"))
		return
	case req.ClientID == mustProvider(s.t, ProviderAnthropic).ClientID && req.State != g.state:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(RenderTokenError("invalid_grant", "bad state"))
		return
	}
	g.used = true
	out := map[string]any{
		"access_token":  hlAccess,
		"refresh_token": hlRefresh,
		"token_type":    "Bearer",
		"expires_in":    3600,
		"scope":         "user:inference user:profile",
		"account":       map[string]any{"uuid": "acc-1", "email_address": "user@example.com"},
	}
	if s.idToken != "" {
		out["id_token"] = s.idToken
		delete(out, "account")
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (s *loginServer) userCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClientID string `json:"client_id"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req) != nil || req.ClientID != mustProvider(s.t, ProviderOpenAI).ClientID {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	status := s.userCodeStatus
	s.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	_, _ = io.WriteString(w, `{"device_auth_id":"`+hlDeviceID+`","user_code":"`+hlUserCode+`","interval":"1"}`)
}

func (s *loginServer) devicePoll(w http.ResponseWriter, r *http.Request) {
	s.polls.Add(1)
	var req struct {
		ID       string `json:"device_auth_id"`
		UserCode string `json:"user_code"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req) != nil || req.ID != hlDeviceID || req.UserCode != hlUserCode {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	if len(s.pollStatus) > 0 {
		status := s.pollStatus[0]
		s.pollStatus = s.pollStatus[1:]
		s.mu.Unlock()
		w.WriteHeader(status)
		return
	}
	approved := s.approved
	s.mu.Unlock()
	if !approved {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	verifier, challenge := NewPKCE()
	code := s.newCode(&loginGrant{challenge: challenge, redirect: s.srv.URL + "/deviceauth/callback"})
	_ = json.NewEncoder(w).Encode(map[string]string{
		"authorization_code": code, "code_challenge": challenge, "code_verifier": verifier,
	})
}

func (s *loginServer) approve() {
	s.mu.Lock()
	s.approved = true
	s.mu.Unlock()
}

func (s *loginServer) lastExchange(t *testing.T) (map[string]string, string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.exchanges) == 0 {
		t.Fatal("no code exchange")
	}
	return s.exchanges[len(s.exchanges)-1], s.encodings[len(s.encodings)-1]
}

// anthropic returns the anthropic provider with the URLs of the fake.
func (s *loginServer) anthropic() Provider {
	p := mustProvider(s.t, ProviderAnthropic)
	p.AuthorizeURLs = []string{s.srv.URL + "/oauth/authorize"}
	p.TokenURLs = []string{s.srv.URL + "/v1/oauth/token"}
	p.ManualRedirectURL = s.srv.URL + "/oauth/code/callback"
	return p
}

// google returns the google provider with the URLs of the fake. Its
// manual page shows only the code.
func (s *loginServer) google() Provider {
	p := mustProvider(s.t, ProviderGoogle)
	p.AuthorizeURLs = []string{s.srv.URL + "/oauth/authorize"}
	p.TokenURLs = []string{s.srv.URL + "/oauth/token"}
	p.ManualRedirectURL = s.srv.URL + "/authcode"
	return p
}

// openai returns the openai provider with the URLs of the fake and the
// fixed loopback ports.
func (s *loginServer) openai(ports []uint16) Provider {
	p := mustProvider(s.t, ProviderOpenAI)
	p.AuthorizeURLs = []string{s.srv.URL + "/oauth/authorize"}
	p.TokenURLs = []string{s.srv.URL + "/oauth/token"}
	p.LoopbackPorts = ports
	d := *p.Device
	d.UserCodeURL = s.srv.URL + "/api/accounts/deviceauth/usercode"
	d.TokenURL = s.srv.URL + "/api/accounts/deviceauth/token"
	d.VerificationURL = s.srv.URL + "/codex/device"
	d.RedirectURI = s.srv.URL + "/deviceauth/callback"
	p.Device = &d
	return p
}

// freePorts returns n loopback ports that were free a moment ago.
func freePorts(t *testing.T, n int) []uint16 {
	t.Helper()
	var lns []net.Listener
	var out []uint16
	for range n {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns = append(lns, ln)
		out = append(out, uint16(ln.Addr().(*net.TCPAddr).Port))
	}
	for _, ln := range lns {
		_ = ln.Close()
	}
	return out
}

// hostFixture is a Manager with a memory store, the fake provider and a
// log buffer.
type hostFixture struct {
	srv   *loginServer
	m     *Manager
	store secrets.Store
	logs  *logBuffer
	ports []uint16
}

func newHostFixture(t *testing.T, edit func(o *Options)) *hostFixture {
	t.Helper()
	fx := &hostFixture{srv: newLoginServer(t), store: secrets.NewMemory(), logs: &logBuffer{}, ports: freePorts(t, 2)}
	st, err := OpenState("")
	if err != nil {
		t.Fatal(err)
	}
	o := Options{
		Store:     fx.store,
		State:     st,
		Providers: ProviderList{fx.srv.anthropic(), fx.srv.openai(fx.ports), fx.srv.google()},
		Logger:    slog.New(slog.NewTextHandler(fx.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if edit != nil {
		edit(&o)
	}
	fx.m, err = NewManager(o)
	if err != nil {
		t.Fatal(err)
	}
	fx.m.pollUnit = 10 * time.Millisecond
	t.Cleanup(func() { fx.stopAll(t) })
	return fx
}

// stopAll cancels the logins that still run and waits for their ends.
func (fx *hostFixture) stopAll(t *testing.T) {
	fx.m.hostMu.Lock()
	var all []*hostLogin
	for _, l := range fx.m.hostLogins {
		l.cancel(ErrLoginCancelled)
		all = append(all, l)
	}
	fx.m.hostMu.Unlock()
	for _, l := range all {
		select {
		case <-l.done:
		case <-time.After(10 * time.Second):
			t.Errorf("the login %s did not end", l.info.ID)
		}
	}
}

// secretsOf returns the state value and the verifier of a running login.
func (fx *hostFixture) secretsOf(t *testing.T, id string) (state, verifier string) {
	t.Helper()
	fx.m.hostMu.Lock()
	defer fx.m.hostMu.Unlock()
	l := fx.m.hostLogins[id]
	if l == nil {
		t.Fatalf("no login %s", id)
	}
	return l.state, l.verifier
}

// checkLog fails when the log shows a secret of the tests.
func (fx *hostFixture) checkLog(t *testing.T, extra ...string) {
	t.Helper()
	checkHostClean(t, "the log", fx.logs.String(), extra...)
}

// stored returns the record of the scope and the service.
func (fx *hostFixture) stored(t *testing.T, scope, service string) Token {
	t.Helper()
	b, err := fx.store.Get(scope, service)
	if err != nil {
		t.Fatalf("no record in scope %s: %v", scope, err)
	}
	tok, err := ParseToken(b)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// checkHostClean fails when s shows a secret of the host login tests.
func checkHostClean(t *testing.T, what, s string, extra ...string) {
	t.Helper()
	for _, v := range append([]string{hlAccess, hlRefresh, hlCodeMark, hlDeviceID, hlUserCode}, extra...) {
		if v != "" && strings.Contains(s, v) {
			t.Errorf("%s shows a secret %q: %s", what, v, s)
		}
	}
}

// waitResult reads the result of a login, and checks that the channel
// then closes.
func waitResult(t *testing.T, ch <-chan LoginResult) LoginResult {
	t.Helper()
	select {
	case r, ok := <-ch:
		if !ok {
			t.Fatal("the result channel closed with no result")
		}
		select {
		case _, ok := <-ch:
			if ok {
				t.Fatal("the result channel gave two results")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the result channel did not close")
		}
		if r.Err != nil {
			checkHostClean(t, "the error", r.Err.Error())
		}
		return r
	case <-time.After(15 * time.Second):
		t.Fatal("the login did not end")
	}
	return LoginResult{}
}

// noResult fails when the login ended.
func noResult(t *testing.T, ch <-chan LoginResult) {
	t.Helper()
	select {
	case r := <-ch:
		t.Fatalf("the login ended: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
}

// browse opens the URL as the browser of the user does: it follows the
// redirects, also to the loopback listener. It returns the status and
// the body of the last answer.
func browse(t *testing.T, raw string) (int, string) {
	t.Helper()
	c := &http.Client{Timeout: 20 * time.Second}
	resp, err := c.Get(raw)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(b)
}

// callback sends a request to the loopback listener of the login.
func callback(t *testing.T, method string, port uint16, target, host string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://127.0.0.1:"+strconv.Itoa(int(port))+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp, string(b)
}

// portOf returns the port of a loopback redirect URI.
func portOf(t *testing.T, redirect string) uint16 {
	t.Helper()
	u, err := url.Parse(redirect)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("redirect %q has no port", redirect)
	}
	return uint16(n)
}

// checkClosed fails when the port still takes connections.
func checkClosed(t *testing.T, port uint16) {
	t.Helper()
	c, err := net.DialTimeout("tcp4", "127.0.0.1:"+strconv.Itoa(int(port)), time.Second)
	if err == nil {
		c.Close()
		t.Errorf("the port %d still takes connections after the end of the login", port)
	}
}

// A browser login: the browser goes from the authorize URL to the loopback
// listener, the Manager exchanges the code and saves the record in the
// global scope. The listener then closes.
func TestHostLoginBrowser(t *testing.T) {
	fx := newHostFixture(t, nil)
	start := time.Now()
	hl, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hl.ID, "login-") || hl.Scope != secrets.ScopeGlobal || hl.Service != "anthropic" || hl.Method != LoginBrowser {
		t.Fatalf("login %+v", hl)
	}
	if hl.UserCode != "" || hl.VerificationURI != "" || hl.AccountEmail != "" {
		t.Errorf("a browser login has device fields: %+v", hl)
	}
	if !strings.HasPrefix(hl.RedirectURI, "http://localhost:") || !strings.HasSuffix(hl.RedirectURI, "/callback") {
		t.Errorf("redirect URI %q", hl.RedirectURI)
	}
	if exp := hl.ExpiresAt.Sub(start); exp < HostLoginTimeout-time.Minute || exp > HostLoginTimeout+time.Minute {
		t.Errorf("expires in %v, want about %v", exp, HostLoginTimeout)
	}
	u, err := url.Parse(hl.AuthorizeURL)
	if err != nil || !strings.HasPrefix(hl.AuthorizeURL, fx.srv.srv.URL+"/oauth/authorize?") {
		t.Fatalf("authorize URL %q", hl.AuthorizeURL)
	}
	q := u.Query()
	state, verifier := fx.secretsOf(t, hl.ID)
	if q.Get("state") != state || q.Get("code_challenge") != PKCEChallenge(verifier) || q.Get("redirect_uri") != hl.RedirectURI ||
		q.Get("code") != "true" || q.Get("client_id") != mustProvider(t, ProviderAnthropic).ClientID {
		t.Errorf("authorize URL query %v", q)
	}
	port := portOf(t, hl.RedirectURI)

	status, body := browse(t, hl.AuthorizeURL)
	if status != http.StatusOK || !strings.Contains(body, "The login is complete") {
		t.Fatalf("page %d %q", status, body)
	}
	checkHostClean(t, "the page", body, state, verifier, "example.com")
	res := waitResult(t, ch)
	if res.Err != nil || res.Account.Email != "user@example.com" {
		t.Fatalf("result %+v", res)
	}
	tok := fx.stored(t, secrets.ScopeGlobal, "anthropic")
	if tok.AccessToken != hlAccess || tok.RefreshToken != hlRefresh || tok.Origin != OriginHost || tok.Provider != ProviderAnthropic ||
		tok.Account.Email != "user@example.com" || !tok.ExpiresAt.After(time.Now()) {
		t.Errorf("record %v %+v", tok, tok.Account)
	}
	params, enc := fx.srv.lastExchange(t)
	if enc != EncodingJSON || params["state"] != state || params["code_verifier"] != verifier || params["redirect_uri"] != hl.RedirectURI {
		t.Errorf("code exchange %s with state=%t verifier=%t redirect=%q", enc, params["state"] == state,
			params["code_verifier"] == verifier, params["redirect_uri"])
	}
	checkClosed(t, port)
	if err := fx.m.Cancel(hl.ID); !errors.Is(err, ErrHostLoginNotFound) {
		t.Errorf("Cancel after the end: %v", err)
	}
	fx.checkLog(t, state, verifier)
}

// An openai browser login uses the fixed ports of the provider in order,
// gets the account from the ID token, and saves the record in the scope
// of the sandbox. With all ports in use, the login does not start.
func TestHostLoginBrowserFixedPorts(t *testing.T) {
	fx := newHostFixture(t, nil)
	fx.srv.idToken = makeJWT(t, map[string]any{"email": "codex@example.com", "exp": time.Now().Add(time.Hour).Unix()})
	busy, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(int(fx.ports[0])))
	if err != nil {
		t.Skipf("cannot hold the test port: %v", err)
	}
	defer busy.Close()

	hl, ch, err := fx.m.StartHostLogin(context.Background(), "box", "openai", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	want := "http://127.0.0.1:" + strconv.Itoa(int(fx.ports[1])) + "/auth/callback"
	if hl.RedirectURI != want {
		t.Fatalf("redirect URI %q, want %q", hl.RedirectURI, want)
	}
	if q := mustQuery(t, hl.AuthorizeURL); q.Get("originator") != "codex_cli_rs" || q.Get("code") != "" {
		t.Errorf("authorize URL query %v", q)
	}
	status, body := browse(t, hl.AuthorizeURL)
	if status != http.StatusOK || !strings.Contains(body, "The login is complete") {
		t.Fatalf("page %d %q", status, body)
	}
	res := waitResult(t, ch)
	if res.Err != nil || res.Account.Email != "codex@example.com" {
		t.Fatalf("result %+v", res)
	}
	tok := fx.stored(t, "box", "openai")
	if tok.Origin != OriginHost || tok.Provider != ProviderOpenAI || tok.IDToken != fx.srv.idToken {
		t.Errorf("record %v", tok)
	}
	if _, err := fx.store.Get(secrets.ScopeGlobal, "openai"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the global scope got a record: %v", err)
	}
	params, enc := fx.srv.lastExchange(t)
	if _, ok := params["state"]; enc != EncodingForm || ok {
		t.Errorf("the openai code exchange is %s with state %t", enc, ok)
	}

	busy2, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(int(fx.ports[1])))
	if err != nil {
		t.Skipf("cannot hold the test port: %v", err)
	}
	defer busy2.Close()
	_, _, err = fx.m.StartHostLogin(context.Background(), "box", "openai", LoginBrowser)
	if !errors.Is(err, ErrPortInUse) || !strings.Contains(err.Error(), strconv.Itoa(int(fx.ports[0]))+" or "+strconv.Itoa(int(fx.ports[1]))) {
		t.Fatalf("start with the ports in use: %v", err)
	}
	fx.checkLog(t)
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

// A manual login takes CODE#STATE from SubmitCode. A bad form or the state
// value of another login does not stop the login.
func TestHostLoginManual(t *testing.T) {
	fx := newHostFixture(t, nil)
	hl, ch, err := fx.m.StartHostLogin(context.Background(), "box", "anthropic", LoginManual)
	if err != nil {
		t.Fatal(err)
	}
	if hl.RedirectURI != fx.srv.srv.URL+"/oauth/code/callback" || mustQuery(t, hl.AuthorizeURL).Get("redirect_uri") != hl.RedirectURI {
		t.Fatalf("login %+v", hl)
	}
	state, verifier := fx.secretsOf(t, hl.ID)
	status, page := browse(t, hl.AuthorizeURL)
	if status != http.StatusOK {
		t.Fatalf("manual page %d", status)
	}
	code := strings.TrimSpace(page)
	plain, _, _ := strings.Cut(code, "#")

	cases := []struct {
		id, code string
		want     error
	}{
		{hl.ID, plain, ErrManualCode},
		{hl.ID, "#" + state, ErrManualCode},
		{hl.ID, plain + "#" + state + "#x", ErrManualCode},
		{hl.ID, strings.Repeat("a", MaxManualCode) + "#" + state, ErrManualCode},
		{hl.ID, plain + "#other-state", ErrStateMismatch},
		{hl.ID, plain + "#" + state[:len(state)-1], ErrStateMismatch},
		{"login-unknown", code, ErrHostLoginNotFound},
	}
	for _, c := range cases {
		if err := fx.m.SubmitCode(c.id, c.code); !errors.Is(err, c.want) {
			t.Errorf("SubmitCode(%s, form %d bytes) = %v, want %v", c.id, len(c.code), err, c.want)
		} else {
			checkHostClean(t, "the error", err.Error(), state, plain)
		}
	}
	noResult(t, ch)
	if err := fx.m.SubmitCode(hl.ID, "  "+code+"\r\n"); err != nil {
		t.Fatalf("SubmitCode: %v", err)
	}
	if err := fx.m.SubmitCode(hl.ID, code); !errors.Is(err, ErrNoCodeWanted) && !errors.Is(err, ErrHostLoginNotFound) {
		t.Errorf("a second SubmitCode: %v", err)
	}
	res := waitResult(t, ch)
	if res.Err != nil || res.Account.Email != "user@example.com" {
		t.Fatalf("result %+v", res)
	}
	if tok := fx.stored(t, "box", "anthropic"); tok.Origin != OriginHost || tok.AccessToken != hlAccess {
		t.Errorf("record %v", tok)
	}
	if params, _ := fx.srv.lastExchange(t); params["redirect_uri"] != hl.RedirectURI || params["state"] != state {
		t.Errorf("the code exchange has redirect %q", params["redirect_uri"])
	}
	fx.checkLog(t, state, verifier, plain)
}

// The manual page of google shows only the code. SubmitCode takes the code
// alone, and still checks a state value when the text has one. The code
// exchange has the client secret of Gemini CLI and no state value. A
// browser login of google also sends the client secret.
func TestHostLoginGoogle(t *testing.T) {
	fx := newHostFixture(t, nil)
	fx.srv.idToken = makeJWT(t, map[string]any{"email": "gemini@example.com"})
	g := fx.srv.google()
	hl, ch, err := fx.m.StartHostLogin(context.Background(), "box", "google", LoginManual)
	if err != nil {
		t.Fatal(err)
	}
	q := mustQuery(t, hl.AuthorizeURL)
	if hl.RedirectURI != g.ManualRedirectURL || q.Get("redirect_uri") != hl.RedirectURI || q.Get("access_type") != "offline" || q.Has("client_secret") {
		t.Fatalf("login %+v", hl)
	}
	state, verifier := fx.secretsOf(t, hl.ID)
	status, page := browse(t, hl.AuthorizeURL)
	code := strings.TrimSpace(page)
	if status != http.StatusOK || code == "" || strings.Contains(code, "#") {
		t.Fatalf("manual page %d", status)
	}
	cases := []struct {
		code string
		want error
	}{
		{"", ErrManualCode},
		{"  \n", ErrManualCode},
		{"co de", ErrManualCode},
		{"code\x00", ErrManualCode},
		{strings.Repeat("a", MaxManualCode+1), ErrManualCode},
		{code + "#other-state", ErrStateMismatch},
		{"#" + state, ErrManualCode},
	}
	for _, c := range cases {
		err := fx.m.SubmitCode(hl.ID, c.code)
		if !errors.Is(err, c.want) {
			t.Errorf("SubmitCode(form %d bytes) = %v, want %v", len(c.code), err, c.want)
			continue
		}
		checkHostClean(t, "the error", err.Error(), state, code)
		if c.want == ErrManualCode && !strings.Contains(c.code, "#") && strings.Contains(err.Error(), "CODE#STATE") {
			t.Errorf("the error of a code-only login asks for a state value: %v", err)
		}
	}
	noResult(t, ch)
	if err := fx.m.SubmitCode(hl.ID, "  "+code+"\r\n"); err != nil {
		t.Fatalf("SubmitCode: %v", err)
	}
	res := waitResult(t, ch)
	if res.Err != nil || res.Account.Email != "gemini@example.com" {
		t.Fatalf("result %+v", res)
	}
	if tok := fx.stored(t, "box", "google"); tok.Provider != ProviderGoogle || tok.Origin != OriginHost || tok.AccessToken != hlAccess {
		t.Errorf("record %v", tok)
	}
	params, enc := fx.srv.lastExchange(t)
	if enc != EncodingForm || params["client_secret"] != g.ClientSecret || params["client_id"] != g.ClientID ||
		params["redirect_uri"] != hl.RedirectURI {
		t.Errorf("the code exchange: encoding %s, client secret set %v, redirect %q", enc, params["client_secret"] != "", params["redirect_uri"])
	}
	if _, ok := params["state"]; ok {
		t.Error("the code exchange of google has a state value")
	}
	fx.checkLog(t, state, verifier, code, g.ClientSecret)

	// The browser method.
	hl, ch, err = fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "google", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hl.RedirectURI, "http://127.0.0.1:") || !strings.HasSuffix(hl.RedirectURI, "/oauth2callback") {
		t.Fatalf("redirect URI %q", hl.RedirectURI)
	}
	if status, _ := browse(t, hl.AuthorizeURL); status != http.StatusOK {
		t.Fatalf("the loopback page answered %d", status)
	}
	if res := waitResult(t, ch); res.Err != nil {
		t.Fatalf("browser result %+v", res)
	}
	if params, _ := fx.srv.lastExchange(t); params["client_secret"] != g.ClientSecret || params["redirect_uri"] != hl.RedirectURI {
		t.Errorf("the code exchange of the browser login has no client secret or the wrong redirect URI")
	}
	fx.checkLog(t, g.ClientSecret)
}

// A device login asks for a user code, polls at the interval of the
// provider, waits on 403, tries again after a server error, slows down on
// 429, and exchanges the code with the verifier of the provider.
func TestHostLoginDevice(t *testing.T) {
	fx := newHostFixture(t, nil)
	fx.srv.idToken = makeJWT(t, map[string]any{"email": "codex@example.com"})
	fx.srv.pollStatus = []int{http.StatusInternalServerError, http.StatusTooManyRequests, http.StatusNotFound}
	start := time.Now()
	hl, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "openai", LoginDevice)
	if err != nil {
		t.Fatal(err)
	}
	if hl.UserCode != hlUserCode || hl.VerificationURI != fx.srv.srv.URL+"/codex/device" ||
		hl.RedirectURI != fx.srv.srv.URL+"/deviceauth/callback" || hl.AuthorizeURL != "" {
		t.Fatalf("login %+v", hl)
	}
	if exp := hl.ExpiresAt.Sub(start); exp < 14*time.Minute || exp > 16*time.Minute {
		t.Errorf("a device login expires in %v, want 15 minutes", exp)
	}
	waitFor(t, "five polls", func() bool { return fx.srv.polls.Load() >= 5 })
	noResult(t, ch)
	fx.srv.approve()
	res := waitResult(t, ch)
	if res.Err != nil || res.Account.Email != "codex@example.com" {
		t.Fatalf("result %+v", res)
	}
	if tok := fx.stored(t, secrets.ScopeGlobal, "openai"); tok.Origin != OriginHost || tok.Provider != ProviderOpenAI {
		t.Errorf("record %v", tok)
	}
	if params, enc := fx.srv.lastExchange(t); enc != EncodingForm || params["redirect_uri"] != hl.RedirectURI {
		t.Errorf("code exchange %s to %q", enc, params["redirect_uri"])
	}
	fx.checkLog(t)
	if err := fx.m.SubmitCode(hl.ID, "a#b"); !errors.Is(err, ErrHostLoginNotFound) {
		t.Errorf("SubmitCode after the end: %v", err)
	}
}

// A device login fails when the provider refuses the poll, when the
// provider fails too often, or when it has no device login.
func TestHostLoginDeviceFails(t *testing.T) {
	fx := newHostFixture(t, nil)
	fx.srv.pollStatus = []int{http.StatusBadRequest}
	_, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "openai", LoginDevice)
	if err != nil {
		t.Fatal(err)
	}
	if res := waitResult(t, ch); res.Err == nil || !strings.Contains(res.Err.Error(), "HTTP status 400") {
		t.Errorf("result after a 400 poll: %+v", res)
	}

	fx.srv.mu.Lock()
	fx.srv.pollStatus = []int{500, 502, 503, 500}
	fx.srv.mu.Unlock()
	_, ch, err = fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "openai", LoginDevice)
	if err != nil {
		t.Fatal(err)
	}
	if res := waitResult(t, ch); res.Err == nil || !strings.Contains(res.Err.Error(), "HTTP status 500") {
		t.Errorf("result after four server errors: %+v", res)
	}

	fx.srv.mu.Lock()
	fx.srv.userCodeStatus = http.StatusNotFound
	fx.srv.mu.Unlock()
	if _, _, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "openai", LoginDevice); err == nil ||
		!strings.Contains(err.Error(), "no device login") {
		t.Errorf("start with no device endpoint: %v", err)
	}
	fx.srv.mu.Lock()
	fx.srv.userCodeStatus = http.StatusTeapot
	fx.srv.mu.Unlock()
	if _, _, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "openai", LoginDevice); err == nil ||
		!strings.Contains(err.Error(), "HTTP status 418") {
		t.Errorf("start with a refused device code: %v", err)
	}
	if _, err := fx.store.Get(secrets.ScopeGlobal, "openai"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("a failed login saved a record: %v", err)
	}
	fx.checkLog(t)
}

// A redirect with the state value of another login gets an error page,
// and the login still waits for the right redirect.
func TestHostLoginStateMismatch(t *testing.T) {
	fx := newHostFixture(t, nil)
	hl, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := fx.secretsOf(t, hl.ID)
	port := portOf(t, hl.RedirectURI)
	host := "localhost:" + strconv.Itoa(int(port))
	for _, q := range []string{
		"code=" + hlCodeMark + "1&state=wrong",
		"code=" + hlCodeMark + "1",
		"code=" + hlCodeMark + "1&state=" + state + "x",
		"error=access_denied&state=other",
	} {
		resp, body := callback(t, http.MethodGet, port, "/callback?"+q, host)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "not valid") {
			t.Errorf("redirect %q: %d %q", q, resp.StatusCode, body)
		}
	}
	noResult(t, ch)
	status, body := browse(t, hl.AuthorizeURL)
	if status != http.StatusOK || !strings.Contains(body, "The login is complete") {
		t.Fatalf("page %d %q", status, body)
	}
	if res := waitResult(t, ch); res.Err != nil {
		t.Fatalf("result %+v", res)
	}
	fx.checkLog(t, state)
	if !strings.Contains(fx.logs.String(), "does not match") {
		t.Error("the log has no line about the state mismatch")
	}
}

// The listener takes only a GET request of the redirect path with a
// loopback Host header and a valid query. The other requests do not stop
// the login.
func TestHostLoginRequestChecks(t *testing.T) {
	fx := newHostFixture(t, nil)
	hl, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := fx.secretsOf(t, hl.ID)
	port := portOf(t, hl.RedirectURI)
	p := strconv.Itoa(int(port))
	good := "/callback?code=" + hlCodeMark + "9&state=" + url.QueryEscape(state)
	cases := []struct {
		name, method, target, host string
		status                     int
	}{
		{"foreign host", http.MethodGet, good, "evil.example:" + p, http.StatusBadRequest},
		{"rebound name", http.MethodGet, good, "127.0.0.1.nip.io:" + p, http.StatusBadRequest},
		{"no port", http.MethodGet, good, "localhost", http.StatusBadRequest},
		{"other port", http.MethodGet, good, "localhost:1", http.StatusBadRequest},
		{"post", http.MethodPost, good, "localhost:" + p, http.StatusMethodNotAllowed},
		{"head", http.MethodHead, good, "localhost:" + p, http.StatusMethodNotAllowed},
		{"other path", http.MethodGet, "/other?state=" + state, "127.0.0.1:" + p, http.StatusNotFound},
		{"trailing slash", http.MethodGet, "/callback/?state=" + state, "127.0.0.1:" + p, http.StatusNotFound},
		{"escaped path", http.MethodGet, "/%63allback?state=" + state, "127.0.0.1:" + p, http.StatusNotFound},
		{"two states", http.MethodGet, good + "&state=" + state, "127.0.0.1:" + p, http.StatusBadRequest},
		{"two codes", http.MethodGet, good + "&code=x", "127.0.0.1:" + p, http.StatusBadRequest},
		{"long query", http.MethodGet, good + "&pad=" + strings.Repeat("a", MaxCallbackQuery), "127.0.0.1:" + p, http.StatusBadRequest},
		{"bad escape", http.MethodGet, good + "&x=%zz", "127.0.0.1:" + p, http.StatusBadRequest},
		{"control in code", http.MethodGet, "/callback?code=a%0Ab&state=" + state, "127.0.0.1:" + p, http.StatusBadRequest},
	}
	for _, c := range cases {
		resp, body := callback(t, c.method, port, c.target, c.host)
		if resp.StatusCode != c.status {
			t.Errorf("%s: status %d, want %d", c.name, resp.StatusCode, c.status)
		}
		if c.method != http.MethodHead {
			if resp.Header.Get("Content-Security-Policy") == "" || resp.Header.Get("Cache-Control") != "no-store" ||
				!strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
				t.Errorf("%s: headers %v", c.name, resp.Header)
			}
			checkHostClean(t, "the page", body, state)
		}
	}
	if resp, _ := callback(t, http.MethodPost, port, good, "localhost:"+p); resp.Header.Get("Allow") != http.MethodGet {
		t.Errorf("405 Allow header %q", resp.Header.Get("Allow"))
	}
	noResult(t, ch)
	// The browser can name the listener with another loopback form.
	nc := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ar, err := nc.Get(hl.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	ar.Body.Close()
	loc, err := url.Parse(ar.Header.Get("Location"))
	if err != nil || loc.Host != "localhost:"+p {
		t.Fatalf("authorize redirect %q", ar.Header.Get("Location"))
	}
	resp, body := callback(t, http.MethodGet, port, loc.RequestURI(), "127.0.0.1:"+p)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "The login is complete") {
		t.Fatalf("page %d %q", resp.StatusCode, body)
	}
	if res := waitResult(t, ch); res.Err != nil {
		t.Fatalf("result %+v", res)
	}
	fx.checkLog(t, state)
}

// The listener takes one answer only: a second redirect while the code
// exchange runs gets the "used" page.
func TestHostLoginOneUse(t *testing.T) {
	fx := newHostFixture(t, nil)
	fx.srv.tokenGate = make(chan struct{})
	hl, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := fx.secretsOf(t, hl.ID)
	port := portOf(t, hl.RedirectURI)
	type page struct {
		status int
		body   string
	}
	first := make(chan page, 1)
	go func() {
		c := &http.Client{Timeout: 20 * time.Second}
		resp, err := c.Get(hl.AuthorizeURL)
		if err != nil {
			first <- page{}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		first <- page{resp.StatusCode, string(b)}
	}()
	select {
	case <-fx.srv.tokenEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("no code exchange")
	}
	resp, body := callback(t, http.MethodGet, port, "/callback?code="+hlCodeMark+"2&state="+url.QueryEscape(state), "localhost:"+strconv.Itoa(int(port)))
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "already has an answer") {
		t.Errorf("second redirect: %d %q", resp.StatusCode, body)
	}
	close(fx.srv.tokenGate)
	if p := <-first; p.status != http.StatusOK || !strings.Contains(p.body, "The login is complete") {
		t.Errorf("first redirect: %d %q", p.status, p.body)
	}
	if res := waitResult(t, ch); res.Err != nil {
		t.Fatalf("result %+v", res)
	}
	checkClosed(t, port)
}

// When the provider sends an error in the redirect, or refuses the code
// exchange, the login fails with the error code of the provider, the page
// has no text of the provider, and no record is saved.
func TestHostLoginProviderRefuses(t *testing.T) {
	fx := newHostFixture(t, nil)
	hl, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := fx.secretsOf(t, hl.ID)
	port := portOf(t, hl.RedirectURI)
	resp, body := callback(t, http.MethodGet, port,
		"/callback?error=access_denied&error_description=PROVIDERTEXT&state="+url.QueryEscape(state), "localhost:"+strconv.Itoa(int(port)))
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "did not complete") || strings.Contains(body, "PROVIDERTEXT") ||
		strings.Contains(body, "access_denied") {
		t.Errorf("page %d %q", resp.StatusCode, body)
	}
	res := waitResult(t, ch)
	if !errors.Is(res.Err, ErrProviderRefused) || !strings.Contains(res.Err.Error(), "access_denied") || strings.Contains(res.Err.Error(), "PROVIDERTEXT") {
		t.Errorf("result %+v", res)
	}

	// A redirect with the right state value and no code.
	hl, ch, err = fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	state, _ = fx.secretsOf(t, hl.ID)
	port = portOf(t, hl.RedirectURI)
	if resp, _ := callback(t, http.MethodGet, port, "/callback?state="+url.QueryEscape(state), "localhost:"+strconv.Itoa(int(port))); resp.StatusCode != http.StatusOK {
		t.Errorf("status %d", resp.StatusCode)
	}
	if res := waitResult(t, ch); !errors.Is(res.Err, errNoCode) {
		t.Errorf("result %+v", res)
	}

	fx.srv.mu.Lock()
	fx.srv.tokenErr = "invalid_grant"
	fx.srv.mu.Unlock()
	hl, ch, err = fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	status, body := browse(t, hl.AuthorizeURL)
	if status != http.StatusOK || !strings.Contains(body, "did not complete") {
		t.Errorf("page %d %q", status, body)
	}
	if res := waitResult(t, ch); !errors.Is(res.Err, ErrProviderRefused) || !strings.Contains(res.Err.Error(), "invalid_grant") {
		t.Errorf("result %+v", res)
	}
	if _, err := fx.store.Get(secrets.ScopeGlobal, "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("a failed login saved a record: %v", err)
	}
	fx.checkLog(t, "PROVIDERTEXT")
}

// Cancel, and the end of the context of StartHostLogin, stop a login and
// close its listener.
func TestHostLoginCancel(t *testing.T) {
	fx := newHostFixture(t, nil)
	hl, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.m.Cancel(hl.ID); err != nil {
		t.Fatal(err)
	}
	if res := waitResult(t, ch); !errors.Is(res.Err, ErrLoginCancelled) || errors.Is(res.Err, ErrLoginReplaced) {
		t.Errorf("result %+v", res)
	}
	checkClosed(t, portOf(t, hl.RedirectURI))
	if err := fx.m.Cancel(hl.ID); !errors.Is(err, ErrHostLoginNotFound) {
		t.Errorf("a second Cancel: %v", err)
	}
	if err := fx.m.Cancel("login-unknown"); !errors.Is(err, ErrHostLoginNotFound) {
		t.Errorf("Cancel of an unknown ID: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	hl, ch, err = fx.m.StartHostLogin(ctx, secrets.ScopeGlobal, "anthropic", LoginManual)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if res := waitResult(t, ch); !errors.Is(res.Err, ErrLoginCancelled) {
		t.Errorf("result after the end of the context: %+v", res)
	}
	if err := fx.m.SubmitCode(hl.ID, "a#b"); !errors.Is(err, ErrHostLoginNotFound) {
		t.Errorf("SubmitCode after a cancel: %v", err)
	}

	_, ch, err = fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "openai", LoginDevice)
	if err != nil {
		t.Fatal(err)
	}
	fx.stopAll(t)
	if res := waitResult(t, ch); !errors.Is(res.Err, ErrLoginCancelled) {
		t.Errorf("result of a cancelled device login: %+v", res)
	}
	if _, _, err := fx.m.StartHostLogin(ctx, secrets.ScopeGlobal, "anthropic", LoginBrowser); !errors.Is(err, context.Canceled) {
		t.Errorf("start with an ended context: %v", err)
	}
	fx.checkLog(t)
}

// A login stops at its time limit: the setting of the Manager, the option
// of the login, the deadline of the context, or the device timeout of the
// provider.
func TestHostLoginTimeout(t *testing.T) {
	const limit, deviceLimit = 100 * time.Millisecond, 150 * time.Millisecond
	fx := newHostFixture(t, func(o *Options) {
		o.HostLoginTimeout = limit
		p := o.Providers[1]
		p.Device.Timeout = deviceLimit
		o.Providers[1] = p
	})
	hl, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	if hl.ExpiresAt.After(time.Now().Add(limit)) {
		t.Errorf("expires at %v", hl.ExpiresAt)
	}
	if res := waitResult(t, ch); !errors.Is(res.Err, ErrLoginTimeout) {
		t.Errorf("result %+v", res)
	}
	checkClosed(t, portOf(t, hl.RedirectURI))

	_, ch, err = fx.m.StartHostLoginWith(context.Background(), secrets.ScopeGlobal, "anthropic", LoginManual, HostLoginOptions{Timeout: 30 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if res := waitResult(t, ch); !errors.Is(res.Err, ErrLoginTimeout) {
		t.Errorf("result with the timeout option: %+v", res)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, ch, err = fx.m.StartHostLoginWith(ctx, "box", "anthropic", LoginManual, HostLoginOptions{Timeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if res := waitResult(t, ch); !errors.Is(res.Err, ErrLoginTimeout) {
		t.Errorf("result with a context deadline: %+v", res)
	}

	hl, ch, err = fx.m.StartHostLoginWith(context.Background(), secrets.ScopeGlobal, "openai", LoginDevice, HostLoginOptions{Timeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if hl.ExpiresAt.After(time.Now().Add(deviceLimit)) {
		t.Errorf("a device login expires at %v, after the device timeout", hl.ExpiresAt)
	}
	if res := waitResult(t, ch); !errors.Is(res.Err, ErrLoginTimeout) {
		t.Errorf("result of the device login: %+v", res)
	}
}

// A new login of the same scope and service cancels the old one and gets
// its fixed port. Logins of other scopes stay.
func TestHostLoginReplaced(t *testing.T) {
	fx := newHostFixture(t, nil)
	hl1, ch1, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "openai", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	other, chOther, err := fx.m.StartHostLogin(context.Background(), "box", "anthropic", LoginManual)
	if err != nil {
		t.Fatal(err)
	}
	hl2, ch2, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "openai", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	res := waitResult(t, ch1)
	if !errors.Is(res.Err, ErrLoginReplaced) || !errors.Is(res.Err, ErrLoginCancelled) {
		t.Errorf("result of the old login %+v", res)
	}
	if hl2.RedirectURI != hl1.RedirectURI || hl2.ID == hl1.ID {
		t.Errorf("new login %q (%s), old %q (%s)", hl2.RedirectURI, hl2.ID, hl1.RedirectURI, hl1.ID)
	}
	noResult(t, chOther)
	noResult(t, ch2)
	status, body := browse(t, hl2.AuthorizeURL)
	if status != http.StatusOK || !strings.Contains(body, "The login is complete") {
		t.Fatalf("page %d %q", status, body)
	}
	if res := waitResult(t, ch2); res.Err != nil {
		t.Fatalf("result %+v", res)
	}
	if err := fx.m.Cancel(other.ID); err != nil {
		t.Fatal(err)
	}
	waitResult(t, chOther)
}

// Forget cancels the logins of the secret scope of the removed sandbox.
func TestHostLoginForget(t *testing.T) {
	fx := newHostFixture(t, nil)
	_, chBox, err := fx.m.StartHostLogin(context.Background(), "box", "anthropic", LoginManual)
	if err != nil {
		t.Fatal(err)
	}
	glob, chGlob, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginManual)
	if err != nil {
		t.Fatal(err)
	}
	fx.m.Forget("box")
	if res := waitResult(t, chBox); !errors.Is(res.Err, ErrLoginCancelled) {
		t.Errorf("result %+v", res)
	}
	noResult(t, chGlob)
	if err := fx.m.Cancel(glob.ID); err != nil {
		t.Fatal(err)
	}
	waitResult(t, chGlob)
}

// gateStore holds each Set until gate closes. entered gets a value when a
// Set comes.
type gateStore struct {
	secrets.Store
	entered chan struct{}
	gate    chan struct{}
}

func (s *gateStore) Set(scope, name string, value []byte) error {
	s.entered <- struct{}{}
	<-s.gate
	return s.Store.Set(scope, name, value)
}

// The sandbox manager removes the secrets of the scope, then calls
// Forget. A login that saves its record at that time removes the record
// again and ends as cancelled, and Forget waits for it, so that a new
// sandbox with the same name does not get the record.
func TestHostLoginForgetWhileSaving(t *testing.T) {
	gs := &gateStore{Store: secrets.NewMemory(), entered: make(chan struct{}, 1), gate: make(chan struct{})}
	fx := newHostFixture(t, func(o *Options) { o.Store = gs })
	fx.store = gs.Store
	hl, ch, err := fx.m.StartHostLogin(context.Background(), "box", "anthropic", LoginManual)
	if err != nil {
		t.Fatal(err)
	}
	_, page := browse(t, hl.AuthorizeURL)
	if err := fx.m.SubmitCode(hl.ID, strings.TrimSpace(page)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gs.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the login did not save its record")
	}
	if err := fx.m.Cancel(hl.ID); !errors.Is(err, ErrHostLoginNotFound) {
		t.Errorf("Cancel while the login saves: %v", err)
	}
	forgot := make(chan struct{})
	go func() {
		fx.m.Forget("box")
		close(forgot)
	}()
	select {
	case <-forgot:
		t.Fatal("Forget did not wait for the login that saves its record")
	case <-time.After(50 * time.Millisecond):
	}
	close(gs.gate)
	select {
	case <-forgot:
	case <-time.After(10 * time.Second):
		t.Fatal("Forget did not end")
	}
	if _, err := gs.Store.Get("box", "anthropic"); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("the record of the removed sandbox stays: %v", err)
	}
	if res := waitResult(t, ch); !errors.Is(res.Err, ErrLoginCancelled) {
		t.Errorf("result %+v", res)
	}
	fx.checkLog(t)
}

// A login on the host replaces an API key or a record that needs a new
// login.
func TestHostLoginReplacesValue(t *testing.T) {
	fx := newHostFixture(t, nil)
	if err := fx.store.Set(secrets.ScopeGlobal, "anthropic", []byte("sk-ant-api03-USERKEY")); err != nil {
		t.Fatal(err)
	}
	hl, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	browse(t, hl.AuthorizeURL)
	if res := waitResult(t, ch); res.Err != nil {
		t.Fatal(res.Err)
	}
	tok := fx.stored(t, secrets.ScopeGlobal, "anthropic")
	tok.NeedsLogin = true
	if err := fx.m.Refresher().Save(secrets.ScopeGlobal, "anthropic", tok); err != nil {
		t.Fatal(err)
	}
	hl, ch, err = fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginBrowser)
	if err != nil {
		t.Fatal(err)
	}
	browse(t, hl.AuthorizeURL)
	if res := waitResult(t, ch); res.Err != nil {
		t.Fatal(res.Err)
	}
	if tok := fx.stored(t, secrets.ScopeGlobal, "anthropic"); tok.NeedsLogin {
		t.Error("the new record still needs a login")
	}
}

// StartHostLogin refuses a bad scope, service, method or ID, and too many
// logins. SubmitCode refuses a login that is not manual.
func TestHostLoginStartErrors(t *testing.T) {
	fx := newHostFixture(t, nil)
	ctx := context.Background()
	cases := []struct {
		scope, service string
		method         LoginMethod
		id             string
		want           error
	}{
		{secrets.ScopeSystem, "anthropic", LoginBrowser, "", errHostScope},
		{"bad/scope", "anthropic", LoginBrowser, "", errHostScope},
		{"", "anthropic", LoginBrowser, "", errHostScope},
		{secrets.ScopeGlobal, "bad name", LoginBrowser, "", errHostService},
		{secrets.ScopeGlobal, "github", LoginBrowser, "", ErrNoOAuthLogin},
		{secrets.ScopeGlobal, "anthropic", "telepathy", "", ErrLoginMethod},
		{secrets.ScopeGlobal, "openai", LoginManual, "", ErrMethodNotSupported},
		{secrets.ScopeGlobal, "anthropic", LoginDevice, "", ErrMethodNotSupported},
		{secrets.ScopeGlobal, "anthropic", LoginManual, "bad id!", errHostLoginID},
	}
	for _, c := range cases {
		_, ch, err := fx.m.StartHostLoginWith(ctx, c.scope, c.service, c.method, HostLoginOptions{ID: c.id})
		if !errors.Is(err, c.want) || ch != nil {
			t.Errorf("start(%q, %q, %q, %q) = %v, want %v", c.scope, c.service, c.method, c.id, err, c.want)
		}
	}
	if _, _, err := fx.m.StartHostLogin(ctx, secrets.ScopeGlobal, "github", LoginBrowser); err == nil ||
		!strings.Contains(err.Error(), "sandpit secret set github") {
		t.Errorf("the error for a service with no login has no hint: %v", err)
	}
	if _, _, err := fx.m.StartHostLogin(ctx, secrets.ScopeGlobal, "openai", LoginManual); err == nil ||
		!strings.Contains(err.Error(), "browser, device") {
		t.Errorf("the error for a method has no list: %v", err)
	}

	hl, ch, err := fx.m.StartHostLoginWith(ctx, secrets.ScopeGlobal, "anthropic", LoginBrowser, HostLoginOptions{ID: "op-0123abcd"})
	if err != nil {
		t.Fatal(err)
	}
	if hl.ID != "op-0123abcd" {
		t.Errorf("ID %q", hl.ID)
	}
	if _, _, err := fx.m.StartHostLoginWith(ctx, "box", "anthropic", LoginManual, HostLoginOptions{ID: "op-0123abcd"}); !errors.Is(err, errHostLoginID) {
		t.Errorf("start with the ID of a running login: %v", err)
	}
	if err := fx.m.SubmitCode(hl.ID, "a#b"); !errors.Is(err, ErrNoCodeWanted) {
		t.Errorf("SubmitCode to a browser login: %v", err)
	}
	if err := fx.m.Cancel("op-0123abcd"); err != nil {
		t.Fatal(err)
	}
	waitResult(t, ch)

	var chans []<-chan LoginResult
	for i := range MaxHostLogins {
		_, ch, err := fx.m.StartHostLogin(ctx, "box"+strconv.Itoa(i), "anthropic", LoginManual)
		if err != nil {
			t.Fatalf("login %d: %v", i, err)
		}
		chans = append(chans, ch)
	}
	if _, _, err := fx.m.StartHostLogin(ctx, "box-extra", "anthropic", LoginManual); !errors.Is(err, ErrTooManyHostLogins) {
		t.Errorf("start over the limit: %v", err)
	}
	// A login of a scope and service that runs replaces it, also at the
	// limit.
	_, ch, err = fx.m.StartHostLogin(ctx, "box0", "anthropic", LoginManual)
	if err != nil {
		t.Fatalf("replace at the limit: %v", err)
	}
	if res := waitResult(t, chans[0]); !errors.Is(res.Err, ErrLoginReplaced) {
		t.Errorf("result of the replaced login %+v", res)
	}
	fx.stopAll(t)
	waitResult(t, ch)
	for _, c := range chans[1:] {
		waitResult(t, c)
	}
}

// Logins of many goroutines at the same time for one scope and service
// end with one login that runs.
func TestHostLoginConcurrentStarts(t *testing.T) {
	fx := newHostFixture(t, nil)
	var wg sync.WaitGroup
	var started atomic.Int32
	chans := make(chan (<-chan LoginResult), 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ch, err := fx.m.StartHostLogin(context.Background(), secrets.ScopeGlobal, "anthropic", LoginManual); err == nil {
				started.Add(1)
				chans <- ch
			}
		}()
	}
	wg.Wait()
	close(chans)
	if started.Load() == 0 {
		t.Fatal("no login started")
	}
	// All logins but one end. The last one runs until the end of the test.
	results := make(chan LoginResult, 8)
	for ch := range chans {
		go func() { results <- <-ch }()
	}
	for range started.Load() - 1 {
		select {
		case r := <-results:
			if !errors.Is(r.Err, ErrLoginReplaced) {
				t.Errorf("result %+v", r)
			}
		case <-time.After(waittest.Limit):
			t.Fatal("two logins still run, want one")
		}
	}
	noResult(t, results)
}

func TestLoopbackHostHeader(t *testing.T) {
	for host, want := range map[string]bool{
		"localhost:1455":          true,
		"LOCALHOST:1455":          true,
		"127.0.0.1:1455":          true,
		"[::1]:1455":              true,
		"localhost":               false,
		"localhost:1456":          false,
		"localhost:01455":         false,
		"127.0.0.2:1455":          false,
		"example.com:1455":        false,
		"localhost.:1455":         false,
		"[::ffff:127.0.0.1]:1455": false,
		"":                        false,
	} {
		if got := loopbackHostHeader(host, 1455); got != want {
			t.Errorf("loopbackHostHeader(%q) = %t, want %t", host, got, want)
		}
	}
}

func TestParseCallbackQuery(t *testing.T) {
	q, err := parseCallbackQuery("code=abc-123&state=s.t_~&scope=a+b&error_description=%00text")
	if err != nil || q.Code != "abc-123" || q.State != "s.t_~" || q.Error != "" {
		t.Fatalf("parse = %+v, %v", q, err)
	}
	if s := fmt.Sprint(q); strings.Contains(s, "abc-123") || strings.Contains(s, "s.t_~") {
		t.Errorf("the summary shows a secret: %s", s)
	}
	if q, err := parseCallbackQuery("error=access_denied&state=x"); err != nil || q.Error != "access_denied" {
		t.Errorf("error answer = %+v, %v", q, err)
	}
	if q, err := parseCallbackQuery(""); err != nil || q != (callbackQuery{}) {
		t.Errorf("empty query = %+v, %v", q, err)
	}
	bad := []string{
		"code=a&code=b",
		"state=a&state=b",
		"error=a&error=b",
		"code=a%20b",
		"state=%C3%A9",
		"code=" + strings.Repeat("a", maxLoginCode+1),
		"state=" + strings.Repeat("a", maxLoginState+1),
		"x=%zz",
		"a=1;b=2",
		strings.Repeat("a", MaxCallbackQuery+1),
	}
	var many []string
	for i := range maxCallbackParams + 1 {
		many = append(many, "p"+strconv.Itoa(i)+"=1")
	}
	bad = append(bad, strings.Join(many, "&"))
	for _, raw := range bad {
		if _, err := parseCallbackQuery(raw); !errors.Is(err, ErrCallbackQuery) {
			t.Errorf("parseCallbackQuery(%.40q) = %v", raw, err)
		}
	}
}

func TestParseManualCode(t *testing.T) {
	code, state, err := parseManualCode(" \tabc_DEF-1.2~#st-ate_1\r\n")
	if err != nil || code != "abc_DEF-1.2~" || state != "st-ate_1" {
		t.Fatalf("parse = %q, %q, %v", code, state, err)
	}
	bad := []string{
		"", "abc", "#state", "code#", "a#b#c", "a b#state", "code#st ate", "c\x00#s", "c#\xff",
		strings.Repeat("a", MaxManualCode) + "#s",
		"c#" + strings.Repeat("s", maxLoginState+1),
	}
	for _, s := range bad {
		if _, _, err := parseManualCode(s); !errors.Is(err, ErrManualCode) {
			t.Errorf("parseManualCode(%.40q) = %v", s, err)
		} else if strings.Contains(err.Error(), "abc") {
			t.Errorf("the error quotes the input: %v", err)
		}
	}
}

func TestParseBareCode(t *testing.T) {
	code, err := parseBareCode(" \t4/0Ab_c-D.e~/f\r\n")
	if err != nil || code != "4/0Ab_c-D.e~/f" {
		t.Fatalf("parse = %q, %v", code, err)
	}
	bad := []string{
		"", " \n", "a#b", "#", "a b", "c\x00", "c\xff", "c\u202e",
		strings.Repeat("a", MaxManualCode+1),
		strings.Repeat("a", maxLoginCode+1),
	}
	for _, s := range bad {
		if _, err := parseBareCode(s); !errors.Is(err, ErrManualCode) {
			t.Errorf("parseBareCode(%.40q) = %v", s, err)
		} else if strings.Contains(err.Error(), "aaa") || strings.Contains(err.Error(), "CODE#STATE") {
			t.Errorf("the error quotes the input or asks for a state value: %v", err)
		}
	}
}

func TestParseDeviceAnswers(t *testing.T) {
	d, err := parseDeviceCodeAnswer([]byte(`{"device_auth_id":"id-1","usercode":"AB-12","interval":"7","extra":{}}`))
	if err != nil || d.ID != "id-1" || d.UserCode != "AB-12" || d.Interval != 7 {
		t.Fatalf("parse = %+v, %v", d, err)
	}
	if s := fmt.Sprint(d); strings.Contains(s, "id-1") || strings.Contains(s, "AB-12") {
		t.Errorf("the summary shows a secret: %s", s)
	}
	for in, want := range map[string]int{
		`{"device_auth_id":"i","user_code":"u"}`:                  defaultDeviceInterval,
		`{"device_auth_id":"i","user_code":"u","interval":0}`:     defaultDeviceInterval,
		`{"device_auth_id":"i","user_code":"u","interval":3}`:     3,
		`{"device_auth_id":"i","user_code":"u","interval":3600}`:  maxDeviceInterval,
		`{"device_auth_id":"i","user_code":"u","interval":null}`:  defaultDeviceInterval,
		`{"device_auth_id":"i","user_code":"u","interval":" 9 "}`: 9,
	} {
		if d, err := parseDeviceCodeAnswer([]byte(in)); err != nil || d.Interval != want {
			t.Errorf("parse %s = %+v, %v; want interval %d", in, d, err, want)
		}
	}
	for _, in := range []string{
		``, `[]`, `{}`,
		`{"device_auth_id":"i"}`,
		`{"user_code":"u"}`,
		`{"device_auth_id":"i","user_code":"u","usercode":"v"}`,
		`{"device_auth_id":"i","device_auth_id":"j","user_code":"u"}`,
		`{"device_auth_id":"i i","user_code":"u"}`,
		`{"device_auth_id":1,"user_code":"u"}`,
		`{"device_auth_id":"i","user_code":"` + strings.Repeat("u", maxUserCode+1) + `"}`,
		`{"device_auth_id":"i","user_code":"u","interval":"-1"}`,
		`{"device_auth_id":"i","user_code":"u","interval":"x"}`,
		`{"device_auth_id":"i","user_code":"u"} x`,
	} {
		if _, err := parseDeviceCodeAnswer([]byte(in)); err == nil {
			t.Errorf("parseDeviceCodeAnswer(%q) gave no error", in)
		}
	}
	if _, err := parseDeviceCodeAnswer(make([]byte, maxDeviceAnswer+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("large answer: %v", err)
	}

	verifier, challenge := NewPKCE()
	tok, err := parseDeviceTokenAnswer([]byte(`{"authorization_code":"c-1","code_challenge":"` + challenge + `","code_verifier":"` + verifier + `"}`))
	if err != nil || tok.Code != "c-1" || tok.Verifier != verifier {
		t.Fatalf("parse token answer: %v", err)
	}
	if s := fmt.Sprint(tok); strings.Contains(s, "c-1") || strings.Contains(s, verifier) {
		t.Errorf("the summary shows a secret: %s", s)
	}
	// The code exchange sends only the verifier, as Codex does, so the
	// challenge is not read: no challenge, another challenge or a plain
	// challenge does not stop the login.
	other, _ := NewPKCE()
	for _, in := range []string{
		`{"authorization_code":"c-1","code_verifier":"` + verifier + `"}`,
		`{"authorization_code":"c-1","code_challenge":"` + PKCEChallenge(other) + `","code_verifier":"` + verifier + `"}`,
		`{"authorization_code":"c-1","code_challenge":"` + verifier + `","code_verifier":"` + verifier + `"}`,
	} {
		if d, err := parseDeviceTokenAnswer([]byte(in)); err != nil || d.Code != "c-1" || d.Verifier != verifier {
			t.Errorf("parseDeviceTokenAnswer(%.60q) = %v", in, err)
		}
	}
	for _, in := range []string{
		`{"code_verifier":"` + verifier + `"}`,
		`{"authorization_code":"c-1"}`,
		`{"authorization_code":"c-1","code_verifier":"short"}`,
		`{"authorization_code":"c-1","code_verifier":"` + verifier + ` "}`,
		`{"authorization_code":"c 1","code_verifier":"` + verifier + `"}`,
	} {
		if _, err := parseDeviceTokenAnswer([]byte(in)); err == nil {
			t.Errorf("parseDeviceTokenAnswer(%.60q) gave no error", in)
		} else if strings.Contains(err.Error(), verifier) || strings.Contains(err.Error(), "c-1") {
			t.Errorf("the error quotes the answer: %v", err)
		}
	}
}

func TestHostLoginLogValue(t *testing.T) {
	var logs logBuffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	hl := HostLogin{ID: "login-1", Scope: "global", Service: "anthropic", Method: LoginDevice,
		AuthorizeURL: "https://x/?state=SECRETSTATE", UserCode: hlUserCode}
	log.Info("x", "login", hl)
	if s := logs.String(); strings.Contains(s, "SECRETSTATE") || strings.Contains(s, hlUserCode) || !strings.Contains(s, "login-1") {
		t.Errorf("log %q", s)
	}
}

func FuzzCallbackQuery(f *testing.F) {
	f.Add("code=abc&state=def")
	f.Add("error=access_denied&error_description=no&state=x")
	f.Add("code=a&code=b&state=s")
	f.Add("code=%zz")
	f.Add("a=1;b=2&state=%C3%A9")
	f.Add("code=" + strings.Repeat("!", MaxCallbackQuery/2))
	f.Add("")
	f.Fuzz(func(t *testing.T, raw string) {
		q, err := parseCallbackQuery(raw)
		if err != nil {
			if !errors.Is(err, ErrCallbackQuery) {
				t.Fatalf("unexpected error type: %v", err)
			}
			// The text names at most a parameter, never a value.
			switch strings.TrimPrefix(err.Error(), ErrCallbackQuery.Error()) {
			case "", ": code", ": state", ": error":
			default:
				t.Fatalf("the error has more than a parameter name: %v", err)
			}
			return
		}
		if len(raw) > MaxCallbackQuery {
			t.Fatal("a query over the limit parsed")
		}
		if len(q.Code) > maxLoginCode || len(q.State) > maxLoginState || len(q.Error) > maxErrorCode {
			t.Fatalf("a value over its limit: %d %d %d", len(q.Code), len(q.State), len(q.Error))
		}
		for _, v := range []string{q.Code, q.State, q.Error} {
			if !visibleASCII(v) {
				t.Fatalf("a value that is not visible ASCII: %q", v)
			}
		}
		// The values come back from a query that is made again.
		v := url.Values{}
		for k, s := range map[string]string{"code": q.Code, "state": q.State, "error": q.Error} {
			if s != "" {
				v.Set(k, s)
			}
		}
		// Encode writes some characters as three bytes, so the new query can be
		// over the limit.
		enc := v.Encode()
		if len(enc) > MaxCallbackQuery {
			return
		}
		back, err := parseCallbackQuery(enc)
		if err != nil || back != q {
			t.Fatalf("round trip: %+v, %v", back, err)
		}
	})
}

func FuzzManualCode(f *testing.F) {
	f.Add("abc#def")
	f.Add("  abc#def\n")
	f.Add("a#b#c")
	f.Add("#")
	f.Add("abc")
	f.Add("a\x00#b")
	f.Fuzz(func(t *testing.T, s string) {
		code, state, err := parseManualCode(s)
		if err != nil {
			if !errors.Is(err, ErrManualCode) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		if len(s) > MaxManualCode {
			t.Fatal("a code over the limit parsed")
		}
		if code == "" || state == "" || !visibleASCII(code) || !visibleASCII(state) ||
			strings.Contains(code, "#") || strings.Contains(state, "#") || len(state) > maxLoginState {
			t.Fatalf("bad result %q %q", code, state)
		}
		if code+"#"+state != strings.TrimSpace(s) {
			t.Fatalf("the parts %q %q are not the input", code, state)
		}
	})
}

func FuzzManualCodeOnly(f *testing.F) {
	f.Add("4/0AbCd-ef_gh")
	f.Add("  4/0AbCd\r\n")
	f.Add("a#b")
	f.Add("")
	f.Add("a b")
	f.Add("a\x00")
	f.Fuzz(func(t *testing.T, s string) {
		code, err := parseBareCode(s)
		if err != nil {
			if !errors.Is(err, ErrManualCode) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		if len(s) > MaxManualCode || len(code) > maxLoginCode {
			t.Fatal("a code over the limit parsed")
		}
		if code == "" || !visibleASCII(code) || strings.Contains(code, "#") {
			t.Fatalf("bad result %q", code)
		}
		if code != strings.TrimSpace(s) {
			t.Fatalf("the code %q is not the input", code)
		}
	})
}

func FuzzDeviceAnswer(f *testing.F) {
	verifier, challenge := NewPKCE()
	f.Add([]byte(`{"device_auth_id":"i","user_code":"u","interval":"5"}`))
	f.Add([]byte(`{"device_auth_id":"i","user_code":"u","interval":" 5\t"}`))
	f.Add([]byte(`{"device_auth_id":"i","usercode":"u","interval":5.5}`))
	f.Add([]byte(`{"device_auth_id":"i","user_code":"u","usercode":"u"}`))
	f.Add([]byte(`{"authorization_code":"c","code_challenge":"` + challenge + `","code_verifier":"` + verifier + `"}`))
	f.Add([]byte(`{"a":1,"a":2}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if d, err := parseDeviceCodeAnswer(b); err == nil {
			if d.ID == "" || d.UserCode == "" || len(d.ID) > maxDeviceID || len(d.UserCode) > maxUserCode ||
				!visibleASCII(d.ID) || !visibleASCII(d.UserCode) || d.Interval < 1 || d.Interval > maxDeviceInterval {
				t.Fatalf("bad device code answer %+v", d)
			}
		} else if len(d.ID) > 0 {
			t.Fatal("an error with a result")
		}
		if d, err := parseDeviceTokenAnswer(b); err == nil {
			if d.Code == "" || len(d.Code) > maxLoginCode || !visibleASCII(d.Code) || !ValidVerifier(d.Verifier) {
				t.Fatal("bad device token answer")
			}
		}
	})
}
