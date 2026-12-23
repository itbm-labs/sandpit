package oauth

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/approvals"
)

// Origins of a Token. They have the same values as the origins of the
// oauth.login event (events.OAuthOriginHost and events.OAuthOriginSandbox).
const (
	// OriginHost: the user logged in on the host, with "sandpit secret
	// login" or the desktop app.
	OriginHost = "host"
	// OriginSandbox: an agent in a sandbox logged in. The daemon keeps
	// such a record only in the secret scope of that sandbox.
	OriginSandbox = "sandbox"
)

// Account describes the account of a login. A provider gives it in the
// token response (anthropic) or in the claims of the ID token (openai).
// No field is a secret, but the values come from a provider or a guest, so
// show them only as text.
type Account struct {
	// Email is the email address of the account.
	Email string `json:"email,omitempty"`
	// ID is the account ID: the account UUID of anthropic, or the ChatGPT
	// account ID of openai (the ChatGPT-Account-Id header of Codex).
	ID string `json:"id,omitempty"`
	// OrgID and OrgName name the organisation of the account.
	OrgID   string `json:"org_id,omitempty"`
	OrgName string `json:"org_name,omitempty"`
	// Plan is the subscription plan, for example "pro".
	Plan string `json:"plan,omitempty"`
	// Tier is the rate limit tier of the plan, when the provider gives it.
	Tier string `json:"tier,omitempty"`
}

// maxAccountField is the largest length of an Account field.
const maxAccountField = 512

// clean returns a copy of a with each field passed through cleanField.
func (a Account) clean() Account {
	return Account{
		Email:   cleanField(a.Email),
		ID:      cleanField(a.ID),
		OrgID:   cleanField(a.OrgID),
		OrgName: cleanField(a.OrgName),
		Plan:    cleanField(a.Plan),
		Tier:    cleanField(a.Tier),
	}
}

// cleanField cleans an Account field with cleanText. The result has at most
// maxAccountField bytes, also with the "..." of a cut, so that ParseToken
// reads each field that Encode writes. A second call gives the same text.
func cleanField(s string) string {
	if len(s) <= maxAccountField {
		// cleanText never makes a text longer, so it does not cut here.
		return cleanText(s, maxAccountField)
	}
	return cleanText(s, maxAccountField-len("..."))
}

// TokenKind names the three tokens of an OAuth record.
type TokenKind string

// Token kinds.
const (
	// TokenAccess is the access token. The API host of the provider
	// takes it in the Authorization header.
	TokenAccess TokenKind = "access"
	// TokenRefresh is the refresh token. Only the host sends it to the
	// token endpoint.
	TokenRefresh TokenKind = "refresh"
	// TokenID is the OpenID Connect ID token (openai).
	TokenID TokenKind = "id"
)

// GuestTokens are the placeholder tokens that one sandbox has for one
// service. State.Mint makes them. A placeholder is a handle to the current
// real token of the record: the gateway puts the real token in its place.
// A placeholder works only through the gateway of its own sandbox.
//
// ExpiresAt, Scopes and Account are the values of the real record when the
// placeholders were made, so that the agent files show the same expiry
// time as the real token.
type GuestTokens struct {
	// Access is the placeholder of the access token. It is never empty.
	Access string `json:"access"`
	// Refresh is the placeholder of the refresh token, or empty when the
	// record has no refresh token.
	Refresh string `json:"refresh,omitempty"`
	// ID is the placeholder of the ID token, or empty when the record has
	// no ID token.
	ID string `json:"id,omitempty"`
	// ExpiresAt is the expiry time of the real access token, or zero when
	// it is not known.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// Scopes are the scopes of the record.
	Scopes []string `json:"scopes,omitempty"`
	// Account is the account of the record.
	Account Account `json:"account,omitzero"`
}

// LogValue makes log/slog write the expiry time and the account, but no
// placeholder.
func (g GuestTokens) LogValue() slog.Value {
	return slog.GroupValue(
		slog.Time("expires_at", g.ExpiresAt),
		slog.String("account", g.Account.Email),
	)
}

// Placeholders returns the placeholders that are not empty, in the order
// access, refresh, ID.
func (g GuestTokens) Placeholders() []string {
	out := make([]string, 0, 3)
	for _, s := range []string{g.Access, g.Refresh, g.ID} {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// BrowserRequest is a URL that a program in a sandbox opened with the
// BROWSER shim. The sandbox manager makes it from a guestproto.BrowserOpen
// frame. URL and Process come from the guest, so they are untrusted. The
// manager passes Process.Command and Process.User through its cleanText
// before it makes the request.
type BrowserRequest struct {
	// Sandbox is the name of the sandbox.
	Sandbox string
	// Services are the credential services that the sandbox binds. A URL
	// is a login URL only for a provider of one of these services.
	Services []string
	// URL is the URL as the guest sent it, at most
	// guestproto.MaxBrowserURL bytes.
	URL string
	// Process is the guest process that ran the shim.
	Process approvals.ProcessInfo
}

// LogValue makes log/slog write the sandbox and the host and path of the
// URL, cleaned. It never writes the query, which has the state value of a
// login.
func (r BrowserRequest) LogValue() slog.Value {
	var host, path string
	if u, err := url.Parse(r.URL); err == nil {
		host, path = u.Host, u.EscapedPath()
	}
	return slog.GroupValue(
		slog.String("sandbox", r.Sandbox),
		slog.String("host", cleanText(host, 256)),
		slog.String("path", cleanText(path, 256)),
	)
}

// BrowserResult is the answer to a BrowserRequest. The sandbox manager
// sends it back to the shim as a guestproto.BrowserResult.
type BrowserResult struct {
	// Opened is true when the host browser opened the URL.
	Opened bool
	// Message tells the user in the guest what happened, for example why
	// the daemon refused the URL. It never contains the query of the URL.
	Message string
}

// Redirector forwards a host loopback port to the same port in a sandbox,
// for the redirect of an OAuth login in the guest. The sandbox manager
// implements it with a transient port forward.
type Redirector interface {
	// OpenRedirect forwards the host port to the guest port of the
	// sandbox. It listens on 127.0.0.1, and also on [::1] when v6 is
	// true. It returns an error and opens nothing when the host port is
	// in use. The caller calls release when the login ends.
	OpenRedirect(ctx context.Context, sandbox string, port uint16, v6 bool) (release func(), err error)
}

// LoginMethod tells how a login on the host gets the answer of the
// provider. The values are those of the API enum SecretLoginMethod.
type LoginMethod string

// Login methods.
const (
	// LoginBrowser: the host browser goes back to a loopback address of
	// the daemon.
	LoginBrowser LoginMethod = "browser"
	// LoginManual: the user copies a code from the browser.
	LoginManual LoginMethod = "manual"
	// LoginDevice: the user types a code on a page of the provider.
	LoginDevice LoginMethod = "device"
)

// ErrLoginMethod is the error of ParseLoginMethod.
var ErrLoginMethod = errors.New("unknown login method: use browser, manual or device")

// ParseLoginMethod reads a login method. The text of an error never quotes
// the input.
func ParseLoginMethod(s string) (LoginMethod, error) {
	switch m := LoginMethod(s); m {
	case LoginBrowser, LoginManual, LoginDevice:
		return m, nil
	}
	return "", ErrLoginMethod
}

// HostLogin describes an OAuth login on the host while it runs. It has the
// fields of the API model SecretLogin. No field holds a token, a code, a
// PKCE verifier or a state value. AuthorizeURL holds the state value and
// the code challenge of the login, because the user must open it; show it
// only to the user who started the login.
type HostLogin struct {
	// ID is the ID of the operation of the login.
	ID string
	// Scope is the secret scope: "global" or the name of a sandbox.
	Scope string
	// Service is the credential service, for example "anthropic".
	Service string
	// Method is the login method.
	Method LoginMethod
	// AuthorizeURL is the URL to open in a browser (browser and manual).
	AuthorizeURL string
	// RedirectURI is the address that gets the answer of the provider.
	RedirectURI string
	// UserCode is the code to type on the verification page (device).
	UserCode string
	// VerificationURI is the page where the user types UserCode (device).
	VerificationURI string
	// ExpiresAt is the time when the login stops if it is not complete.
	ExpiresAt time.Time
	// AccountEmail is the email address of the account. It is set when
	// the login is complete.
	AccountEmail string
}

// LogValue makes log/slog write the ID, the scope, the service, the method
// and the expiry time. It never writes the authorize URL, which has the
// state value, or the user code.
func (l HostLogin) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("id", l.ID),
		slog.String("scope", l.Scope),
		slog.String("service", l.Service),
		slog.String("method", string(l.Method)),
		slog.Time("expires_at", l.ExpiresAt),
	)
}

// LoginResult is the end of a login on the host. Err is nil when the
// tokens are in the secret store. The text of Err never contains a token,
// a code or a state value.
type LoginResult struct {
	// Account is the account of the new record.
	Account Account
	// Err tells why the login failed or stopped.
	Err error
}

// cleanText makes text from a guest or a provider safe to show: it
// replaces control characters, bidi controls and bad UTF-8 with spaces. It
// cuts the text to at most max bytes and then adds "..." to show the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == ' ' || r == ' ' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// alphanumeric is the alphabet of the random part of a placeholder and of
// the placeholder signature of a JWT. It is a subset of the base64url
// alphabet, so a placeholder JWT is still a valid JWT form.
const alphanumeric = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// randomAlnum returns n random characters of alphanumeric.
func randomAlnum(n int) string {
	out := make([]byte, 0, n)
	var buf [64]byte
	for len(out) < n {
		_, _ = rand.Read(buf[:]) // crypto/rand.Read never fails.
		for _, b := range buf {
			// 248 is the largest multiple of 62 that fits in a byte, so
			// that each character has the same chance.
			if b >= 248 {
				continue
			}
			out = append(out, alphanumeric[b%62])
			if len(out) == n {
				break
			}
		}
	}
	return string(out)
}

// PlaceholderMark starts the random part of each placeholder that this
// package makes, and the signature of each placeholder JWT.
const PlaceholderMark = "sandpit"

// placeholderRandomLen is the number of random characters after
// PlaceholderMark: 43 characters of a 62-character alphabet give more than
// 256 bits.
const placeholderRandomLen = 43

// randomPart returns PlaceholderMark and placeholderRandomLen random
// characters.
func randomPart() string {
	return PlaceholderMark + randomAlnum(placeholderRandomLen)
}
