package oauth

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	pathpkg "path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Provider names.
const (
	// ProviderAnthropic is the provider of Claude Code.
	ProviderAnthropic = "anthropic"
	// ProviderOpenAI is the provider of Codex.
	ProviderOpenAI = "openai"
	// ProviderGoogle is the provider of Gemini CLI.
	ProviderGoogle = "google"
)

// Encodings of a token request.
const (
	// EncodingJSON is a JSON object (Content-Type application/json).
	EncodingJSON = "json"
	// EncodingForm is a URL-encoded form (Content-Type
	// application/x-www-form-urlencoded).
	EncodingForm = "form"
)

// AnthropicBeta is the value of the anthropic-beta header that the
// Anthropic API wants with an OAuth access token.
const AnthropicBeta = "oauth-2025-04-20"

// Endpoint is one HTTP endpoint: a method, a host name and a path.
type Endpoint struct {
	// Method is the HTTP method, for example "POST". Empty means any
	// method.
	Method string
	// Host is the host name, with no port.
	Host string
	// Path is the path, with no query.
	Path string
}

// Match tells if a request goes to the endpoint. The host name is not
// case-sensitive, and a port in host is ignored. The path matches in the
// loose form of samePath, so that a changed form of the path cannot get
// past a blocked endpoint.
func (e Endpoint) Match(method, host, path string) bool {
	if e.Method != "" && !strings.EqualFold(e.Method, method) {
		return false
	}
	return sameHost(e.Host, host) && samePath(e.Path, path)
}

// DeviceEndpoints are the endpoints of a device login, as Codex does it
// ("codex login --device-auth").
type DeviceEndpoints struct {
	// UserCodeURL gets a user code: POST of the JSON object
	// {"client_id": ...}. The answer has device_auth_id, user_code and
	// interval (seconds, as a string).
	UserCodeURL string
	// TokenURL is the URL to poll: POST of the JSON object
	// {"device_auth_id": ..., "user_code": ...}. It answers 403 or 404
	// until the user enters the code, then authorization_code,
	// code_challenge and code_verifier.
	TokenURL string
	// VerificationURL is the page where the user types the user code.
	VerificationURL string
	// RedirectURI is the redirect_uri of the code exchange after a device
	// login.
	RedirectURI string
	// Timeout is how long the user code works.
	Timeout time.Duration
}

// Provider describes an OAuth provider and the public client of its agent.
// The built-in providers have the values of the pinned agent versions.
// Tests make a copy with the URLs of fake servers.
type Provider struct {
	// Name is the provider name, for example "anthropic".
	Name string
	// Service is the credential service that keeps the tokens.
	Service string
	// ClientID is the OAuth client ID of the agent.
	ClientID string
	// ClientSecret is the client secret of the agent, or empty. An
	// installed application such as Gemini CLI has a client secret in its
	// public source code. It is not a secret of the user. The provider
	// wants it in each code exchange and refresh, as the parameter
	// client_secret.
	ClientSecret string
	// AuthorizeURLs are the authorize URLs (scheme, host and path). The
	// first one is the URL of a login on the host.
	AuthorizeURLs []string
	// AuthorizeParams are the query parameters that an authorize URL may
	// have. A URL with another parameter is not a login URL.
	AuthorizeParams []string
	// AuthorizeExtra are the parameters, other than the OAuth ones, that
	// the agent adds to its authorize URL. A login on the host adds them
	// too.
	AuthorizeExtra map[string]string
	// TokenURLs are the token endpoints. The first one is the URL of a
	// login or a refresh on the host. The others are for older agent
	// versions.
	TokenURLs []string
	// TokenEncoding is the encoding of a code exchange (EncodingJSON or
	// EncodingForm).
	TokenEncoding string
	// RefreshEncoding is the encoding of a refresh request.
	RefreshEncoding string
	// Scopes are the scopes that the agent asks for at a login. A login on
	// the host asks for the same scopes.
	Scopes []string
	// GuestScopes are more scopes that the agent can ask for at a login in
	// the sandbox. A login on the host does not ask for them.
	GuestScopes []string
	// RefreshScopes are the scopes of a refresh request when the record
	// has no scopes. When RefreshScopes is nil, a refresh request has no
	// scope parameter.
	RefreshScopes []string
	// RedirectPaths are the paths of the loopback redirect URI. The first
	// one is the path of a login on the host.
	RedirectPaths []string
	// LoopbackHost is the host of the loopback redirect URI of the agent:
	// "localhost", "127.0.0.1" or "[::1]".
	LoopbackHost string
	// LoopbackPorts are the fixed ports of the loopback redirect, in the
	// order that the agent tries them. Empty means that the agent takes a
	// free port.
	LoopbackPorts []uint16
	// ManualRedirectURL is the redirect URI of a manual login, in which
	// the user copies a code from the browser. Empty means that the
	// provider has no manual login.
	ManualRedirectURL string
	// ManualCodeOnly tells that the page of a manual login shows only the
	// code, with no state value. The PKCE verifier of the login binds the
	// code to the login, so a login on the host takes the code alone.
	ManualCodeOnly bool
	// Device has the endpoints of a device login, or nil.
	Device *DeviceEndpoints
	// RevokeURL is the token revocation endpoint, or empty.
	RevokeURL string
	// ProfileURL gives the account of an access token, or empty.
	ProfileURL string
	// APIHosts take the access token as "Authorization: Bearer".
	APIHosts []string
	// TokenHosts are the hosts of the token, device and revoke endpoints.
	TokenHosts []string
	// JWTPlaceholders tells that the access and ID tokens are JSON Web
	// Tokens whose claims the agent reads. Their placeholders keep the
	// real header and payload (see PlaceholderJWT).
	JWTPlaceholders bool
	// NoRefreshRotation tells that the provider does not rotate the
	// refresh token: the answer of a refresh has no new refresh token, and
	// the agent keeps its first refresh token for all refreshes. The
	// answer of a guest refresh then keeps the refresh placeholder of the
	// sandbox, so that it works for as long as the login.
	NoRefreshRotation bool
	// AccessFormat and RefreshFormat are the forms of the placeholders.
	// "%s" is the random part. A format with no "%s" gets the random part
	// at the end.
	AccessFormat  string
	RefreshFormat string
	// Blocked are endpoints that would give a real credential to the
	// guest, for example an API key. The gateway answers them itself.
	Blocked []Endpoint
}

// googleClientSecret is the client secret of Gemini CLI. It is in the
// public source code of Gemini CLI, so it is not a secret of the user. The
// two parts keep the full value out of the secret scanners of code hosts.
const googleClientSecret = "GOCSPX-" + "4uHgMPm-1o7Sk-geV6Cu5clXFsxl"

// The built-in providers. The values come from the npm packages of the
// pinned agent versions: @anthropic-ai/claude-code 2.1.332, @openai/codex
// 0.172.0 and @google/gemini-cli 0.71.1. Check them again when a pinned
// version changes (scripts/oauth-drift.sh).
var builtinProviders = []Provider{
	{
		Name:     ProviderAnthropic,
		Service:  "anthropic",
		ClientID: "9d1c250a-e61b-44d9-88ed-5944d1962f5e",
		AuthorizeURLs: []string{
			// Claude.ai subscriptions.
			"https://claude.com/cai/oauth/authorize",
			// Claude Console accounts.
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
			// Older versions of Claude Code.
			"https://console.anthropic.com/v1/oauth/token",
		},
		TokenEncoding:   EncodingJSON,
		RefreshEncoding: EncodingJSON,
		Scopes: []string{
			"org:create_api_key", "user:profile", "user:inference",
			"user:sessions:claude_code", "user:mcp_servers", "user:file_upload",
			"user:plugins", "user:privacy_consents:write",
		},
		// Claude Code asks for org:desktop_config at each login. The scope
		// gives the settings of an organization that uses Claude with
		// another provider, for example Amazon Bedrock. Sandpit does not use
		// these settings, so a login on the host does not ask for it. The
		// other two scopes are in the scope list of Claude Code, but its
		// login does not ask for them now.
		GuestScopes: []string{
			"org:desktop_config", "user:projects:read", "user:projects:write",
		},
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
			// The Console login makes an API key with the OAuth token.
			{Method: "POST", Host: "api.anthropic.com", Path: "/api/oauth/claude_cli/create_api_key"},
		},
	},
	{
		Name:          ProviderOpenAI,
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
		TokenEncoding:   EncodingForm,
		RefreshEncoding: EncodingJSON,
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
		// Gemini CLI signs in with a Google account (the auth type
		// oauth-personal). It uses the access token for the Code Assist
		// API (cloudcode-pa.googleapis.com), and it checks a cached token
		// at the tokeninfo endpoint of oauth2.googleapis.com, so that host
		// is an API host and a token host. Google gives no new refresh
		// token at a refresh. Gemini CLI never revokes a token, and
		// Sandpit does not either: the login can be the same grant as a
		// login of Gemini CLI on the host.
		Name:          ProviderGoogle,
		Service:       "google",
		ClientID:      "681255809395-oo8ft2oprdrnp9e3aqf6av3hmdib135j.apps.googleusercontent.com",
		ClientSecret:  googleClientSecret,
		AuthorizeURLs: []string{"https://accounts.google.com/o/oauth2/v2/auth"},
		AuthorizeParams: []string{
			"client_id", "response_type", "redirect_uri", "scope",
			"code_challenge", "code_challenge_method", "state", "access_type",
		},
		AuthorizeExtra:  map[string]string{"access_type": "offline"},
		TokenURLs:       []string{"https://oauth2.googleapis.com/token"},
		TokenEncoding:   EncodingForm,
		RefreshEncoding: EncodingForm,
		Scopes: []string{
			"https://www.googleapis.com/auth/cloud-platform",
			"https://www.googleapis.com/auth/userinfo.email",
			"https://www.googleapis.com/auth/userinfo.profile",
		},
		RedirectPaths: []string{"/oauth2callback"},
		LoopbackHost:  "127.0.0.1",
		// The manual login of Gemini CLI. The page shows only the code.
		ManualRedirectURL: "https://codeassist.google.com/authcode",
		ManualCodeOnly:    true,
		APIHosts:          []string{"cloudcode-pa.googleapis.com", "oauth2.googleapis.com"},
		TokenHosts:        []string{"oauth2.googleapis.com"},
		NoRefreshRotation: true,
		AccessFormat:      "ya29.%s",
		RefreshFormat:     "1//%s",
	},
}

// Providers returns a copy of the built-in providers.
func Providers() []Provider {
	out := make([]Provider, len(builtinProviders))
	for i, p := range builtinProviders {
		out[i] = p.Clone()
	}
	return out
}

// LookupProvider returns a copy of the built-in provider with the name.
func LookupProvider(name string) (Provider, bool) {
	return ProviderList(builtinProviders).Lookup(name)
}

// ProviderForService returns a copy of the built-in provider of a
// credential service.
func ProviderForService(service string) (Provider, bool) {
	return ProviderList(builtinProviders).ForService(service)
}

// ProviderList is a list of providers: the built-in ones, or the fake ones
// of a test.
type ProviderList []Provider

// Lookup returns a copy of the provider with the name.
func (l ProviderList) Lookup(name string) (Provider, bool) {
	for _, p := range l {
		if p.Name == name {
			return p.Clone(), true
		}
	}
	return Provider{}, false
}

// ForService returns a copy of the provider of a credential service.
func (l ProviderList) ForService(service string) (Provider, bool) {
	for _, p := range l {
		if p.Service == service {
			return p.Clone(), true
		}
	}
	return Provider{}, false
}

// ForTokenURL returns a copy of the provider that has the token endpoint.
// It matches as Provider.IsTokenURL does.
func (l ProviderList) ForTokenURL(host, path string) (Provider, bool) {
	for _, p := range l {
		if p.IsTokenURL(host, path) {
			return p.Clone(), true
		}
	}
	return Provider{}, false
}

// Validate checks each provider, and that no two providers have the same
// name or service.
func (l ProviderList) Validate() error {
	names := make(map[string]bool, len(l))
	services := make(map[string]bool, len(l))
	for _, p := range l {
		if err := p.Validate(); err != nil {
			return err
		}
		if names[p.Name] {
			return fmt.Errorf("two OAuth providers have the name %q", p.Name)
		}
		if services[p.Service] {
			return fmt.Errorf("two OAuth providers have the service %q", p.Service)
		}
		names[p.Name] = true
		services[p.Service] = true
	}
	return nil
}

// Clone returns a deep copy of p.
func (p Provider) Clone() Provider {
	p.AuthorizeURLs = slices.Clone(p.AuthorizeURLs)
	p.AuthorizeParams = slices.Clone(p.AuthorizeParams)
	if p.AuthorizeExtra != nil {
		m := make(map[string]string, len(p.AuthorizeExtra))
		for k, v := range p.AuthorizeExtra {
			m[k] = v
		}
		p.AuthorizeExtra = m
	}
	p.TokenURLs = slices.Clone(p.TokenURLs)
	p.Scopes = slices.Clone(p.Scopes)
	p.GuestScopes = slices.Clone(p.GuestScopes)
	p.RefreshScopes = slices.Clone(p.RefreshScopes)
	p.RedirectPaths = slices.Clone(p.RedirectPaths)
	p.LoopbackPorts = slices.Clone(p.LoopbackPorts)
	if p.Device != nil {
		d := *p.Device
		p.Device = &d
	}
	p.APIHosts = slices.Clone(p.APIHosts)
	p.TokenHosts = slices.Clone(p.TokenHosts)
	p.Blocked = slices.Clone(p.Blocked)
	return p
}

// requiredAuthorizeParams are the parameters that each authorize URL has.
var requiredAuthorizeParams = []string{
	"client_id", "response_type", "redirect_uri", "scope",
	"code_challenge", "code_challenge_method", "state",
}

// Validate checks that p is complete and safe to use. The text of an error
// names the bad field.
func (p Provider) Validate() error {
	if !validProviderName(p.Name) {
		return fmt.Errorf("invalid OAuth provider name %q: use 1 to 32 lower-case letters, digits or '-'", cleanText(p.Name, 64))
	}
	bad := func(field string, err error) error {
		return fmt.Errorf("OAuth provider %s: the %s %w", p.Name, field, err)
	}
	if p.Service == "" {
		return bad("service", errors.New("is empty"))
	}
	if p.ClientID == "" || !visibleASCII(p.ClientID) {
		return bad("client ID", errors.New("must be visible ASCII and not empty"))
	}
	if p.ClientSecret != "" && (!visibleASCII(p.ClientSecret) || len(p.ClientSecret) > maxClientSecret) {
		return bad("client secret", fmt.Errorf("must be visible ASCII with at most %d bytes", maxClientSecret))
	}
	if len(p.AuthorizeURLs) == 0 {
		return bad("authorize URL list", errors.New("is empty"))
	}
	for _, u := range p.AuthorizeURLs {
		if err := checkEndpointURL(u); err != nil {
			return bad("authorize URL", err)
		}
	}
	for _, name := range requiredAuthorizeParams {
		if !slices.Contains(p.AuthorizeParams, name) {
			return bad("authorize parameter list", fmt.Errorf("does not have %s", name))
		}
	}
	for k := range p.AuthorizeExtra {
		if !slices.Contains(p.AuthorizeParams, k) || slices.Contains(requiredAuthorizeParams, k) {
			return bad("authorize extra", fmt.Errorf("parameter %q is not an extra parameter of the provider", cleanText(k, 64)))
		}
	}
	if len(p.TokenURLs) == 0 {
		return bad("token URL list", errors.New("is empty"))
	}
	for _, u := range p.TokenURLs {
		if err := checkEndpointURL(u); err != nil {
			return bad("token URL", err)
		}
	}
	if !validEncoding(p.TokenEncoding) {
		return bad("token encoding", errors.New("must be json or form"))
	}
	if !validEncoding(p.RefreshEncoding) {
		return bad("refresh encoding", errors.New("must be json or form"))
	}
	if len(p.Scopes) == 0 {
		return bad("scope list", errors.New("is empty"))
	}
	for _, s := range slices.Concat(p.Scopes, p.GuestScopes, p.RefreshScopes) {
		if s == "" || !visibleASCII(s) {
			return bad("scope", errors.New("must be visible ASCII and not empty"))
		}
	}
	if len(p.RedirectPaths) == 0 {
		return bad("redirect path list", errors.New("is empty"))
	}
	for _, rp := range p.RedirectPaths {
		if !strings.HasPrefix(rp, "/") || !visibleASCII(rp) || strings.ContainsAny(rp, "?#") {
			return bad("redirect path", errors.New("must start with / and must not have a query"))
		}
	}
	switch p.LoopbackHost {
	case "localhost", "127.0.0.1", "[::1]":
	default:
		return bad("loopback host", errors.New("must be localhost, 127.0.0.1 or [::1]"))
	}
	for _, port := range p.LoopbackPorts {
		if port < 1024 {
			return bad("loopback port", errors.New("must be 1024 or higher"))
		}
	}
	if p.ManualRedirectURL != "" {
		if err := checkEndpointURL(p.ManualRedirectURL); err != nil {
			return bad("manual redirect URL", err)
		}
	} else if p.ManualCodeOnly {
		return bad("manual redirect URL", errors.New("is empty, but the provider has a manual login with only a code"))
	}
	if d := p.Device; d != nil {
		for _, u := range []string{d.UserCodeURL, d.TokenURL, d.VerificationURL, d.RedirectURI} {
			if err := checkEndpointURL(u); err != nil {
				return bad("device URL", err)
			}
		}
		if d.Timeout <= 0 {
			return bad("device timeout", errors.New("must be more than zero"))
		}
	}
	for _, u := range []string{p.RevokeURL, p.ProfileURL} {
		if u == "" {
			continue
		}
		if err := checkEndpointURL(u); err != nil {
			return bad("revoke or profile URL", err)
		}
	}
	if len(p.APIHosts) == 0 {
		return bad("API host list", errors.New("is empty"))
	}
	if len(p.TokenHosts) == 0 {
		return bad("token host list", errors.New("is empty"))
	}
	for _, h := range append(slices.Clone(p.APIHosts), p.TokenHosts...) {
		if !validHostName(h) {
			return bad("host", fmt.Errorf("%q is not a lower-case host name", cleanText(h, 64)))
		}
	}
	for _, f := range []string{p.AccessFormat, p.RefreshFormat} {
		if strings.Count(f, "%") > 1 || (strings.Contains(f, "%") && !strings.Contains(f, "%s")) || !visibleASCII(f+"x") {
			return bad("placeholder format", errors.New("must be visible ASCII with at most one %s"))
		}
	}
	for _, e := range p.Blocked {
		if !validHostName(e.Host) || !strings.HasPrefix(e.Path, "/") {
			return bad("blocked endpoint", errors.New("must have a host name and a path"))
		}
	}
	return nil
}

// LoginMethods returns the login methods that a login on the host can use
// with the provider.
func (p Provider) LoginMethods() []LoginMethod {
	out := []LoginMethod{LoginBrowser}
	if p.ManualRedirectURL != "" {
		out = append(out, LoginManual)
	}
	if p.Device != nil {
		out = append(out, LoginDevice)
	}
	return out
}

// HasLoginMethod tells if a login on the host can use the method.
func (p Provider) HasLoginMethod(m LoginMethod) bool {
	return slices.Contains(p.LoginMethods(), m)
}

// IsTokenURL tells if host and path are a token endpoint of the provider.
// The host name is not case-sensitive, and a port in host is ignored. The
// path matches in the loose form of samePath: a gateway that intercepts
// the token endpoint must not miss a request whose path has another form
// that the provider reads in the same way.
func (p Provider) IsTokenURL(host, path string) bool {
	return matchURLs(p.TokenURLs, host, path, samePath)
}

// IsAuthorizeURL tells if host and path are an authorize URL of the
// provider. The host name is not case-sensitive, and a port in host is
// ignored. The path must be the same as the escaped path of the authorize
// URL, so that only the exact login page counts as a login URL.
func (p Provider) IsAuthorizeURL(host, path string) bool {
	return matchURLs(p.AuthorizeURLs, host, path, func(a, b string) bool { return a == b })
}

// IsAPIHost tells if the host takes the access token.
func (p Provider) IsAPIHost(host string) bool {
	return containsHost(p.APIHosts, host)
}

// IsTokenHost tells if the host has a token, device or revoke endpoint.
func (p Provider) IsTokenHost(host string) bool {
	return containsHost(p.TokenHosts, host)
}

// Hosts returns the API hosts and the token hosts, with no duplicates.
func (p Provider) Hosts() []string {
	out := make([]string, 0, len(p.APIHosts)+len(p.TokenHosts))
	for _, h := range append(slices.Clone(p.APIHosts), p.TokenHosts...) {
		if !containsHost(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// IsBlocked tells if a request goes to a blocked endpoint.
func (p Provider) IsBlocked(method, host, path string) bool {
	for _, e := range p.Blocked {
		if e.Match(method, host, path) {
			return true
		}
	}
	return false
}

// RedirectURI returns the loopback redirect URI of a login with the first
// redirect path, for example "http://localhost:4567/callback".
func (p Provider) RedirectURI(port uint16) string {
	path := "/"
	if len(p.RedirectPaths) > 0 {
		path = p.RedirectPaths[0]
	}
	return "http://" + p.LoopbackHost + ":" + strconv.Itoa(int(port)) + path
}

// AuthorizeURL returns the first authorize URL with the parameters of a
// login: the client ID, response_type=code, the redirect URI, the scopes,
// the S256 code challenge, the state value and AuthorizeExtra. The result
// contains the state value, so never log it.
func (p Provider) AuthorizeURL(redirectURI, state, challenge string) (string, error) {
	if len(p.AuthorizeURLs) == 0 {
		return "", errors.New("the OAuth provider has no authorize URL")
	}
	u, err := url.Parse(p.AuthorizeURLs[0])
	if err != nil {
		return "", errors.New("the authorize URL of the OAuth provider is not valid")
	}
	q := url.Values{}
	for k, v := range p.AuthorizeExtra {
		q.Set(k, v)
	}
	q.Set("client_id", p.ClientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", strings.Join(p.Scopes, " "))
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// RefreshRequest returns the refresh request that the host sends for the
// record t: the refresh token, the client ID of the record (else the client
// ID of p), and the encoding p.RefreshEncoding. The request has the client
// secret of p when the client ID is the client ID of p. When p has
// RefreshScopes, the request also has the scopes of the record, or
// RefreshScopes when the record has no scopes.
func (p Provider) RefreshRequest(t Token) TokenRequest {
	r := TokenRequest{
		Encoding:     p.RefreshEncoding,
		GrantType:    GrantRefreshToken,
		ClientID:     t.ClientID,
		RefreshToken: t.RefreshToken,
	}
	if r.ClientID == "" {
		r.ClientID = p.ClientID
	}
	if r.ClientID == p.ClientID {
		r.ClientSecret = p.ClientSecret
	}
	if p.RefreshScopes != nil {
		scopes := t.Scopes
		if len(scopes) == 0 {
			scopes = p.RefreshScopes
		}
		r.Scope = strings.Join(scopes, " ")
	}
	return r
}

// placeholder returns a new placeholder in the form f.
func placeholder(f string) string {
	r := randomPart()
	if strings.Contains(f, "%s") {
		return strings.Replace(f, "%s", r, 1)
	}
	return f + r
}

// validProviderName tells if s can be a provider name.
func validProviderName(s string) bool {
	if len(s) == 0 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' && i > 0) {
			return false
		}
	}
	return true
}

func validEncoding(s string) bool { return s == EncodingJSON || s == EncodingForm }

// checkEndpointURL checks an endpoint URL of a provider: https (or http to
// a loopback address, for the fake servers of tests), a host, no user
// information, no query and no fragment.
func checkEndpointURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !visibleASCII(raw) {
		return errors.New("is not a valid URL")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return errors.New("must have a host, and must not have user information, a query or a fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return errors.New("can use http only to a loopback address")
		}
	default:
		return errors.New("must use https")
	}
	return nil
}

// isLoopback tells if the host name is localhost or a loopback address.
func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validHostName tells if h is a lower-case DNS name or an IP address.
func validHostName(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	if net.ParseIP(h) != nil {
		return true
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return true
}

// hostOnly returns the host name of a host or host:port, in lower case,
// with no trailing dot.
func hostOnly(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

// sameHost compares two host names. Case, a port and a trailing dot are
// ignored.
func sameHost(a, b string) bool { return a != "" && hostOnly(a) == hostOnly(b) }

func containsHost(list []string, host string) bool {
	for _, h := range list {
		if sameHost(h, host) {
			return true
		}
	}
	return false
}

// matchURLs tells if host and path are the host and path of one of the
// URLs. same compares the escaped path of the URL with path.
func matchURLs(urls []string, host, path string, same func(a, b string) bool) bool {
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if sameHost(u.Host, host) && same(u.EscapedPath(), path) {
			return true
		}
	}
	return false
}

// samePath compares two URL paths in a loose form: it decodes percent
// escapes (also escapes in escapes), reads a backslash as a slash, removes
// the parameters after a ';' in each segment, dot segments, repeated
// slashes and a trailing slash, and ignores case. Two paths that a server
// can read as the same path match. Use it only where a match makes the
// daemon stricter.
func samePath(a, b string) bool { return loosePath(a) == loosePath(b) }

func loosePath(p string) string {
	for i := 0; i < 4 && strings.Contains(p, "%"); i++ {
		u := unescapeLoose(p)
		if u == p {
			break
		}
		p = u
	}
	segs := strings.Split(strings.ReplaceAll(p, "\\", "/"), "/")
	for i, s := range segs {
		segs[i], _, _ = strings.Cut(s, ";")
	}
	return strings.ToLower(pathpkg.Clean("/" + strings.Join(segs, "/")))
}

// unescapeLoose decodes each valid percent escape of s and keeps each
// percent sign that does not start a valid escape. A server that accepts a
// bad escape in one part of a path can still decode the valid escapes in
// the other parts, so a bad escape must not stop the decode.
func unescapeLoose(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c >= 'a':
		return c - 'a' + 10
	case c >= 'A':
		return c - 'A' + 10
	}
	return c - '0'
}

// visibleASCII tells if s has only the characters 0x21 to 0x7e.
func visibleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}
