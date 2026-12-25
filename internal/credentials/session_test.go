package credentials

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

const (
	realCursor   = "crsr_REALCURSORREALCURSORREAL"
	otherCursor  = "crsr_OTHERCURSOROTHERCURSOROT"
	cursorHost   = "api2.cursor.sh"
	exchangePath = "/auth/exchange_user_api_key"
	accessSig    = "REALACCESSSIGNATURE-REALACCESSSIGNATURE_123"
	refreshSig   = "REALREFRESHSIGNATUREREALREFRESHSIGNATURE123"
)

// testJWT returns a JSON Web Token with the claims and the signature sig.
func testJWT(claims, sig string) string {
	e := base64.RawURLEncoding
	return e.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`)) + "." + e.EncodeToString([]byte(claims)) + "." + sig
}

var (
	realAccess  = testJWT(`{"sub":"user_1","exp":4102444800}`, accessSig)
	realRefresh = testJWT(`{"sub":"user_1","type":"refresh"}`, refreshSig)
)

// cursorRequest returns a request of the guest to the Cursor API.
func cursorRequest(method, path, auth string) *http.Request {
	r := httptest.NewRequest(method, "https://"+cursorHost+path, strings.NewReader("{}"))
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	return r
}

// cursorAnswer returns an answer of the Cursor API.
func cursorAnswer(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, ProtoMajor: 1, ProtoMinor: 1,
		Header:        http.Header{"Content-Type": {"application/json"}, "Set-Cookie": {"s=" + accessSig}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

// exchangeKey runs the exchange of the API key through inj, with the
// answer of the provider, and returns the answer for the guest.
func exchangeKey(t *testing.T, inj *Injector, sb *Sandbox, status int, answer string) (int, string) {
	t.Helper()
	v, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	r := cursorRequest("POST", exchangePath, "Bearer "+placeholder(sb, "cursor"))
	if m, err := v.Prepare(r, cursorHost, true); m != nil || err != nil {
		t.Fatalf("Prepare: misuse %v, err %v", m, err)
	}
	if got := r.Header.Values("Authorization"); !slices.Equal(got, []string{"Bearer " + realCursor}) {
		t.Fatalf("the exchange has the authorization %q", got)
	}
	resp := cursorAnswer(status, answer)
	v.ScrubResponse(resp)
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if h := resp.Header.Get("Set-Cookie"); status < 300 && h != "" {
		t.Errorf("the answer has the header Set-Cookie: %s", h)
	}
	return resp.StatusCode, string(b)
}

// TestSessionExchange checks that the guest gets placeholders for the
// session tokens, and that a placeholder becomes the token in a later
// request, also after a restart of the daemon.
func TestSessionExchange(t *testing.T) {
	sb, inj := agentSandbox(t, []string{"cursor"}, map[string]string{"cursor": realCursor})
	status, body := exchangeKey(t, inj, sb, 200,
		`{"accessToken":"`+realAccess+`","refreshToken":"`+realRefresh+`","apiKey":"`+realCursor+`","other":"x"}`)
	if status != 200 {
		t.Fatalf("status %d, body %s", status, body)
	}
	for _, s := range []string{accessSig, refreshSig, realCursor, "other"} {
		if strings.Contains(body, s) {
			t.Errorf("the guest got %q in %s", s, body)
		}
	}
	var got struct{ AccessToken, RefreshToken string }
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	// The agent reads the claims.
	head, _, _ := cutJWT(realAccess)
	if !strings.HasPrefix(got.AccessToken, head+"."+sessionMark) || got.AccessToken == got.RefreshToken {
		t.Errorf("access placeholder %q", got.AccessToken)
	}
	if exp, ok := oauth.JWTExpiry(got.AccessToken); !ok || exp.Unix() != 4102444800 {
		t.Errorf("the placeholder has the expiry time %v, %v", exp, ok)
	}

	// A new injector has no state of the first one.
	for name, i := range map[string]*Injector{"same daemon": inj, "new daemon": NewInjector(newTestStore(t, map[string]string{"cursor": realCursor}))} {
		v, err := i.Load(sb)
		if err != nil {
			t.Fatal(err)
		}
		r := cursorRequest("POST", "/aiserver.v1.AiService/AvailableModels", "Bearer "+got.AccessToken)
		if m, err := v.Prepare(r, cursorHost, true); m != nil || err != nil {
			t.Fatalf("%s: misuse %v, err %v", name, m, err)
		}
		if a := r.Header.Get("Authorization"); a != "Bearer "+realAccess {
			t.Errorf("%s: authorization %q", name, a)
		}
		// The token in an answer becomes the placeholder again.
		resp := cursorAnswer(200, `{"echo":"`+realAccess+`","sig":"`+accessSig+`"}`)
		v.ScrubResponse(resp)
		b, _ := io.ReadAll(resp.Body)
		if strings.Contains(string(b), accessSig) || !strings.Contains(string(b), got.AccessToken) {
			t.Errorf("%s: the answer is %s", name, b)
		}
		if strings.Contains(resp.Header.Get("Set-Cookie"), accessSig) {
			t.Errorf("%s: the header has the token", name)
		}
		if s := v.Redact("failed: " + realAccess); strings.Contains(s, accessSig) {
			t.Errorf("%s: Redact gives %q", name, s)
		}
	}

	// With another API key, the placeholder has no value.
	_, other := agentSandbox(t, []string{"cursor"}, map[string]string{"cursor": otherCursor})
	r := cursorRequest("POST", "/aiserver.v1.AiService/AvailableModels", "Bearer "+got.AccessToken)
	if m, err := other.Prepare(r, sb, cursorHost, true); m != nil || err != nil {
		t.Fatalf("misuse %v, err %v", m, err)
	}
	if a := r.Header.Get("Authorization"); a != "Bearer "+got.AccessToken {
		t.Errorf("another API key changed the authorization to %q", a)
	}
}

// TestSessionOnlyInjected checks the session tokens with the setting
// credentials.only_injected, and the scrub of the gateway (ScrubHost). The
// sealed token of the gateway passes, and a login of another account does
// not. Only an answer to the API key itself tells about the secret.
func TestSessionOnlyInjected(t *testing.T) {
	sb, _ := agentSandbox(t, []string{"cursor"}, map[string]string{"cursor": realCursor})
	inj := NewInjectorOptions(InjectorOptions{Store: newTestStore(t, map[string]string{"cursor": realCursor}), Settings: onlyInjected()})
	send := func(path, auth string) (*Values, *http.Request) {
		t.Helper()
		v, err := inj.Load(sb)
		if err != nil {
			t.Fatal(err)
		}
		r := cursorRequest("POST", path, auth)
		if m, err := v.PrepareGuest(r, cursorHost, true); m != nil || err != nil {
			t.Fatalf("%s: misuse %v, err %v", path, m, err)
		}
		return v, r
	}
	v, r := send(exchangePath, "Bearer "+placeholder(sb, "cursor"))
	if a := r.Header.Get("Authorization"); a != "Bearer "+realCursor || len(v.used) != 1 {
		t.Errorf("exchange: authorization %q, used %d", a, len(v.used))
	}
	resp := cursorAnswer(200, `{"accessToken":"`+realAccess+`","refreshToken":"`+realRefresh+`"}`)
	if err := v.ScrubHost(resp, true); err != nil {
		t.Fatal(err)
	}
	var got struct{ AccessToken string }
	b, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), accessSig) || !strings.Contains(got.AccessToken, sessionMark) {
		t.Fatalf("the guest got %s", b)
	}
	const call = "/aiserver.v1.AiService/AvailableModels"
	v, r = send(call, "Bearer "+got.AccessToken)
	if a := r.Header.Get("Authorization"); a != "Bearer "+realAccess || v.OwnKeyRemoved() || len(v.used) != 0 {
		t.Errorf("sealed token: authorization %q, removed %v, used %d", a, v.OwnKeyRemoved(), len(v.used))
	}
	v, r = send(call, "Bearer "+testJWT(`{"sub":"attacker"}`, refreshSig))
	if a := r.Header.Get("Authorization"); a != "" || !v.OwnKeyRemoved() {
		t.Errorf("token of another account: authorization %q, removed %v", a, v.OwnKeyRemoved())
	}
}

// TestSessionKeyOnlyForExchange checks that no other request gets the API
// key: its answer could give a real token to the guest.
func TestSessionKeyOnlyForExchange(t *testing.T) {
	sb, inj := agentSandbox(t, []string{"cursor"}, map[string]string{"cursor": realCursor})
	ph := "Bearer " + placeholder(sb, "cursor")
	for _, c := range []struct{ method, path string }{
		{"GET", exchangePath},
		{"POST", exchangePath + "/"},
		{"POST", "/auth//exchange_user_api_key"},
		{"POST", "/auth/./exchange_user_api_key"},
		{"POST", "/AUTH/exchange_user_api_key"},
		{"POST", "/auth/exchange%5Fuser_api_key"},
		{"POST", "/x?/auth/exchange_user_api_key"},
		{"POST", "/aiserver.v1.AiService/AvailableModels"},
	} {
		r := cursorRequest(c.method, c.path, ph)
		if m, err := inj.Prepare(r, sb, cursorHost, true); m != nil || err != nil {
			t.Fatalf("%s %s: misuse %v, err %v", c.method, c.path, m, err)
		}
		if a := r.Header.Get("Authorization"); a != ph {
			t.Errorf("%s %s: authorization %q", c.method, c.path, a)
		}
	}
	// Plain HTTP gets no value.
	r := cursorRequest("POST", exchangePath, "")
	if _, err := inj.Prepare(r, sb, cursorHost, false); err != nil {
		t.Fatal(err)
	}
	if a := r.Header.Get("Authorization"); a != "" {
		t.Errorf("plain HTTP: authorization %q", a)
	}
	// The own login of the agent stays.
	own := "Bearer " + testJWT(`{"sub":"user_2"}`, "OWNSIGNATUREOWNSIGNATURE")
	r = cursorRequest("POST", "/aiserver.v1.AiService/AvailableModels", own)
	if _, err := inj.Prepare(r, sb, cursorHost, true); err != nil {
		t.Fatal(err)
	}
	if a := r.Header.Get("Authorization"); a != own {
		t.Errorf("the login of the agent became %q", a)
	}
	// The placeholder of the key cannot go to another host.
	r = httptest.NewRequest("POST", "https://evil.example/", nil)
	r.Header.Set("Authorization", ph)
	if m, err := inj.Prepare(r, sb, "evil.example", true); err != nil || m == nil || m.Service != "cursor" {
		t.Errorf("another host: misuse %v, err %v", m, err)
	}
}

// TestSessionBlocked checks that a session token cannot make or read
// another credential of the account.
func TestSessionBlocked(t *testing.T) {
	sb, inj := agentSandbox(t, []string{"cursor"}, map[string]string{"cursor": realCursor})
	ph, err := sealSession("cursor", []byte(realCursor), realAccess)
	if err != nil {
		t.Fatal(err)
	}
	for path, blocked := range map[string]bool{
		"/aiserver.v1.DashboardService/CreateUserApiKey":             true,
		"/aiserver.v1.DashboardService/createuserapikey/":            true,
		"/aiserver.v1.DashboardService/Create%55serApi%4Bey":         true,
		"/aiserver.v1.DashboardService/Create%2555serApi%254Bey":     true,
		"/aiserver.v1.DashboardService/CreateTeamServiceAccount":     true,
		"/aiserver.v1.DashboardService/GetGithubAccessTokenForRepos": true,
		"/aiserver.v1.DashboardService/MintRealtimeVoiceSecret":      true,
		"/aiserver.v1.DashboardService/GetMe":                        false,
		"/aiserver.v1.DashboardService/GetUserPrivacyMode":           false,
		"/aiserver.v1.DashboardService/GetTokenUsage":                false,
		"/aiserver.v1.AiService/AvailableModels":                     false,
		"/agent.v1.AgentService/RunSSE":                              false,
		"/aiserver.v1.BidiService/BidiAppend":                        false,
	} {
		r := cursorRequest("POST", path, "Bearer "+ph)
		_, err := inj.Prepare(r, sb, cursorHost, true)
		var re *RequestError
		if blocked != (errors.As(err, &re) && re.StatusCode == http.StatusForbidden) {
			t.Errorf("%s: err %v, want blocked %v", path, err, blocked)
		}
		if blocked && strings.Contains(r.Header.Get("Authorization"), accessSig) {
			t.Errorf("%s: the blocked request has the token", path)
		}
	}
}

// TestSessionBadAnswer checks that an answer that the proxy cannot read
// never goes to the guest, and that an error of the provider does.
func TestSessionBadAnswer(t *testing.T) {
	sb, inj := agentSandbox(t, []string{"cursor"}, map[string]string{"cursor": realCursor})
	for name, body := range map[string]string{
		"not JSON":  "token " + realAccess,
		"no object": `["` + realAccess + `"]`,
		"no token":  `{"token":"` + realAccess + `"}`,
		"a number":  `{"accessToken":1,"x":"` + realAccess + `"}`,
		"control":   `{"accessToken":"a\u0001b"}`,
		"too large": `{"accessToken":"` + realAccess + `","x":"` + strings.Repeat("x", maxSessionAnswer) + `"}`,
		"long":      `{"accessToken":"` + strings.Repeat("x", maxSessionToken+1) + `"}`,
	} {
		status, got := exchangeKey(t, inj, sb, 200, body)
		if status != http.StatusBadGateway || strings.Contains(got, accessSig) || !strings.Contains(got, "Sandpit gateway") {
			t.Errorf("%s: status %d, body %s", name, status, got)
		}
	}
	status, got := exchangeKey(t, inj, sb, 404, `{"error":"no key `+realCursor+`"}`)
	if status != 404 || strings.Contains(got, realCursor) || !strings.Contains(got, "no key") {
		t.Errorf("an error of the provider: status %d, body %s", status, got)
	}
}

// TestSealSession checks the two forms of a session token, and a changed
// placeholder.
func TestSealSession(t *testing.T) {
	key := []byte(realCursor)
	for _, token := range []string{realAccess, "opaque-token-0123456789", "a.b.c"} {
		p, err := sealSession("cursor", key, token)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(p, accessSig) || p == token || !visibleASCII(p) {
			t.Errorf("placeholder %q of %q", p, token)
		}
		if got, ok := openSession("cursor", key, p); !ok || got != token {
			t.Errorf("openSession(%q) = %q, %v", p, got, ok)
		}
		if _, ok := openSession("other", key, p); ok {
			t.Error("another service opened the placeholder")
		}
		if _, ok := openSession("cursor", []byte(otherCursor), p); ok {
			t.Error("another key opened the placeholder")
		}
		if _, ok := openSession("cursor", key, p[:len(p)-2]); ok {
			t.Error("openSession takes a cut placeholder")
		}
	}
	// Other claims with the same signature.
	p, _ := sealSession("cursor", key, realAccess)
	forged := testJWT(`{"sub":"user_9"}`, p[strings.LastIndexByte(p, '.')+1:])
	if _, ok := openSession("cursor", key, forged); ok {
		t.Error("openSession takes other claims")
	}
}

func FuzzOpenSession(f *testing.F) {
	key := []byte(realCursor)
	p, _ := sealSession("cursor", key, realAccess)
	for _, s := range []string{p, sessionMark, "a.b." + sessionMark + "AAAA", "..", sessionMark + strings.Repeat("A", 60)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got, ok := openSession("cursor", key, s); ok && got != realAccess {
			t.Errorf("openSession(%q) = %q", s, got)
		}
	})
}

// TestKeyOnly checks a binding that takes only an API key: the OAuth login
// of the service does not go to the sandbox, and the login hosts of the
// provider have no owner.
func TestKeyOnly(t *testing.T) {
	const (
		apiHost   = "generativelanguage.googleapis.com"
		loginHost = "cloudcode-pa.googleapis.com"
		tokenHost = "oauth2.googleapis.com"
		ownToken  = "Bearer ya29.OWNTOKENOFANOTHERPROGRAM"
	)
	login := oauth.Token{Provider: "google", ClientID: "c1", AccessToken: "ya29.REALGEMINITOKENREALGEMINI", RefreshToken: "1//REALGEMINIREFRESH", Origin: oauth.OriginHost}
	rec, err := login.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for _, keyOnly := range []bool{false, true} {
		sb, err := NewSandbox("my-sandbox", []string{"google", "github"})
		if err != nil {
			t.Fatal(err)
		}
		if keyOnly {
			if !sb.SetKeyOnly([]string{"google"}) || sb.SetKeyOnly([]string{"google"}) {
				t.Error("SetKeyOnly gives the wrong result")
			}
		} else if sb.SetKeyOnly(nil) {
			t.Error("SetKeyOnly(nil) changed a new binding")
		}
		store := secrets.NewMemory()
		if err := store.Set(secrets.ScopeGlobal, "google", rec); err != nil {
			t.Fatal(err)
		}
		inj := NewInjector(store)
		if got := slices.Contains(sb.Services(store), "google"); got == keyOnly {
			t.Errorf("key only %v: the login is a service of the sandbox: %v", keyOnly, got)
		}
		if len(sb.Env(store)) != 0 {
			t.Errorf("Env = %v", sb.Env(store))
		}
		for _, h := range []string{loginHost, tokenHost} {
			if got := inj.Bound(sb, h); got == keyOnly {
				t.Errorf("key only %v: Bound(%s) = %v", keyOnly, h, got)
			}
		}
		if keyOnly && inj.Bound(sb, apiHost) {
			t.Errorf("a login that the sandbox does not get binds %s", apiHost)
		}
		r := httptest.NewRequest("POST", "https://"+loginHost+"/v1internal:loadCodeAssist", nil)
		r.Header.Set("Authorization", ownToken)
		if m, err := inj.Prepare(r, sb, loginHost, true); m != nil || err != nil {
			t.Fatalf("misuse %v, err %v", m, err)
		}
		if a := r.Header.Get("Authorization"); (a == ownToken) != keyOnly {
			t.Errorf("key only %v: authorization %q", keyOnly, a)
		}

		// An API key works in both.
		if err := store.Set(secrets.ScopeGlobal, "google", []byte("AIzaREALGOOGLEKEYREALGOOGLE")); err != nil {
			t.Fatal(err)
		}
		if env := sb.Env(store); env["GEMINI_API_KEY"] != placeholder(sb, "google") {
			t.Errorf("Env = %v", env)
		}
		r = httptest.NewRequest("POST", "https://"+apiHost+"/v1beta/models", nil)
		r.Header.Set("X-Goog-Api-Key", placeholder(sb, "google"))
		if _, err := inj.Prepare(r, sb, apiHost, true); err != nil {
			t.Fatal(err)
		}
		if k := r.Header.Get("X-Goog-Api-Key"); k != "AIzaREALGOOGLEKEYREALGOOGLE" {
			t.Errorf("key only %v: the API key is %q", keyOnly, k)
		}
	}
}
