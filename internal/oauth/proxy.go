package oauth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// GuestRefreshMargin is the refresh margin of a refresh request from a
// guest. When the access token of the record expires within this time, the
// proxy refreshes the record on the host before it answers. Else the guest
// gets placeholders for the record as it is, and the host makes no upstream
// call.
const GuestRefreshMargin = 5 * time.Minute

// revokeTimeout limits the upstream revoke of a login that a guest ends.
const revokeTimeout = 15 * time.Second

// guestMintInterval is the shortest time between two new generations of
// placeholders that guest refreshes make for one sandbox and service while
// the record does not change. A refresh in this time gets the current
// placeholders again. Each new generation writes the state file, and the
// state lock is common to all sandboxes. So a guest that sends refresh
// requests in a loop must not make a new generation for each one.
const guestMintInterval = 30 * time.Second

// maxMintMarks is the number of sandbox and service pairs whose last
// guest refresh the proxy keeps before it removes the old ones.
const maxMintMarks = 4096

// Sandbox is what the Proxy needs to know about one sandbox.
type Sandbox struct {
	// Name is the sandbox name. It is also the secret scope of the
	// sandbox, where the proxy saves a login of the guest.
	Name string
	// Services are the credential services that the sandbox binds. The
	// proxy handles only the endpoints of the providers of these
	// services.
	Services []string
}

// GuestLogin tells about a login of an agent in a sandbox that the proxy
// saved. No field holds a real token.
type GuestLogin struct {
	// Sandbox is the name of the sandbox. The record is in its secret
	// scope.
	Sandbox string
	// Service is the credential service, for example "anthropic".
	Service string
	// Provider is the name of the OAuth provider.
	Provider string
	// RedirectPort is the port of the loopback redirect URI of the code
	// exchange, or zero when the login used the manual or the device
	// redirect of the provider. The guest chose the value.
	RedirectPort uint16
	// Tokens are the placeholders that the guest got.
	Tokens GuestTokens
}

// BlockedError is the answer of the Proxy to a request that Sandpit never
// lets a guest make, for example a request that makes an API key with the
// OAuth token. The gateway sends Status and Body (a JSON error object) to
// the guest, and writes an audit record with the rule ID
// policy.RuleOAuthBlocked and Reason. No field holds data from the
// request.
type BlockedError struct {
	// Status is the HTTP status for the guest.
	Status int
	// Body is the JSON body for the guest.
	Body []byte
	// Reason tells why the proxy refused the request, for the audit
	// record.
	Reason string
}

// Error returns Reason.
func (e *BlockedError) Error() string { return e.Reason }

// blocked returns a BlockedError with a token error body.
func blocked(status int, code, description, reason string) *BlockedError {
	return &BlockedError{Status: status, Body: RenderTokenError(code, description), Reason: reason}
}

// ProxyOptions configure NewProxy.
type ProxyOptions struct {
	// Refresher refreshes the records and keeps them in its secret store.
	// It is required. The proxy reads and writes the records through it,
	// so that a refresh and a login do not write over each other.
	Refresher *Refresher
	// State keeps the placeholders of the guests. It is required.
	State *State
	// Providers are the OAuth providers. Nil means the providers of the
	// Refresher.
	Providers ProviderList
	// Bus gets an oauth.login event for each login of a guest that ends
	// at the token endpoint. Nil means no events.
	Bus *events.Bus
	// Logger gets a line for each login, refresh and logout of a guest.
	// Nil means no log.
	Logger *slog.Logger
	// OnGuestLogin is called after the proxy saved a login of a guest,
	// in a goroutine of its own, so that it does not delay the answer to
	// the guest. Nil means no call.
	OnGuestLogin func(GuestLogin)
	// Settings returns the settings in force. With
	// credentials.only_injected, the proxy refuses a login of a guest,
	// except at a host of credentials.own_key_hosts: the guest chooses the
	// account of the login, and the gateway then writes its token into the
	// requests of the sandbox. Nil means that a guest can log in.
	Settings func() config.Settings
	// Now gives the time, for tests. Nil means time.Now.
	Now func() time.Time
}

// Proxy handles the OAuth endpoints of the providers in the gateway, so
// that no real token reaches a guest:
//
//   - A code exchange (grant authorization_code) of the client of the
//     agent goes to the provider. The proxy keeps the real tokens of the
//     answer in the secret scope of the sandbox, never in the global
//     scope, and gives the guest new placeholders with the same lifetime.
//     It publishes an oauth.login event with the origin "sandbox".
//   - A refresh (grant refresh_token) needs a refresh placeholder that the
//     sandbox has for the service. The host answers it: the proxy
//     refreshes the record with the Refresher when it expires within
//     GuestRefreshMargin, and gives the guest new placeholders. While the
//     record does not change, it makes at most one new generation of
//     placeholders in 30 seconds for each sandbox and service, and a
//     refresh in between gets the current placeholders. A guest refresh
//     token never goes to the provider.
//   - A token exchange (Codex asks for an API key with the ID token) gets
//     400 unsupported_grant_type, and a blocked endpoint of the provider
//     (Provider.Blocked) gets 403. Both are a *BlockedError. The proxy
//     also refuses other grant types and a code exchange of another
//     client in this way.
//   - A revoke gets a local 200. When it names a placeholder of the
//     sandbox, the proxy forgets the placeholders of the service in the
//     sandbox. When the record is in the secret scope of the sandbox and
//     a guest made it, the proxy also revokes the record at the provider
//     (best effort) and removes it.
//
// Other requests, for example the device login endpoints, go to the
// provider as they are.
//
// The request bodies come from the guest and are untrusted: the proxy
// reads at most MaxTokenRequest bytes and parses them strictly. The
// answers of the provider are read up to MaxTokenResponse bytes. No log
// line, event or error of the proxy contains a token, a code, a PKCE
// verifier or a state value.
//
// A Proxy is safe for use by more than one goroutine.
type Proxy struct {
	refresher *Refresher
	store     secrets.Store
	state     *State
	providers map[string]Provider // by service
	bus       *events.Bus
	log       *slog.Logger
	onLogin   func(GuestLogin)
	settings  func() config.Settings
	now       func() time.Time

	mintMu sync.Mutex
	// minted is the last new generation that a guest refresh made, for
	// each sandbox and service.
	minted map[recordKey]mintMark
}

// mintMark tells about the last new generation that a guest refresh made
// for a sandbox and a service.
type mintMark struct {
	// at is the time of the refresh.
	at time.Time
	// sum is the tokenSum of the record.
	sum [sha256.Size]byte
	// access is the access placeholder of the generation.
	access string
}

// NewProxy returns a Proxy. It checks the providers.
func NewProxy(o ProxyOptions) (*Proxy, error) {
	if o.Refresher == nil {
		return nil, errors.New("oauth: a Proxy needs a Refresher")
	}
	if o.State == nil {
		return nil, errors.New("oauth: a Proxy needs a placeholder State")
	}
	list := o.Providers
	if list == nil {
		list = o.Refresher.providers
	}
	if err := list.Validate(); err != nil {
		return nil, err
	}
	p := &Proxy{
		refresher: o.Refresher,
		store:     o.Refresher.store,
		state:     o.State,
		providers: make(map[string]Provider, len(list)),
		bus:       o.Bus,
		log:       o.Logger,
		onLogin:   o.OnGuestLogin,
		settings:  o.Settings,
		now:       o.Now,
		minted:    make(map[recordKey]mintMark),
	}
	for _, prov := range list {
		p.providers[prov.Service] = prov.Clone()
	}
	if p.log == nil {
		p.log = slog.New(slog.DiscardHandler)
	}
	if p.now == nil {
		p.now = time.Now
	}
	return p, nil
}

// endpointKind is the kind of an OAuth endpoint that the proxy handles.
type endpointKind int

const (
	endpointNone endpointKind = iota
	// endpointBlocked is a blocked endpoint of the provider.
	endpointBlocked
	// endpointToken is a token endpoint.
	endpointToken
	// endpointRevoke is the revoke endpoint.
	endpointRevoke
)

// endpoint finds the OAuth endpoint of a request, for the providers of the
// services of the sandbox. host can have a port, which is ignored. The path
// matches in the loose form of samePath, so that another form of the path
// cannot get past the proxy.
func (p *Proxy) endpoint(sb *Sandbox, host string, r *http.Request) (Provider, endpointKind) {
	if sb == nil || r == nil || r.URL == nil {
		return Provider{}, endpointNone
	}
	path := r.URL.EscapedPath()
	for _, svc := range sb.Services {
		prov, ok := p.providers[svc]
		if !ok {
			continue
		}
		switch {
		case prov.IsBlocked(r.Method, host, path):
			return prov, endpointBlocked
		case prov.IsTokenURL(host, path):
			return prov, endpointToken
		case prov.RevokeURL != "" && matchURLs([]string{prov.RevokeURL}, host, path, samePath):
			return prov, endpointRevoke
		}
	}
	return Provider{}, endpointNone
}

// Match tells if the request goes to an OAuth endpoint that the proxy
// handles: a token endpoint, the revoke endpoint or a blocked endpoint of
// the provider of a service of the sandbox. host is the host of the
// request, with or without a port. A nil Proxy matches no request.
func (p *Proxy) Match(sb *Sandbox, host string, r *http.Request) bool {
	if p == nil {
		return false
	}
	_, kind := p.endpoint(sb, host, r)
	return kind != endpointNone
}

// RoundTrip handles a request to an OAuth endpoint (see Proxy). next sends
// a request to the provider. The proxy calls it for a code exchange and
// for the upstream revoke, never for a refresh. A request that Match does
// not accept goes to next as it is, also with a nil Proxy.
//
// The answer is a new response that the proxy made, or a *BlockedError.
// Another error is an error of next, or of a read of the request body (for
// example a credential misuse that the gateway found in the body).
func (p *Proxy) RoundTrip(r *http.Request, sb *Sandbox, host string, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	if p == nil {
		return next(r)
	}
	prov, kind := p.endpoint(sb, host, r)
	if kind == endpointNone {
		return next(r)
	}
	if !validRecordScope(sb.Name) || sb.Name == secrets.ScopeGlobal {
		closeBody(r)
		return nil, errors.New("oauth: the sandbox name is not a valid secret scope")
	}
	switch kind {
	case endpointBlocked:
		closeBody(r)
		// The gateway writes an audit record with a rate limit. A guest
		// can send this request in a loop, so the log line is debug only.
		p.log.Debug("oauth: blocked an endpoint that makes a credential for the guest",
			"sandbox", sb.Name, "service", prov.Service)
		return nil, blocked(http.StatusForbidden, "access_denied",
			"Sandpit does not let a sandbox make an API key with an OAuth login.",
			"The gateway blocked an OAuth endpoint that makes an API key for the guest.")
	case endpointRevoke:
		return p.revoke(r, sb, prov, next)
	}
	return p.token(r, sb, prov, next)
}

// token handles a request to a token endpoint.
func (p *Proxy) token(r *http.Request, sb *Sandbox, prov Provider, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	if r.Method != http.MethodPost {
		closeBody(r)
		return tokenAnswer(r, http.StatusMethodNotAllowed,
			RenderTokenError("invalid_request", "The token endpoint takes only POST requests.")), nil
	}
	body, err := readRequestBody(r)
	switch {
	case errors.Is(err, ErrTooLarge):
		return tokenAnswer(r, http.StatusBadRequest,
			RenderTokenError("invalid_request", "The token request is larger than "+strconv.Itoa(MaxTokenRequest>>10)+" KiB.")), nil
	case err != nil:
		return nil, err
	}
	req, err := ParseTokenRequest(r.Header.Get("Content-Type"), body)
	if err != nil {
		// The parser errors have fixed texts.
		return tokenAnswer(r, http.StatusBadRequest,
			RenderTokenError("invalid_request", "Sandpit cannot read the token request: "+err.Error()+".")), nil
	}
	switch req.GrantType {
	case GrantAuthorizationCode:
		return p.exchange(r, sb, prov, req, body, next)
	case GrantRefreshToken:
		return p.refresh(r, sb, prov, req)
	case GrantTokenExchange:
		p.log.Debug("oauth: refused a token exchange of the guest", "sandbox", sb.Name, "service", prov.Service)
		return nil, blocked(http.StatusBadRequest, "unsupported_grant_type",
			"Sandpit does not let a sandbox exchange an OAuth token for an API key.",
			"The gateway refused an OAuth token exchange that makes an API key for the guest.")
	}
	return nil, blocked(http.StatusBadRequest, "unsupported_grant_type",
		"Sandpit allows only the grants authorization_code and refresh_token at this token endpoint.",
		"The gateway refused an OAuth grant type that it does not handle.")
}

// noLoginText tells that credentials.only_injected does not let a sandbox log
// in to a service.
func noLoginText(service string) string {
	return "The setting credentials.only_injected does not let a sandbox log in. Log in on the host: run \"sandpit secret login " + service + "\" there."
}

// noLogin returns the refusal of a login of a guest at the token endpoint of
// r, or nil when the guest can log in.
func (p *Proxy) noLogin(r *http.Request, service string) error {
	if p.settings == nil || p.settings().Credentials.OwnKeys(r.URL.Hostname()) {
		return nil
	}
	return blocked(http.StatusBadRequest, "access_denied", noLoginText(service),
		"The gateway refused an OAuth login of the guest, because the setting credentials.only_injected is on.")
}

// errForeignClient is the answer to a token request of a client that is
// not the client of the agent.
func errForeignClient() *BlockedError {
	return blocked(http.StatusBadRequest, "invalid_client",
		"Sandpit accepts only the OAuth client of the agent at this token endpoint.",
		"The gateway refused an OAuth token request of a client that is not the client of the agent.")
}

// exchange handles a code exchange: it sends the request to the provider,
// saves the real tokens of the answer in the secret scope of the sandbox,
// and gives the guest placeholders.
func (p *Proxy) exchange(r *http.Request, sb *Sandbox, prov Provider, req TokenRequest, body []byte, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	if req.ClientID != prov.ClientID {
		return nil, errForeignClient()
	}
	if err := p.noLogin(r, prov.Service); err != nil {
		return nil, err
	}
	// A value of the sandbox scope that is not an OAuth record is an API
	// key of the user. A login of the guest must not replace it. Check
	// before the exchange, so that no new login is lost.
	v, err := p.store.Get(sb.Name, prov.Service)
	switch {
	case err == nil && len(bytes.TrimSpace(v)) > 0 && !IsToken(v):
		return nil, blocked(http.StatusBadRequest, "access_denied",
			"The secret scope of this sandbox has an API key for the service, and Sandpit keeps it. Remove the key on the host to log in from the sandbox.",
			"The gateway refused an OAuth login of the guest, because the secret scope of the sandbox has an API key for the service.")
	case err != nil && !errors.Is(err, secrets.ErrNotFound):
		return nil, fmt.Errorf("read the secret of service %s: %w", prov.Service, err)
	}

	out := r.Clone(r.Context())
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	out.ContentLength = int64(len(body))
	out.TransferEncoding = nil
	// The proxy reads the answer. With no Accept-Encoding of the guest,
	// the gateway asks for a body with no content coding.
	out.Header.Del("Accept-Encoding")
	resp, err := next(out)
	if err != nil {
		p.loginFailed(sb, prov, "Sandpit could not send the code exchange to the provider.")
		return nil, err
	}
	defer resp.Body.Close()
	rb, rerr := io.ReadAll(io.LimitReader(resp.Body, MaxTokenResponse+1))
	ce := strings.TrimSpace(resp.Header.Get("Content-Encoding"))
	if rerr != nil || len(rb) > MaxTokenResponse || (ce != "" && !strings.EqualFold(ce, "identity")) {
		p.loginFailed(sb, prov, "The answer of the token endpoint is too large or cannot be read.")
		return tokenAnswer(r, http.StatusBadGateway, nil), nil
	}
	tr, perr := ParseTokenResponse(rb)
	if resp.StatusCode < 200 || resp.StatusCode > 299 || (perr == nil && tr.IsError()) {
		// Give the guest only the error code and the description, both
		// cleaned and cut to 200 bytes.
		code, desc := "server_error", ""
		if perr == nil && tr.Error != "" {
			code, desc = tr.Error, tr.ErrorDescription
		}
		status := resp.StatusCode
		if status < 400 || status > 599 {
			status = http.StatusBadRequest
			if perr != nil || tr.Error == "" {
				status = http.StatusBadGateway
			}
		}
		p.loginFailed(sb, prov, providerError(TokenResponse{Error: code}).Error())
		return tokenAnswer(r, status, RenderTokenError(code, desc)), nil
	}
	if perr != nil || tr.AccessToken == "" {
		p.loginFailed(sb, prov, "The answer of the token endpoint has no valid token.")
		return tokenAnswer(r, http.StatusBadGateway, nil), nil
	}
	tok, err := TokenFromResponse(prov, tr, p.now())
	if err != nil {
		p.loginFailed(sb, prov, "The answer of the token endpoint has no valid token.")
		return tokenAnswer(r, http.StatusBadGateway, nil), nil
	}
	tok.Origin = OriginSandbox
	if err := p.refresher.Save(sb.Name, prov.Service, tok); err != nil {
		p.log.Warn("oauth: cannot save the login of the sandbox", "sandbox", sb.Name, "service", prov.Service, "error", err)
		p.loginFailed(sb, prov, "Sandpit could not save the login on the host.")
		return tokenAnswer(r, http.StatusInternalServerError,
			RenderTokenError("server_error", "Sandpit could not save the login on the host.")), nil
	}
	gt, err := p.state.Mint(sb.Name, prov.Service, tok, prov)
	if err != nil {
		p.log.Warn("oauth: cannot make placeholders for the login of the sandbox", "sandbox", sb.Name, "service", prov.Service, "error", err)
		p.loginFailed(sb, prov, "Sandpit could not make the placeholder tokens.")
		return tokenAnswer(r, http.StatusInternalServerError,
			RenderTokenError("server_error", "Sandpit could not make the placeholder tokens.")), nil
	}
	p.log.Info("oauth: saved a login of the sandbox", "sandbox", sb.Name, "service", prov.Service,
		"provider", prov.Name, "expires_at", tok.ExpiresAt)
	p.publishLogin(sb.Name, prov.Service, events.OAuthLoginSucceeded, "", tok.Account.Email)
	if p.onLogin != nil {
		gl := GuestLogin{
			Sandbox:      sb.Name,
			Service:      prov.Service,
			Provider:     prov.Name,
			RedirectPort: loopbackPort(req.RedirectURI),
			Tokens:       gt,
		}
		go p.onLogin(gl)
	}
	return tokenAnswer(r, http.StatusOK, renderTokenResponse(prov, gt, tr, p.now())), nil
}

// refresh answers a refresh request on the host.
func (p *Proxy) refresh(r *http.Request, sb *Sandbox, prov Provider, req TokenRequest) (*http.Response, error) {
	if req.ClientID != "" && req.ClientID != prov.ClientID {
		return nil, errForeignClient()
	}
	invalidGrant := func(desc string) (*http.Response, error) {
		return tokenAnswer(r, http.StatusBadRequest, RenderTokenError("invalid_grant", desc)), nil
	}
	unavailable := func() (*http.Response, error) {
		return tokenAnswer(r, http.StatusServiceUnavailable, RenderTokenError("temporarily_unavailable",
			"Sandpit could not refresh the token on the host. Try again later.")), nil
	}
	if kind, ok := p.state.Lookup(sb.Name, prov.Service, req.RefreshToken); !ok || kind != TokenRefresh {
		return invalidGrant("Sandpit does not know this refresh token. Log in again.")
	}
	scope, err := p.recordScope(sb.Name, prov.Service)
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, ErrNotOAuth):
		return invalidGrant("The service has no OAuth login on the host now. Log in again.")
	case err != nil:
		p.log.Warn("oauth: cannot read the login for a refresh of the guest", "sandbox", sb.Name,
			"service", prov.Service, "error", err)
		return unavailable()
	}
	tok, ferr := p.refresher.Fresh(r.Context(), scope, prov.Service, GuestRefreshMargin)
	switch {
	case tok.AccessToken == "":
		if errors.Is(ferr, secrets.ErrNotFound) || errors.Is(ferr, ErrNotOAuth) {
			return invalidGrant("The service has no OAuth login on the host now. Log in again.")
		}
		return unavailable()
	case tok.Provider != prov.Name:
		return invalidGrant("The OAuth login on the host is for another provider. Log in again.")
	case errors.Is(ferr, ErrNeedsLogin):
		return invalidGrant("The OAuth login on the host has expired. Log in again.")
	case ferr != nil && tok.Expired(p.now()):
		if errors.Is(ferr, ErrNoRefreshToken) {
			return invalidGrant("The OAuth login on the host has expired. Log in again.")
		}
		return unavailable()
	}
	// With another error, the access token still works: the guest gets
	// it, and it can ask again later.
	gt, err := p.refreshTokens(sb.Name, prov, tok)
	if err != nil {
		p.log.Warn("oauth: cannot make placeholders for a refresh of the guest", "sandbox", sb.Name,
			"service", prov.Service, "error", err)
		return tokenAnswer(r, http.StatusInternalServerError,
			RenderTokenError("server_error", "Sandpit could not make the placeholder tokens.")), nil
	}
	extra := TokenResponse{TokenType: "Bearer"}
	if !tok.RefreshExpiresAt.IsZero() {
		if left := tok.RefreshExpiresAt.Sub(p.now()); left > 0 {
			extra.RefreshTokenExpiresIn = int64((left + time.Second - 1) / time.Second)
		}
	}
	p.log.Debug("oauth: answered a token refresh of the guest on the host", "sandbox", sb.Name,
		"service", prov.Service, "scope", scope, "expires_at", tok.ExpiresAt)
	return tokenAnswer(r, http.StatusOK, renderTokenResponse(prov, gt, extra, p.now())), nil
}

// refreshTokens returns the placeholders for the answer to a guest refresh
// of the record t: the current placeholders when a guest refresh made them
// less than guestMintInterval ago for the same record (see recentTokens),
// else a new generation. The check and the new generation run under one
// lock, so that many refresh requests at the same time make at most one
// new generation.
func (p *Proxy) refreshTokens(sandbox string, prov Provider, t Token) (GuestTokens, error) {
	p.mintMu.Lock()
	defer p.mintMu.Unlock()
	if gt, ok := p.recentTokens(sandbox, prov.Service, t); ok {
		return gt, nil
	}
	gt, err := p.state.mint(sandbox, prov.Service, t, prov, prov.NoRefreshRotation)
	if err != nil {
		return GuestTokens{}, err
	}
	p.markMinted(sandbox, prov.Service, t, gt)
	return gt, nil
}

// recentTokens returns the current placeholders of the sandbox and the
// service when a guest refresh made them less than guestMintInterval ago
// for the same record t, and they are still current. The caller holds
// p.mintMu.
func (p *Proxy) recentTokens(sandbox, service string, t Token) (GuestTokens, bool) {
	m, ok := p.minted[recordKey{sandbox, service}]
	if !ok {
		return GuestTokens{}, false
	}
	if age := p.now().Sub(m.at); age < 0 || age >= guestMintInterval || m.sum != tokenSum(t) {
		return GuestTokens{}, false
	}
	cur, ok := p.state.Current(sandbox, service)
	if !ok || cur.Access != m.access {
		return GuestTokens{}, false
	}
	return cur, true
}

// markMinted keeps the time, the record and the access placeholder of a
// new generation that a guest refresh made (see recentTokens). When the
// proxy keeps too many marks, it removes the old ones. The caller holds
// p.mintMu.
func (p *Proxy) markMinted(sandbox, service string, t Token, gt GuestTokens) {
	now := p.now()
	if len(p.minted) >= maxMintMarks {
		for k, m := range p.minted {
			if age := now.Sub(m.at); age < 0 || age >= guestMintInterval {
				delete(p.minted, k)
			}
		}
		if len(p.minted) >= maxMintMarks {
			clear(p.minted)
		}
	}
	p.minted[recordKey{sandbox, service}] = mintMark{at: now, sum: tokenSum(t), access: gt.Access}
}

// tokenSum returns a SHA-256 hash of the real tokens and the expiry of a
// record, so that the proxy can tell if a record changed without a copy of
// its tokens.
func tokenSum(t Token) [sha256.Size]byte {
	h := sha256.New()
	for _, s := range []string{t.Provider, t.AccessToken, t.RefreshToken, t.IDToken} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	var e [12]byte
	binary.BigEndian.PutUint64(e[:8], uint64(t.ExpiresAt.Unix()))
	binary.BigEndian.PutUint32(e[8:], uint32(t.ExpiresAt.Nanosecond()))
	h.Write(e[:])
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// recordScope returns the secret scope whose value the gateway uses for
// the service in the sandbox: the scope of the sandbox first, then the
// global scope or the account of the sandbox, as the credential injector
// reads them. The error is secrets.ErrNotFound when neither scope has a
// value, and ErrNotOAuth when the value is not an OAuth record.
func (p *Proxy) recordScope(sandbox, service string) (string, error) {
	for _, scope := range secrets.LookupScopes(p.store, sandbox, service) {
		v, err := p.store.Get(scope, service)
		if errors.Is(err, secrets.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read the secret of service %s: %w", service, err)
		}
		if len(bytes.TrimSpace(v)) == 0 {
			continue
		}
		if !IsToken(v) {
			return scope, ErrNotOAuth
		}
		return scope, nil
	}
	return "", secrets.ErrNotFound
}

// revoke answers a request to the revoke endpoint with a local 200. When
// the request names a placeholder of the sandbox, the guest ends its login
// (see endGuestLogin).
func (p *Proxy) revoke(r *http.Request, sb *Sandbox, prov Provider, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	if r.Method != http.MethodPost {
		closeBody(r)
		return tokenAnswer(r, http.StatusMethodNotAllowed,
			RenderTokenError("invalid_request", "The revoke endpoint takes only POST requests.")), nil
	}
	body, err := readRequestBody(r)
	switch {
	case errors.Is(err, ErrTooLarge):
		return tokenAnswer(r, http.StatusBadRequest,
			RenderTokenError("invalid_request", "The revoke request is larger than "+strconv.Itoa(MaxTokenRequest>>10)+" KiB.")), nil
	case err != nil:
		return nil, err
	}
	// RFC 7009: the answer is 200 also for a token that the server does
	// not know, so a request that does not parse gets 200 too.
	encoding, params, err := revokeParams(r.Header.Get("Content-Type"), body)
	if err == nil {
		if kind, ok := p.state.Lookup(sb.Name, prov.Service, params["token"]); ok {
			p.endGuestLogin(r, sb, prov, kind, encoding, next)
		}
	}
	return tokenAnswer(r, http.StatusOK, []byte("{}")), nil
}

// endGuestLogin ends the login of the service in the sandbox after a
// revoke of the guest. kind is the kind of the placeholder in the request.
//
// When the secret scope of the sandbox has a record that a guest made, the
// proxy sends a revoke of its real refresh token (else its access token)
// to the provider with next, in the encoding of the request of the guest,
// and removes the record. The result of the upstream revoke does not
// change the answer to the guest. A record of a login on the host stays:
// only the user can remove it. In all cases, the proxy forgets the
// placeholders of the service in the sandbox.
func (p *Proxy) endGuestLogin(r *http.Request, sb *Sandbox, prov Provider, kind TokenKind, encoding string, next func(*http.Request) (*http.Response, error)) {
	tok, err := p.refresher.Load(sb.Name, prov.Service)
	if err == nil && tok.Origin == OriginSandbox && tok.Provider == prov.Name {
		real, hint := tok.RefreshToken, "refresh_token"
		if real == "" {
			real, hint = tok.AccessToken, "access_token"
		}
		if out, berr := revokeRequest(r, prov, encoding, real, hint); berr == nil {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), revokeTimeout)
			resp, rerr := next(out.WithContext(ctx))
			if rerr == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxTokenResponse))
				resp.Body.Close()
				if resp.StatusCode < 200 || resp.StatusCode > 299 {
					rerr = fmt.Errorf("the provider answered the revoke with HTTP status %d", resp.StatusCode)
				}
			}
			cancel()
			if rerr != nil {
				p.log.Warn("oauth: the revoke of the login of the sandbox at the provider failed", "sandbox", sb.Name,
					"service", prov.Service, "error", rerr)
			}
		}
		if err := p.removeRecord(sb.Name, prov.Service, tok); err != nil {
			p.log.Warn("oauth: cannot remove the login of the sandbox", "sandbox", sb.Name,
				"service", prov.Service, "error", err)
		}
	}
	if err := p.state.ForgetService(sb.Name, prov.Service); err != nil {
		p.log.Warn("oauth: cannot forget the placeholders of the sandbox", "sandbox", sb.Name,
			"service", prov.Service, "error", err)
	}
	p.log.Info("oauth: the guest ended its login", "sandbox", sb.Name, "service", prov.Service, "kind", string(kind))
}

// removeRecord removes the record of the scope and the service when it is
// still the record old: a new login in between stays. It takes the lock of
// the record, so that a refresh that runs at the same time does not write
// the record again.
func (p *Proxy) removeRecord(scope, service string, old Token) error {
	rs := p.refresher.record(scope, service)
	rs.write.Lock()
	defer rs.write.Unlock()
	cur, err := p.refresher.Load(scope, service)
	if err != nil {
		if errors.Is(err, secrets.ErrNotFound) {
			return nil
		}
		return err
	}
	if cur.AccessToken != old.AccessToken || cur.RefreshToken != old.RefreshToken {
		return nil
	}
	if err := p.store.Delete(scope, service); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return fmt.Errorf("remove the OAuth record of service %s: %w", service, err)
	}
	return nil
}

// revokeParams reads the parameters of a revoke request (RFC 7009): a
// URL-encoded form or a JSON object, with the rules of ParseTokenRequest
// for the size, duplicate keys and characters. It returns the encoding.
func revokeParams(contentType string, body []byte) (string, map[string]string, error) {
	if len(body) > MaxTokenRequest {
		return "", nil, ErrTooLarge
	}
	mt, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return "", nil, ErrContentType
	}
	var encoding string
	var params map[string]string
	switch mt {
	case ContentTypeJSON:
		encoding = EncodingJSON
		params, err = jsonParams(body)
	case ContentTypeForm:
		encoding = EncodingForm
		params, err = formParams(body)
	default:
		return "", nil, ErrContentType
	}
	if err != nil {
		return "", nil, err
	}
	for name, v := range params {
		if name == "" || len(name) > maxParamName || !cleanValue(name) || !cleanValue(v) || len(v) > MaxIDToken {
			return "", nil, invalidField("a parameter")
		}
	}
	return encoding, params, nil
}

// revokeRequest makes the upstream revoke request of a real token from the
// request of the guest: the same method, scheme, address and Host, the
// path of Provider.RevokeURL with no query, and a new body in the encoding
// with only token, token_type_hint and the client ID of the provider. It
// keeps no header of the guest. So the real token goes only to the revoke
// endpoint itself, also when the guest wrote the path in another form.
func revokeRequest(r *http.Request, prov Provider, encoding, token, hint string) (*http.Request, error) {
	ru, err := url.Parse(prov.RevokeURL)
	if err != nil || ru.Path == "" {
		return nil, errors.New("the revoke URL of the OAuth provider is not valid")
	}
	var ct string
	var body []byte
	switch encoding {
	case EncodingForm:
		v := url.Values{}
		v.Set("token", token)
		v.Set("token_type_hint", hint)
		v.Set("client_id", prov.ClientID)
		ct, body = ContentTypeForm, []byte(v.Encode())
	case EncodingJSON:
		b, err := json.Marshal(map[string]string{"token": token, "token_type_hint": hint, "client_id": prov.ClientID})
		if err != nil {
			return nil, err
		}
		ct, body = ContentTypeJSON, b
	default:
		return nil, errors.New("unknown encoding of the revoke request")
	}
	out := r.Clone(r.Context())
	out.URL.Path, out.URL.RawPath = ru.Path, ru.RawPath
	out.URL.RawQuery, out.URL.ForceQuery, out.URL.Fragment = "", false, ""
	out.Header = http.Header{}
	out.Header.Set("Content-Type", ct)
	out.Header.Set("Accept", ContentTypeJSON)
	out.Trailer = nil
	out.TransferEncoding = nil
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
	out.ContentLength = int64(len(body))
	return out, nil
}

// loginFailed logs a code exchange of the guest that failed, and publishes
// its oauth.login event. reason is a fixed text or the cleaned error code
// of the provider.
func (p *Proxy) loginFailed(sb *Sandbox, prov Provider, reason string) {
	p.log.Info("oauth: a login of the sandbox failed", "sandbox", sb.Name, "service", prov.Service, "reason", reason)
	p.publishLogin(sb.Name, prov.Service, events.OAuthLoginFailed, reason, "")
}

// publishLogin publishes an oauth.login event of a login in the sandbox.
func (p *Proxy) publishLogin(sandbox, service, state, errText, email string) {
	if p.bus == nil {
		return
	}
	p.bus.Publish(events.Event{
		Type:    events.TypeOAuthLogin,
		Sandbox: sandbox,
		Data: events.OAuthLogin{
			Origin:       events.OAuthOriginSandbox,
			Scope:        sandbox,
			Service:      service,
			State:        state,
			Error:        cleanText(errText, 512),
			AccountEmail: email,
		},
	})
}

// readRequestBody reads the body of a request from the guest, at most
// MaxTokenRequest bytes. A larger body gives ErrTooLarge. A read error,
// for example a credential misuse that the gateway found in the body,
// comes back as it is.
func readRequestBody(r *http.Request) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	defer r.Body.Close()
	if r.ContentLength > MaxTokenRequest {
		return nil, ErrTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, MaxTokenRequest+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxTokenRequest {
		return nil, ErrTooLarge
	}
	return b, nil
}

// closeBody closes the body of a request that the proxy answers without a
// read.
func closeBody(r *http.Request) {
	if r.Body != nil && r.Body != http.NoBody {
		_ = r.Body.Close()
	}
}

// tokenAnswer makes the answer of the proxy: a JSON body that no cache
// keeps. A nil body gives an answer with no body.
func tokenAnswer(r *http.Request, status int, body []byte) *http.Response {
	h := http.Header{}
	if body != nil {
		h.Set("Content-Type", ContentTypeJSON)
	}
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	return &http.Response{
		Status:        strconv.Itoa(status) + " " + http.StatusText(status),
		StatusCode:    status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}
}

// loopbackPort returns the port of a loopback redirect URI, or zero for
// another URI or a port under 1024.
func loopbackPort(redirectURI string) uint16 {
	u, err := url.Parse(redirectURI)
	if err != nil || u.Scheme != "http" || !isLoopback(u.Hostname()) {
		return 0
	}
	n, err := strconv.ParseUint(u.Port(), 10, 16)
	if err != nil || n < 1024 {
		return 0
	}
	return uint16(n)
}
