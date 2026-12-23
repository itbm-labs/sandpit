package credentials

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// The tokens of the kit OAuth tests.
const (
	kitOAAccess  = "kit-oa-REAL-ACCESS-0123456789"
	kitOARefresh = "kit-oa-REAL-REFRESH-0123456789"
)

// kitOAuthCred returns the oauth form of the test kit credential
// acme-oauth: the token endpoint auth.example.com/oauth/token and the
// resource host api.example.com.
func kitOAuthCred(apiKey *spec.APIKey) spec.Credential {
	return spec.Credential{Service: "acme-oauth", Phase: spec.Phases{"runtime"}, APIKey: apiKey, OAuth: &spec.OAuth{
		TokenEndpoint: &spec.TokenEndpoint{Host: "auth.example.com", Path: "/oauth/token"},
		ResourceHosts: []string{"api.example.com"},
		CredentialFile: &spec.CredentialFile{Path: "~/.acme/credentials.json", Structure: map[string]any{
			"token": "{{.AccessToken}}", "refresh": "{{.RefreshToken}}", "expiresAt": "{{.ExpiresAt}}",
		}},
	}}
}

// kitOAuthRecord returns a record of a kit login.
func kitOAuthRecord(t *testing.T) []byte {
	t.Helper()
	return encodeToken(t, oauth.Token{Provider: oauth.KitProviderName, AccessToken: kitOAAccess, RefreshToken: kitOARefresh,
		ExpiresAt: time.Now().Add(time.Hour).UTC(), Origin: oauth.OriginSandbox})
}

// kitOAuthSetup returns a sandbox with the phase 1 services and an
// active kit binding acme-oauth, its definition, the store and an
// injector.
func kitOAuthSetup(t *testing.T, apiKey *spec.APIKey) (*Sandbox, Service, secrets.Store, *Injector) {
	t.Helper()
	store := newTestStore(t, allSecrets())
	sb := newTestSandbox(t)
	if _, err := sb.EnsureKit([]string{"acme-oauth"}); err != nil {
		t.Fatal(err)
	}
	def, err := ServiceFromKit("acme", kitOAuthCred(apiKey), "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.ActivateKit([]Service{def}); err != nil {
		t.Fatal(err)
	}
	return sb, def, store, NewInjector(store)
}

func TestServiceFromKitOAuth(t *testing.T) {
	def, err := ServiceFromKit("acme", kitOAuthCred(nil), "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(def.Hosts, []string{"api.example.com", "auth.example.com"}) || !slices.Equal(def.OwnedHeaders, []string{"authorization"}) ||
		len(def.EnvVars) != 0 || len(def.Inject) != 0 || def.kitOAuth == nil {
		t.Errorf("definition %+v", def)
	}

	// With an apiKey: the inject domains are resource hosts too.
	def, err = ServiceFromKit("acme", kitOAuthCred(&spec.APIKey{Name: "ACME_KEY", Inject: []spec.Inject{{Domain: "up.example.com", Header: "X-Key"}}}), "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(def.Hosts, []string{"up.example.com", "api.example.com", "auth.example.com"}) ||
		!slices.Equal(def.OwnedHeaders, []string{"x-key", "authorization"}) || !slices.Equal(def.EnvVars, []string{"ACME_KEY"}) ||
		!slices.Equal(def.kitOAuth.resource, []string{"api.example.com", "up.example.com"}) {
		t.Errorf("definition %+v %+v", def, def.kitOAuth)
	}

	// A token endpoint with a port, and with no resource host.
	def, err = ServiceFromKit("acme", spec.Credential{Service: "acme-oauth", Phase: spec.Phases{"runtime"}, OAuth: &spec.OAuth{
		TokenEndpoint: &spec.TokenEndpoint{Host: "auth.example.com:8443"},
	}}, "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(def.Hosts, []string{"auth.example.com:8443"}) {
		t.Errorf("hosts %q", def.Hosts)
	}
	// Too many resource hosts.
	many := make([]string, maxKitInject+1)
	for i := range many {
		many[i] = "h" + strings.Repeat("x", i) + ".example.com"
	}
	if _, err := ServiceFromKit("acme", spec.Credential{Service: "acme-oauth", Phase: spec.Phases{"runtime"}, OAuth: &spec.OAuth{ResourceHosts: many}}, "runtime"); err == nil {
		t.Error("no error for too many resource hosts")
	}
}

func TestKitOAuthEndpoint(t *testing.T) {
	sb, _, _, _ := kitOAuthSetup(t, nil)
	for _, tt := range []struct {
		host, path string
		want       bool
	}{
		{"auth.example.com", "/oauth/token", true},
		{"auth.example.com:443", "/oauth/token", true},
		{"AUTH.example.com", "/oauth/%74oken", true},
		{"auth.example.com:8443", "/oauth/token", false},
		{"auth.example.com", "/oauth/other", false},
		{"api.example.com", "/oauth/token", false},
	} {
		kp, ok := sb.KitOAuthEndpoint(tt.host, tt.path)
		if ok != tt.want || (ok && kp.Service != "acme-oauth") {
			t.Errorf("KitOAuthEndpoint(%s, %s) = %v, %v", tt.host, tt.path, kp, ok)
		}
	}
	sb.DeactivateKit()
	if _, ok := sb.KitOAuthEndpoint("auth.example.com", "/oauth/token"); ok {
		t.Error("an inactive binding has a token endpoint")
	}
	var nilSB *Sandbox
	if _, ok := nilSB.KitOAuthEndpoint("auth.example.com", "/oauth/token"); ok {
		t.Error("a nil sandbox has a token endpoint")
	}
}

func TestKitOAuthInject(t *testing.T) {
	sb, def, store, inj := kitOAuthSetup(t, nil)
	a, r := oauth.DefaultKitSentinels("acme-oauth")
	bearer := func(host, v string) *http.Request {
		return guestRequest(t, "POST", "/v1/x", [][2]string{{"Authorization", "Bearer " + v}}, "{}", host)
	}

	// With no value, the binding owns its hosts for the first login.
	for host, want := range map[string]bool{"api.example.com:443": true, "auth.example.com:443": true, "other.example.com:443": false} {
		if got := inj.Bound(sb, host); got != want {
			t.Errorf("Bound(%s) = %v", host, got)
		}
	}
	req := bearer("api.example.com:443", a)
	prepareOK(t, inj, req, sb, "api.example.com:443")
	if got := req.Header.Get("Authorization"); got != "Bearer "+a {
		t.Errorf("no value: Authorization = %q", got)
	}
	if ok, err := HasKitOAuth(store, sb.Name, "acme-oauth"); ok || err != nil {
		t.Errorf("HasKitOAuth = %v, %v", ok, err)
	}

	// With a record, the resource host gets the real access token.
	if err := store.Set(sb.Name, "acme-oauth", kitOAuthRecord(t)); err != nil {
		t.Fatal(err)
	}
	if ok, err := HasKitOAuth(store, sb.Name, "acme-oauth"); !ok || err != nil {
		t.Errorf("HasKitOAuth = %v, %v", ok, err)
	}
	if ok, err := HasKitValue(store, sb.Name, "acme-oauth"); ok || err != nil {
		t.Errorf("HasKitValue = %v, %v", ok, err)
	}
	req = bearer("api.example.com:443", a)
	prepareOK(t, inj, req, sb, "api.example.com:443")
	if got := req.Header.Get("Authorization"); got != "Bearer "+kitOAAccess {
		t.Errorf("record: Authorization = %q", got)
	}
	// The token endpoint gets no token: the OAuth proxy handles it.
	req = guestRequest(t, "POST", "/oauth/token", [][2]string{{"Content-Type", "application/x-www-form-urlencoded"}}, "grant_type=refresh_token&refresh_token="+r, "auth.example.com:443")
	prepareOK(t, inj, req, sb, "auth.example.com:443")
	if req.Header.Get("Authorization") != "" {
		t.Errorf("the token endpoint got %q", req.Header.Get("Authorization"))
	}
	// A real token to another host is a misuse.
	m, err := inj.Prepare(bearer("other.example.com:443", kitOAAccess), sb, "other.example.com:443", true)
	if err != nil || m == nil || !m.Real {
		t.Errorf("misuse %+v, %v", m, err)
	}
	// The answers get the sentinels in the place of the real tokens.
	vals, err := inj.Load(sb)
	if err != nil {
		t.Fatal(err)
	}
	body := "a " + kitOAAccess + " b " + kitOARefresh
	resp := &http.Response{StatusCode: 200, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
	vals.ScrubResponse(resp)
	got, _ := io.ReadAll(resp.Body)
	if string(got) != "a "+a+" b "+r {
		t.Errorf("scrubbed %q", got)
	}
	if s := vals.Redact("x " + kitOAAccess + " " + kitOARefresh); strings.Contains(s, kitOAAccess) || strings.Contains(s, kitOARefresh) {
		t.Errorf("Redact = %q", s)
	}

	// The credential file has the sentinels.
	f := kitOAuthCred(nil).OAuth.CredentialFile
	file, ok, err := KitCredentialFile(store, sb.Name, def, f)
	if err != nil || !ok {
		t.Fatalf("KitCredentialFile = %v, %v", ok, err)
	}
	var cf map[string]any
	if err := json.Unmarshal(file, &cf); err != nil || cf["token"] != a || cf["refresh"] != r {
		t.Errorf("credential file %s: %v", file, err)
	}
	if strings.Contains(string(file), kitOAAccess) || strings.Contains(string(file), kitOARefresh) {
		t.Errorf("the credential file has a real token: %s", file)
	}

	// An inactive binding owns no host: the real token is a misuse, and
	// the sentinel goes as it is.
	sb.DeactivateKit()
	m, err = inj.Prepare(bearer("api.example.com:443", kitOAAccess), sb, "api.example.com:443", true)
	if err != nil || m == nil {
		t.Errorf("inactive misuse %+v, %v", m, err)
	}
	req = bearer("api.example.com:443", a)
	prepareOK(t, inj, req, sb, "api.example.com:443")
	if got := req.Header.Get("Authorization"); got != "Bearer "+a {
		t.Errorf("inactive: Authorization = %q", got)
	}
}

// TestKitOAuthBadRecord checks a record that the binding cannot use: the
// proxy writes no token and tells the guest to log in again.
func TestKitOAuthBadRecord(t *testing.T) {
	sb, _, store, inj := kitOAuthSetup(t, nil)
	a, _ := oauth.DefaultKitSentinels("acme-oauth")
	tok := oauth.Token{Provider: oauth.ProviderAnthropic, AccessToken: kitOAAccess, ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.Set(secrets.ScopeGlobal, "acme-oauth", encodeToken(t, tok)); err != nil {
		t.Fatal(err)
	}
	req := guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Bearer " + a}}, "", "api.example.com:443")
	m, err := inj.Prepare(req, sb, "api.example.com:443", true)
	if err == nil || m != nil || strings.Contains(err.Error(), kitOAAccess) || strings.Contains(err.Error(), a) {
		t.Errorf("record of another provider: %+v, %v", m, err)
	}
	if req.Header.Get("Authorization") == "Bearer "+kitOAAccess {
		t.Error("the proxy wrote the token of another provider")
	}
	def, _ := ServiceFromKit("acme", kitOAuthCred(nil), "runtime")
	if _, ok, err := KitCredentialFile(store, sb.Name, def, kitOAuthCred(nil).OAuth.CredentialFile); err != nil || !ok {
		// The file has only the sentinels, so a record of another
		// provider still gives one.
		t.Errorf("KitCredentialFile = %v, %v", ok, err)
	}
	// A record that does not parse.
	if err := store.Set(secrets.ScopeGlobal, "acme-oauth", []byte(`{"sandpit_oauth":1,"provider":"kit"}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := KitCredentialFile(store, sb.Name, def, kitOAuthCred(nil).OAuth.CredentialFile); !errors.Is(err, ErrKitCredentialFile) {
		t.Errorf("bad record: %v", err)
	}
}

// TestKitOAuthTextValue checks a text value of a kit credential with the
// apiKey form and the oauth form: it goes only to the inject domains, and
// the guest gets no credential file.
func TestKitOAuthTextValue(t *testing.T) {
	sb, def, store, inj := kitOAuthSetup(t, &spec.APIKey{Name: "ACME_KEY", Inject: []spec.Inject{{Domain: "up.example.com", Header: "X-Key"}}})
	if err := store.Set(secrets.ScopeGlobal, "acme-oauth", []byte(realKit)); err != nil {
		t.Fatal(err)
	}
	ph := kitPh(t, sb, "acme-oauth")
	req := guestRequest(t, "GET", "/", [][2]string{{"X-Key", ph}}, "", "up.example.com:443")
	prepareOK(t, inj, req, sb, "up.example.com:443")
	if got := req.Header.Get("X-Key"); got != realKit {
		t.Errorf("X-Key = %q", got)
	}
	m, err := inj.Prepare(guestRequest(t, "GET", "/", [][2]string{{"Authorization", "Bearer " + realKit}}, "", "api.example.com:443"), sb, "api.example.com:443", true)
	if err != nil || m == nil {
		t.Errorf("the text value at a resource host: %+v, %v", m, err)
	}
	if ok, err := HasKitOAuth(store, sb.Name, "acme-oauth"); ok || err != nil {
		t.Errorf("HasKitOAuth = %v, %v", ok, err)
	}
	if _, ok, err := KitCredentialFile(store, sb.Name, def, kitOAuthCred(nil).OAuth.CredentialFile); ok || err != nil {
		t.Errorf("KitCredentialFile = %v, %v", ok, err)
	}
	if _, ok, err := KitCredentialFile(store, sb.Name, def, nil); ok || err != nil {
		t.Errorf("KitCredentialFile(nil) = %v, %v", ok, err)
	}
	apiOnly, err := ServiceFromKit("acme", kitAPIKey("acme-oauth", spec.APIKey{Name: "ACME_KEY"}, "runtime"), "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := KitCredentialFile(store, sb.Name, apiOnly, kitOAuthCred(nil).OAuth.CredentialFile); !errors.Is(err, ErrKitCredentialFile) {
		t.Errorf("no oauth form: %v", err)
	}
}

// TestKitOAuthBuiltin checks a kit credential with the oauth form for a
// built-in service with an OAuth provider: a record of the provider owns
// the resource hosts, and the guest has the sentinels of the kit.
func TestKitOAuthBuiltin(t *testing.T) {
	store := secrets.NewMemory()
	if err := store.Set(secrets.ScopeGlobal, "anthropic", encodeToken(t, anthropicToken(time.Now().Add(8*time.Hour)))); err != nil {
		t.Fatal(err)
	}
	sb, err := NewSandbox("kit-box", []string{"github"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sb.EnsureKit([]string{"anthropic"}); err != nil {
		t.Fatal(err)
	}
	def, err := ServiceFromKit("claude", spec.Credential{Service: "anthropic", Phase: spec.Phases{"runtime"},
		APIKey: &spec.APIKey{Name: "ANTHROPIC_API_KEY", Inject: []spec.Inject{{Domain: "api.anthropic.com", Header: "x-api-key"}}},
		OAuth: &spec.OAuth{
			TokenEndpoint: &spec.TokenEndpoint{Host: "platform.claude.com", Path: "/v1/oauth/token"},
			Sentinels:     &spec.Sentinels{AccessToken: "sk-ant-oat01-proxy-managed", RefreshToken: "sk-ant-ort01-proxy-managed"},
		}}, "runtime")
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.ActivateKit([]Service{def}); err != nil {
		t.Fatal(err)
	}
	inj := NewInjector(store)
	req := guestRequest(t, "POST", "/v1/messages", [][2]string{{"Authorization", "Bearer sk-ant-oat01-proxy-managed"}}, "{}", "api.anthropic.com:443")
	prepareOK(t, inj, req, sb, "api.anthropic.com:443")
	if got := req.Header.Get("Authorization"); got != "Bearer "+oauthAccess {
		t.Errorf("Authorization = %q", got)
	}
	if ok, err := HasKitOAuth(store, sb.Name, "anthropic"); !ok || err != nil {
		t.Errorf("HasKitOAuth = %v, %v", ok, err)
	}
	// A blocked endpoint of the provider gets no token, and loses the
	// owned headers: it would give the guest a real API key.
	req = guestRequest(t, "POST", "/api/oauth/claude_cli/create_api_key",
		[][2]string{{"Authorization", "Bearer sk-ant-oat01-proxy-managed"}, {"X-Api-Key", "x"}}, "{}", "api.anthropic.com:443")
	prepareOK(t, inj, req, sb, "api.anthropic.com:443")
	if got := req.Header.Get("Authorization") + req.Header.Get("X-Api-Key"); got != "" {
		t.Errorf("the blocked endpoint got the headers %q", got)
	}
	// A record of the kit provider is not valid for a built-in service.
	tok := anthropicToken(time.Now().Add(time.Hour))
	tok.Provider = oauth.KitProviderName
	if err := store.Set(sb.Name, "anthropic", encodeToken(t, tok)); err != nil {
		t.Fatal(err)
	}
	req = guestRequest(t, "POST", "/v1/messages", [][2]string{{"Authorization", "Bearer sk-ant-oat01-proxy-managed"}}, "{}", "api.anthropic.com:443")
	if _, err := inj.Prepare(req, sb, "api.anthropic.com:443", true); err == nil {
		t.Error("a kit record of a built-in service works")
	}
}

func TestCheckKitCredentialFile(t *testing.T) {
	def, err := ServiceFromKit("acme", kitOAuthCred(nil), "runtime")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		f  *spec.CredentialFile
		ok bool
	}{
		{nil, true},
		{&spec.CredentialFile{Path: "~/.x"}, true},
		{kitOAuthCred(nil).OAuth.CredentialFile, true},
		{&spec.CredentialFile{Structure: map[string]any{"a": "{{.Nope}}"}}, false},
		{&spec.CredentialFile{Structure: map[string]any{"a": "x"}, Format: "ini"}, false},
	} {
		err := CheckKitCredentialFile(def, tt.f)
		if (err == nil) != tt.ok || (err != nil && !errors.Is(err, ErrKitCredentialFile)) {
			t.Errorf("%+v: %v", tt.f, err)
		}
	}
	apiOnly, _ := ServiceFromKit("acme", kitAPIKey("acme-oauth", spec.APIKey{Name: "ACME_KEY"}, "runtime"), "runtime")
	if err := CheckKitCredentialFile(apiOnly, kitOAuthCred(nil).OAuth.CredentialFile); !errors.Is(err, ErrKitCredentialFile) {
		t.Errorf("no oauth form: %v", err)
	}
}
