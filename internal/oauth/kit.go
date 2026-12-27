package oauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// Kit OAuth credentials.
//
// A kit can ask for a credential with the oauth form of credential@1 of
// the Kit Specification. The request names a token endpoint, sentinels
// (fixed placeholder tokens), the field names of the token response and a
// credential file. KitProvider is the checked form of one such request.
//
// The gateway gives each TLS request to the token endpoint of an active
// kit credential to Proxy.KitRoundTrip:
//
//   - A request with a sentinel in its body or its query is a refresh. The
//     proxy reads the OAuth record of the service: the secret scope of the
//     sandbox first, then the global scope. When the access token does not
//     expire within GuestRefreshMargin, the proxy answers on the host with
//     the sentinels. A record of the built-in provider of the service is
//     refreshed with the Refresher. A record of a kit login
//     (KitProviderName) is refreshed with the request of the guest: the
//     proxy puts the real tokens in the place of the sentinels and sends a
//     copy of the request to the token endpoint. At most one such upstream
//     refresh of a record starts in each RefreshInterval. The guest gets
//     the sentinels, never the new tokens.
//   - A request with no sentinel is a login. The proxy sends it to the
//     token endpoint. When the answer has an access token, the proxy keeps
//     the real tokens in the secret scope of the sandbox and gives the
//     guest the answer with the sentinels in the place of the tokens.
//     An answer with no token goes to the guest as it is. An answer that
//     can have a token that the proxy cannot replace, for example XML or
//     a token in a nested object, does not go to the guest.
//
// The proxy refuses passthrough, because the real token would go into the
// sandbox. No log line, event or error of these functions holds a token, a
// sentinel, a field value or a value of the kit.

// KitProviderName is the provider name of an OAuth record that the
// gateway saved from a login at the token endpoint of a kit, for a
// service with no built-in OAuth provider.
const KitProviderName = "kit"

// MaxCredentialFile is the largest credential file that
// KitProvider.RenderCredentialFile makes.
const MaxCredentialFile = 256 << 10

// Limits of a kit OAuth request.
const (
	// minKitSentinel and maxKitSentinel are the shortest and the longest
	// sentinel.
	minKitSentinel = 8
	maxKitSentinel = 256
	// maxKitField is the longest field name of the token response.
	maxKitField = 64
	// maxKitPath is the longest path of the token endpoint.
	maxKitPath = 1024
)

// The errors of the kit OAuth functions. Each one has a fixed text.
var (
	// ErrKitPassthrough tells that a kit asks for oauth passthrough, which
	// Sandpit refuses: the real token would go into the sandbox.
	ErrKitPassthrough = errors.New("Sandpit does not apply oauth passthrough, because the real token would go into the sandbox")
	// ErrNoCredentialFile tells that the credential file of a kit has no
	// structure, so there is no file to write.
	ErrNoCredentialFile = errors.New("the credential file of the kit has no structure")
	// errKitSwap tells that the proxy cannot put the real tokens into a
	// refresh request of the guest.
	errKitSwap = errors.New("the request has the placeholder tokens in a place that Sandpit cannot change")
	// errKitUpstream tells that the refresh at the token endpoint of the
	// kit failed. It never holds the error of the transport, because
	// the request holds a real token.
	errKitUpstream = errors.New("the refresh at the token endpoint of the kit failed")
	// errKitAnswer tells that the token endpoint of the kit gave an
	// answer with no valid token.
	errKitAnswer = errors.New("the token endpoint of the kit gave no valid token")
)

// KitProvider is the checked oauth form of one kit credential. Make it
// with NewKitProvider. It does not change after that.
type KitProvider struct {
	// Service is the credential service: the name of the secret in the
	// secret store.
	Service string
	// TokenHost is the host name of the token endpoint, in lower case, or
	// "" when the kit names no token endpoint.
	TokenHost string
	// TokenPort is the port of the token endpoint.
	TokenPort uint16
	// TokenPath is the path of the token endpoint. Empty means each path
	// of TokenHost.
	TokenPath string
	// AccessSentinel and RefreshSentinel are the placeholder tokens that
	// the guest gets.
	AccessSentinel  string
	RefreshSentinel string
	// AccessField, RefreshField and ExpiresField are the names of the
	// fields of the token response. RefreshField can be AccessField.
	AccessField  string
	RefreshField string
	ExpiresField string
}

// DefaultKitSentinels returns the sentinels of a kit credential of the
// service that names no sentinels. Each service gets its own sentinels.
func DefaultKitSentinels(service string) (access, refresh string) {
	return "kit-oauth-access-" + service + "-proxy-managed", "kit-oauth-refresh-" + service + "-proxy-managed"
}

// NewKitProvider checks the oauth form o of a kit credential of the
// service, and returns its KitProvider:
//
//   - Passthrough gives ErrKitPassthrough.
//   - The host of the token endpoint is a host name or an IP address,
//     with an optional port, and no wildcard. The path is empty, or it
//     starts with "/" and has only visible ASCII with no "?" and no "#".
//   - A sentinel has 8 to 256 characters of A-Z, a-z, 0-9, ".", "_", "~"
//     and "-". The two sentinels are different, and neither one has the
//     other in it. With no sentinels, the service gets
//     DefaultKitSentinels.
//   - A field name has 1 to 64 characters of A-Z, a-z, 0-9, "_", "." and
//     "-". The defaults are access_token, refresh_token and expires_in.
//
// The resource hosts are the task of the caller. The error text never
// holds a value of the request.
func NewKitProvider(service string, o *spec.OAuth) (*KitProvider, error) {
	switch {
	case o == nil:
		return nil, errors.New("the credential has no oauth form")
	case o.Passthrough:
		return nil, ErrKitPassthrough
	case !secrets.ValidName(service):
		return nil, errors.New("the service is not a valid secret name")
	}
	kp := &KitProvider{Service: service, TokenPort: 443}
	if te := o.TokenEndpoint; te != nil {
		host, port, ok := kitHostPort(te.Host)
		if !ok {
			return nil, errors.New("the token endpoint does not have the host name or the IP address of one host, with an optional port")
		}
		if te.Path != "" && !validKitPath(te.Path) {
			return nil, errors.New("the path of the token endpoint must start with / and have only visible ASCII, with no ? and no #")
		}
		kp.TokenHost, kp.TokenPort, kp.TokenPath = host, port, te.Path
	}
	kp.AccessSentinel, kp.RefreshSentinel = DefaultKitSentinels(service)
	if s := o.Sentinels; s != nil {
		if s.AccessToken != "" {
			kp.AccessSentinel = s.AccessToken
		}
		if s.RefreshToken != "" {
			kp.RefreshSentinel = s.RefreshToken
		}
	}
	switch {
	case !validKitSentinel(kp.AccessSentinel) || !validKitSentinel(kp.RefreshSentinel):
		return nil, fmt.Errorf("a sentinel must have %d to %d characters of A-Z, a-z, 0-9, '.', '_', '~' and '-'", minKitSentinel, maxKitSentinel)
	case strings.Contains(kp.AccessSentinel, kp.RefreshSentinel) || strings.Contains(kp.RefreshSentinel, kp.AccessSentinel):
		return nil, errors.New("the access sentinel and the refresh sentinel must be different, and neither one can have the other in it")
	}
	kp.AccessField, kp.RefreshField, kp.ExpiresField = "access_token", "refresh_token", "expires_in"
	if f := o.ResponseFields; f != nil {
		if f.AccessToken != "" {
			kp.AccessField = f.AccessToken
		}
		if f.RefreshToken != "" {
			kp.RefreshField = f.RefreshToken
		}
		if f.ExpiresIn != "" {
			kp.ExpiresField = f.ExpiresIn
		}
	}
	switch {
	case !validKitField(kp.AccessField) || !validKitField(kp.RefreshField) || !validKitField(kp.ExpiresField):
		return nil, fmt.Errorf("a field name of the token response must have 1 to %d characters of A-Z, a-z, 0-9, '_', '.' and '-'", maxKitField)
	case kp.ExpiresField == kp.AccessField || kp.ExpiresField == kp.RefreshField:
		return nil, errors.New("the expiresIn field of the token response must not be a token field")
	}
	return kp, nil
}

// kitHostPort reads the host of a token endpoint: a host name or an IP
// address, with an optional port. The host name is in lower case after
// the read.
func kitHostPort(s string) (string, uint16, bool) {
	if s == "" || len(s) > 253+len(":65535") {
		return "", 0, false
	}
	host, port := s, uint16(443)
	if h, p, err := net.SplitHostPort(s); err == nil {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return "", 0, false
		}
		host, port = h, uint16(n)
	} else if strings.Count(s, ":") == 1 {
		return "", 0, false
	}
	host = strings.ToLower(host)
	if !validHostName(host) {
		return "", 0, false
	}
	return host, port, true
}

// validKitPath tells if p can be the path of a token endpoint.
func validKitPath(p string) bool {
	return len(p) <= maxKitPath && strings.HasPrefix(p, "/") && visibleASCII(p) && !strings.ContainsAny(p, "?#")
}

// validKitSentinel tells if s can be a sentinel. The characters need no
// escape in a URL, a form, a JSON string or a header.
func validKitSentinel(s string) bool {
	if len(s) < minKitSentinel || len(s) > maxKitSentinel {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '~' || c == '-') {
			return false
		}
	}
	return true
}

// validKitField tells if f can be a field name of the token response.
func validKitField(f string) bool {
	if f == "" || len(f) > maxKitField {
		return false
	}
	for i := 0; i < len(f); i++ {
		c := f[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

// HasTokenEndpoint tells if the kit names a token endpoint.
func (kp *KitProvider) HasTokenEndpoint() bool { return kp != nil && kp.TokenHost != "" }

// TokenHostPattern returns the host of the token endpoint as a host
// pattern of package credentials: the host name, and ":port" when the
// port is not 443.
func (kp *KitProvider) TokenHostPattern() string {
	if !kp.HasTokenEndpoint() {
		return ""
	}
	if kp.TokenPort == 443 {
		return kp.TokenHost
	}
	return net.JoinHostPort(kp.TokenHost, strconv.Itoa(int(kp.TokenPort)))
}

// TokenURL returns the URL of the token endpoint, or "" when the kit
// names no token endpoint or no path.
func (kp *KitProvider) TokenURL() string {
	if !kp.HasTokenEndpoint() || kp.TokenPath == "" {
		return ""
	}
	u := url.URL{Scheme: "https", Host: kp.TokenHostPattern()}
	if p, err := url.PathUnescape(kp.TokenPath); err == nil {
		u.Path, u.RawPath = p, kp.TokenPath
	} else {
		u.Path = kp.TokenPath
	}
	return u.String()
}

// IsTokenEndpoint tells if host, port and the escaped path are the token
// endpoint of the kit. The host name is not case-sensitive. The path
// matches in the loose form of samePath, so that another form of the path
// cannot get past the proxy.
func (kp *KitProvider) IsTokenEndpoint(host string, port uint16, path string) bool {
	if !kp.HasTokenEndpoint() || port != kp.TokenPort || hostOnly(host) != kp.TokenHost {
		return false
	}
	return kp.TokenPath == "" || samePath(kp.TokenPath, path)
}

// sentinels returns the two sentinels.
func (kp *KitProvider) sentinels() []string {
	return []string{kp.AccessSentinel, kp.RefreshSentinel}
}

// GuestTokens returns the sentinels for the record t, as the guest sees
// them: the refresh sentinel only when t has a refresh token.
func (kp *KitProvider) GuestTokens(t Token) GuestTokens {
	g := GuestTokens{Access: kp.AccessSentinel, ExpiresAt: t.ExpiresAt, Scopes: append([]string(nil), t.Scopes...)}
	if t.RefreshToken != "" {
		g.Refresh = kp.RefreshSentinel
	}
	return g
}

// CredentialFileValues returns the values of the credential file of the
// record t: the sentinels in the place of the tokens, the expiry time in
// Unix milliseconds (zero when it is not known) and the scopes. The
// primary API key is empty: Sandpit never captures one.
func (kp *KitProvider) CredentialFileValues(t Token) spec.CredentialFileValues {
	g := kp.GuestTokens(t)
	v := spec.CredentialFileValues{AccessToken: g.Access, RefreshToken: g.Refresh, Scopes: g.Scopes}
	if !t.ExpiresAt.IsZero() {
		v.ExpiresAt = t.ExpiresAt.UnixMilli()
	}
	if v.Scopes == nil {
		v.Scopes = []string{}
	}
	return v
}

// RenderCredentialFile makes the credential file f of the kit for the
// record t, in the format of f (spec.CredentialFile.Render). The file has
// the sentinels, never a real token. A file with no structure gives
// ErrNoCredentialFile: there is no file to write. The error text never
// holds a part of the structure, because it can hold an argument value of
// the kit.
func (kp *KitProvider) RenderCredentialFile(f *spec.CredentialFile, t Token) ([]byte, error) {
	if f == nil {
		return nil, ErrNoCredentialFile
	}
	out, err := f.Render(kp.CredentialFileValues(t))
	switch {
	case errors.Is(err, spec.ErrNoCredentialStructure):
		return nil, ErrNoCredentialFile
	case err != nil:
		return nil, errors.New("the credential file of the kit has a structure or a format that Sandpit cannot write")
	case len(out) > MaxCredentialFile:
		return nil, fmt.Errorf("the credential file of the kit is larger than %d KiB", MaxCredentialFile>>10)
	}
	for _, real := range []string{t.AccessToken, t.RefreshToken, t.IDToken} {
		if real != "" && bytes.Contains(out, []byte(real)) {
			clear(out)
			return nil, errors.New("the credential file of the kit has a real token, so Sandpit does not write it")
		}
	}
	return out, nil
}

// KitRoundTrip handles a request to the token endpoint of the kit
// credential kp in the sandbox (see the comment at the top of the file).
// next sends a request to the token endpoint. other, when it is not nil,
// handles a request with no sentinel in place of the kit login: the
// gateway gives the OAuth endpoint of a built-in provider at the same URL.
//
// The answer is a new response that the proxy made, the answer of the
// token endpoint, or a *BlockedError. Another error is an error of next
// for a login, or of a read of the request body. No error holds a token.
func (p *Proxy) KitRoundTrip(r *http.Request, sandbox string, kp *KitProvider, next, other func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	if p == nil || kp == nil {
		closeBody(r)
		return nil, blocked(http.StatusForbidden, "access_denied",
			"Sandpit cannot handle the token endpoint of this kit credential.",
			"The gateway refused a request to the token endpoint of a kit credential, because it has no OAuth proxy.")
	}
	if !validRecordScope(sandbox) || sandbox == secrets.ScopeGlobal {
		closeBody(r)
		return nil, errors.New("oauth: the sandbox name is not a valid secret scope")
	}
	body, err := readRequestBody(r)
	switch {
	case errors.Is(err, ErrTooLarge):
		return tokenAnswer(r, http.StatusBadRequest,
			RenderTokenError("invalid_request", "The token request is larger than "+strconv.Itoa(MaxTokenRequest>>10)+" KiB.")), nil
	case err != nil:
		return nil, err
	}
	if kp.carries(r, body) {
		return p.kitRefresh(r, body, sandbox, kp, next)
	}
	if other != nil {
		return other(withBody(r, body))
	}
	return p.kitLogin(r, body, sandbox, kp, next)
}

// withBody returns a copy of r with the body b.
func withBody(r *http.Request, b []byte) *http.Request {
	out := r.Clone(r.Context())
	out.Body = io.NopCloser(bytes.NewReader(b))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
	out.ContentLength = int64(len(b))
	out.TransferEncoding = nil
	if len(b) == 0 {
		out.Body, out.GetBody = http.NoBody, nil
	}
	return out
}

// carries tells if the body or the query of a request has a sentinel, also
// with percent escapes or JSON escapes.
func (kp *KitProvider) carries(r *http.Request, body []byte) bool {
	s := kp.sentinels()
	q := ""
	if r.URL != nil {
		q = r.URL.RawQuery
	}
	b := string(body)
	if containsAny(q, s) || containsAny(unescapeLoose(q), s) || containsAny(b, s) || containsAny(unescapeLoose(b), s) {
		return true
	}
	return len(body) > 0 && json.Valid(body) && hasSecret(body, s)
}

// containsAny tells if s has one of the needles in it.
func containsAny(s string, needles []string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(s, n) {
			return true
		}
	}
	return false
}

// kitRefresh answers a refresh request of the guest with a sentinel.
func (p *Proxy) kitRefresh(r *http.Request, body []byte, sandbox string, kp *KitProvider, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	if gt := kitParam(r, body, "grant_type"); gt != "" && gt != GrantRefreshToken {
		p.log.Debug("oauth: refused a grant of the guest with the sentinels of a kit credential", "sandbox", sandbox, "service", kp.Service)
		return nil, blocked(http.StatusBadRequest, "unsupported_grant_type",
			"Sandpit allows only the grant refresh_token with the placeholder tokens of a kit credential.",
			"The gateway refused an OAuth grant with the placeholder tokens of a kit credential.")
	}
	scope, err := p.recordScope(sandbox, kp.Service)
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, ErrNotOAuth):
		return kitInvalidGrant(r, "The service has no OAuth login on the host now. Log in again."), nil
	case err != nil:
		p.log.Warn("oauth: cannot read the login for a kit refresh of the guest", "sandbox", sandbox,
			"service", kp.Service, "error", err)
		return kitUnavailable(r), nil
	}
	tok, err := p.refresher.Load(scope, kp.Service)
	switch {
	case errors.Is(err, secrets.ErrNotFound), errors.Is(err, ErrNotOAuth):
		return kitInvalidGrant(r, "The service has no OAuth login on the host now. Log in again."), nil
	case err != nil:
		p.log.Warn("oauth: cannot read the login for a kit refresh of the guest", "sandbox", sandbox,
			"service", kp.Service, "error", err)
		return kitUnavailable(r), nil
	}
	prov, builtin := p.providers[kp.Service]
	switch {
	case builtin && tok.Provider == prov.Name:
		return p.kitRefreshBuiltin(r, scope, kp)
	case !builtin && tok.Provider == KitProviderName:
		return p.kitRefreshUpstream(r, body, scope, kp, tok, next)
	}
	return kitInvalidGrant(r, "The OAuth login on the host is for another provider. Log in again."), nil
}

// kitRefreshBuiltin answers a refresh of a record of the built-in
// provider of the service: the Refresher refreshes it on the host when it
// expires within GuestRefreshMargin.
func (p *Proxy) kitRefreshBuiltin(r *http.Request, scope string, kp *KitProvider) (*http.Response, error) {
	tok, ferr := p.refresher.Fresh(r.Context(), scope, kp.Service, GuestRefreshMargin)
	switch {
	case tok.AccessToken == "":
		if errors.Is(ferr, secrets.ErrNotFound) || errors.Is(ferr, ErrNotOAuth) {
			return kitInvalidGrant(r, "The service has no OAuth login on the host now. Log in again."), nil
		}
		return kitUnavailable(r), nil
	case errors.Is(ferr, ErrNeedsLogin):
		return kitInvalidGrant(r, "The OAuth login on the host has expired. Log in again."), nil
	case ferr != nil && tok.Expired(p.now()):
		if errors.Is(ferr, ErrNoRefreshToken) {
			return kitInvalidGrant(r, "The OAuth login on the host has expired. Log in again."), nil
		}
		return kitUnavailable(r), nil
	}
	return p.kitAnswer(r, kp, tok), nil
}

// kitRefreshError is the error answer of the token endpoint of a kit to
// an upstream refresh. code and desc are cleaned texts of the answer.
type kitRefreshError struct {
	status int
	code   string
	desc   string
}

func (e *kitRefreshError) Error() string {
	return "the token endpoint of the kit refused the refresh: " + e.code
}

// kitErrorCode returns the error code of an answer of the token endpoint
// of a kit when it has the form of an OAuth error code (RFC 6749, section
// 5.2): 1 to 64 lower-case letters, digits and '_', with a letter first.
// Another value gives server_error, so that no other text of the answer
// goes into a log or to the guest.
func kitErrorCode(s string) string {
	if s == "" || len(s) > 64 {
		return "server_error"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
		case i > 0 && (c == '_' || (c >= '0' && c <= '9')):
		default:
			return "server_error"
		}
	}
	return s
}

// kitErrorDesc returns the error description of an answer of the token
// endpoint of a kit for the guest, or "" when it has a real token of t.
func kitErrorDesc(desc string, t Token) string {
	for _, v := range []string{t.AccessToken, t.RefreshToken, t.IDToken} {
		if v != "" && strings.Contains(desc, v) {
			return ""
		}
	}
	return desc
}

// kitRefreshUpstream answers a refresh of a record of a kit login. When
// the access token expires within GuestRefreshMargin, the request of the
// guest goes to the token endpoint with the real tokens. It uses the
// refresh state of the Refresher for the record, so that at most one
// upstream refresh runs at a time and at most one starts in each
// interval of the Refresher.
func (p *Proxy) kitRefreshUpstream(r *http.Request, body []byte, scope string, kp *KitProvider, tok Token, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	now := p.now()
	switch {
	case tok.NeedsLogin:
		return kitInvalidGrant(r, "The OAuth login on the host has expired. Log in again."), nil
	case !tok.ExpiresWithin(now, GuestRefreshMargin):
		return p.kitAnswer(r, kp, tok), nil
	case tok.RefreshToken == "":
		if tok.Expired(now) {
			return kitInvalidGrant(r, "The OAuth login on the host has expired. Log in again."), nil
		}
		return p.kitAnswer(r, kp, tok), nil
	}
	// Make the request with the real tokens first. A request that cannot
	// get them uses no refresh of the record.
	out, nb, err := kp.swapRequest(r, body, tok)
	if err != nil {
		return tokenAnswer(r, http.StatusBadRequest, RenderTokenError("invalid_request",
			"Sandpit cannot put the real tokens into this refresh request.")), nil
	}
	defer clear(nb)
	rf := p.refresher
	rs := rf.record(scope, kp.Service)
	rf.mu.Lock()
	if c := rs.call; c != nil {
		rf.mu.Unlock()
		n, err := wait(r.Context(), c, tok)
		return p.kitAfter(r, kp, n, err), nil
	}
	if t := rf.now(); !rs.last.IsZero() && t.Sub(rs.last) < rf.interval {
		lastErr := rs.lastErr
		rf.mu.Unlock()
		n, err := rf.Load(scope, kp.Service)
		if err != nil {
			n = tok
		}
		if !n.ExpiresWithin(p.now(), GuestRefreshMargin) {
			lastErr = nil
		}
		return p.kitAfter(r, kp, n, lastErr), nil
	}
	c := &refreshCall{done: make(chan struct{})}
	rs.call = c
	rs.last = rf.now()
	rf.mu.Unlock()

	n, err := tok, errKitUpstream
	func() {
		defer func() {
			rf.mu.Lock()
			rs.call = nil
			rs.lastErr = err
			rf.mu.Unlock()
			c.tok, c.err = n, err
			close(c.done)
		}()
		// Read the record again: a login or a refresh can have written a
		// new one. Then the old refresh token must not go to the token
		// endpoint, because a provider can take a rotated token as a
		// stolen one.
		cur, lerr := rf.Load(scope, kp.Service)
		if lerr == nil && (cur.AccessToken != tok.AccessToken || cur.RefreshToken != tok.RefreshToken ||
			!cur.ExpiresWithin(p.now(), GuestRefreshMargin)) {
			n, err = cur, nil
			return
		}
		n, err = p.kitUpstream(out, scope, kp, tok, rs, next)
	}()
	return p.kitAfter(r, kp, n, err), nil
}

// kitAfter makes the answer to a refresh of the guest after an upstream
// refresh: the sentinels for the record t, or an error answer when the
// refresh failed and the access token of t has expired. The answer of the
// token endpoint to a refresh with a refresh token that it does not
// accept goes to the guest as an error.
func (p *Proxy) kitAfter(r *http.Request, kp *KitProvider, t Token, err error) *http.Response {
	var kre *kitRefreshError
	switch {
	case t.AccessToken == "":
		return kitUnavailable(r)
	case errors.As(err, &kre) && kre.code == "invalid_grant":
		return tokenAnswer(r, kre.status, RenderTokenError(kre.code, kre.desc))
	case err != nil && t.Expired(p.now()):
		if errors.As(err, &kre) {
			return tokenAnswer(r, kre.status, RenderTokenError(kre.code, kre.desc))
		}
		return kitUnavailable(r)
	}
	return p.kitAnswer(r, kp, t)
}

// kitUpstream sends out, the refresh request of the guest with the real
// tokens of old, to the token endpoint, and saves the new record with a
// compare and set on the tokens. It returns the record that is now in the
// store, or old when it has no newer one. The send runs with its own
// deadline (the timeout of the Refresher), not with the context of the
// guest: when the provider rotates the refresh token, a stopped refresh
// would lose the new one.
func (p *Proxy) kitUpstream(out *http.Request, scope string, kp *KitProvider, old Token, rs *recordState, next func(*http.Request) (*http.Response, error)) (Token, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(out.Context()), p.refresher.timeout)
	defer cancel()
	resp, err := next(out.WithContext(ctx))
	if err != nil {
		// The transport error can hold the URL of the request, with a
		// real token in its query. Log no part of it.
		p.log.Info("oauth: the kit refresh of the guest could not reach the token endpoint", "service", kp.Service, "scope", scope)
		return old, errKitUpstream
	}
	defer resp.Body.Close()
	rb, rerr := io.ReadAll(io.LimitReader(resp.Body, MaxTokenResponse+1))
	defer clear(rb)
	if rerr != nil || len(rb) > MaxTokenResponse || !plainBody(resp.Header) {
		p.log.Info("oauth: the answer of the token endpoint of the kit is too large or cannot be read", "service", kp.Service, "scope", scope)
		return old, errKitAnswer
	}
	kr, perr := kp.ParseTokenResponse(rb)
	if resp.StatusCode < 200 || resp.StatusCode > 299 || perr != nil || kr.AccessToken == "" {
		code, desc := "server_error", ""
		if perr == nil && kr.Error != "" {
			code, desc = kitErrorCode(kr.Error), kitErrorDesc(kr.ErrorDescription, old)
		}
		status := resp.StatusCode
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		p.log.Info("oauth: the token endpoint of the kit refused a refresh", "service", kp.Service, "scope", scope,
			"status", resp.StatusCode, "error", code)
		if code == "invalid_grant" {
			p.kitNeedsLogin(scope, kp.Service, rs, old)
		}
		return old, &kitRefreshError{status: status, code: code, desc: desc}
	}
	now := p.now()
	n := old
	n.Scopes = append([]string(nil), old.Scopes...)
	n.AccessToken = kr.AccessToken
	if kr.RefreshToken != "" {
		n.RefreshToken = kr.RefreshToken
	}
	n.ExpiresAt = kr.expiry(now)
	if s := strings.Fields(kr.Scope); len(s) > 0 {
		n.Scopes = s
	}
	n.RefreshedAt = now.UTC()
	n.NeedsLogin = false
	if err := n.Validate(); err != nil {
		return old, errKitAnswer
	}
	saved, err := p.kitSave(scope, kp.Service, rs, old, n)
	if err != nil {
		p.log.Warn("oauth: cannot save the kit refresh", "service", kp.Service, "scope", scope, "error", err)
		return n, nil
	}
	p.log.Debug("oauth: refreshed a kit login at the token endpoint of the kit", "service", kp.Service, "scope", scope,
		"expires_at", saved.ExpiresAt)
	return saved, nil
}

// kitSave writes n in the place of old, when the store still has old
// (compare and set on the tokens). It returns the record that is in the
// store after the write.
func (p *Proxy) kitSave(scope, service string, rs *recordState, old, n Token) (Token, error) {
	b, err := n.Encode()
	if err != nil {
		return old, err
	}
	defer clear(b)
	rs.write.Lock()
	defer rs.write.Unlock()
	cur, err := p.refresher.Load(scope, service)
	if err != nil {
		return old, err
	}
	if cur.AccessToken != old.AccessToken || cur.RefreshToken != old.RefreshToken {
		// A login or another refresh came in between. It stays.
		return cur, nil
	}
	if err := p.store.Set(scope, service, b); err != nil {
		return old, fmt.Errorf("write the OAuth record of service %s: %w", service, err)
	}
	return n, nil
}

// kitNeedsLogin marks the record old with NeedsLogin, when the store
// still has it. The next refresh of the guest then gets invalid_grant
// with no upstream call.
func (p *Proxy) kitNeedsLogin(scope, service string, rs *recordState, old Token) {
	n := old
	n.NeedsLogin = true
	if _, err := p.kitSave(scope, service, rs, old, n); err != nil {
		p.log.Warn("oauth: cannot mark the kit login for a new login", "service", service, "scope", scope, "error", err)
	}
}

// kitLogin sends a request of the guest with no sentinel to the token
// endpoint. An answer with an access token is a login: the proxy keeps
// the real tokens in the secret scope of the sandbox and gives the guest
// the answer with the sentinels.
func (p *Proxy) kitLogin(r *http.Request, body []byte, sandbox string, kp *KitProvider, next func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	if err := p.noLogin(r, kp.Service); err != nil {
		return nil, err
	}
	// A value of the sandbox scope that is not an OAuth record is an API
	// key of the user. A login of the guest must not replace it. Check
	// before the request, so that no new login is lost.
	v, err := p.store.Get(sandbox, kp.Service)
	switch {
	case err == nil && len(bytes.TrimSpace(v)) > 0 && !IsToken(v):
		clear(v)
		return nil, blocked(http.StatusBadRequest, "access_denied",
			"The secret scope of this sandbox has an API key for the service, and Sandpit keeps it. Remove the key on the host to log in from the sandbox.",
			"The gateway refused an OAuth login of the guest at the token endpoint of a kit, because the secret scope of the sandbox has an API key for the service.")
	case err != nil && !errors.Is(err, secrets.ErrNotFound):
		return nil, fmt.Errorf("read the secret of service %s: %w", kp.Service, err)
	}
	clear(v)
	prov, builtin := p.providers[kp.Service]
	if builtin {
		if id := kitParam(r, body, "client_id"); id != "" && id != prov.ClientID {
			return nil, errForeignClient()
		}
	}
	out := withBody(r, body)
	// The proxy reads the answer. With no Accept-Encoding of the guest,
	// the gateway asks for a body with no content coding. A part of an
	// answer can have a token with no field name.
	for _, h := range []string{"Accept-Encoding", "Range", "If-Range"} {
		out.Header.Del(h)
	}
	resp, err := next(out)
	if err != nil {
		p.kitLoginFailed(sandbox, kp, "Sandpit could not send the request to the token endpoint of the kit.")
		return nil, err
	}
	defer resp.Body.Close()
	rb, rerr := io.ReadAll(io.LimitReader(resp.Body, MaxTokenResponse+1))
	defer clear(rb)
	if rerr != nil || len(rb) > MaxTokenResponse || !plainBody(resp.Header) {
		p.kitLoginFailed(sandbox, kp, "The answer of the token endpoint of the kit is too large or cannot be read.")
		return tokenAnswer(r, http.StatusBadGateway, nil), nil
	}
	kr, perr := kp.ParseTokenResponse(rb)
	// A JSON object with no token can have a lifetime that is not valid.
	object := kr.obj.values != nil
	if !object && !kr.HasToken && (kp.tokenLike(rb) || kp.unreadable(r, body, resp, rb)) {
		// A token answer that is not a JSON object, for example a
		// URL-encoded form, or an answer that can be one. The guest
		// selects the format with its Accept header. Sandpit cannot
		// replace its tokens, and the guest must not get them.
		p.kitLoginFailed(sandbox, kp, "The token endpoint of the kit gave an answer that is not a JSON object.")
		return tokenAnswer(r, http.StatusBadGateway, RenderTokenError("server_error",
			"The token endpoint gave an answer that is not a JSON object, so Sandpit cannot replace a token in it. Ask for JSON with the header Accept: application/json.")), nil
	}
	if object && !kr.HasToken && kr.stdToken() {
		// A token in a standard field that the kit does not name (see
		// responseFields). Sandpit cannot replace it, and the guest must
		// not get it.
		p.kitLoginFailed(sandbox, kp, "The token endpoint of the kit gave a token in a field that the kit does not name.")
		return tokenAnswer(r, http.StatusBadGateway, RenderTokenError("server_error",
			"The token endpoint gave a token in a field that the kit does not name in responseFields.")), nil
	}
	if object && !kr.HasToken && tokenField(rb, kp.tokenNames()) {
		p.kitLoginFailed(sandbox, kp, "The token endpoint of the kit gave a token inside another field.")
		return tokenAnswer(r, http.StatusBadGateway, RenderTokenError("server_error",
			"The token endpoint gave a token inside another field. Sandpit can replace only a token in a top field of the answer.")), nil
	}
	if !kr.HasToken && !errors.Is(perr, errKitTokenField) {
		// Not a token answer, for example a device code or an error. It
		// goes to the guest as it is.
		return passAnswer(r, resp, rb), nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 || perr != nil || kr.AccessToken == "" {
		p.kitLoginFailed(sandbox, kp, "The answer of the token endpoint of the kit has no valid token.")
		return tokenAnswer(r, http.StatusBadGateway, nil), nil
	}
	now := p.now()
	tok := Token{
		Provider:     KitProviderName,
		AccessToken:  kr.AccessToken,
		RefreshToken: kr.RefreshToken,
		ExpiresAt:    kr.expiry(now),
		ObtainedAt:   now.UTC(),
		Scopes:       strings.Fields(kr.Scope),
		Origin:       OriginSandbox,
	}
	if builtin {
		tok.Provider, tok.ClientID = prov.Name, prov.ClientID
	}
	if len(tok.Scopes) == 0 {
		tok.Scopes = nil
	}
	if err := tok.Validate(); err != nil {
		p.kitLoginFailed(sandbox, kp, "The answer of the token endpoint of the kit has no valid token.")
		return tokenAnswer(r, http.StatusBadGateway, nil), nil
	}
	guest, err := kp.guestAnswer(kr, tok)
	if err != nil {
		p.kitLoginFailed(sandbox, kp, "Sandpit could not remove the real tokens from the answer of the token endpoint of the kit.")
		return tokenAnswer(r, http.StatusBadGateway, nil), nil
	}
	if err := p.refresher.Save(sandbox, kp.Service, tok); err != nil {
		p.log.Warn("oauth: cannot save the kit login of the sandbox", "sandbox", sandbox, "service", kp.Service, "error", err)
		p.kitLoginFailed(sandbox, kp, "Sandpit could not save the login on the host.")
		return tokenAnswer(r, http.StatusInternalServerError,
			RenderTokenError("server_error", "Sandpit could not save the login on the host.")), nil
	}
	p.log.Info("oauth: saved a kit login of the sandbox", "sandbox", sandbox, "service", kp.Service,
		"provider", tok.Provider, "expires_at", tok.ExpiresAt)
	p.publishLogin(sandbox, kp.Service, events.OAuthLoginSucceeded, "", "")
	if builtin && p.onLogin != nil {
		gl := GuestLogin{
			Sandbox:      sandbox,
			Service:      kp.Service,
			Provider:     prov.Name,
			RedirectPort: loopbackPort(kitParam(r, body, "redirect_uri")),
			Tokens:       kp.GuestTokens(tok),
		}
		go p.onLogin(gl)
	}
	return tokenAnswer(r, resp.StatusCode, guest), nil
}

// kitLoginFailed logs a kit login of the guest that failed, and publishes
// its oauth.login event. reason is a fixed text.
func (p *Proxy) kitLoginFailed(sandbox string, kp *KitProvider, reason string) {
	p.log.Info("oauth: a kit login of the sandbox failed", "sandbox", sandbox, "service", kp.Service, "reason", reason)
	p.publishLogin(sandbox, kp.Service, events.OAuthLoginFailed, reason, "")
}

// plainBody tells if the body of an answer has no content coding, or only
// the identity coding.
func plainBody(h http.Header) bool {
	for _, v := range h.Values("Content-Encoding") {
		for c := range strings.SplitSeq(v, ",") {
			if c = strings.TrimSpace(c); c != "" && !strings.EqualFold(c, "identity") {
				return false
			}
		}
	}
	return true
}

// passAnswer returns the answer of the token endpoint with the body b
// that the proxy read.
func passAnswer(r *http.Request, resp *http.Response, b []byte) *http.Response {
	h := resp.Header.Clone()
	if h == nil {
		h = http.Header{}
	}
	h.Del("Content-Encoding")
	h.Del("Transfer-Encoding")
	h.Set("Content-Length", strconv.Itoa(len(b)))
	body := bytes.Clone(b)
	return &http.Response{
		Status:        resp.Status,
		StatusCode:    resp.StatusCode,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        h,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}
}

// kitInvalidGrant is the answer invalid_grant with the description desc.
func kitInvalidGrant(r *http.Request, desc string) *http.Response {
	return tokenAnswer(r, http.StatusBadRequest, RenderTokenError("invalid_grant", desc))
}

// kitUnavailable is the answer to a refresh that Sandpit cannot do now.
func kitUnavailable(r *http.Request) *http.Response {
	return tokenAnswer(r, http.StatusServiceUnavailable, RenderTokenError("temporarily_unavailable",
		"Sandpit could not refresh the token on the host. Try again later."))
}

// kitAnswer is the answer of the host to a refresh of the guest: a JSON
// object with the field names of the kit, the sentinels, the lifetime
// that is left, the token type and the scopes of t.
func (p *Proxy) kitAnswer(r *http.Request, kp *KitProvider, t Token) *http.Response {
	w := newObjectWriter()
	g := kp.GuestTokens(t)
	w.add(kp.AccessField, g.Access)
	if g.Refresh != "" {
		w.add(kp.RefreshField, g.Refresh)
	}
	if !t.ExpiresAt.IsZero() {
		secs := int64(0)
		if left := t.ExpiresAt.Sub(p.now()); left > 0 {
			secs = int64((left + time.Second - 1) / time.Second)
		}
		w.add(kp.ExpiresField, secs)
	}
	w.add("token_type", "Bearer")
	if len(t.Scopes) > 0 {
		w.add("scope", strings.Join(t.Scopes, " "))
	}
	return tokenAnswer(r, http.StatusOK, w.bytes())
}

// objectWriter writes a JSON object with its keys in order. A key that
// it has already gets no second value.
type objectWriter struct {
	b    bytes.Buffer
	keys map[string]bool
}

func newObjectWriter() *objectWriter {
	w := &objectWriter{keys: map[string]bool{}}
	w.b.WriteByte('{')
	return w
}

// add writes the key with the value v, encoded as JSON.
func (w *objectWriter) add(key string, v any) {
	vb, err := json.Marshal(v)
	if err != nil {
		return
	}
	w.addRaw(key, vb)
}

// addRaw writes the key with the raw JSON value.
func (w *objectWriter) addRaw(key string, raw json.RawMessage) {
	if w.keys[key] {
		return
	}
	kb, err := json.Marshal(key)
	if err != nil {
		return
	}
	if len(w.keys) > 0 {
		w.b.WriteByte(',')
	}
	w.keys[key] = true
	w.b.Write(kb)
	w.b.WriteByte(':')
	w.b.Write(bytes.TrimSpace(raw))
}

// bytes returns the object.
func (w *objectWriter) bytes() []byte {
	out := bytes.Clone(w.b.Bytes())
	return append(out, '}')
}

// KitTokenResponse is the token response of the token endpoint of a kit,
// read with the field names of the kit. It holds tokens: fmt and log/slog
// write no field of it.
type KitTokenResponse struct {
	// HasToken is true when the answer has the access field or the
	// refresh field of the kit with a value that is not null.
	HasToken bool
	// AccessToken and RefreshToken are the real tokens, or empty.
	AccessToken  string
	RefreshToken string
	// ExpiresIn is the lifetime of the access token in seconds, or zero.
	ExpiresIn int64
	// Scope is the scope value, or empty.
	Scope string
	// Error and ErrorDescription are the cleaned error code and
	// description of an error answer.
	Error            string
	ErrorDescription string

	obj object
}

// String returns a summary with no token.
func (r KitTokenResponse) String() string {
	return "oauth.KitTokenResponse{has_token=" + strconv.FormatBool(r.HasToken) + " error=" + cleanText(r.Error, 64) + "}"
}

// GoString returns the same text as String.
func (r KitTokenResponse) GoString() string { return r.String() }

// Format writes the summary of String for each verb.
func (r KitTokenResponse) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, r.String()) }

// errKitTokenField tells that a token field of the answer is not valid.
var errKitTokenField = errors.New("a token field of the answer of the token endpoint of the kit is not valid")

// ParseTokenResponse reads the body of an answer of the token endpoint of
// the kit: a JSON object with at most MaxTokenResponse bytes and no
// duplicate keys. The access field and the refresh field must be JSON
// strings of visible ASCII within MaxAccessToken and MaxRefreshToken. The
// expires field is a number or a string of digits. A null value counts as
// no value. When the kit names one field for the two tokens
// (responseFields), the token of that field is also the refresh token,
// if it is within MaxRefreshToken. The text of an error never quotes the
// body.
func (kp *KitProvider) ParseTokenResponse(body []byte) (KitTokenResponse, error) {
	if len(body) > MaxTokenResponse {
		return KitTokenResponse{}, ErrTooLarge
	}
	o, err := readObject(bytes.TrimSpace(body))
	if err != nil {
		return KitTokenResponse{}, err
	}
	out := KitTokenResponse{obj: o}
	token := func(k string, max int) (string, error) {
		raw, ok := o.values[k]
		if !ok || jsonKind(raw) == '0' {
			return "", nil
		}
		out.HasToken = true
		if jsonKind(raw) != 's' {
			return "", errKitTokenField
		}
		var s string
		if json.Unmarshal(raw, &s) != nil || len(s) > max || !visibleASCII(s) {
			return "", errKitTokenField
		}
		return s, nil
	}
	if out.AccessToken, err = token(kp.AccessField, MaxAccessToken); err != nil {
		return KitTokenResponse{HasToken: true}, err
	}
	if kp.RefreshField != kp.AccessField {
		if out.RefreshToken, err = token(kp.RefreshField, MaxRefreshToken); err != nil {
			return KitTokenResponse{HasToken: true}, err
		}
	} else if len(out.AccessToken) <= MaxRefreshToken {
		// One field holds the two tokens. The guest refreshes with the
		// sentinel of that field, and the token endpoint gets the token.
		out.RefreshToken = out.AccessToken
	}
	if raw, ok := o.values[kp.ExpiresField]; ok {
		if out.ExpiresIn, err = lifetime(kp.ExpiresField, raw); err != nil {
			return KitTokenResponse{HasToken: out.HasToken, obj: o}, invalidField("the expiresIn field")
		}
	}
	if raw, ok := o.values["scope"]; ok && jsonKind(raw) == 's' {
		var s string
		if json.Unmarshal(raw, &s) == nil && len(s) <= maxParamValue && cleanValue(s) {
			out.Scope = s
		}
	}
	out.Error = errorText(o.values["error"])
	out.ErrorDescription = errorText(o.values["error_description"])
	return out, nil
}

// stdTokenFields are the fields of a token response that hold a token
// in RFC 6749 and in OpenID Connect.
var stdTokenFields = []string{"access_token", "refresh_token", "id_token"}

// stdToken tells if the answer has a value that is not null in a field of
// stdTokenFields.
func (r KitTokenResponse) stdToken() bool {
	for _, k := range stdTokenFields {
		if raw, ok := r.obj.values[k]; ok && jsonKind(raw) != '0' {
			return true
		}
	}
	return false
}

// tokenNames are the names of the fields that can hold a token: the access
// field and the refresh field of the kit, and stdTokenFields.
func (kp *KitProvider) tokenNames() []string {
	return append([]string{kp.AccessField, kp.RefreshField}, stdTokenFields...)
}

// tokenLike tells if b, an answer that ParseTokenResponse does not read,
// can still have a token: a URL-encoded form with a field of tokenNames, or
// a text with one of these names in JSON quotes or as an XML element.
func (kp *KitProvider) tokenLike(b []byte) bool {
	s := string(b)
	names := kp.tokenNames()
	marked := make([]string, 0, 2*len(names))
	forms := make([]string, 0, 4*len(names))
	for _, n := range names {
		marked = append(marked, `"`+n+`"`, "<"+n)
		forms = append(forms, n+"=", n+"]", n+"%5D", n+"%5d")
	}
	if containsAny(s, marked) {
		return true
	}
	q, err := url.ParseQuery(strings.TrimSpace(s))
	if err != nil {
		// A form that does not parse can still carry a token.
		return containsAny(s, forms)
	}
	for k := range q {
		// A form can have a nested field: user[access_token] or
		// user.access_token.
		parts := strings.FieldsFunc(k, func(r rune) bool { return r == '[' || r == ']' || r == '.' })
		if containsString(names, k) || slices.ContainsFunc(parts, func(p string) bool { return containsString(names, p) }) {
			return true
		}
	}
	return false
}

// unreadable tells if an answer that is not a JSON object must not go to the
// guest, because it can be a token answer in a form that tokenLike does not
// know: an answer with a good status and a body that is not a URL-encoded
// form with a value for each name. r and body are the request.
func (kp *KitProvider) unreadable(r *http.Request, body []byte, resp *http.Response, b []byte) bool {
	b = bytes.TrimSpace(b)
	if resp.StatusCode < 200 || resp.StatusCode > 299 || len(b) == 0 || !kp.tokenRequest(r, body) {
		return false
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mt != ContentTypeForm || !visibleASCII(string(b)) {
		return true
	}
	for pair := range strings.SplitSeq(string(b), "&") {
		if !strings.Contains(pair, "=") {
			return true // No form: the body can be the token.
		}
	}
	return false
}

// tokenRequest tells if a request to the host of the token endpoint can ask
// for a token. When the kit names no path, each path of the host counts as
// the token endpoint, so only a GET with no parameters is no such request.
// The parameters do not show that another request is no login: the guest
// selects their form, and the endpoint can read a form that kitParam does
// not.
func (kp *KitProvider) tokenRequest(r *http.Request, body []byte) bool {
	if kp.TokenPath != "" || len(body) > 0 || r.URL.RawQuery != "" {
		return true
	}
	return r.Method != http.MethodGet && r.Method != http.MethodHead
}

// tokenField tells if the JSON text b has a field with one of the names at
// any depth, with a value that is not null.
func tokenField(b []byte, names []string) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var objects []bool         // for each open object or array: true for an object
	key, named := false, false // the next text is a key, and the last key is one of names
	for {
		t, err := dec.Token()
		if err != nil {
			// The text ends here, or it is not valid JSON, which counts as
			// a token.
			return err != io.EOF
		}
		if d, ok := t.(json.Delim); ok && (d == '}' || d == ']') {
			objects = objects[:len(objects)-1]
			key = len(objects) > 0 && objects[len(objects)-1]
			continue
		}
		if key {
			s, _ := t.(string)
			key, named = false, containsString(names, s)
			continue
		}
		if named && t != nil {
			return true
		}
		named = false
		if d, ok := t.(json.Delim); ok {
			objects = append(objects, d == '{')
		}
		key = len(objects) > 0 && objects[len(objects)-1]
	}
}

// expiry returns the expiry time of the access token of the answer: now
// plus the lifetime, else the exp claim of a JWT access token, else zero.
func (r KitTokenResponse) expiry(now time.Time) time.Time {
	if r.ExpiresIn > 0 {
		return now.Add(time.Duration(r.ExpiresIn) * time.Second).UTC()
	}
	if exp, ok := JWTExpiry(r.AccessToken); ok {
		return exp
	}
	return time.Time{}
}

// kitKeepKeys are fields of a token response that the guest gets also
// when their name tells that they can hold a credential.
var kitKeepKeys = []string{"token_type", "expires_in", "refresh_token_expires_in"}

// guestAnswer makes the answer of a kit login for the guest from the
// answer kr of the token endpoint, with the keys in the same order:
//
//   - The access field gets the access sentinel. The refresh field gets
//     the refresh sentinel, or no value when the record t has no refresh
//     token.
//   - Another field whose name tells that it can hold a credential
//     (sensitiveKey) is left out, except the token type and the
//     lifetimes. A member of a nested object with such a name is removed.
//   - A field whose value has a real token is left out.
//
// At the end, the answer must have no real token.
func (kp *KitProvider) guestAnswer(kr KitTokenResponse, t Token) ([]byte, error) {
	real := []string{t.AccessToken, t.RefreshToken, kr.AccessToken, kr.RefreshToken}
	g := kp.GuestTokens(t)
	w := newObjectWriter()
	for _, k := range kr.obj.keys {
		raw := kr.obj.values[k]
		switch {
		case k == kp.AccessField:
			w.add(k, g.Access)
		case k == kp.RefreshField:
			if g.Refresh != "" {
				w.add(k, g.Refresh)
			}
		case sensitiveKey(k) && !containsString(kitKeepKeys, k) && k != kp.ExpiresField:
		default:
			if v, ok := guestValue(raw, real); ok {
				w.addRaw(k, v)
			}
		}
	}
	out := w.bytes()
	if hasSecret(out, real) {
		return nil, errKitAnswer
	}
	return out, nil
}

// containsString tells if list has s.
func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// kitParam returns the parameter name of a request: from a URL-encoded
// form body, a JSON object body or the query, in this order. It returns
// "" when no part has it or a part does not parse.
func kitParam(r *http.Request, body []byte, name string) string {
	if len(body) > 0 {
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		switch mt {
		case ContentTypeForm:
			if q, err := url.ParseQuery(string(body)); err == nil && q.Has(name) {
				return q.Get(name)
			}
		case ContentTypeJSON:
			if o, err := readObject(bytes.TrimSpace(body)); err == nil {
				if s, ok := scalarText(o.values[name]); ok {
					return s
				}
			}
		}
	}
	if r.URL != nil && r.URL.RawQuery != "" {
		if q, err := url.ParseQuery(r.URL.RawQuery); err == nil && q.Has(name) {
			return q.Get(name)
		}
	}
	return ""
}

// swapRequest returns a copy of the refresh request r of the guest, with
// the real tokens of t in the place of the sentinels: in the header
// values, in the values of the query, and in the values of a URL-encoded
// form body or in the string values at the top level of a JSON object
// body. A sentinel in another place, or a sentinel with no real token,
// gives errKitSwap. The copy goes to the same URL. nb is the new body,
// which the caller clears after the send.
func (kp *KitProvider) swapRequest(r *http.Request, body []byte, t Token) (*http.Request, []byte, error) {
	reals := map[string]string{kp.AccessSentinel: t.AccessToken}
	if t.RefreshToken != "" {
		reals[kp.RefreshSentinel] = t.RefreshToken
	}
	sents := kp.sentinels()
	out := r.Clone(r.Context())
	for k, vs := range out.Header {
		nv := make([]string, len(vs))
		for i, v := range vs {
			for s, real := range reals {
				v = strings.ReplaceAll(v, s, real)
			}
			if containsAny(v, sents) {
				return nil, nil, errKitSwap
			}
			nv[i] = v
		}
		out.Header[k] = nv
	}
	if out.URL != nil && out.URL.RawQuery != "" && containsAny(unescapeLoose(out.URL.RawQuery), sents) {
		q, err := swapValues(out.URL.RawQuery, reals, sents)
		if err != nil {
			return nil, nil, err
		}
		out.URL.RawQuery, out.URL.ForceQuery = q, false
	}
	nb := bytes.Clone(body)
	if len(body) > 0 && containsSentinel(body, sents) {
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		switch mt {
		case ContentTypeForm:
			q, err := swapValues(string(body), reals, sents)
			if err != nil {
				return nil, nil, err
			}
			nb = []byte(q)
		case ContentTypeJSON:
			b, err := swapJSON(body, reals, sents)
			if err != nil {
				return nil, nil, err
			}
			nb = b
		default:
			return nil, nil, errKitSwap
		}
	}
	out.Body = io.NopCloser(bytes.NewReader(nb))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(nb)), nil }
	out.ContentLength = int64(len(nb))
	out.TransferEncoding = nil
	if len(nb) == 0 {
		out.Body, out.GetBody = http.NoBody, nil
	}
	out.Header.Del("Accept-Encoding")
	return out, nb, nil
}

// containsSentinel tells if b has a sentinel, also with percent escapes
// or JSON escapes.
func containsSentinel(b []byte, sents []string) bool {
	s := string(b)
	if containsAny(s, sents) || containsAny(unescapeLoose(s), sents) {
		return true
	}
	return json.Valid(b) && hasSecret(b, sents)
}

// swapValues swaps the values of a URL-encoded query or form that are a
// sentinel for their real tokens. A value that has a sentinel in a longer
// text gives errKitSwap.
func swapValues(raw string, reals map[string]string, sents []string) (string, error) {
	q, err := url.ParseQuery(raw)
	if err != nil {
		return "", errKitSwap
	}
	for k, vs := range q {
		if containsAny(k, sents) {
			return "", errKitSwap
		}
		for i, v := range vs {
			if real, ok := reals[v]; ok {
				vs[i] = real
				continue
			}
			if containsAny(v, sents) {
				return "", errKitSwap
			}
		}
	}
	return q.Encode(), nil
}

// swapJSON swaps the string values at the top level of a JSON object that
// are a sentinel for their real tokens. The keys keep their order. A
// sentinel in another place gives errKitSwap.
func swapJSON(body []byte, reals map[string]string, sents []string) ([]byte, error) {
	o, err := readObject(bytes.TrimSpace(body))
	if err != nil {
		return nil, errKitSwap
	}
	w := newObjectWriter()
	for _, k := range o.keys {
		raw := o.values[k]
		if jsonKind(raw) == 's' {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				if real, ok := reals[s]; ok {
					w.add(k, real)
					continue
				}
			}
		}
		w.addRaw(k, raw)
	}
	out := w.bytes()
	if hasSecret(out, sents) {
		clear(out)
		return nil, errKitSwap
	}
	return out, nil
}
