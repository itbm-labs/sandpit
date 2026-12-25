package oauth

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// The BROWSER URL checks.
//
// A program in a sandbox opens a URL with the BROWSER shim. The URL comes
// from the guest, so it is untrusted. Decide applies these steps, in this
// order:
//
//  1. ParseBrowserURL checks the URL and makes its canonical form: https
//     only, port 443 only, no user information, no fragment, an ASCII host
//     with no percent escapes, and at most MaxBrowserURL bytes.
//  2. A rate limit: at most BrowserRateLimit URLs in BrowserRateWindow for
//     each sandbox.
//  3. The network policy of the sandbox, as for an HTTP GET request to the
//     host on port 443 with the path of the URL. So HTTP rules apply too.
//  4. A URL that MatchAuthorize accepts for the provider of a service that
//     the sandbox binds is a login URL, and it opens. Another URL opens
//     only after a browser approval, or when an earlier "sandbox" answer
//     allows its host. With approvals off, it does not open.
//
// The daemon opens the canonical URL, not the URL that the guest sent, as
// one argument of the opener program (package hostopen).

// MaxBrowserURL is the longest URL in bytes that ParseBrowserURL accepts,
// before and after the canonical re-encode.
const MaxBrowserURL = guestproto.MaxBrowserURL

// Limits of Decide.
const (
	// BrowserRateLimit is the number of URLs that one sandbox can send in
	// BrowserRateWindow.
	BrowserRateLimit = 5
	// BrowserRateWindow is the window of the rate limit.
	BrowserRateWindow = time.Minute
	// MaxBrowserGrants is the largest number of hosts that the "sandbox"
	// answers of one sandbox can allow.
	MaxBrowserGrants = 64
)

// maxBrowserText is the longest host or path in a decision, an event or a
// log record. A path that is longer is cut.
const maxBrowserText = 1024

// maxBrowserState is the longest state value of a login URL.
const maxBrowserState = 512

// maxRedirectURI is the longest redirect_uri of a login URL.
const maxRedirectURI = 512

// ErrBrowserURL is the error of ParseBrowserURL. A wrapped error adds a
// fixed reason. No error quotes the URL.
var ErrBrowserURL = errors.New("the URL is not valid for the BROWSER shim")

// browserURLError is an ErrBrowserURL with a reason.
type browserURLError struct{ reason string }

func (e *browserURLError) Error() string { return ErrBrowserURL.Error() + ": " + e.reason }

func (e *browserURLError) Is(target error) bool { return target == ErrBrowserURL }

// badBrowserURL returns an ErrBrowserURL with the reason. reason is always
// a constant text of this package, never data from the URL.
func badBrowserURL(reason string) error { return &browserURLError{reason: reason} }

// ParseBrowserURL checks a URL from the BROWSER shim and returns its
// canonical form. The URL must:
//
//   - have at most MaxBrowserURL bytes of valid UTF-8 with no control
//     character (guestproto.CheckBrowserURL);
//   - start with "https://" (in any case);
//   - have no user information, no fragment and no port other than 443;
//   - have a host that is an ASCII DNS name, an IPv4 address in dotted
//     decimal form, or an IPv6 address in brackets, with no percent
//     escapes. Use the punycode form ("xn--") of an international name.
//     A host name that ends in a number must be an IPv4 address, because a
//     browser reads such a name as an address;
//   - have only valid percent escapes in the query.
//
// The canonical form has the scheme "https", the host in lower case with
// no trailing dot and no port, the path with no dot segments (also not the
// percent-encoded ones that a browser removes) and "/" for an empty path,
// and the query with each character percent-encoded that a URL must not
// have as it is. The order of the query parameters does not change. The
// canonical form also has at most MaxBrowserURL bytes.
//
// The text of an error never quotes the URL.
func ParseBrowserURL(raw string) (*url.URL, error) {
	if err := guestproto.CheckBrowserURL(raw); err != nil {
		return nil, badBrowserURL(err.Error())
	}
	const prefix = "https://"
	if len(raw) < len(prefix) || !strings.EqualFold(raw[:len(prefix)], prefix) {
		return nil, badBrowserURL("the URL must start with https://")
	}
	// The authority as a browser reads it: up to the first '/', '?', '#'
	// or '\'. A browser reads '\' as '/' in an https URL.
	auth := raw[len(prefix):]
	if i := strings.IndexAny(auth, "/?#\\"); i >= 0 {
		auth = auth[:i]
	}
	if strings.Contains(auth, "@") {
		return nil, badBrowserURL("the URL must not have user information")
	}
	if strings.Contains(auth, "%") {
		return nil, badBrowserURL("the host of the URL must not have percent escapes")
	}
	if strings.Contains(raw, "#") {
		return nil, badBrowserURL("the URL must not have a fragment")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, badBrowserURL("the URL does not parse")
	}
	switch {
	case u.Scheme != "https" || u.Opaque != "":
		return nil, badBrowserURL("the URL must start with https://")
	case u.User != nil:
		return nil, badBrowserURL("the URL must not have user information")
	case u.Fragment != "" || u.RawFragment != "":
		return nil, badBrowserURL("the URL must not have a fragment")
	case u.Host != auth:
		// Go and a browser would read another host.
		return nil, badBrowserURL("the host of the URL is not a valid host name or IP address")
	}
	hostPart := auth
	if port := u.Port(); port != "" || strings.HasSuffix(auth, ":") {
		if port != "443" {
			return nil, badBrowserURL("the port of the URL must be 443")
		}
		hostPart = strings.TrimSuffix(auth, ":"+port)
	}
	host, err := canonicalBrowserHost(hostPart)
	if err != nil {
		return nil, err
	}
	path := removeDotSegments(u.EscapedPath())
	query, ok := canonicalQuery(u.RawQuery)
	if !ok {
		return nil, badBrowserURL("the query of the URL has a bad percent escape")
	}
	s := prefix + host + path
	if query != "" {
		s += "?" + query
	}
	if len(s) > MaxBrowserURL {
		return nil, badBrowserURL("the URL is longer than " + strconv.Itoa(MaxBrowserURL) + " bytes after the canonical encoding")
	}
	out, err := url.Parse(s)
	if err != nil || out.String() != s {
		// The canonical form must read back as the same URL.
		return nil, badBrowserURL("the URL does not parse")
	}
	return out, nil
}

// canonicalBrowserHost checks the host of a BROWSER URL (with no port) and
// returns its canonical form.
func canonicalBrowserHost(h string) (string, error) {
	if h == "" {
		return "", badBrowserURL("the URL has no host")
	}
	for i := 0; i < len(h); i++ {
		if h[i] >= 0x80 {
			return "", badBrowserURL("the host of the URL must be ASCII; use the punycode form (xn--) of an international name")
		}
	}
	invalid := badBrowserURL("the host of the URL is not a valid host name or IP address")
	if strings.HasPrefix(h, "[") {
		if !strings.HasSuffix(h, "]") {
			return "", invalid
		}
		a, err := netip.ParseAddr(h[1 : len(h)-1])
		if err != nil || !a.Is6() || a.Zone() != "" {
			return "", invalid
		}
		return "[" + a.String() + "]", nil
	}
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "" || len(h) > 253 {
		return "", invalid
	}
	labels := strings.Split(h, ".")
	if endsInNumber(labels[len(labels)-1]) {
		// A browser reads the host as an IPv4 address, also in forms such
		// as "127.1", "0x7f.1" or "2130706433". Only the dotted decimal
		// form is clear.
		a, err := netip.ParseAddr(h)
		if err != nil || !a.Is4() {
			return "", invalid
		}
		return a.String(), nil
	}
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return "", invalid
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", invalid
			}
		}
	}
	return h, nil
}

// endsInNumber tells if a browser reads a host name whose last label is l
// as an IPv4 address: l has only decimal digits, or starts with "0x" and
// has only hexadecimal digits after it.
func endsInNumber(l string) bool {
	if l == "" {
		return false
	}
	if len(l) >= 2 && l[0] == '0' && (l[1] == 'x' || l[1] == 'X') {
		for i := 2; i < len(l); i++ {
			if !isHex(l[i]) {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(l); i++ {
		if l[i] < '0' || l[i] > '9' {
			return false
		}
	}
	return true
}

// removeDotSegments removes the dot segments of an escaped path, as a
// browser does for an https URL: ".", "..", and their percent-encoded
// forms such as "%2e" and ".%2E". An empty path becomes "/".
func removeDotSegments(p string) string {
	if p == "" || p == "/" {
		return "/"
	}
	segs := strings.Split(strings.TrimPrefix(p, "/"), "/")
	out := make([]string, 0, len(segs))
	for i, s := range segs {
		last := i == len(segs)-1
		switch dotSegment(s) {
		case 1:
			if last {
				out = append(out, "")
			}
		case 2:
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, s)
		}
	}
	return "/" + strings.Join(out, "/")
}

// dotSegment returns 1 for a single-dot segment, 2 for a double-dot
// segment and 0 for another segment.
func dotSegment(s string) int {
	switch strings.ToLower(s) {
	case ".", "%2e":
		return 1
	case "..", ".%2e", "%2e.", "%2e%2e":
		return 2
	}
	return 0
}

// canonicalQuery percent-encodes each byte of a raw query that a URL must
// not have as it is. It keeps the valid percent escapes. ok is false for a
// '%' that does not start a valid escape.
func canonicalQuery(q string) (string, bool) {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(q))
	for i := 0; i < len(q); i++ {
		c := q[i]
		switch {
		case c == '%':
			if i+2 >= len(q) || !isHex(q[i+1]) || !isHex(q[i+2]) {
				return "", false
			}
			b.WriteString(q[i : i+3])
			i += 2
		case queryChar(c):
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0xf])
		}
	}
	return b.String(), true
}

// queryChar tells if c can be in the query of a URL as it is (RFC 3986):
// an unreserved character, a sub-delimiter, ':', '@', '/' or '?'.
func queryChar(c byte) bool {
	return unreserved(c) || strings.IndexByte("!$&'()*+,;=:@/?", c) >= 0
}

// AuthorizeRequest describes a login URL that MatchAuthorize accepts. It
// has no state value and no code challenge, so it is safe to log.
type AuthorizeRequest struct {
	// Provider is the name of the provider.
	Provider string
	// ClientID is the client ID of the URL. It is the client ID of the
	// provider.
	ClientID string
	// RedirectURI is the redirect_uri parameter of the URL.
	RedirectURI string
	// Manual is true when RedirectURI is the manual redirect URL of the
	// provider. The other redirect fields are then empty.
	Manual bool
	// RedirectHost is the host of a loopback redirect URI: "localhost",
	// "127.0.0.1" or "[::1]".
	RedirectHost string
	// RedirectPort is the port of a loopback redirect URI, from 1024 to
	// 65535. The redirect forward of the daemon uses the same port on the
	// host and in the guest.
	RedirectPort uint16
	// RedirectPath is the path of a loopback redirect URI. It is one of
	// the redirect paths of the provider.
	RedirectPath string
	// Scopes are the scopes of the URL.
	Scopes []string
	// UnknownScopes are the scopes of the URL that the Provider does not
	// list. A new version of an agent can ask for a new scope. The daemon
	// logs them.
	UnknownScopes []string
}

// RedirectV6 tells if the redirect forward must also listen on [::1]: the
// redirect host is "localhost" or "[::1]". A host browser can resolve
// "localhost" to ::1.
func (a AuthorizeRequest) RedirectV6() bool {
	return a.RedirectHost == "localhost" || a.RedirectHost == "[::1]"
}

// LogValue makes log/slog write the provider and the redirect.
func (a AuthorizeRequest) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("provider", a.Provider),
		slog.Bool("manual", a.Manual),
		slog.String("redirect_host", a.RedirectHost),
		slog.Int("redirect_port", int(a.RedirectPort)),
	)
}

// MatchAuthorize tells if u is an authorize URL of the provider that an
// agent opens for a login, and describes it. u must be a canonical URL of
// ParseBrowserURL. All these rules apply:
//
//   - the scheme is https, the port is 443, and the host and the path are
//     those of an authorize URL of the provider (the path must be the
//     same);
//   - each query parameter comes one time, is in AuthorizeParams, and has
//     a value of valid UTF-8 with no control character;
//   - client_id is the client ID of the provider;
//   - response_type is "code" and code_challenge_method is "S256";
//   - code_challenge has the form of an S256 code challenge, and state is
//     1 to 512 visible ASCII characters;
//   - scope has 1 to maxScopes scopes, and each one is 1 to maxScopeLen
//     visible ASCII characters;
//   - redirect_uri is the manual redirect URL of the provider, or
//     "http://HOST:PORT/PATH" with HOST "localhost", "127.0.0.1" or
//     "[::1]", PORT from 1024 to 65535 with no leading zero, and PATH a
//     redirect path of the provider.
//
// A scope that the provider does not list (UnknownScopes) breaks no rule.
// The client ID, the redirect and PKCE already bind the login to the agent,
// the gateway keeps the tokens, and the user sees the scopes on the page of
// the provider. Without this, a new scope of an agent stops each login.
//
// A URL that breaks a rule is not a login URL. It can still open after a
// browser approval.
func (p Provider) MatchAuthorize(u *url.URL) (AuthorizeRequest, bool) {
	if u == nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Fragment != "" || u.RawFragment != "" {
		return AuthorizeRequest{}, false
	}
	if port := u.Port(); port != "" && port != "443" {
		return AuthorizeRequest{}, false
	}
	if len(u.RawQuery) > MaxBrowserURL || !p.IsAuthorizeURL(u.Hostname(), u.EscapedPath()) {
		return AuthorizeRequest{}, false
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q) > len(p.AuthorizeParams) {
		return AuthorizeRequest{}, false
	}
	for k, v := range q {
		if !slices.Contains(p.AuthorizeParams, k) || len(v) != 1 || len(v[0]) > maxParamValue || !cleanValue(v[0]) {
			return AuthorizeRequest{}, false
		}
	}
	for _, k := range requiredAuthorizeParams {
		if q.Get(k) == "" {
			return AuthorizeRequest{}, false
		}
	}
	if q.Get("client_id") != p.ClientID || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" {
		return AuthorizeRequest{}, false
	}
	if !validChallenge(q.Get("code_challenge")) {
		return AuthorizeRequest{}, false
	}
	if st := q.Get("state"); len(st) > maxBrowserState || !visibleASCII(st) {
		return AuthorizeRequest{}, false
	}
	scopes := strings.Fields(q.Get("scope"))
	if len(scopes) == 0 || len(scopes) > maxScopes {
		return AuthorizeRequest{}, false
	}
	var unknown []string
	for _, s := range scopes {
		if len(s) > maxScopeLen || !visibleASCII(s) {
			return AuthorizeRequest{}, false
		}
		if !p.knowsScope(s) && !slices.Contains(unknown, s) {
			unknown = append(unknown, s)
		}
	}
	out := AuthorizeRequest{
		Provider:      p.Name,
		ClientID:      p.ClientID,
		RedirectURI:   q.Get("redirect_uri"),
		Scopes:        scopes,
		UnknownScopes: unknown,
	}
	if p.ManualRedirectURL != "" && out.RedirectURI == p.ManualRedirectURL {
		out.Manual = true
		return out, true
	}
	host, port, path, ok := p.loopbackRedirect(out.RedirectURI)
	if !ok {
		return AuthorizeRequest{}, false
	}
	out.RedirectHost, out.RedirectPort, out.RedirectPath = host, port, path
	return out, true
}

// knowsScope tells if s is a scope that the provider lists.
func (p Provider) knowsScope(s string) bool {
	return slices.Contains(p.Scopes, s) || slices.Contains(p.GuestScopes, s) || slices.Contains(p.RefreshScopes, s)
}

// loopbackRedirect checks a loopback redirect URI of the provider, in the
// exact form "http://HOST:PORT/PATH".
func (p Provider) loopbackRedirect(s string) (host string, port uint16, path string, ok bool) {
	const prefix = "http://"
	if len(s) > maxRedirectURI || !strings.HasPrefix(s, prefix) || strings.ContainsAny(s, "?#@%\\") {
		return "", 0, "", false
	}
	rest := s[len(prefix):]
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return "", 0, "", false
	}
	hostPort, path := rest[:slash], rest[slash:]
	colon := strings.LastIndexByte(hostPort, ':')
	if colon < 0 {
		return "", 0, "", false
	}
	host, portText := hostPort[:colon], hostPort[colon+1:]
	switch host {
	case "localhost", "127.0.0.1", "[::1]":
	default:
		return "", 0, "", false
	}
	n, err := strconv.Atoi(portText)
	if err != nil || strconv.Itoa(n) != portText || n < 1024 || n > 65535 {
		return "", 0, "", false
	}
	if !slices.Contains(p.RedirectPaths, path) {
		return "", 0, "", false
	}
	return host, uint16(n), path, true
}

// validChallenge tells if s has the form of an S256 code challenge: 43
// characters of the base64url alphabet.
func validChallenge(s string) bool {
	if len(s) != challengeLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// PolicyDecider decides a request of the network policy. *policy.Engine
// satisfies it.
type PolicyDecider interface {
	Decide(ctx context.Context, req policy.Request) policy.Decision
}

// BrowserAction is the result of Decide.
type BrowserAction string

// Browser actions.
const (
	// BrowserActionOpen: open the canonical URL on the host.
	BrowserActionOpen BrowserAction = "open"
	// BrowserActionAsk: ask the user with a browser approval, and open the
	// URL after an allow.
	BrowserActionAsk BrowserAction = "ask"
	// BrowserActionDeny: do not open the URL.
	BrowserActionDeny BrowserAction = "deny"
)

// BrowserInput is the input of Decide.
type BrowserInput struct {
	// Request is the URL from the guest.
	Request BrowserRequest
	// Providers are the OAuth providers. Nil means the built-in
	// providers.
	Providers ProviderList
	// Policy is the network policy. With no policy, Decide denies each
	// URL.
	Policy PolicyDecider
	// Approvals tells if approvals are on.
	Approvals bool
	// Limiter limits the rate of URLs for each sandbox. Nil means no
	// limit. The daemon always gives one.
	Limiter *BrowserLimiter
	// Grants are the hosts that "sandbox" answers of browser approvals
	// allow. Nil means none.
	Grants *BrowserGrants
	// Keys has the settings credentials.only_injected and
	// credentials.own_key_hosts. When the guest cannot log in at the token
	// host of a provider (see ProxyOptions.Settings), Decide denies its
	// login URL.
	Keys config.Credentials
}

// BrowserDecision is the result of Decide. No field holds the state value
// or the code challenge of a login URL, except URL itself. Authorize has
// only the client ID, the redirect URI and the scopes.
type BrowserDecision struct {
	// Action tells what to do with the URL.
	Action BrowserAction
	// URL is the canonical URL, or nil when ParseBrowserURL refused the
	// URL. It holds the state value of a login: give it only to the
	// opener, to a browser approval, and to the event of a login URL that
	// did not open.
	URL *url.URL
	// Host and Path are the host and the escaped path of the URL, with no
	// query. For a URL that ParseBrowserURL refused, they are cleaned and
	// can be empty.
	Host string
	Path string
	// Login tells that the URL is a login URL of a provider of a service
	// that the sandbox binds.
	Login bool
	// Authorize describes the login URL when Login is true.
	Authorize AuthorizeRequest
	// Service is the service, of those that the sandbox binds, whose
	// provider has the host and the path of the URL as a login page. It is
	// also set when MatchAuthorize refuses the URL, so that the user can
	// get the command for a login on the host.
	Service string
	// Granted tells that an earlier "sandbox" answer allows the host.
	Granted bool
	// RuleID is the ID of the policy rule that decided, when the policy
	// decided.
	RuleID string
	// Reason tells the user why, in plain words. It never holds the query
	// of the URL, so the daemon can send it to the guest.
	Reason string
}

// LogValue makes log/slog write the action, the host, the path and the
// reason, but never the query of the URL.
func (d BrowserDecision) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("action", string(d.Action)),
		slog.String("host", d.Host),
		slog.String("path", d.Path),
		slog.Bool("login", d.Login),
		slog.Bool("granted", d.Granted),
		slog.String("rule", d.RuleID),
		slog.String("reason", d.Reason),
	)
}

// Event returns the data of the oauth.browser event for the outcome: one
// of events.OAuthBrowserOpened, OAuthBrowserNotOpened, OAuthBrowserDenied
// and OAuthBrowserAsked. The data has the full URL only when the outcome
// is OAuthBrowserNotOpened and the URL is a login URL, so that the desktop
// app can open it.
func (d BrowserDecision) Event(sandbox, outcome string) events.OAuthBrowser {
	ev := events.OAuthBrowser{
		Sandbox:  sandbox,
		Decision: outcome,
		Reason:   d.Reason,
		Host:     d.Host,
		Path:     d.Path,
		Login:    d.Login,
	}
	if d.Login && !d.Authorize.Manual {
		ev.RedirectPort = int(d.Authorize.RedirectPort)
	}
	if outcome == events.OAuthBrowserNotOpened && d.Login && d.URL != nil {
		ev.URL = d.URL.String()
	}
	return ev
}

// Reasons of Decide.
const (
	reasonRateLimit  = "The sandbox sent too many URLs. Sandpit opens at most 5 URLs in each minute for each sandbox."
	reasonNoPolicy   = "Sandpit cannot check the URL against the network policy."
	reasonInternal   = "The host name of the URL works only in the sandbox."
	reasonPolicyDeny = "The network policy of the sandbox does not allow the URL."
	reasonPolicyAsk  = "No network rule allows the host of the URL. The user must approve the URL."
	reasonLogin      = "The URL is a login URL of the provider "
	reasonGranted    = "An earlier answer allows URLs to this host from this sandbox."
	reasonAsk        = "The URL is not a login URL of a known provider. The user must approve the URL."
	reasonOff        = "The URL is not a login URL of a known provider, and approvals are off. Sandpit opens other URLs only after an approval."
	reasonOffPolicy  = "No network rule allows the host of the URL, and approvals are off."
	// The URL has the login page of a provider, but MatchAuthorize refuses
	// it, for example because a new version of the agent has a new
	// parameter.
	reasonLoginForm    = "The URL is the login page of the provider "
	reasonLoginFormAsk = ", but it has a part that Sandpit does not know. The user must approve the URL."
	reasonLoginFormOff = ", but it has a part that Sandpit does not know, and approvals are off."
)

// internalSuffix ends the names that work only in a sandbox, for example
// host.sandpit.internal.
const internalSuffix = ".sandpit.internal"

// Decide decides what to do with a URL from the BROWSER shim of a sandbox.
// It has no side effects other than the count of the rate limit: it opens
// nothing, asks nothing and publishes nothing. The steps are:
//
//  1. ParseBrowserURL. An error gives BrowserActionDeny.
//  2. The rate limit of in.Limiter. Over the limit gives BrowserActionDeny.
//  3. The network policy, with policy.Request{Sandbox, Host, Port: 443,
//     Method: "GET", Path, Phase: policy.PhaseHTTP}. A deny gives
//     BrowserActionDeny. A host name of the sandbox network
//     (*.sandpit.internal, or an alias of host.sandpit.internal) also gives BrowserActionDeny.
//  4. When the policy allows the URL and MatchAuthorize accepts it for
//     the provider of a service of in.Request.Services, the result is
//     BrowserActionOpen with Login set. When in.Keys does not let the
//     guest log in, it is BrowserActionDeny. After step 2, Service names
//     the service when only the host and the path are those of its provider.
//  5. When in.Grants has the host for the sandbox, the result is
//     BrowserActionOpen with Granted set.
//  6. Else, with approvals on, the result is BrowserActionAsk; with
//     approvals off, it is BrowserActionDeny.
//
// When the policy asks (no rule allows the host and approvals are on), a
// login URL also needs an approval.
func Decide(ctx context.Context, in BrowserInput) BrowserDecision {
	req := in.Request
	u, err := ParseBrowserURL(req.URL)
	if err != nil {
		d := BrowserDecision{Action: BrowserActionDeny, Reason: "Sandpit did not open the URL: " + browserErrorReason(err) + "."}
		d.Host, d.Path = looseHostPath(req.URL)
		return d
	}
	d := BrowserDecision{
		Action: BrowserActionDeny,
		URL:    u,
		Host:   u.Host,
		Path:   cleanText(u.EscapedPath(), maxBrowserText),
	}
	if in.Limiter != nil && !in.Limiter.Allow(req.Sandbox) {
		d.Reason = reasonRateLimit
		return d
	}
	providers := in.Providers
	if providers == nil {
		providers = ProviderList(builtinProviders)
	}
	var provider string
	var authorize AuthorizeRequest
	var login, loginAllowed bool
	for _, svc := range req.Services {
		p, ok := providers.ForService(svc)
		if !ok || !p.IsAuthorizeURL(u.Hostname(), u.EscapedPath()) {
			continue
		}
		// The URL of a denied host is not a login, so Login waits for the
		// policy.
		d.Service, provider = svc, p.Name
		if authorize, login = p.MatchAuthorize(u); login {
			loginAllowed = canLogIn(p, in.Keys)
			break
		}
	}
	host := strings.Trim(u.Host, "[]")
	if host == internalSuffix[1:] || strings.HasSuffix(host, internalSuffix) || netconf.IsHostAlias(host) {
		d.Reason = reasonInternal
		return d
	}
	if in.Policy == nil {
		d.Reason = reasonNoPolicy
		return d
	}
	pd := in.Policy.Decide(ctx, policy.Request{
		Sandbox: req.Sandbox,
		Host:    host,
		Port:    443,
		Method:  "GET",
		Path:    u.EscapedPath(),
		Phase:   policy.PhaseHTTP,
	})
	d.RuleID = pd.RuleID
	switch pd.Action {
	case policy.Allow, policy.Ask:
	default:
		d.Reason = reasonPolicyDeny
		if pd.Reason != "" {
			d.Reason += " " + cleanText(pd.Reason, maxBrowserText)
		}
		return d
	}
	d.Login, d.Authorize = login, authorize
	if login && !loginAllowed {
		d.Reason = noLoginText(d.Service)
		return d
	}
	switch {
	case pd.Action == policy.Allow && d.Login:
		d.Action = BrowserActionOpen
		d.Reason = reasonLogin + d.Authorize.Provider + "."
	case in.Grants != nil && in.Grants.Has(req.Sandbox, u.Host):
		d.Action, d.Granted = BrowserActionOpen, true
		d.Reason = reasonGranted
	case in.Approvals:
		d.Action = BrowserActionAsk
		d.Reason = reasonAsk
		if pd.Action == policy.Ask {
			d.Reason = reasonPolicyAsk
		} else if d.Service != "" {
			d.Reason = reasonLoginForm + provider + reasonLoginFormAsk
		}
	case pd.Action == policy.Ask:
		d.Reason = reasonOffPolicy
	case d.Service != "":
		d.Reason = reasonLoginForm + provider + reasonLoginFormOff
	default:
		d.Reason = reasonOff
	}
	return d
}

// canLogIn tells if the settings let a guest log in at the token endpoint
// of p.
func canLogIn(p Provider, keys config.Credentials) bool {
	for _, t := range p.TokenURLs {
		if u, err := url.Parse(t); err == nil && keys.OwnKeys(u.Hostname()) {
			return true
		}
	}
	return false
}

// browserErrorReason returns the fixed reason of an ErrBrowserURL.
func browserErrorReason(err error) string {
	var e *browserURLError
	if errors.As(err, &e) {
		return e.reason
	}
	return "the URL is not valid"
}

// looseHostPath returns the host and the escaped path of a URL that
// ParseBrowserURL refused, cleaned, for an event or a log record. They are
// empty when the URL does not parse.
func looseHostPath(raw string) (host, path string) {
	if len(raw) > MaxBrowserURL {
		raw = raw[:MaxBrowserURL]
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", ""
	}
	return cleanText(u.Host, maxBrowserText), cleanText(u.EscapedPath(), maxBrowserText)
}

// BrowserLimiter limits the rate of BROWSER URLs for each sandbox: at most
// BrowserRateLimit URLs in BrowserRateWindow. The zero value is not
// valid; use NewBrowserLimiter. It is safe for concurrent use.
type BrowserLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	now    func() time.Time
	hits   map[string][]time.Time
}

// maxLimiterSandboxes is the number of sandboxes in a BrowserLimiter after
// which Allow removes the sandboxes with no recent URL.
const maxLimiterSandboxes = 1024

// NewBrowserLimiter returns a limiter of BrowserRateLimit URLs in
// BrowserRateWindow for each sandbox.
func NewBrowserLimiter() *BrowserLimiter {
	return &BrowserLimiter{
		limit:  BrowserRateLimit,
		window: BrowserRateWindow,
		now:    time.Now,
		hits:   map[string][]time.Time{},
	}
}

// Allow counts one URL of the sandbox. It returns false, and does not
// count the URL, when the sandbox has sent the limit of URLs in the
// window.
func (l *BrowserLimiter) Allow(sandbox string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	cut := now.Add(-l.window)
	if len(l.hits) > maxLimiterSandboxes {
		for k, v := range l.hits {
			if len(v) == 0 || !v[len(v)-1].After(cut) {
				delete(l.hits, k)
			}
		}
	}
	h := l.hits[sandbox]
	i := 0
	for i < len(h) && !h[i].After(cut) {
		i++
	}
	h = h[i:]
	if len(h) >= l.limit {
		l.hits[sandbox] = h
		return false
	}
	l.hits[sandbox] = append(h, now)
	return true
}

// Forget removes the count of a sandbox, for example when it stops.
func (l *BrowserLimiter) Forget(sandbox string) {
	l.mu.Lock()
	delete(l.hits, sandbox)
	l.mu.Unlock()
}

// BrowserGrants holds the hosts that "sandbox" answers of browser
// approvals allow, for each sandbox. A grant lasts until the sandbox stops:
// the daemon calls Forget then. The zero value is an empty set. It is safe
// for concurrent use.
type BrowserGrants struct {
	mu sync.Mutex
	m  map[string]map[string]bool
}

// Grant allows the host for the sandbox. host is the host of a canonical
// URL (BrowserDecision.Host). It returns false when the sandbox already
// has MaxBrowserGrants hosts: the next URL to the host then asks again.
func (g *BrowserGrants) Grant(sandbox, host string) bool {
	host = grantHost(host)
	if sandbox == "" || host == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]map[string]bool{}
	}
	hosts := g.m[sandbox]
	if hosts[host] {
		return true
	}
	if len(hosts) >= MaxBrowserGrants {
		return false
	}
	if hosts == nil {
		hosts = map[string]bool{}
		g.m[sandbox] = hosts
	}
	hosts[host] = true
	return true
}

// Has tells if a "sandbox" answer allows the host for the sandbox.
func (g *BrowserGrants) Has(sandbox, host string) bool {
	host = grantHost(host)
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.m[sandbox][host]
}

// Forget removes the grants of a sandbox.
func (g *BrowserGrants) Forget(sandbox string) {
	g.mu.Lock()
	delete(g.m, sandbox)
	g.mu.Unlock()
}

// grantHost returns the form of a host in BrowserGrants: lower case, with
// no trailing dot.
func grantHost(h string) string { return strings.TrimSuffix(strings.ToLower(h), ".") }
