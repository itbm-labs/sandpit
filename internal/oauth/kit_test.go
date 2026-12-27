package oauth

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// The secrets of the kit tests. No answer to the guest, log line or event
// may show one of them.
const (
	kxAccess   = "kx-REAL-ACCESS-0123456789abcdef"
	kxRefresh  = "kx-REAL-REFRESH-0123456789abcdef"
	kxID       = "kx-REAL-ID-0123456789abcdef"
	kxCode     = "KXCODEKXCODEKXCODEKXCODE"
	kxVerifier = "KXVERIFIERKXVERIFIERKXVERIFIERKXVERIFIER12345"
	kxService  = "acme-kit"
	kxSandbox  = "kitbox"
	// kxMark is in each value of a request that is not valid, so that a
	// test can find it in an error text.
	kxMark = "zqmarkzq"
)

// kxSecrets are the parts of the secrets that a check looks for.
var kxSecrets = []string{kxAccess, kxRefresh, kxID, kxCode, kxVerifier, "kx-NEW-ACCESS", "kx-ROTATED"}

func TestNewKitProvider(t *testing.T) {
	kp, err := NewKitProvider(kxService, &spec.OAuth{})
	if err != nil {
		t.Fatal(err)
	}
	a, r := DefaultKitSentinels(kxService)
	if kp.HasTokenEndpoint() || kp.TokenURL() != "" || kp.TokenHostPattern() != "" || kp.IsTokenEndpoint("", 443, "/") {
		t.Errorf("a kit with no token endpoint: %+v", kp)
	}
	if kp.AccessSentinel != a || kp.RefreshSentinel != r || kp.AccessField != "access_token" ||
		kp.RefreshField != "refresh_token" || kp.ExpiresField != "expires_in" {
		t.Errorf("defaults %+v", kp)
	}
	if a2, _ := DefaultKitSentinels("other"); a2 == a {
		t.Error("two services have the same default sentinel")
	}

	kp, err = NewKitProvider(kxService, &spec.OAuth{
		TokenEndpoint:  &spec.TokenEndpoint{Host: "Auth.Example.com:8443", Path: "/oauth/token"},
		Sentinels:      &spec.Sentinels{AccessToken: "acme-access-sentinel", RefreshToken: "acme-refresh-sentinel"},
		ResponseFields: &spec.ResponseFields{AccessToken: "at", RefreshToken: "rt", ExpiresIn: "ttl"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if kp.TokenHost != "auth.example.com" || kp.TokenPort != 8443 || kp.TokenHostPattern() != "auth.example.com:8443" ||
		kp.TokenURL() != "https://auth.example.com:8443/oauth/token" {
		t.Errorf("token endpoint %+v %q %q", kp, kp.TokenHostPattern(), kp.TokenURL())
	}
	for _, tt := range []struct {
		host string
		port uint16
		path string
		want bool
	}{
		{"auth.example.com", 8443, "/oauth/token", true},
		{"AUTH.example.com", 8443, "/oauth/token", true},
		{"auth.example.com", 8443, "/oauth/%74oken", true},
		{"auth.example.com", 8443, "//oauth/token", true},
		{"auth.example.com", 443, "/oauth/token", false},
		{"other.example.com", 8443, "/oauth/token", false},
		{"auth.example.com", 8443, "/oauth/other", false},
	} {
		if got := kp.IsTokenEndpoint(tt.host, tt.port, tt.path); got != tt.want {
			t.Errorf("IsTokenEndpoint(%s, %d, %s) = %v", tt.host, tt.port, tt.path, got)
		}
	}
	kp, err = NewKitProvider(kxService, &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: "auth.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if kp.TokenURL() != "" || !kp.IsTokenEndpoint("auth.example.com", 443, "/any/path") || kp.TokenHostPattern() != "auth.example.com" {
		t.Errorf("a token endpoint with no path: %+v", kp)
	}

	for _, tt := range []struct {
		name    string
		service string
		o       *spec.OAuth
		want    error
	}{
		{name: "no oauth", service: kxService},
		{name: "passthrough", service: kxService, o: &spec.OAuth{Passthrough: true}, want: ErrKitPassthrough},
		{name: "service", service: "Kit:" + kxMark, o: &spec.OAuth{}},
		{name: "wildcard host", service: kxService, o: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: "*." + kxMark + ".com"}}},
		{name: "host with a space", service: kxService, o: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: kxMark + " example.com"}}},
		{name: "host with a path", service: kxService, o: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: kxMark + ".example.com/x"}}},
		{name: "port zero", service: kxService, o: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: kxMark + ".example.com:0"}}},
		{name: "port not a number", service: kxService, o: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: kxMark + ".example.com:x"}}},
		{name: "empty host", service: kxService, o: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Path: "/" + kxMark}}},
		{name: "relative path", service: kxService, o: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: "a.example.com", Path: kxMark}}},
		{name: "path with a query", service: kxService, o: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: "a.example.com", Path: "/" + kxMark + "?x"}}},
		{name: "path with a space", service: kxService, o: &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: "a.example.com", Path: "/" + kxMark + " x"}}},
		{name: "short sentinel", service: kxService, o: &spec.OAuth{Sentinels: &spec.Sentinels{AccessToken: "zq"}}},
		{name: "sentinel with a space", service: kxService, o: &spec.OAuth{Sentinels: &spec.Sentinels{AccessToken: kxMark + " x"}}},
		{name: "sentinel with a quote", service: kxService, o: &spec.OAuth{Sentinels: &spec.Sentinels{RefreshToken: kxMark + `"x`}}},
		{name: "long sentinel", service: kxService, o: &spec.OAuth{Sentinels: &spec.Sentinels{AccessToken: kxMark + strings.Repeat("x", maxKitSentinel)}}},
		{name: "same sentinels", service: kxService, o: &spec.OAuth{Sentinels: &spec.Sentinels{AccessToken: kxMark + "-1", RefreshToken: kxMark + "-1"}}},
		{name: "sentinel in the other", service: kxService, o: &spec.OAuth{Sentinels: &spec.Sentinels{AccessToken: kxMark + "-1", RefreshToken: kxMark + "-12"}}},
		{name: "field with a space", service: kxService, o: &spec.OAuth{ResponseFields: &spec.ResponseFields{AccessToken: kxMark + " x"}}},
		{name: "long field", service: kxService, o: &spec.OAuth{ResponseFields: &spec.ResponseFields{RefreshToken: kxMark + strings.Repeat("x", maxKitField)}}},
		{name: "expires field is a token field", service: kxService, o: &spec.OAuth{ResponseFields: &spec.ResponseFields{ExpiresIn: "access_token"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewKitProvider(tt.service, tt.o)
			if err == nil {
				t.Fatal("no error")
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("error %v, want %v", err, tt.want)
			}
			if strings.Contains(strings.ToLower(err.Error()), kxMark) {
				t.Errorf("the error has a value of the request: %v", err)
			}
		})
	}
}

// kxStructure is a credential file structure in the form of the example
// kit of the Kit Specification.
func kxStructure() map[string]any {
	return map[string]any{
		"acmeOauth": map[string]any{
			"accessToken":  "{{.AccessToken}}",
			"refreshToken": "{{ .RefreshToken }}",
			"expiresAt":    "{{.ExpiresAt}}",
			"scopes":       "{{.Scopes}}",
			"note":         "expires at {{.ExpiresAt}}",
		},
		"primaryApiKey": "{{.PrimaryApiKey}}",
	}
}

func TestKitRenderCredentialFile(t *testing.T) {
	kp, err := NewKitProvider(kxService, &spec.OAuth{})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Date(2030, 1, 2, 3, 4, 5, 6_000_000, time.UTC)
	tok := Token{Provider: KitProviderName, AccessToken: kxAccess, RefreshToken: kxRefresh, IDToken: kxID,
		ExpiresAt: exp, Scopes: []string{"read", "write"}}
	out, err := kp.RenderCredentialFile(&spec.CredentialFile{Path: "~/.acme/credentials.json", Structure: kxStructure()}, tok)
	if err != nil {
		t.Fatal(err)
	}
	checkKitClean(t, "the credential file", string(out))
	var got struct {
		Acme struct {
			Access    string   `json:"accessToken"`
			Refresh   string   `json:"refreshToken"`
			ExpiresAt int64    `json:"expiresAt"`
			Scopes    []string `json:"scopes"`
			Note      string   `json:"note"`
		} `json:"acmeOauth"`
		Key *string `json:"primaryApiKey"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	a, r := DefaultKitSentinels(kxService)
	if got.Acme.Access != a || got.Acme.Refresh != r || got.Acme.ExpiresAt != exp.UnixMilli() ||
		!slices.Equal(got.Acme.Scopes, []string{"read", "write"}) || got.Acme.Note != fmt.Sprintf("expires at %d", exp.UnixMilli()) {
		t.Errorf("file %s", out)
	}
	if got.Key != nil {
		t.Errorf("the file has a primary API key: %s", out)
	}

	// TOML, and a record with no refresh token and no expiry time.
	out, err = kp.RenderCredentialFile(&spec.CredentialFile{Structure: kxStructure(), Format: "toml"},
		Token{Provider: KitProviderName, AccessToken: kxAccess})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(out); !strings.Contains(s, `accessToken = '`+a+`'`) || !strings.Contains(s, `refreshToken = ''`) ||
		!strings.Contains(s, "expiresAt = 0") || strings.Contains(s, r) {
		t.Errorf("TOML file %s", out)
	}
	checkKitClean(t, "the TOML file", string(out))

	// No structure: no file.
	for _, f := range []*spec.CredentialFile{nil, {Path: "~/.x"}} {
		if _, err := kp.RenderCredentialFile(f, tok); !errors.Is(err, ErrNoCredentialFile) {
			t.Errorf("no structure: %v", err)
		}
	}
	// A structure or a format that the spec does not allow.
	for _, f := range []*spec.CredentialFile{
		{Structure: map[string]any{"a": "{{.Nope" + kxMark + "}}"}},
		{Structure: map[string]any{"a": "{{.AccessToken}}"}, Format: "yaml-" + kxMark},
		{Structure: map[string]any{"a": "{{ if ." + kxMark + " }}"}},
	} {
		_, err := kp.RenderCredentialFile(f, tok)
		if err == nil || errors.Is(err, ErrNoCredentialFile) || strings.Contains(err.Error(), kxMark) {
			t.Errorf("structure %v: %v", f.Structure, err)
		}
	}
	// A structure with a real token in it: no file.
	if out, err := kp.RenderCredentialFile(&spec.CredentialFile{Structure: map[string]any{"a": "x" + kxRefresh}}, tok); err == nil ||
		strings.Contains(err.Error(), kxRefresh) || out != nil {
		t.Errorf("a structure with a real token: %v", err)
	}
	// A file that is too large.
	big := map[string]any{}
	for i := 0; i < 300; i++ {
		big[fmt.Sprintf("k%d", i)] = strings.Repeat("x", 1024)
	}
	if _, err := kp.RenderCredentialFile(&spec.CredentialFile{Structure: big}, tok); err == nil {
		t.Error("no error for a file that is too large")
	}
	// The values.
	v := kp.CredentialFileValues(Token{AccessToken: kxAccess})
	if v.ExpiresAt != 0 || v.Scopes == nil || len(v.Scopes) != 0 || v.RefreshToken != "" || v.AccessToken != a || v.PrimaryApiKey != "" {
		t.Errorf("values %+v", v)
	}
}

func TestKitParseTokenResponse(t *testing.T) {
	kp, err := NewKitProvider(kxService, &spec.OAuth{ResponseFields: &spec.ResponseFields{AccessToken: "at", RefreshToken: "rt", ExpiresIn: "ttl"}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := kp.ParseTokenResponse([]byte(`{"at":"` + kxAccess + `","rt":"` + kxRefresh + `","ttl":"120","scope":"a b","error":"x"}`))
	if err != nil || !r.HasToken || r.AccessToken != kxAccess || r.RefreshToken != kxRefresh || r.ExpiresIn != 120 || r.Scope != "a b" {
		t.Fatalf("%v %#v", err, r)
	}
	for _, s := range []string{r.String(), fmt.Sprintf("%v %+v %#v %s", r, r, r, r)} {
		checkKitClean(t, "the text of a response", s)
	}
	for _, tt := range []struct {
		name     string
		body     string
		hasToken bool
		ok       bool
	}{
		{"error answer", `{"error":"authorization_pending","error_description":"wait"}`, false, true},
		{"null token", `{"at":null,"error":"slow_down"}`, false, true},
		{"number token", `{"at":12345}`, true, false},
		{"object token", `{"rt":{"x":"y"}}`, true, false},
		{"token with a new line", `{"at":"a\nb"}`, true, false},
		{"duplicate key", `{"at":"a","at":"b"}`, false, false},
		{"not an object", `["at"]`, false, false},
		{"bad lifetime", `{"at":"abcdefgh","ttl":"soon"}`, true, false},
		{"form", `at=abcdefgh`, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, err := kp.ParseTokenResponse([]byte(tt.body))
			if (err == nil) != tt.ok || r.HasToken != tt.hasToken {
				t.Errorf("err %v, HasToken %v", err, r.HasToken)
			}
		})
	}
	if _, err := kp.ParseTokenResponse(bytes.Repeat([]byte(" "), MaxTokenResponse+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("large answer: %v", err)
	}
	if !kp.tokenLike([]byte("at=abc&rt=def")) || !kp.tokenLike([]byte(`{"at":"a","at":"b"}`)) || kp.tokenLike([]byte(`{"device_code":"x"}`)) {
		t.Error("tokenLike")
	}
}

// kitServer is a fake token endpoint of a kit, behind an httptest TLS
// server.
type kitServer struct {
	srv *httptest.Server

	mu sync.Mutex
	// valid is the refresh token that a refresh takes now.
	valid string
	// logins and refreshes count the requests of each grant.
	logins, refreshes int
	// gotRefresh and gotAuth are the refresh tokens and the
	// Authorization headers of the refreshes.
	gotRefresh, gotAuth []string
	// answer, when not nil, writes each answer.
	answer func(w http.ResponseWriter, grant string)
}

func newKitServer(t *testing.T) *kitServer {
	t.Helper()
	k := &kitServer{valid: kxRefresh}
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/token", k.token)
	k.srv = httptest.NewTLSServer(mux)
	t.Cleanup(k.srv.Close)
	return k
}

func (k *kitServer) token(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	vals := url.Values{}
	if strings.HasPrefix(r.Header.Get("Content-Type"), ContentTypeJSON) {
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		for key, v := range m {
			if s, ok := v.(string); ok {
				vals.Set(key, s)
			}
		}
	} else {
		vals, _ = url.ParseQuery(string(body))
	}
	grant := vals.Get("grant_type")
	k.mu.Lock()
	answer := k.answer
	switch grant {
	case GrantAuthorizationCode:
		k.logins++
	case GrantRefreshToken:
		k.refreshes++
		k.gotRefresh = append(k.gotRefresh, vals.Get("refresh_token"))
		k.gotAuth = append(k.gotAuth, r.Header.Get("Authorization"))
	}
	n := k.refreshes
	k.mu.Unlock()
	if answer != nil {
		answer(w, grant)
		return
	}
	w.Header().Set("Content-Type", ContentTypeJSON)
	switch grant {
	case GrantAuthorizationCode:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": kxAccess, "refresh_token": kxRefresh, "id_token": kxID, "expires_in": 60,
			"token_type": "Bearer", "scope": "read write", "user": map[string]any{"name": "Example"},
		})
	case GrantRefreshToken:
		k.mu.Lock()
		defer k.mu.Unlock()
		if vals.Get("refresh_token") != k.valid {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write(RenderTokenError("invalid_grant", "not valid"))
			return
		}
		k.valid = fmt.Sprintf("kx-ROTATED-REFRESH-%04d-abcdef", n)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("kx-NEW-ACCESS-%04d-abcdef", n), "refresh_token": k.valid, "expires_in": 3600,
		})
	default:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(RenderTokenError("unsupported_grant_type", "no"))
	}
}

func (k *kitServer) counts() (logins, refreshes int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.logins, k.refreshes
}

// kitFixture is a Proxy with a fake kit token endpoint, a memory store, an
// event bus and a log buffer.
type kitFixture struct {
	k     *kitServer
	store secrets.Store
	ref   *Refresher
	px    *Proxy
	kp    *KitProvider
	logs  *logBuffer
	evs   func() []string
}

func newKitFixture(t *testing.T, interval time.Duration) *kitFixture {
	t.Helper()
	fx := &kitFixture{k: newKitServer(t), store: secrets.NewMemory(), logs: &logBuffer{}}
	bus := events.NewBus(256)
	sub := bus.SubscribeBuffered(events.Filter{}, 4096)
	t.Cleanup(sub.Close)
	var evs []string
	fx.evs = func() []string {
		// The bus keeps the order, so the subscription has all the events
		// before this one.
		const end = "test.end"
		last := bus.Publish(events.Event{Type: end}).Seq
		for e := range sub.C {
			if e.Seq == last {
				break
			}
			if e.Type != end {
				b, _ := json.Marshal(e)
				evs = append(evs, string(b))
			}
		}
		if n := sub.Dropped(); n != 0 {
			t.Errorf("the test lost %d events", n)
		}
		return slices.Clone(evs)
	}
	logger := slog.New(slog.NewTextHandler(fx.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	state, err := OpenState("")
	if err != nil {
		t.Fatal(err)
	}
	fx.ref, err = NewRefresher(RefresherOptions{Store: fx.store, Providers: ProviderList{}, HTTPClient: fx.k.srv.Client(),
		Bus: bus, Logger: logger, Interval: interval})
	if err != nil {
		t.Fatal(err)
	}
	fx.px, err = NewProxy(ProxyOptions{Refresher: fx.ref, State: state, Bus: bus, Logger: logger})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(fx.k.srv.URL)
	fx.kp, err = NewKitProvider(kxService, &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: u.Host, Path: "/oauth/token"}})
	if err != nil {
		t.Fatal(err)
	}
	return fx
}

// next sends a request to the fake token endpoint, as the gateway does.
func (fx *kitFixture) next(r *http.Request) (*http.Response, error) {
	return fx.k.srv.Client().Transport.RoundTrip(r)
}

// do sends a request of the guest through the proxy.
func (fx *kitFixture) do(t *testing.T, contentType, body string, hdr ...string) (*http.Response, string, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), "POST", fx.k.srv.URL+"/oauth/token", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := fx.px.KitRoundTrip(req, kxSandbox, fx.kp, fx.next, nil)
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

// put stores a record of the kit in the scope.
func (fx *kitFixture) put(t *testing.T, scope string, tok Token) {
	t.Helper()
	b, err := tok.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.store.Set(scope, kxService, b); err != nil {
		t.Fatal(err)
	}
}

// stored returns the record of the scope.
func (fx *kitFixture) stored(t *testing.T, scope string) (Token, bool) {
	t.Helper()
	b, err := fx.store.Get(scope, kxService)
	if errors.Is(err, secrets.ErrNotFound) {
		return Token{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	tok, err := ParseToken(b)
	if err != nil {
		t.Fatal(err)
	}
	return tok, true
}

// checkClean checks the log and the events of the fixture.
func (fx *kitFixture) checkClean(t *testing.T, extra ...string) {
	t.Helper()
	logs := fx.logs.String()
	checkKitClean(t, "the log", logs, append(extra, fx.kp.AccessSentinel, fx.kp.RefreshSentinel)...)
	for _, e := range fx.evs() {
		checkKitClean(t, "an event", e, append(extra, fx.kp.AccessSentinel, fx.kp.RefreshSentinel)...)
	}
}

// checkKitClean fails when s has a secret of the kit tests.
func checkKitClean(t *testing.T, what, s string, extra ...string) {
	t.Helper()
	for _, v := range append(slices.Clone(kxSecrets), extra...) {
		if v != "" && strings.Contains(s, v) {
			t.Errorf("%s shows the secret %q", what, v)
		}
	}
}

// kitRecord returns a record of a kit login that expires in d.
func kitRecord(d time.Duration) Token {
	return Token{Provider: KitProviderName, AccessToken: kxAccess, RefreshToken: kxRefresh,
		ExpiresAt: time.Now().Add(d).UTC(), Scopes: []string{"read"}, Origin: OriginSandbox}
}

// guestTokens reads the tokens of an answer to the guest.
func guestTokens(t *testing.T, body string) (access, refresh string, expiresIn int64, m map[string]any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	access, _ = m["access_token"].(string)
	refresh, _ = m["refresh_token"].(string)
	if f, ok := m["expires_in"].(float64); ok {
		expiresIn = int64(f)
	}
	return access, refresh, expiresIn, m
}

func TestKitLogin(t *testing.T) {
	for _, form := range []bool{false, true} {
		t.Run(fmt.Sprintf("form=%v", form), func(t *testing.T) {
			fx := newKitFixture(t, time.Nanosecond)
			ct, body := ContentTypeJSON, `{"grant_type":"authorization_code","code":"`+kxCode+`","code_verifier":"`+kxVerifier+`","client_id":"acme"}`
			if form {
				ct, body = ContentTypeForm, url.Values{"grant_type": {"authorization_code"}, "code": {kxCode}, "code_verifier": {kxVerifier}}.Encode()
			}
			resp, b, err := fx.do(t, ct, body)
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("%v %v %s", err, resp, b)
			}
			checkKitClean(t, "the answer", b)
			access, refresh, exp, m := guestTokens(t, b)
			if access != fx.kp.AccessSentinel || refresh != fx.kp.RefreshSentinel || exp != 60 || m["token_type"] != "Bearer" ||
				m["scope"] != "read write" || m["id_token"] != nil || m["user"] == nil {
				t.Errorf("answer %s", b)
			}
			tok, ok := fx.stored(t, kxSandbox)
			if !ok || tok.Provider != KitProviderName || tok.AccessToken != kxAccess || tok.RefreshToken != kxRefresh ||
				tok.Origin != OriginSandbox || !slices.Equal(tok.Scopes, []string{"read", "write"}) ||
				time.Until(tok.ExpiresAt) < 50*time.Second || time.Until(tok.ExpiresAt) > 70*time.Second {
				t.Errorf("record %v %+v", ok, tok)
			}
			if _, ok := fx.stored(t, secrets.ScopeGlobal); ok {
				t.Error("the login went to the global scope")
			}
			saw := false
			for _, e := range fx.evs() {
				if strings.Contains(e, `"type":"oauth.login"`) && strings.Contains(e, `"state":"succeeded"`) && strings.Contains(e, kxService) {
					saw = true
				}
			}
			if !saw {
				t.Error("no oauth.login event")
			}
			fx.checkClean(t)
		})
	}
}

// TestKitLoginOnlyInjected checks that credentials.only_injected refuses a
// login of the guest at the token endpoint of a kit.
func TestKitLoginOnlyInjected(t *testing.T) {
	fx := newKitFixture(t, time.Nanosecond)
	fx.px.settings = func() config.Settings {
		return config.Settings{Credentials: config.Credentials{OnlyInjected: true}}
	}
	if _, _, err := fx.do(t, ContentTypeJSON, `{"grant_type":"authorization_code","code":"`+kxCode+`"}`); !isBlocked(err, 400, "access_denied") {
		t.Errorf("login: %v", err)
	}
	if _, ok := fx.stored(t, kxSandbox); ok {
		t.Error("the proxy saved the login")
	}
}

func TestKitLoginAnswers(t *testing.T) {
	login := `{"grant_type":"authorization_code","code":"` + kxCode + `"}`
	for _, tt := range []struct {
		name   string
		answer func(w http.ResponseWriter, grant string)
		status int
		pass   string
	}{
		{name: "form answer", status: http.StatusBadGateway, answer: func(w http.ResponseWriter, _ string) {
			w.Header().Set("Content-Type", ContentTypeForm)
			_, _ = io.WriteString(w, "access_token="+kxAccess+"&refresh_token="+kxRefresh)
		}},
		{name: "duplicate token keys", status: http.StatusBadGateway, answer: func(w http.ResponseWriter, _ string) {
			_, _ = io.WriteString(w, `{"access_token":"`+kxAccess+`","access_token":"x"}`)
		}},
		{name: "number token", status: http.StatusBadGateway, answer: func(w http.ResponseWriter, _ string) {
			_, _ = io.WriteString(w, `{"access_token":12345678,"refresh_token":"`+kxRefresh+`"}`)
		}},
		{name: "token with an error status", status: http.StatusBadGateway, answer: func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"access_token":"`+kxAccess+`"}`)
		}},
		{name: "error answer", status: http.StatusBadRequest, pass: `{"error":"invalid_grant","error_description":"bad code"}`,
			answer: func(w http.ResponseWriter, _ string) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":"invalid_grant","error_description":"bad code"}`)
			}},
		{name: "device code answer", status: http.StatusOK, pass: `{"device_code":"dc-1","user_code":"ABCD","interval":5}`,
			answer: func(w http.ResponseWriter, _ string) {
				_, _ = io.WriteString(w, `{"device_code":"dc-1","user_code":"ABCD","interval":5}`)
			}},
		{name: "pending answer with a null token", status: http.StatusBadRequest, pass: `{"access_token":null,"error":"authorization_pending"}`,
			answer: func(w http.ResponseWriter, _ string) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"access_token":null,"error":"authorization_pending"}`)
			}},
		{name: "answer too large", status: http.StatusBadGateway, answer: func(w http.ResponseWriter, _ string) {
			_, _ = io.WriteString(w, `{"access_token":"`+kxAccess+`","pad":"`+strings.Repeat("x", MaxTokenResponse)+`"}`)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newKitFixture(t, time.Nanosecond)
			fx.k.answer = tt.answer
			resp, b, err := fx.do(t, ContentTypeJSON, login)
			if err != nil || resp.StatusCode != tt.status {
				t.Fatalf("%v %v %s", err, resp, b)
			}
			if tt.pass != "" && b != tt.pass {
				t.Errorf("answer %q, want %q", b, tt.pass)
			}
			checkKitClean(t, "the answer", b)
			if _, ok := fx.stored(t, kxSandbox); ok {
				t.Error("a record was saved")
			}
			fx.checkClean(t)
		})
	}

	// A kit that names other fields: a token in a standard field does not
	// go to the guest, in JSON or in a form.
	for _, form := range []bool{false, true} {
		fx := newKitFixture(t, time.Nanosecond)
		kp, err := NewKitProvider(kxService, &spec.OAuth{
			TokenEndpoint:  &spec.TokenEndpoint{Host: fx.kp.TokenHostPattern(), Path: "/oauth/token"},
			ResponseFields: &spec.ResponseFields{AccessToken: "accessToken", RefreshToken: "refreshToken"},
		})
		if err != nil {
			t.Fatal(err)
		}
		fx.kp = kp
		if form {
			fx.k.answer = func(w http.ResponseWriter, _ string) {
				w.Header().Set("Content-Type", ContentTypeForm)
				_, _ = io.WriteString(w, "id_token="+kxID)
			}
		}
		resp, b, err := fx.do(t, ContentTypeJSON, login)
		if err != nil || resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("standard fields (form %v): %v %v %s", form, err, resp, b)
		}
		checkKitClean(t, "the answer", b)
		if _, ok := fx.stored(t, kxSandbox); ok {
			t.Error("a record was saved")
		}
		fx.checkClean(t)
	}

	// An API key of the sandbox scope stays: no login.
	fx := newKitFixture(t, time.Nanosecond)
	if err := fx.store.Set(kxSandbox, kxService, []byte("api-key-of-the-user-0123456789")); err != nil {
		t.Fatal(err)
	}
	_, _, err := fx.do(t, ContentTypeJSON, login)
	var be *BlockedError
	if !errors.As(err, &be) || be.Status != http.StatusBadRequest || !strings.Contains(string(be.Body), "access_denied") {
		t.Fatalf("login over an API key: %v", err)
	}
	if n, _ := fx.k.counts(); n != 0 {
		t.Errorf("the token endpoint got %d logins", n)
	}
}

// TestKitLoginUnreadable checks that an answer that Sandpit cannot read as
// JSON does not go to the guest as it is. The guest can choose the format and
// the part of an answer with the headers of its request.
func TestKitLoginUnreadable(t *testing.T) {
	// A short text stays readable in a deflate stream, so the token answer
	// has the size of a usual one.
	pad := make([]byte, 0, 600)
	for i := range 300 {
		pad = fmt.Appendf(pad, "%02x", (i*i*7+i*13)%251)
	}
	token := `{"access_token":"` + kxAccess + `","refresh_token":"` + kxRefresh + `","id_token":"` + string(pad) + `"}`
	gz := func(s string) string {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = io.WriteString(w, s)
		_ = w.Close()
		return b.String()
	}
	const xml = `<OAuth><token_type>bearer</token_type><access_token>` + kxAccess + `</access_token></OAuth>`
	type answer = func(w http.ResponseWriter, r *http.Request)
	text := func(contentType, body string, coding ...string) answer {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			for _, c := range coding {
				w.Header().Add("Content-Encoding", c)
			}
			_, _ = io.WriteString(w, body)
		}
	}
	for _, tt := range []struct {
		name   string
		method string // empty: POST
		noPath bool   // the kit names no path of the token endpoint
		noBody bool   // the request has no authorization code in its body
		query  string
		hdr    []string
		answer answer
		status int
		pass   string
		saved  bool
	}{
		{name: "XML", hdr: []string{"Accept", "application/xml"}, status: http.StatusBadGateway, answer: text("application/xml", xml)},
		{name: "XML with an error status", status: http.StatusBadGateway, answer: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, xml)
		}},
		{name: "XML for another method", method: http.MethodPut, noPath: true, status: http.StatusBadGateway, answer: text("application/xml", xml)},
		{name: "plain text", status: http.StatusBadGateway, answer: text("text/plain", kxAccess)},
		{name: "JSON string", status: http.StatusBadGateway, answer: text(ContentTypeJSON, `"`+kxAccess+`"`)},
		{name: "range", hdr: []string{"Range", "bytes=17-50", "If-Range", `"x"`}, status: http.StatusOK, saved: true, answer: func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", `"x"`)
			http.ServeContent(w, r, "a.json", time.Time{}, strings.NewReader(token))
		}},
		{name: "gzip with no header", status: http.StatusBadGateway, answer: text(ContentTypeJSON, gz(token))},
		{name: "identity, then gzip", status: http.StatusBadGateway, answer: text(ContentTypeJSON, gz(token), "identity", "gzip")},
		{name: "identity, then br", status: http.StatusBadGateway, answer: text(ContentTypeJSON, gz(token), "identity", "br")},
		{name: "nested token", status: http.StatusBadGateway, answer: text(ContentTypeJSON, `{"ok":true,"authed_user":{"id":"U1","access_token":"`+kxAccess+`"}}`)},
		{name: "nested token in a list", status: http.StatusBadGateway, answer: text(ContentTypeJSON, `{"ok":true,"list":[1,{"a":[{"refresh_token":"`+kxRefresh+`"}]}]}`)},
		{name: "nested token two times", status: http.StatusBadGateway, answer: text(ContentTypeJSON, `{"user":{"access_token":"`+kxAccess+`","access_token":null}}`)},
		{name: "nested null token", status: http.StatusOK, pass: `{"error":"authorization_pending","user":{"access_token":null,"name":"access_token"}}`,
			answer: text(ContentTypeJSON, `{"error":"authorization_pending","user":{"access_token":null,"name":"access_token"}}`)},
		{name: "form with no token", status: http.StatusOK, pass: "error=authorization_pending&interval=5",
			answer: text(ContentTypeForm+"; charset=utf-8", "error=authorization_pending&interval=5")},
		{name: "form that is not text", status: http.StatusBadGateway, answer: text(ContentTypeForm, gz(token))},
		{name: "empty answer", status: http.StatusNoContent, answer: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }},
		{name: "text with an error status", status: http.StatusTooManyRequests, pass: "slow down", answer: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, "slow down")
		}},
		{name: "form with a nested token", status: http.StatusBadGateway,
			answer: text(ContentTypeForm, "ok=1&authed_user%5Baccess_token%5D="+kxAccess)},
		{name: "form with a nested token and a bad pair", status: http.StatusBadGateway,
			answer: text(ContentTypeForm, "ok=1;a&authed_user[access_token]="+kxAccess)},
		// The lifetime is not valid, but Sandpit can read the answer.
		{name: "pending with a bad lifetime", status: http.StatusOK, pass: `{"status":"pending","expires_in":""}`,
			answer: text(ContentTypeJSON, `{"status":"pending","expires_in":""}`)},
		{name: "nested token with a bad lifetime", status: http.StatusBadGateway,
			answer: text(ContentTypeJSON, `{"expires_in":-1,"user":{"access_token":"`+kxAccess+`"}}`)},
		{name: "ID token with a bad lifetime", status: http.StatusBadGateway,
			answer: text(ContentTypeJSON, `{"expires_in":-1,"id_token":"`+kxAccess+`"}`)},
		{name: "form that is only the token", status: http.StatusBadGateway, answer: text(ContentTypeForm, kxAccess)},
		// With no path, the endpoint is each path of the host. A page of the
		// host is not a token answer, but the answer to each request with
		// parameters can be one.
		{name: "page of the host", method: http.MethodGet, noPath: true, noBody: true, status: http.StatusOK, pass: "<html>help</html>",
			answer: text("text/html", "<html>help</html>")},
		{name: "plain text for a GET with a body", method: http.MethodGet, noPath: true, status: http.StatusBadGateway, answer: text("text/plain", kxAccess)},
		{name: "plain text for a GET with a query", method: http.MethodGet, noPath: true, noBody: true, query: "?code=" + kxCode, status: http.StatusBadGateway,
			answer: text("text/plain", kxAccess)},
		{name: "plain text for a POST with no body", noPath: true, noBody: true, status: http.StatusBadGateway, answer: text("text/plain", kxAccess)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fx := newKitFixture(t, time.Nanosecond)
			srv := httptest.NewTLSServer(http.HandlerFunc(tt.answer))
			t.Cleanup(srv.Close)
			u, _ := url.Parse(srv.URL)
			path := "/oauth/token"
			if tt.noPath {
				path = ""
			}
			kp, err := NewKitProvider(kxService, &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: u.Host, Path: path}})
			if err != nil {
				t.Fatal(err)
			}
			method := cmp.Or(tt.method, http.MethodPost)
			body := "grant_type=authorization_code&code=" + kxCode
			if tt.noBody {
				body = ""
			}
			req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+"/oauth/token"+tt.query, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", ContentTypeForm)
			for i := 0; i+1 < len(tt.hdr); i += 2 {
				req.Header.Set(tt.hdr[i], tt.hdr[i+1])
			}
			resp, err := fx.px.KitRoundTrip(req, kxSandbox, kp, func(r *http.Request) (*http.Response, error) {
				// The gateway asks for a body with no content coding.
				r.Header.Set("Accept-Encoding", "identity")
				return srv.Client().Transport.RoundTrip(r)
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			rb, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			b := string(rb)
			if resp.StatusCode != tt.status || (tt.pass != "" && b != tt.pass) {
				t.Errorf("answer %d %q, want %d %q", resp.StatusCode, b, tt.status, tt.pass)
			}
			checkKitClean(t, "the answer", b)
			if zr, err := gzip.NewReader(strings.NewReader(b)); err == nil {
				plain, _ := io.ReadAll(zr)
				checkKitClean(t, "the answer", string(plain))
			}
			if _, ok := fx.stored(t, kxSandbox); ok != tt.saved {
				t.Errorf("a record was saved: %v, want %v", ok, tt.saved)
			}
			failed := strings.Contains(strings.Join(fx.evs(), "\n"), "oauth.login")
			if want := tt.status == http.StatusBadGateway || tt.saved; failed != want {
				t.Errorf("the login has an event: %v, want %v", failed, want)
			}
			fx.checkClean(t)
		})
	}
}

func TestKitRefreshLocal(t *testing.T) {
	for _, scope := range []string{kxSandbox, secrets.ScopeGlobal} {
		t.Run(scope, func(t *testing.T) {
			fx := newKitFixture(t, time.Nanosecond)
			fx.put(t, scope, kitRecord(time.Hour))
			body := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {fx.kp.RefreshSentinel}}.Encode()
			resp, b, err := fx.do(t, ContentTypeForm, body)
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("%v %v %s", err, resp, b)
			}
			access, refresh, exp, m := guestTokens(t, b)
			if access != fx.kp.AccessSentinel || refresh != fx.kp.RefreshSentinel || exp < 3590 || exp > 3600 || m["scope"] != "read" {
				t.Errorf("answer %s", b)
			}
			if _, n := fx.k.counts(); n != 0 {
				t.Errorf("the token endpoint got %d refreshes for a fresh token", n)
			}
			fx.checkClean(t)
		})
	}
}

func TestKitRefreshUpstream(t *testing.T) {
	fx := newKitFixture(t, time.Nanosecond)
	fx.put(t, kxSandbox, kitRecord(time.Minute))
	body := `{"grant_type":"refresh_token","refresh_token":"` + fx.kp.RefreshSentinel + `","client_id":"acme"}`
	resp, b, err := fx.do(t, ContentTypeJSON, body, "Authorization", "Bearer "+fx.kp.AccessSentinel)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v %s", err, resp, b)
	}
	checkKitClean(t, "the answer", b)
	access, refresh, exp, _ := guestTokens(t, b)
	if access != fx.kp.AccessSentinel || refresh != fx.kp.RefreshSentinel || exp < 3590 || exp > 3600 {
		t.Errorf("answer %s", b)
	}
	fx.k.mu.Lock()
	gotRefresh, gotAuth := slices.Clone(fx.k.gotRefresh), slices.Clone(fx.k.gotAuth)
	fx.k.mu.Unlock()
	if !slices.Equal(gotRefresh, []string{kxRefresh}) || !slices.Equal(gotAuth, []string{"Bearer " + kxAccess}) {
		t.Errorf("the token endpoint got %q %q", gotRefresh, gotAuth)
	}
	tok, _ := fx.stored(t, kxSandbox)
	if tok.AccessToken != "kx-NEW-ACCESS-0001-abcdef" || tok.RefreshToken != "kx-ROTATED-REFRESH-0001-abcdef" ||
		tok.Provider != KitProviderName || time.Until(tok.ExpiresAt) < 50*time.Minute || tok.RefreshedAt.IsZero() {
		t.Errorf("record %+v", tok)
	}

	// The token is fresh now: the host answers.
	resp, b, err = fx.do(t, ContentTypeJSON, body)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v %s", err, resp, b)
	}
	if _, n := fx.k.counts(); n != 1 {
		t.Errorf("the token endpoint got %d refreshes", n)
	}
	fx.checkClean(t)
}

// TestKitSharedField checks a kit that names one field for the two tokens
// (responseFields): the guest gets one sentinel in that field, and a
// refresh with that sentinel goes to the token endpoint with the token.
func TestKitSharedField(t *testing.T) {
	const next = "kx-NEW-ACCESS-SHARED-abcdef"
	fx := newKitFixture(t, time.Nanosecond)
	kp, err := NewKitProvider(kxService, &spec.OAuth{
		TokenEndpoint:  &spec.TokenEndpoint{Host: fx.kp.TokenHostPattern(), Path: "/oauth/token"},
		ResponseFields: &spec.ResponseFields{AccessToken: "token", RefreshToken: "token"},
	})
	if err != nil {
		t.Fatal(err)
	}
	fx.kp = kp
	var got []string
	fx.k.answer = func(w http.ResponseWriter, grant string) {
		w.Header().Set("Content-Type", ContentTypeJSON)
		switch grant {
		case GrantAuthorizationCode:
			_, _ = io.WriteString(w, `{"token":"`+kxAccess+`","expires_in":60}`)
		case GrantRefreshToken:
			fx.k.mu.Lock()
			got = slices.Clone(fx.k.gotRefresh)
			fx.k.mu.Unlock()
			_, _ = io.WriteString(w, `{"token":"`+next+`","expires_in":3600}`)
		}
	}
	resp, b, err := fx.do(t, ContentTypeJSON, `{"grant_type":"authorization_code","code":"`+kxCode+`"}`)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v %s", err, resp, b)
	}
	checkKitClean(t, "the answer", b)
	var m map[string]any
	if err := json.Unmarshal([]byte(b), &m); err != nil || m["token"] != kp.AccessSentinel || len(m) != 2 {
		t.Fatalf("answer %s", b)
	}
	tok, ok := fx.stored(t, kxSandbox)
	if !ok || tok.AccessToken != kxAccess || tok.RefreshToken != kxAccess {
		t.Fatalf("record %v %+v", ok, tok)
	}

	// The token expires within the margin: the guest refreshes with the
	// sentinel of the field, and the token endpoint gets the token.
	tok.ExpiresAt = time.Now().Add(time.Minute).UTC()
	fx.put(t, kxSandbox, tok)
	body := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {kp.AccessSentinel}}.Encode()
	resp, b, err = fx.do(t, ContentTypeForm, body)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v %s", err, resp, b)
	}
	checkKitClean(t, "the answer", b, next)
	m = nil
	if err := json.Unmarshal([]byte(b), &m); err != nil || m["token"] != kp.AccessSentinel {
		t.Fatalf("answer %s", b)
	}
	if !slices.Equal(got, []string{kxAccess}) {
		t.Errorf("the token endpoint got the refresh tokens %q", got)
	}
	tok, _ = fx.stored(t, kxSandbox)
	if tok.AccessToken != next || tok.RefreshToken != next || time.Until(tok.ExpiresAt) < 50*time.Minute {
		t.Errorf("record %+v", tok)
	}
	fx.checkClean(t, next)
}

func TestKitRefreshConcurrent(t *testing.T) {
	fx := newKitFixture(t, time.Hour)
	fx.put(t, kxSandbox, kitRecord(time.Minute))
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock() // so that the server can close when the test fails
	fx.k.answer = func(w http.ResponseWriter, _ string) {
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "kx-NEW-ACCESS-0001-abcdef", "expires_in": 3600})
	}
	body := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {fx.kp.RefreshSentinel}}.Encode()
	var wg sync.WaitGroup
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _, err := fx.do(t, ContentTypeForm, body)
			if err == nil {
				codes[i] = resp.StatusCode
			}
		}()
	}
	// One request sends the refresh, and the others wait for its result.
	waittest.Blocked(t, len(codes)-1, "oauth.wait")
	unblock()
	wg.Wait()
	for i, c := range codes {
		if c != 200 {
			t.Errorf("refresh %d: status %d", i, c)
		}
	}
	if _, n := fx.k.counts(); n != 1 {
		t.Errorf("the token endpoint got %d refreshes, want 1", n)
	}
	tok, _ := fx.stored(t, kxSandbox)
	if tok.AccessToken != "kx-NEW-ACCESS-0001-abcdef" || tok.RefreshToken != kxRefresh {
		t.Errorf("record %+v", tok)
	}
}

func TestKitRefreshFailures(t *testing.T) {
	body := func(fx *kitFixture) string {
		return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {fx.kp.RefreshSentinel}}.Encode()
	}

	t.Run("invalid grant", func(t *testing.T) {
		fx := newKitFixture(t, time.Nanosecond)
		tok := kitRecord(time.Minute)
		tok.RefreshToken = "kx-ROTATED-WRONG-0123456789"
		fx.put(t, kxSandbox, tok)
		resp, b, err := fx.do(t, ContentTypeForm, body(fx))
		if err != nil || resp.StatusCode != http.StatusBadRequest || !strings.Contains(b, "invalid_grant") {
			t.Fatalf("%v %v %s", err, resp, b)
		}
		if got, _ := fx.stored(t, kxSandbox); !got.NeedsLogin {
			t.Error("the record does not need a login")
		}
		resp, b, err = fx.do(t, ContentTypeForm, body(fx))
		if err != nil || resp.StatusCode != http.StatusBadRequest || !strings.Contains(b, "invalid_grant") {
			t.Fatalf("%v %v %s", err, resp, b)
		}
		if _, n := fx.k.counts(); n != 1 {
			t.Errorf("the token endpoint got %d refreshes", n)
		}
		fx.checkClean(t, "kx-ROTATED-WRONG")
	})

	t.Run("server error with a valid token", func(t *testing.T) {
		fx := newKitFixture(t, time.Hour)
		fx.put(t, kxSandbox, kitRecord(time.Minute))
		fx.k.answer = func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"server_error"}`)
		}
		for range 2 {
			resp, b, err := fx.do(t, ContentTypeForm, body(fx))
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("%v %v %s", err, resp, b)
			}
		}
		if _, n := fx.k.counts(); n != 1 {
			t.Errorf("the token endpoint got %d refreshes in one interval", n)
		}
		fx.checkClean(t)
	})

	t.Run("server error with an expired token", func(t *testing.T) {
		fx := newKitFixture(t, time.Nanosecond)
		fx.put(t, kxSandbox, kitRecord(-time.Minute))
		fx.k.answer = func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"server_error"}`)
		}
		resp, b, err := fx.do(t, ContentTypeForm, body(fx))
		if err != nil || resp.StatusCode != http.StatusInternalServerError || !strings.Contains(b, "server_error") {
			t.Fatalf("%v %v %s", err, resp, b)
		}
		fx.checkClean(t)
	})

	t.Run("refusals", func(t *testing.T) {
		fx := newKitFixture(t, time.Nanosecond)
		fx.put(t, kxSandbox, kitRecord(time.Minute))
		s := fx.kp.RefreshSentinel
		for _, tt := range []struct {
			name, ct, body string
			status         int
			code           string
		}{
			{"sentinel in a longer value", ContentTypeForm, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {"x" + s}}.Encode(), 400, "invalid_request"},
			{"sentinel in a key", ContentTypeForm, url.Values{"grant_type": {"refresh_token"}, s: {"x"}}.Encode(), 400, "invalid_request"},
			{"sentinel in a nested JSON value", ContentTypeJSON, `{"grant_type":"refresh_token","x":{"refresh_token":"` + s + `"}}`, 400, "invalid_request"},
			{"sentinel in a text body", "text/plain", "refresh_token=" + s, 400, "invalid_request"},
		} {
			resp, b, err := fx.do(t, tt.ct, tt.body)
			if err != nil || resp.StatusCode != tt.status || !strings.Contains(b, tt.code) {
				t.Errorf("%s: %v %v %s", tt.name, err, resp, b)
			}
		}
		// Another grant with a sentinel.
		_, _, err := fx.do(t, ContentTypeForm, url.Values{"grant_type": {"authorization_code"}, "code": {s}}.Encode())
		var be *BlockedError
		if !errors.As(err, &be) || !strings.Contains(string(be.Body), "unsupported_grant_type") {
			t.Errorf("another grant: %v", err)
		}
		if _, n := fx.k.counts(); n != 0 {
			t.Errorf("the token endpoint got %d refreshes", n)
		}
		// A request that is too large.
		resp, b, err := fx.do(t, ContentTypeForm, "refresh_token="+s+"&pad="+strings.Repeat("x", MaxTokenRequest))
		if err != nil || resp.StatusCode != 400 || !strings.Contains(b, "invalid_request") {
			t.Errorf("large request: %v %v %s", err, resp, b)
		}
		fx.checkClean(t)
	})

	t.Run("no record", func(t *testing.T) {
		fx := newKitFixture(t, time.Nanosecond)
		resp, b, err := fx.do(t, ContentTypeForm, body(fx))
		if err != nil || resp.StatusCode != 400 || !strings.Contains(b, "invalid_grant") {
			t.Fatalf("%v %v %s", err, resp, b)
		}
		// A record of another provider.
		tok := kitRecord(time.Hour)
		tok.Provider = ProviderAnthropic
		fx.put(t, kxSandbox, tok)
		resp, b, err = fx.do(t, ContentTypeForm, body(fx))
		if err != nil || resp.StatusCode != 400 || !strings.Contains(b, "invalid_grant") {
			t.Fatalf("%v %v %s", err, resp, b)
		}
		// A record with no refresh token that expired.
		tok = kitRecord(-time.Minute)
		tok.RefreshToken = ""
		fx.put(t, kxSandbox, tok)
		resp, b, err = fx.do(t, ContentTypeForm, "grant_type=refresh_token&refresh_token="+fx.kp.AccessSentinel)
		if err != nil || resp.StatusCode != 400 || !strings.Contains(b, "invalid_grant") {
			t.Fatalf("%v %v %s", err, resp, b)
		}
		if _, n := fx.k.counts(); n != 0 {
			t.Errorf("the token endpoint got %d refreshes", n)
		}
	})
}

func TestKitRoundTripChecks(t *testing.T) {
	fx := newKitFixture(t, time.Nanosecond)
	req := httptest.NewRequest("POST", fx.k.srv.URL+"/oauth/token", strings.NewReader("{}"))
	var nilProxy *Proxy
	_, err := nilProxy.KitRoundTrip(req, kxSandbox, fx.kp, fx.next, nil)
	var be *BlockedError
	if !errors.As(err, &be) || be.Status != http.StatusForbidden {
		t.Errorf("nil proxy: %v", err)
	}
	if _, err := fx.px.KitRoundTrip(req, kxSandbox, nil, fx.next, nil); !errors.As(err, &be) {
		t.Errorf("nil kit: %v", err)
	}
	for _, sb := range []string{secrets.ScopeGlobal, "", "Bad Name"} {
		req := httptest.NewRequest("POST", fx.k.srv.URL+"/oauth/token", strings.NewReader("{}"))
		if _, err := fx.px.KitRoundTrip(req, sb, fx.kp, fx.next, nil); err == nil {
			t.Errorf("sandbox %q: no error", sb)
		}
	}

	// other gets a request with no sentinel, never one with a sentinel.
	var got []string
	other := func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		got = append(got, string(b))
		return tokenAnswer(r, 200, []byte(`{}`)), nil
	}
	fx.put(t, kxSandbox, kitRecord(time.Hour))
	for _, body := range []string{`{"grant_type":"authorization_code","code":"x"}`, `{"grant_type":"refresh_token","refresh_token":"` + fx.kp.RefreshSentinel + `"}`} {
		req := httptest.NewRequest("POST", fx.k.srv.URL+"/oauth/token", strings.NewReader(body))
		req.Header.Set("Content-Type", ContentTypeJSON)
		resp, err := fx.px.KitRoundTrip(req, kxSandbox, fx.kp, fx.next, other)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%v %v", err, resp)
		}
	}
	if len(got) != 1 || !strings.Contains(got[0], "authorization_code") {
		t.Errorf("other got %q", got)
	}
}

func TestKitBuiltinService(t *testing.T) {
	fx := newProxyFixture(t, false)
	u, _ := url.Parse(fx.up.srv.URL)
	kp, err := NewKitProvider(fx.prov.Service, &spec.OAuth{TokenEndpoint: &spec.TokenEndpoint{Host: u.Host, Path: "/v1/oauth/token"}})
	if err != nil {
		t.Fatal(err)
	}
	do := func(body string) (*http.Response, string, error) {
		req := httptest.NewRequest("POST", fx.up.srv.URL+"/v1/oauth/token", strings.NewReader(body))
		req.Header.Set("Content-Type", ContentTypeJSON)
		resp, err := fx.px.KitRoundTrip(req, pxSandbox, kp, fx.up.next, nil)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b), nil
	}

	// A client that is not the client of the agent.
	_, body := fx.codeExchange("other-client")
	if _, _, err := do(body); err == nil || !strings.Contains(err.Error(), "client") {
		t.Errorf("foreign client: %v", err)
	}
	// The client of the agent: a record of the built-in provider.
	_, body = fx.codeExchange(fx.prov.ClientID)
	resp, b, err := do(body)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v %s", err, resp, b)
	}
	access, refresh, _, _ := guestTokens(t, b)
	if access != kp.AccessSentinel || refresh != kp.RefreshSentinel {
		t.Errorf("answer %s", b)
	}
	tok, ok := fx.stored(t, pxSandbox)
	if !ok || tok.Provider != fx.prov.Name || tok.ClientID != fx.prov.ClientID || tok.AccessToken != pxAccess {
		t.Fatalf("record %+v", tok)
	}
	select {
	case gl := <-fx.logins:
		if gl.Service != fx.prov.Service || gl.Tokens.Access != kp.AccessSentinel || gl.RedirectPort != 45678 {
			t.Errorf("guest login %+v", gl)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnGuestLogin was not called")
	}
	// A refresh with the sentinel: the host answers for a fresh record.
	rb, _ := json.Marshal(map[string]string{"grant_type": "refresh_token", "refresh_token": kp.RefreshSentinel})
	resp, b, err = do(string(rb))
	if err != nil || resp.StatusCode != 200 || !strings.Contains(b, kp.AccessSentinel) || strings.Contains(b, pxAccess) {
		t.Fatalf("refresh %v %v %s", err, resp, b)
	}
	if n := fx.up.refreshes.Load(); n != 0 {
		t.Errorf("the provider got %d refreshes", n)
	}
	// A record of the built-in provider that expires soon is refreshed
	// with the Refresher.
	fx.putRecord(t, pxSandbox, OriginSandbox, time.Minute)
	resp, b, err = do(string(rb))
	if err != nil || resp.StatusCode != 200 || strings.Contains(b, "PXNEWACCESS") {
		t.Fatalf("refresh %v %v %s", err, resp, b)
	}
	if n := fx.up.refreshes.Load(); n != 1 {
		t.Errorf("the provider got %d refreshes", n)
	}
}

// FuzzCredentialFile renders a credential file from any structure and
// format. The file never has a real token, and an error never quotes the
// structure.
func FuzzCredentialFile(f *testing.F) {
	s, _ := json.Marshal(kxStructure())
	f.Add(string(s), "", kxAccess, kxRefresh)
	f.Add(string(s), "toml", kxAccess, "")
	f.Add(`{"a":["{{.Scopes}}",1,true,null,{"b":"{{.ExpiresAt}} x"}]}`, "json", "a", "b")
	f.Add(`{"a":"{{.AccessToken}}{{.RefreshToken}}"}`, "toml", "kit", "oauth")
	f.Add(`{"a":"{{ if .X }}"}`, "json", kxAccess, kxRefresh)
	fixed := []string{
		"the credential file of the kit has a structure or a format that Sandpit cannot write",
		fmt.Sprintf("the credential file of the kit is larger than %d KiB", MaxCredentialFile>>10),
		"the credential file of the kit has a real token, so Sandpit does not write it",
		ErrNoCredentialFile.Error(),
	}
	kp, err := NewKitProvider(kxService, &spec.OAuth{})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, structure, format, access, refresh string) {
		var m map[string]any
		if json.Unmarshal([]byte(structure), &m) != nil {
			m = nil
		}
		tok := Token{Provider: KitProviderName, AccessToken: access, RefreshToken: refresh,
			ExpiresAt: time.Unix(1_900_000_000, 0), Scopes: []string{"read"}}
		out, err := kp.RenderCredentialFile(&spec.CredentialFile{Path: "~/.x", Structure: m, Format: format}, tok)
		if err != nil {
			if out != nil {
				t.Fatal("a file with an error")
			}
			if !slices.Contains(fixed, err.Error()) {
				t.Fatalf("the error text is not fixed: %v", err)
			}
			return
		}
		if len(out) > MaxCredentialFile {
			t.Fatalf("the file has %d bytes", len(out))
		}
		for _, real := range []string{access, refresh} {
			if real != "" && bytes.Contains(out, []byte(real)) {
				t.Fatalf("the file has a real token: %q", out)
			}
		}
		if (format == "" || format == "json") && !json.Valid(out) {
			t.Fatalf("the JSON file does not parse: %q", out)
		}
	})
}

// hasField tells if the JSON text b has a field with one of the names and a
// value that is not null, as encoding/json reads it.
func hasField(t *testing.T, b []byte, names []string) bool {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	var walk func(v any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				if (e != nil && slices.Contains(names, k)) || walk(e) {
					return true
				}
			}
		case []any:
			return slices.ContainsFunc(v, walk)
		}
		return false
	}
	return walk(v)
}

// FuzzKitTokenResponse reads any answer of the token endpoint of a kit.
// The text of the result never shows a token, and the answer to the guest
// never has a real token.
func FuzzKitTokenResponse(f *testing.F) {
	f.Add([]byte(`{"access_token":"` + kxAccess + `","refresh_token":"` + kxRefresh + `","expires_in":60,"id_token":"` + kxID + `"}`))
	f.Add([]byte(`{"at":"abc","rt":"def","ttl":"60","nested":{"refresh_token":"def"},"list":["abc"]}`))
	f.Add([]byte(`{"error":"authorization_pending","access_token":null}`))
	f.Add([]byte(`{"access_token":"\u0061bc","x":"\u0061bc"}`))
	f.Add([]byte(`access_token=abc`))
	f.Add([]byte(`{"token":"abcdefgh","expires_in":60}`))
	f.Add([]byte(`{"a":[{},[1,{"access_token":null,"b":{"\u0061ccess_token":"abc"}}]],"c":"refresh_token"}`))
	kps := make([]*KitProvider, 0, 3)
	for _, o := range []*spec.OAuth{{}, {ResponseFields: &spec.ResponseFields{AccessToken: "at", RefreshToken: "rt", ExpiresIn: "ttl"}},
		{ResponseFields: &spec.ResponseFields{AccessToken: "token", RefreshToken: "token"}}} {
		kp, err := NewKitProvider(kxService, o)
		if err != nil {
			f.Fatal(err)
		}
		kps = append(kps, kp)
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		for _, kp := range kps {
			r, err := kp.ParseTokenResponse(body)
			_ = kp.tokenLike(body)
			if names := kp.tokenNames(); err == nil && !tokenField(body, names) && hasField(t, body, names) {
				t.Fatal("tokenField missed a field that can have a token")
			}
			text := fmt.Sprintf("%v %+v %#v %s", r, r, r, r.String())
			for _, tok := range []string{r.AccessToken, r.RefreshToken} {
				if len(tok) >= 4 && !strings.Contains(r.Error, tok) && strings.Contains(text, tok) {
					t.Fatalf("the text shows a token: %s", text)
				}
			}
			if err != nil {
				if err != nil && (r.AccessToken != "" || r.RefreshToken != "") {
					t.Fatal("tokens with an error")
				}
				continue
			}
			if r.AccessToken == "" {
				continue
			}
			if !visibleASCII(r.AccessToken) || !visibleASCII(r.RefreshToken) || r.ExpiresIn < 0 {
				t.Fatalf("result %#v", r)
			}
			tok := Token{Provider: KitProviderName, AccessToken: r.AccessToken, RefreshToken: r.RefreshToken}
			out, err := kp.guestAnswer(r, tok)
			if err != nil {
				continue
			}
			if !json.Valid(out) {
				t.Fatalf("the answer does not parse: %q", out)
			}
			if hasSecret(out, []string{r.AccessToken, r.RefreshToken}) {
				t.Fatalf("the answer has a real token: %q", out)
			}
		}
	})
}

// FuzzKitSwap puts the real tokens into any refresh request of the guest.
// A request that the proxy sends has no sentinel left.
func FuzzKitSwap(f *testing.F) {
	kp, err := NewKitProvider(kxService, &spec.OAuth{})
	if err != nil {
		f.Fatal(err)
	}
	a, r := kp.AccessSentinel, kp.RefreshSentinel
	f.Add(uint8(0), "grant_type=refresh_token&refresh_token="+r, "", "Bearer "+a)
	f.Add(uint8(1), `{"grant_type":"refresh_token","refresh_token":"`+r+`","n":{"a":1}}`, "x=1", "")
	f.Add(uint8(1), `{"refresh_token":"\u006bit-oauth-refresh-acme-kit-proxy-managed"}`, "", "")
	f.Add(uint8(0), "refresh%5ftoken="+url.QueryEscape(r), "refresh_token="+r, "")
	f.Add(uint8(2), "x"+r, "", "")
	f.Add(uint8(0), "a=%6bit-oauth-access-acme-kit-proxy-managed", "", "")
	cts := []string{ContentTypeForm, ContentTypeJSON, "text/plain", ""}
	tok := Token{Provider: KitProviderName, AccessToken: kxAccess, RefreshToken: kxRefresh}
	sents := kp.sentinels()
	f.Fuzz(func(t *testing.T, ct uint8, body, query, auth string) {
		req := httptest.NewRequest("POST", "https://auth.example.com/oauth/token", nil)
		req.URL.RawQuery = query
		req.Header.Set("Content-Type", cts[int(ct)%len(cts)])
		if auth != "" {
			req.Header["Authorization"] = []string{auth}
		}
		out, nb, err := kp.swapRequest(req, []byte(body), tok)
		if err != nil {
			if !errors.Is(err, errKitSwap) {
				t.Fatalf("error %v", err)
			}
			return
		}
		if containsSentinel(nb, sents) {
			t.Fatalf("the body has a sentinel: %q", nb)
		}
		if containsAny(unescapeLoose(out.URL.RawQuery), sents) {
			t.Fatalf("the query has a sentinel: %q", out.URL.RawQuery)
		}
		for k, vs := range out.Header {
			for _, v := range vs {
				if containsAny(v, sents) {
					t.Fatalf("the header %s has a sentinel: %q", k, v)
				}
			}
		}
		if out.ContentLength != int64(len(nb)) {
			t.Fatalf("length %d, body %d", out.ContentLength, len(nb))
		}
	})
}

// TestKitErrorText checks the error code and the description of a refused
// kit refresh that go to a log and to the guest.
func TestKitErrorText(t *testing.T) {
	for in, want := range map[string]string{
		"invalid_grant":         "invalid_grant",
		"server_error":          "server_error",
		"a1":                    "a1",
		"":                      "server_error",
		"Invalid_Grant":         "server_error",
		"_x":                    "server_error",
		"1x":                    "server_error",
		"bad code":              "server_error",
		kxRefresh:               "server_error",
		strings.Repeat("a", 65): "server_error",
	} {
		if got := kitErrorCode(in); got != want {
			t.Errorf("kitErrorCode(%q) = %q, want %q", in, got, want)
		}
	}
	tok := Token{AccessToken: kxAccess, RefreshToken: kxRefresh}
	if got := kitErrorDesc("the refresh token "+kxRefresh+" is not valid", tok); got != "" {
		t.Errorf("a description with the refresh token: %q", got)
	}
	if got := kitErrorDesc("no", tok); got != "no" {
		t.Errorf("kitErrorDesc = %q", got)
	}
}
