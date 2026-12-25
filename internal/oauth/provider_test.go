package oauth

import (
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestBuiltinProviders checks the built-in providers against the research
// values of the pinned agent versions (@anthropic-ai/claude-code 2.1.332,
// @openai/codex 0.172.0 and @google/gemini-cli 0.71.1). A change here needs
// a check of the agent sources, for example with scripts/oauth-drift.sh.
func TestBuiltinProviders(t *testing.T) {
	want := []Provider{
		{
			Name:     "anthropic",
			Service:  "anthropic",
			ClientID: "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
			AuthorizeURLs: []string{
				"https://claude.com/cai/oauth/authorize",
				"https://platform.claude.com/oauth/authorize",
			},
			AuthorizeParams: []string{
				"code", "client_id", "response_type", "redirect_uri", "scope",
				"code_challenge", "code_challenge_method", "state",
				"orgUUID", "login_hint", "login_method",
			},
			AuthorizeExtra: map[string]string{"code": "true"},
			TokenURLs: []string{
				"https://platform.claude.com/v1/oauth/token",
				"https://console.anthropic.com/v1/oauth/token",
			},
			TokenEncoding:   "json",
			RefreshEncoding: "json",
			Scopes: []string{
				"org:create_api_key", "user:profile", "user:inference",
				"user:sessions:claude_code", "user:mcp_servers", "user:file_upload",
				"user:plugins", "user:privacy_consents:write",
			},
			GuestScopes: []string{"org:desktop_config", "user:projects:read", "user:projects:write"},
			RefreshScopes: []string{
				"user:profile", "user:inference", "user:sessions:claude_code",
				"user:mcp_servers", "user:file_upload", "user:plugins",
			},
			RedirectPaths:     []string{"/callback"},
			LoopbackHost:      "localhost",
			ManualRedirectURL: "https://platform.claude.com/oauth/code/callback",
			ProfileURL:        "https://api.anthropic.com/api/oauth/profile",
			APIHosts:          []string{"api.anthropic.com"},
			TokenHosts:        []string{"platform.claude.com", "console.anthropic.com"},
			AccessFormat:      "sk-ant-oat01-%s",
			RefreshFormat:     "sk-ant-ort01-%s",
			Blocked: []Endpoint{
				{Method: "POST", Host: "api.anthropic.com", Path: "/api/oauth/claude_cli/create_api_key"},
			},
		},
		{
			Name:          "openai",
			Service:       "openai",
			ClientID:      "app_EMoamEEZ73f0CkXaXp7hrann",
			AuthorizeURLs: []string{"https://auth.openai.com/oauth/authorize"},
			AuthorizeParams: []string{
				"response_type", "client_id", "redirect_uri", "scope",
				"code_challenge", "code_challenge_method", "state",
				"id_token_add_organizations", "codex_cli_simplified_flow", "originator",
				"allowed_workspace_id", "current_workspace_id", "login_hint", "connection",
			},
			AuthorizeExtra: map[string]string{
				"id_token_add_organizations": "true",
				"codex_cli_simplified_flow":  "true",
				"originator":                 "codex_cli_rs",
			},
			TokenURLs:       []string{"https://auth.openai.com/oauth/token"},
			TokenEncoding:   "form",
			RefreshEncoding: "json",
			Scopes: []string{
				"openid", "profile", "email", "offline_access",
				"api.connectors.read", "api.connectors.invoke",
			},
			RedirectPaths: []string{"/auth/callback"},
			LoopbackHost:  "127.0.0.1",
			LoopbackPorts: []uint16{1455, 1457},
			Device: &DeviceEndpoints{
				UserCodeURL:     "https://auth.openai.com/api/accounts/deviceauth/usercode",
				TokenURL:        "https://auth.openai.com/api/accounts/deviceauth/token",
				VerificationURL: "https://auth.openai.com/codex/device",
				RedirectURI:     "https://auth.openai.com/deviceauth/callback",
				Timeout:         15 * time.Minute,
			},
			RevokeURL:       "https://auth.openai.com/oauth/revoke",
			APIHosts:        []string{"chatgpt.com"},
			TokenHosts:      []string{"auth.openai.com"},
			JWTPlaceholders: true,
			AccessFormat:    "%s",
			RefreshFormat:   "%s",
		},
		{
			Name:     "google",
			Service:  "google",
			ClientID: "681255809395-oo8ft2oprdrnp9e3aqf6av3hmdib135j.apps.googleusercontent.com",
			// The public client secret of Gemini CLI, in two parts.
			ClientSecret:  "GOCSPX-" + "4uHgMPm-1o7Sk-geV6Cu5clXFsxl",
			AuthorizeURLs: []string{"https://accounts.google.com/o/oauth2/v2/auth"},
			AuthorizeParams: []string{
				"client_id", "response_type", "redirect_uri", "scope",
				"code_challenge", "code_challenge_method", "state", "access_type",
			},
			AuthorizeExtra:  map[string]string{"access_type": "offline"},
			TokenURLs:       []string{"https://oauth2.googleapis.com/token"},
			TokenEncoding:   "form",
			RefreshEncoding: "form",
			Scopes: []string{
				"https://www.googleapis.com/auth/cloud-platform",
				"https://www.googleapis.com/auth/userinfo.email",
				"https://www.googleapis.com/auth/userinfo.profile",
			},
			RedirectPaths:     []string{"/oauth2callback"},
			LoopbackHost:      "127.0.0.1",
			ManualRedirectURL: "https://codeassist.google.com/authcode",
			ManualCodeOnly:    true,
			APIHosts:          []string{"cloudcode-pa.googleapis.com", "oauth2.googleapis.com"},
			TokenHosts:        []string{"oauth2.googleapis.com"},
			NoRefreshRotation: true,
			AccessFormat:      "ya29.%s",
			RefreshFormat:     "1//%s",
		},
	}
	got := Providers()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("built-in providers differ from the research values:\n got %+v\nwant %+v", got, want)
	}
	if err := ProviderList(got).Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}

// TestProviderHostsInAgentRules checks that each API host, each authorize
// host and the token host of the pinned agent are in the agent rules: the
// rules that claude and codex have now (api.anthropic.com), and the rules
// that the merged plan adds (section 2.6, decision 18: claude.com and
// platform.claude.com for claude, auth.openai.com and chatgpt.com for
// codex), and the rules of a Google login for gemini (section 3.3).
// The BROWSER policy check of a login URL needs the authorize hosts. The
// token URLs after the first one are for older agent versions, and the
// rules do not allow them. The manual page of Gemini CLI is a page for the
// browser of the user: the guest never opens it, so the rules leave it
// out.
func TestProviderHostsInAgentRules(t *testing.T) {
	rules := map[string][]string{
		"anthropic": {"api.anthropic.com", "claude.com", "platform.claude.com"},
		"openai":    {"auth.openai.com", "chatgpt.com"},
		"google":    {"accounts.google.com", "oauth2.googleapis.com", "cloudcode-pa.googleapis.com"},
	}
	browserOnly := map[string]bool{"https://codeassist.google.com/authcode": true}
	for _, p := range Providers() {
		allowed, ok := rules[p.Name]
		if !ok {
			t.Errorf("%s: the test has no agent rules for the provider", p.Name)
		}
		urls := append(slices.Clone(p.AuthorizeURLs), p.TokenURLs[0])
		if p.ManualRedirectURL != "" && !browserOnly[p.ManualRedirectURL] {
			urls = append(urls, p.ManualRedirectURL)
		}
		if p.RevokeURL != "" {
			urls = append(urls, p.RevokeURL)
		}
		if d := p.Device; d != nil {
			urls = append(urls, d.UserCodeURL, d.TokenURL, d.VerificationURL)
		}
		for _, raw := range urls {
			u, err := url.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(allowed, u.Hostname()) {
				t.Errorf("%s: host %s is not in the agent rules", p.Name, u.Hostname())
			}
		}
		for _, h := range p.APIHosts {
			if !slices.Contains(allowed, h) {
				t.Errorf("%s: API host %s is not in the agent rules", p.Name, h)
			}
		}
	}
}

func TestProvidersReturnsCopies(t *testing.T) {
	a := Providers()
	a[0].AuthorizeURLs[0] = "https://evil.example/authorize"
	a[0].AuthorizeExtra["x"] = "y"
	a[1].Device.TokenURL = "https://evil.example/token"
	a[1].LoopbackPorts[0] = 1
	b := Providers()
	if b[0].AuthorizeURLs[0] != "https://claude.com/cai/oauth/authorize" || b[0].AuthorizeExtra["x"] != "" {
		t.Fatal("a change of a copy changed the built-in anthropic provider")
	}
	if b[1].Device.TokenURL == "https://evil.example/token" || b[1].LoopbackPorts[0] != 1455 {
		t.Fatal("a change of a copy changed the built-in openai provider")
	}
	p, _ := LookupProvider("openai")
	p.Scopes[0] = "x"
	if q, _ := LookupProvider("openai"); q.Scopes[0] != "openid" {
		t.Fatal("LookupProvider returned a shared slice")
	}
}

func TestLookupProvider(t *testing.T) {
	if p, ok := LookupProvider("anthropic"); !ok || p.Service != "anthropic" {
		t.Fatalf("LookupProvider(anthropic) = %v, %v", p.Name, ok)
	}
	if p, ok := LookupProvider("google"); !ok || p.Service != "google" {
		t.Fatalf("LookupProvider(google) = %v, %v", p.Name, ok)
	}
	if _, ok := LookupProvider("gitlab"); ok {
		t.Fatal("LookupProvider(gitlab) found a provider")
	}
	if p, ok := ProviderForService("openai"); !ok || p.Name != "openai" {
		t.Fatalf("ProviderForService(openai) = %v, %v", p.Name, ok)
	}
	if _, ok := ProviderForService("github"); ok {
		t.Fatal("ProviderForService(github) found a provider")
	}
	l := ProviderList(Providers())
	cases := []struct {
		host, path, want string
	}{
		{"platform.claude.com", "/v1/oauth/token", "anthropic"},
		{"PLATFORM.claude.com:443", "/v1/oauth/token", "anthropic"},
		{"console.anthropic.com", "/v1/oauth/token", "anthropic"},
		{"auth.openai.com", "/oauth/token", "openai"},
		{"auth.openai.com.", "/oauth/token", "openai"},
		{"auth.openai.com", "/oauth/token/", "openai"},
		{"auth.openai.com", "/oauth//token", "openai"},
		{"auth.openai.com", "/oauth/./token", "openai"},
		{"auth.openai.com", "/x/../oauth/token", "openai"},
		{"auth.openai.com", "/oauth/%74oken", "openai"},
		{"auth.openai.com", "/oauth/%2574oken", "openai"},
		{"auth.openai.com", "/OAuth/Token", "openai"},
		{"auth.openai.com", "/oauth\\token", "openai"},
		{"auth.openai.com", "/oauth/token;jsessionid=1", "openai"},
		{"auth.openai.com", "oauth/token", "openai"},
		{"auth.openai.com", "/oauth/tokens", ""},
		{"auth.openai.com", "/oauth/token/x", ""},
		{"auth.openai.com", "/oauth/revoke", ""},
		{"oauth2.googleapis.com", "/token", "google"},
		{"oauth2.googleapis.com", "/Token/", "google"},
		{"oauth2.googleapis.com", "/tokeninfo", ""},
		{"cloudcode-pa.googleapis.com", "/token", ""},
		{"api.anthropic.com", "/v1/oauth/token", ""},
		{"evil.example", "/oauth/token", ""},
	}
	for _, c := range cases {
		p, ok := l.ForTokenURL(c.host, c.path)
		if got := p.Name; ok != (c.want != "") || got != c.want {
			t.Errorf("ForTokenURL(%q, %q) = %q, %v; want %q", c.host, c.path, got, ok, c.want)
		}
	}
}

func TestProviderMatchers(t *testing.T) {
	a, _ := LookupProvider("anthropic")
	o, _ := LookupProvider("openai")
	if !a.IsAuthorizeURL("claude.com", "/cai/oauth/authorize") || a.IsAuthorizeURL("claude.com", "/oauth/authorize") {
		t.Error("IsAuthorizeURL of anthropic is wrong")
	}
	if !a.IsAPIHost("API.anthropic.com") || a.IsAPIHost("chatgpt.com") {
		t.Error("IsAPIHost of anthropic is wrong")
	}
	if !o.IsTokenHost("auth.openai.com:443") || o.IsTokenHost("api.openai.com") {
		t.Error("IsTokenHost of openai is wrong")
	}
	if !a.IsBlocked("POST", "api.anthropic.com", "/api/oauth/claude_cli/create_api_key") {
		t.Error("the create_api_key endpoint is not blocked")
	}
	if a.IsBlocked("POST", "api.anthropic.com", "/v1/messages") || a.IsBlocked("GET", "api.anthropic.com", "/api/oauth/claude_cli/create_api_key") {
		t.Error("IsBlocked blocks too much")
	}
	for _, p := range []string{
		"/api/oauth/claude_cli/create_api_key/", "/api//oauth/claude_cli/create%5Fapi%5Fkey", "/API/oauth/claude_cli/create_api_key",
		// A bad escape in one place does not stop the decode of the others.
		"/api/oauth/claude_cli/create_api_ke%79;%zz", "/api/oauth/claude_cli%2fcreate_api_key;x=%",
	} {
		if !a.IsBlocked("post", "api.anthropic.com", p) {
			t.Errorf("IsBlocked(%q) is false", p)
		}
	}
	// The authorize URL must match exactly.
	for _, p := range []string{"/cai/oauth/authorize/", "/cai/oauth/%61uthorize", "/CAI/oauth/authorize"} {
		if a.IsAuthorizeURL("claude.com", p) {
			t.Errorf("IsAuthorizeURL(%q) is true", p)
		}
	}
	if !slices.Equal(a.Hosts(), []string{"api.anthropic.com", "platform.claude.com", "console.anthropic.com"}) {
		t.Errorf("Hosts() = %v", a.Hosts())
	}
	if (Endpoint{Host: "x.example", Path: "/p"}).Match("PUT", "X.example", "/p") != true {
		t.Error("an endpoint with no method must match each method")
	}
}

func TestLoginMethods(t *testing.T) {
	a, _ := LookupProvider("anthropic")
	o, _ := LookupProvider("openai")
	if got := a.LoginMethods(); !slices.Equal(got, []LoginMethod{LoginBrowser, LoginManual}) {
		t.Errorf("anthropic login methods = %v", got)
	}
	if got := o.LoginMethods(); !slices.Equal(got, []LoginMethod{LoginBrowser, LoginDevice}) {
		t.Errorf("openai login methods = %v", got)
	}
	if o.HasLoginMethod(LoginManual) || !a.HasLoginMethod(LoginManual) {
		t.Error("HasLoginMethod is wrong")
	}
	g, _ := LookupProvider("google")
	if got := g.LoginMethods(); !slices.Equal(got, []LoginMethod{LoginBrowser, LoginManual}) {
		t.Errorf("google login methods = %v", got)
	}
}

// TestGoogleProvider checks the parts of the google provider that the
// other providers do not have: the client secret, the code-only manual
// page, the host that is an API host and a token host, and the refresh
// token that does not rotate.
func TestGoogleProvider(t *testing.T) {
	g, _ := LookupProvider(ProviderGoogle)
	if got := g.RedirectURI(40123); got != "http://127.0.0.1:40123/oauth2callback" {
		t.Errorf("RedirectURI = %q", got)
	}
	_, challenge := NewPKCE()
	state := NewState()
	for _, redirect := range []string{g.RedirectURI(40123), g.ManualRedirectURL} {
		raw, err := g.AuthorizeURL(redirect, state, challenge)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(raw)
		q := u.Query()
		if u.Host != "accounts.google.com" || u.Path != "/o/oauth2/v2/auth" || q.Get("access_type") != "offline" ||
			q.Get("redirect_uri") != redirect || q.Get("code_challenge_method") != "S256" || q.Get("client_id") != g.ClientID {
			t.Errorf("AuthorizeURL(%s) = %s", redirect, raw)
		}
		if q.Has("client_secret") {
			t.Errorf("AuthorizeURL(%s) has the client secret", redirect)
		}
		for k := range q {
			if !slices.Contains(g.AuthorizeParams, k) {
				t.Errorf("parameter %s is not in AuthorizeParams", k)
			}
		}
	}
	if !g.IsAPIHost("oauth2.googleapis.com") || !g.IsTokenHost("oauth2.googleapis.com") || !g.IsAPIHost("cloudcode-pa.googleapis.com") {
		t.Error("the API and token hosts of google are wrong")
	}
	if g.IsAPIHost("generativelanguage.googleapis.com") || g.IsAPIHost("www.googleapis.com") {
		t.Error("google binds a host that takes an API key or that the plan leaves out")
	}
	if !slices.Equal(g.Hosts(), []string{"cloudcode-pa.googleapis.com", "oauth2.googleapis.com"}) {
		t.Errorf("Hosts() = %v", g.Hosts())
	}
	if g.RevokeURL != "" || g.ProfileURL != "" || g.Device != nil {
		t.Error("google must have no revoke, profile or device endpoint")
	}
}

func TestAuthorizeURL(t *testing.T) {
	o, _ := LookupProvider("openai")
	verifier, challenge := NewPKCE()
	_ = verifier
	state := NewState()
	redirect := o.RedirectURI(1455)
	if redirect != "http://127.0.0.1:1455/auth/callback" {
		t.Fatalf("RedirectURI = %q", redirect)
	}
	raw, err := o.AuthorizeURL(redirect, state, challenge)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "https" || u.Host != "auth.openai.com" || u.Path != "/oauth/authorize" {
		t.Fatalf("AuthorizeURL base = %s://%s%s", u.Scheme, u.Host, u.Path)
	}
	q := u.Query()
	want := map[string]string{
		"client_id":                  o.ClientID,
		"response_type":              "code",
		"redirect_uri":               redirect,
		"scope":                      strings.Join(o.Scopes, " "),
		"code_challenge":             challenge,
		"code_challenge_method":      "S256",
		"state":                      state,
		"id_token_add_organizations": "true",
		"codex_cli_simplified_flow":  "true",
		"originator":                 "codex_cli_rs",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("parameter %s = %q, want %q", k, q.Get(k), v)
		}
	}
	for k := range q {
		if !slices.Contains(o.AuthorizeParams, k) {
			t.Errorf("parameter %s is not in AuthorizeParams", k)
		}
	}
	a, _ := LookupProvider("anthropic")
	if got := a.RedirectURI(54321); got != "http://localhost:54321/callback" {
		t.Errorf("anthropic RedirectURI = %q", got)
	}
	raw, _ = a.AuthorizeURL(a.ManualRedirectURL, state, challenge)
	if u, _ := url.Parse(raw); u.Host != "claude.com" || u.Query().Get("code") != "true" {
		t.Errorf("anthropic AuthorizeURL = %s", raw)
	}
	if _, err := (Provider{}).AuthorizeURL("x", "y", "z"); err == nil {
		t.Error("AuthorizeURL of an empty provider worked")
	}
}

func TestProviderValidate(t *testing.T) {
	base, _ := LookupProvider("openai")
	cases := []struct {
		name   string
		change func(p *Provider)
	}{
		{"bad name", func(p *Provider) { p.Name = "Open AI" }},
		{"no service", func(p *Provider) { p.Service = "" }},
		{"no client", func(p *Provider) { p.ClientID = "" }},
		{"client with space", func(p *Provider) { p.ClientID = "a b" }},
		{"no authorize URL", func(p *Provider) { p.AuthorizeURLs = nil }},
		{"http authorize URL", func(p *Provider) { p.AuthorizeURLs = []string{"http://auth.openai.com/oauth/authorize"} }},
		{"authorize URL with query", func(p *Provider) { p.AuthorizeURLs = []string{"https://auth.openai.com/a?x=1"} }},
		{"authorize URL with user", func(p *Provider) { p.AuthorizeURLs = []string{"https://u@auth.openai.com/a"} }},
		{"missing state parameter", func(p *Provider) { p.AuthorizeParams = []string{"client_id"} }},
		{"extra not a parameter", func(p *Provider) { p.AuthorizeExtra = map[string]string{"foo": "1"} }},
		{"extra overrides state", func(p *Provider) { p.AuthorizeExtra = map[string]string{"state": "1"} }},
		{"no token URL", func(p *Provider) { p.TokenURLs = nil }},
		{"token URL ftp", func(p *Provider) { p.TokenURLs = []string{"ftp://auth.openai.com/t"} }},
		{"bad encoding", func(p *Provider) { p.TokenEncoding = "xml" }},
		{"bad refresh encoding", func(p *Provider) { p.RefreshEncoding = "" }},
		{"no scopes", func(p *Provider) { p.Scopes = nil }},
		{"scope with space", func(p *Provider) { p.Scopes = []string{"a b"} }},
		{"no redirect path", func(p *Provider) { p.RedirectPaths = nil }},
		{"relative redirect path", func(p *Provider) { p.RedirectPaths = []string{"cb"} }},
		{"bad loopback host", func(p *Provider) { p.LoopbackHost = "example.com" }},
		{"low port", func(p *Provider) { p.LoopbackPorts = []uint16{80} }},
		{"http manual URL", func(p *Provider) { p.ManualRedirectURL = "http://example.com/cb" }},
		{"code-only manual login with no URL", func(p *Provider) { p.ManualRedirectURL = ""; p.ManualCodeOnly = true }},
		{"client secret with space", func(p *Provider) { p.ClientSecret = "a b" }},
		{"long client secret", func(p *Provider) { p.ClientSecret = strings.Repeat("s", maxClientSecret+1) }},
		{"device timeout", func(p *Provider) { p.Device.Timeout = 0 }},
		{"device URL", func(p *Provider) { p.Device.TokenURL = "" }},
		{"revoke URL", func(p *Provider) { p.RevokeURL = "javascript:x" }},
		{"no API host", func(p *Provider) { p.APIHosts = nil }},
		{"no token host", func(p *Provider) { p.TokenHosts = nil }},
		{"upper-case host", func(p *Provider) { p.APIHosts = []string{"ChatGPT.com"} }},
		{"two %s", func(p *Provider) { p.AccessFormat = "%s%s" }},
		{"other verb", func(p *Provider) { p.RefreshFormat = "%d" }},
		{"blocked with no path", func(p *Provider) { p.Blocked = []Endpoint{{Host: "x.example"}} }},
	}
	for _, c := range cases {
		p := base.Clone()
		c.change(&p)
		if err := p.Validate(); err == nil {
			t.Errorf("%s: Validate passed", c.name)
		}
	}
	// A fake provider of a test can use http to a loopback address.
	p := base.Clone()
	p.TokenURLs = []string{"http://127.0.0.1:8080/oauth/token"}
	if err := p.Validate(); err != nil {
		t.Errorf("http to a loopback address: %v", err)
	}
	dup := ProviderList{base, base}
	if err := dup.Validate(); err == nil {
		t.Error("two providers with one name passed")
	}
	other := base.Clone()
	other.Name = "other"
	if err := (ProviderList{base, other}).Validate(); err == nil {
		t.Error("two providers with one service passed")
	}
}

func TestPlaceholderForms(t *testing.T) {
	a, _ := LookupProvider("anthropic")
	acc := placeholder(a.AccessFormat)
	if !strings.HasPrefix(acc, "sk-ant-oat01-"+PlaceholderMark) || len(acc) != len("sk-ant-oat01-")+len(PlaceholderMark)+placeholderRandomLen {
		t.Errorf("access placeholder %q has the wrong form", acc)
	}
	if strings.Trim(strings.TrimPrefix(acc, "sk-ant-oat01-"), alphanumeric) != "" {
		t.Errorf("access placeholder %q has a character that is not alphanumeric", acc)
	}
	if got := placeholder("pfx-"); !strings.HasPrefix(got, "pfx-"+PlaceholderMark) {
		t.Errorf("placeholder with no %%s = %q", got)
	}
	if a, b := placeholder("%s"), placeholder("%s"); a == b {
		t.Error("two placeholders are the same")
	}
}

func TestRefreshRequest(t *testing.T) {
	a, _ := LookupProvider("anthropic")
	o, _ := LookupProvider("openai")
	tok := Token{Provider: "anthropic", AccessToken: "a", RefreshToken: "r1"}
	r := a.RefreshRequest(tok)
	if r.Encoding != EncodingJSON || r.GrantType != GrantRefreshToken || r.ClientID != a.ClientID ||
		r.RefreshToken != "r1" || r.Scope != strings.Join(a.RefreshScopes, " ") {
		t.Fatalf("anthropic RefreshRequest = %+v", r)
	}
	tok.Scopes = []string{"user:inference"}
	tok.ClientID = "other-client"
	if r = a.RefreshRequest(tok); r.Scope != "user:inference" || r.ClientID != "other-client" {
		t.Fatalf("anthropic RefreshRequest with scopes = %+v", r)
	}
	r = o.RefreshRequest(Token{Provider: "openai", AccessToken: "a", RefreshToken: "r2", Scopes: []string{"openid"}})
	if r.Encoding != EncodingJSON || r.ClientID != o.ClientID || r.Scope != "" {
		t.Fatalf("openai RefreshRequest = %+v", r)
	}
	ct, body, err := r.Encode()
	if err != nil || ct != ContentTypeJSON {
		t.Fatal(err)
	}
	want := `{"grant_type":"refresh_token","client_id":"app_EMoamEEZ73f0CkXaXp7hrann","refresh_token":"r2"}`
	if string(body) != want {
		t.Fatalf("openai refresh body = %s", body)
	}

	// Google wants the client secret of Gemini CLI in a form, and no
	// scope. A record of another client gets no client secret.
	g, _ := LookupProvider("google")
	r = g.RefreshRequest(Token{Provider: "google", AccessToken: "a", RefreshToken: "r3", Scopes: g.Scopes})
	if r.Encoding != EncodingForm || r.ClientID != g.ClientID || r.ClientSecret != g.ClientSecret || r.Scope != "" {
		t.Fatalf("google RefreshRequest = %+v", r)
	}
	ct, body, err = r.Encode()
	if err != nil || ct != ContentTypeForm {
		t.Fatal(err)
	}
	q, err := url.ParseQuery(string(body))
	if err != nil || len(q) != 4 || q.Get("grant_type") != GrantRefreshToken || q.Get("client_id") != g.ClientID ||
		q.Get("client_secret") != g.ClientSecret || q.Get("refresh_token") != "r3" {
		t.Fatalf("google refresh body has the wrong parameters: %v", slices.Sorted(maps.Keys(q)))
	}
	if r = g.RefreshRequest(Token{Provider: "google", ClientID: "other", AccessToken: "a", RefreshToken: "r3"}); r.ClientSecret != "" {
		t.Error("a refresh of another client got the client secret of Gemini CLI")
	}
}
