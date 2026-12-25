package credentials

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// OAuthRefreshMargin is the time before the expiry of an access token at
// which LoadContext and Prepare refresh the OAuth record on the host.
const OAuthRefreshMargin = time.Minute

// OAuthHooks give the injector the OAuth state of the daemon. The OAuth
// manager of the daemon implements them with an oauth.State and an
// oauth.Refresher. All methods must be safe for concurrent use.
type OAuthHooks interface {
	// Placeholders returns each placeholder that the sandbox has for the
	// OAuth login of the service, of all generations that the daemon
	// keeps (oauth.State.Known).
	Placeholders(sandbox, service string) []string
	// Current returns the current placeholders of the sandbox for the
	// service (oauth.State.Current).
	Current(sandbox, service string) (oauth.GuestTokens, bool)
	// Lookup tells which token a placeholder of the sandbox and the
	// service stands for (oauth.State.Lookup).
	Lookup(sandbox, service, placeholder string) (oauth.TokenKind, bool)
	// Fresh returns the OAuth record of the secret scope and the service,
	// refreshed on the host when the access token expires within margin
	// (oauth.Refresher.Fresh). It waits for the refresh until ctx ends,
	// and the refresh must go on after that. The injector gives a context
	// that has ended when it does not want to wait. On an error, Fresh
	// returns the newest record that it has, when it has one.
	Fresh(ctx context.Context, scope, service string, margin time.Duration) (oauth.Token, error)
}

// InjectorOptions configure NewInjectorOptions.
type InjectorOptions struct {
	// Store keeps the secret values.
	Store secrets.Store
	// Custom gives the definitions of the custom secrets. With nil, the
	// custom bindings of a sandbox are not active.
	Custom CustomLookup
	// OAuth gives the placeholders of the OAuth logins and refreshes the
	// records. With nil, the injector still injects the access token of
	// an OAuth record, but it knows no OAuth placeholder and never
	// refreshes a record.
	OAuth OAuthHooks
	// Providers are the OAuth providers. Nil means the built-in providers
	// (oauth.Providers).
	Providers oauth.ProviderList
	// RateLimits are the rate limits of the bindings. Prepare takes one
	// request from the limit of each binding that it writes. Nil means no
	// limit.
	RateLimits *RateLimiter
	// Rejections keeps the secrets that a server refused (see
	// Values.Answered). Nil means that the injector keeps none.
	Rejections *Rejections
	// Settings returns the settings in force. The injector reads
	// credentials.only_injected and credentials.own_key_hosts from them for
	// each request. Nil means that a guest can use keys of its own.
	Settings func() config.Settings
}

// NewInjectorOptions returns an injector with the options. It reads the
// values, the custom definitions and the OAuth state at request time, so
// a new value or a new login has an effect at once. The gateway and the
// server must use the same options.
func NewInjectorOptions(o InjectorOptions) *Injector {
	i := newInjector(o.Store, o.Custom)
	i.oauth = o.OAuth
	i.limits = o.RateLimits
	i.rejections = o.Rejections
	i.settings = o.Settings
	if o.Providers != nil {
		i.providers = compileProviders(o.Providers)
	}
	return i
}

// LoadContext is Load for a request with the context ctx. It also
// refreshes on the host each OAuth record whose access token expires
// within OAuthRefreshMargin, through the OAuth hooks. While the access
// token still works, LoadContext does not wait: the values have the
// current access token, and the refresh goes on in the background. So a
// slow OAuth provider does not stop the other requests of the sandbox.
// When the access token has expired, LoadContext waits for the refresh, or
// until ctx ends. When the refresh fails, the values have the access token
// of the old record.
func (i *Injector) LoadContext(ctx context.Context, sb *Sandbox) (*Values, error) {
	return i.values(ctx, sb, true)
}

// ValueFormatOf returns the format of a secret value of the service:
// ValueOAuth when the service has an OAuth provider and the value is an
// OAuth record (oauth.IsToken), else the ValueFormat of the service.
func ValueFormatOf(svc Service, value []byte) string {
	if svc.OAuth != "" && oauth.IsToken(value) {
		return ValueOAuth
	}
	return svc.ValueFormat
}

// oauthProvider is an OAuth provider with parsed host patterns.
type oauthProvider struct {
	p     oauth.Provider
	api   []hostPattern
	token []hostPattern
}

// defaultProviders are the built-in providers, by name.
var defaultProviders = compileProviders(oauth.Providers())

func compileProviders(list oauth.ProviderList) map[string]*oauthProvider {
	out := make(map[string]*oauthProvider, len(list))
	for _, p := range list {
		op := &oauthProvider{p: p.Clone()}
		for _, h := range p.APIHosts {
			if hp, err := parseHostPattern(h); err == nil {
				op.api = append(op.api, hp)
			}
		}
		for _, h := range p.TokenHosts {
			if hp, err := parseHostPattern(h); err == nil {
				op.token = append(op.token, hp)
			}
		}
		out[p.Name] = op
	}
	return out
}

// isAPIHost tells if the host takes the access token.
func (op *oauthProvider) isAPIHost(host string, port uint16) bool {
	return matchAny(op.api, host, port)
}

// matchHost tells if the host is an API host or a token host.
func (op *oauthProvider) matchHost(host string, port uint16) bool {
	return matchAny(op.api, host, port) || matchAny(op.token, host, port)
}

func matchAny(ps []hostPattern, host string, port uint16) bool {
	for _, p := range ps {
		if p.match(host, port) {
			return true
		}
	}
	return false
}

// provider returns the OAuth provider of a service, or nil.
func (i *Injector) provider(svc Service) *oauthProvider {
	if svc.OAuth == "" {
		return nil
	}
	providers := i.providers
	if providers == nil {
		providers = defaultProviders
	}
	return providers[svc.OAuth]
}

// bindingProvider returns the OAuth provider of the service of a binding,
// or nil. A binding that takes only an API key has no provider.
func (i *Injector) bindingProvider(b Binding, svc Service) *oauthProvider {
	if b.KeyOnly {
		return nil
	}
	return i.provider(svc)
}

// takes tells if the binding can use a value of the service. A binding
// that takes only an API key cannot use an OAuth record.
func (b Binding) takes(svc Service, value []byte) bool {
	return !b.KeyOnly || ValueFormatOf(svc, value) != ValueOAuth
}

func (s *Sandbox) setKeyOnly(services []string) bool {
	if s == nil {
		return false
	}
	changed := false
	for i, b := range s.Bindings {
		if b.Custom || b.Kit != nil {
			continue
		}
		if only := slices.Contains(services, b.Service); only != b.KeyOnly {
			s.Bindings[i].KeyOnly = only
			changed = true
		}
	}
	return changed
}

// errOAuthProvider is the error of an OAuth record of another provider.
var errOAuthProvider = errors.New("the OAuth record is for another provider")

// loadOAuth fills the OAuth fields of a value of a service with an OAuth
// provider: the placeholders that the sandbox got, and the parsed record.
// With refresh, it refreshes a record that expires within
// OAuthRefreshMargin.
func (i *Injector) loadOAuth(ctx context.Context, sandbox string, v *value, refresh bool) {
	svc := v.b.Service
	if h := i.oauth; h != nil && validSandboxScope(sandbox) {
		v.known = h.Placeholders(sandbox, svc)
		v.current, _ = h.Current(sandbox, svc)
		for _, p := range v.known {
			if k, ok := h.Lookup(sandbox, svc, p); ok && k == oauth.TokenAccess {
				v.access = append(v.access, p)
			}
		}
	}
	if v.real == nil || !oauth.IsToken(v.real) {
		return
	}
	v.format = ValueOAuth
	t, err := oauth.ParseToken(v.real)
	switch {
	case err != nil:
		v.tokErr = err
		return
	case t.Provider != v.prov.p.Name:
		v.tokErr = errOAuthProvider
		return
	}
	v.tok = t
	if !refresh || i.oauth == nil || t.NeedsLogin || t.RefreshToken == "" ||
		!t.ExpiresWithin(time.Now(), OAuthRefreshMargin) {
		return
	}
	// Wait for the refresh only when the access token has expired. The
	// request may go to a host of another service, which does not need
	// the token.
	if !t.Expired(time.Now()) {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		cancel()
	}
	// The refresher publishes an event and logs each failure, so the
	// error is not needed here: the request goes on with the old token.
	n, _ := i.oauth.Fresh(ctx, v.scope, svc, OAuthRefreshMargin)
	if n.Provider == t.Provider && n.Validate() == nil {
		v.tok = n
	}
}

// splitOAuth fills v.parts from an OAuth record: the access token, the
// refresh token and the ID token, each with the current guest placeholder
// of its kind, or Redacted when the guest has none. A record that does not
// parse stays one part, so that the misuse checks still find it.
func (v *value) splitOAuth() {
	if v.tokErr != nil {
		v.parts = []secretPart{{real: string(v.real), placeholder: Redacted}}
		return
	}
	ph := func(guest string) string {
		if guest != "" {
			return guest
		}
		return Redacted
	}
	v.parts = []secretPart{{real: v.tok.AccessToken, placeholder: ph(v.current.Access)}}
	if v.tok.RefreshToken != "" {
		v.parts = append(v.parts, secretPart{real: v.tok.RefreshToken, placeholder: ph(v.current.Refresh)})
	}
	if v.tok.IDToken != "" {
		v.parts = append(v.parts, secretPart{real: v.tok.IDToken, placeholder: ph(v.current.ID)})
	}
}

// placeholders returns the placeholders of the binding of v and the OAuth
// placeholders that the sandbox got for the service, with no duplicates.
func (v value) placeholders() []string {
	out := v.b.placeholders()
	for _, p := range v.known {
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

// ownsHost tells if the binding of v owns the host: the hosts of the
// service for a text value, and the API and token hosts of the provider
// for an OAuth record. A binding of a service with an OAuth provider and
// no secret owns both, so that the first login of an agent is not a
// misuse.
func (v value) ownsHost(host string, port uint16) bool {
	if v.prov != nil {
		switch {
		case v.format == ValueOAuth:
			return v.prov.matchHost(host, port)
		case v.real == nil:
			return v.prov.matchHost(host, port) || v.cs.matchHost(host, port)
		}
	}
	return v.cs.matchHost(host, port)
}

// ofProvider tells if the host belongs to the provider of a built-in
// service: a host of the service, or an API or token host of its OAuth
// provider. The binding of v can own the host or not (see ownsHost).
func (v value) ofProvider(host string, port uint16) bool {
	if v.b.Custom || v.b.Kit != nil || !v.cs.svc.Available() {
		return false
	}
	return v.cs.matchHost(host, port) || v.prov != nil && v.prov.matchHost(host, port)
}

// injectOAuth writes the access token of the OAuth record of v into a
// request to an API host of the provider: it removes the owned headers of
// the service and writes "Authorization: Bearer <access token>". When the
// request has no known access placeholder in its Authorization header
// (for example an agent that still sends the API key placeholder) and the
// rule of the host is InjectAnthropic, it also adds the anthropic-beta
// value oauth.AnthropicBeta when the header does not have it.
//
// A request to a token host gets no token: the gateway answers or forwards
// the token endpoint (see package oauth). This is also true for a request
// to a token endpoint on a host that is also an API host (the tokeninfo
// host of google), and for a record that is not valid, so that the agent
// can log in again. A request to a blocked endpoint of the provider, which
// would make a real credential for the guest, gets no token and loses its
// owned headers.
func injectOAuth(r *http.Request, v value, host string, port uint16) error {
	if !v.prov.isAPIHost(host, port) || v.prov.p.IsTokenURL(host, r.URL.EscapedPath()) {
		return nil
	}
	if v.tokErr != nil {
		return fmt.Errorf("the OAuth record of service %s is not valid, so the gateway writes no token; log in again: %w", v.b.Service, v.tokErr)
	}
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	carries := carriesAccess(r.Header, v.access)
	for k := range r.Header {
		for _, o := range v.cs.svc.OwnedHeaders {
			if strings.EqualFold(k, o) {
				delete(r.Header, k)
			}
		}
	}
	if v.prov.p.IsBlocked(r.Method, host, r.URL.EscapedPath()) {
		return nil
	}
	// Validate allows only visible ASCII in a token, which a header can
	// always carry.
	r.Header.Set("Authorization", "Bearer "+v.tok.AccessToken)
	if rule, ok := v.cs.rule(host, port); ok && rule.Kind == InjectAnthropic && !carries {
		addAnthropicBeta(r.Header)
	}
	return nil
}

// carriesAccess tells if the Authorization header is "Bearer" and one of
// the access placeholders.
func carriesAccess(h http.Header, access []string) bool {
	if len(access) == 0 {
		return false
	}
	for k, vs := range h {
		if !strings.EqualFold(k, "Authorization") {
			continue
		}
		for _, hv := range vs {
			scheme, tok, ok := strings.Cut(strings.TrimSpace(hv), " ")
			if ok && strings.EqualFold(scheme, "Bearer") && slices.Contains(access, strings.TrimSpace(tok)) {
				return true
			}
		}
	}
	return false
}

// addAnthropicBeta adds oauth.AnthropicBeta to the comma-separated values
// of the anthropic-beta header, when no value is the same. When it adds the
// value, it joins all values into one header line. When the header has the
// value, the header does not change.
func addAnthropicBeta(h http.Header) {
	const name = "Anthropic-Beta"
	var keys []string
	for k := range h {
		if strings.EqualFold(k, name) {
			keys = append(keys, k)
		}
	}
	// The order of a map is random: sort the keys, so that the values keep
	// one order when the header has more than one form of the name.
	slices.Sort(keys)
	var vals []string
	for _, k := range keys {
		for _, hv := range h[k] {
			for _, item := range strings.Split(hv, ",") {
				if item = strings.TrimSpace(item); item == "" {
					continue
				}
				if strings.EqualFold(item, oauth.AnthropicBeta) {
					return
				}
				vals = append(vals, item)
			}
		}
	}
	for _, k := range keys {
		delete(h, k)
	}
	h.Set(name, strings.Join(append(vals, oauth.AnthropicBeta), ","))
}
