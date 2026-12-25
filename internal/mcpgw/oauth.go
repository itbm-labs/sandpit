package mcpgw

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// MCP OAuth logins.
//
// A remote server with auth.oauth gets its access token from an OAuth
// login on the host. OAuth runs these logins, keeps the tokens and
// refreshes them. It implements OAuthTokens, OAuthStates, OAuthLogins and
// OAuthStarter, so the daemon gives it to the Service as
// ServiceOptions.OAuth.
//
// A login has these steps:
//
//  1. Discovery. OAuth sends an MCP initialize request with no token to
//     the server URL. A 401 answer can name the protected resource
//     metadata (RFC 9728) and the scopes in its WWW-Authenticate header.
//     OAuth reads the metadata from that URL, else from the well-known
//     URLs of the server. The resource of the metadata must be the server
//     URL or a parent of it on the same origin. The metadata names the
//     authorisation server. A server with no metadata is its own
//     authorisation server (MCP 2025-03-26). Then OAuth reads the
//     metadata of the authorisation server (RFC 8414, or OpenID Connect
//     Discovery). Its issuer must be the URL of the authorisation server,
//     and it must support PKCE with S256. An authorisation server with no
//     metadata gets the endpoints /authorize, /token and /register.
//  2. Registration. An https URL in auth.client_id is a client ID
//     metadata document, when the authorisation server supports such
//     documents. Another auth.client_id is a pre-registered client. Else
//     OAuth registers a public client (RFC 7591), and keeps the
//     registration for the next login.
//  3. Authorisation. The login has a PKCE verifier, a state value and the
//     redirect URI http://127.0.0.1:<port>/callback. For the method
//     browser, a listener on that port gets the redirect while the login
//     runs. For the method manual, nothing listens: the user copies the
//     address that the browser shows after the login, and gives it to
//     SubmitCode. The authorize URL has the resource parameter (RFC 8707)
//     and the scopes: auth.scopes, else the scopes of the 401 answer, else
//     the scopes of the metadata. OAuth adds offline_access when the
//     authorisation server supports it, so that it gets a refresh token.
//  4. Exchange. The answer must have the state value of the login. When
//     the metadata says that the authorisation server sends the iss
//     parameter (RFC 9207), the answer must have it. An iss of another
//     issuer always stops the login. Then OAuth exchanges the code for the
//     tokens and saves them.
//
// The tokens are JSON in the secret store, in the scope
// secrets.ScopeSystem with the name mcp-oauth.<scope>.<server>. "sandpit
// secret ls" does not show them. A record is for the URL, the client ID
// and the scopes of the definition. After a change of these, the server
// needs a new login.
//
// Token gives the access token. When the token expires within a minute
// (within half of its life for a token that lives less than two
// minutes), or when the server refused it (Rejected), Token refreshes it
// on the host first. One refresh runs at a time for each server. When a
// refresh fails for another reason, for example no answer, Token gives
// the old token until it expires. When the authorisation server refuses
// a refresh (for example invalid_grant), the server needs a new login.
// When the server refuses two different tokens within five minutes, it
// also needs a new login.
//
// Each request uses the upstream proxy and the CA of the daemon, and only
// https. A request to a private address fails, also after the DNS lookup,
// unless the host of the server URL is a private address or a name that
// has one. Discovery follows at most three redirects to https URLs. The
// other requests follow no redirect. OAuth reads each answer up to a
// limit.
//
// No log line, error or event has a token, a code, a PKCE verifier, a
// state value, a client secret or the body of an answer. The authorize
// URL has the state value, because the user must open it: only the
// operation of the login shows it.

// Limits and times of the MCP OAuth logins.
const (
	// oauthSecretPrefix is the start of the name of the secret that holds
	// the OAuth record of a server, in the scope secrets.ScopeSystem.
	oauthSecretPrefix = "mcp-oauth."
	// oauthRecordVersion is the version of the format of a record.
	oauthRecordVersion = 1
	// oauthRequestTimeout limits each request.
	oauthRequestTimeout = 30 * time.Second
	// oauthPrepareTimeout limits the discovery and the registration of a
	// login.
	oauthPrepareTimeout = 2 * time.Minute
	// oauthDialTimeout limits a TCP connection.
	oauthDialTimeout = 10 * time.Second
	// oauthLookupTimeout limits the DNS lookup of the host of the server
	// URL.
	oauthLookupTimeout = 5 * time.Second
	// oauthRevokeTimeout limits the revocation of a token when a login
	// goes.
	oauthRevokeTimeout = 10 * time.Second
	// oauthRefreshEarly is how long before its expiry an access token gets
	// a refresh.
	oauthRefreshEarly = time.Minute
	// oauthRejectWindow is the time in which two refused tokens make the
	// server need a new login.
	oauthRejectWindow = 5 * time.Minute
	// oauthRetryWait is how long Token waits after a refresh that failed
	// before it tries again. In that time, Token fails at once.
	oauthRetryWait = 30 * time.Second
	// oauthCloseWait is the longest time that the end of a login waits for
	// the page of its listener.
	oauthCloseWait = 2 * time.Second
	// oauthReplaceWait is the longest time that a new login waits for the
	// end of the old login of the same server.
	oauthReplaceWait = 5 * time.Second
	// maxOAuthRedirects is the number of redirects that discovery follows.
	maxOAuthRedirects = 3
	// maxOAuthMetadata is the largest metadata document.
	maxOAuthMetadata = 256 << 10
	// maxOAuthRegistration is the largest answer of a client registration.
	maxOAuthRegistration = 64 << 10
	// maxOAuthErrorBody is the largest error answer that OAuth reads.
	maxOAuthErrorBody = 64 << 10
	// maxOAuthHeader is the largest header of an answer.
	maxOAuthHeader = 64 << 10
	// maxOAuthURL is the longest URL in metadata.
	maxOAuthURL = 2048
	// maxOAuthClientID is the longest client ID.
	maxOAuthClientID = 1024
	// maxOAuthClientSecret is the longest client secret.
	maxOAuthClientSecret = 4096
	// maxOAuthCode is the longest authorisation code.
	maxOAuthCode = 4096
	// maxOAuthState is the longest state value of an answer. The state
	// value of a login has 43 characters.
	maxOAuthState = 1024
	// maxOAuthErrorCode is the longest error code of an answer.
	maxOAuthErrorCode = 256
	// maxOAuthShownCode is the longest error code in an error text.
	maxOAuthShownCode = 64
	// maxOAuthParams is the largest number of parameters in the query of
	// an answer.
	maxOAuthParams = 64
	// maxOAuthAuthServers is the number of authorisation servers of the
	// metadata that OAuth looks at.
	maxOAuthAuthServers = 8
	// maxOAuthListItems is the number of items of a list in metadata that
	// OAuth keeps.
	maxOAuthListItems = 64
	// maxOAuthScope is the longest scope that OAuth asks for.
	maxOAuthScope = 256
	// maxOAuthLoggedMismatches is the number of state mismatches of a
	// login that get an info line. The others get a debug line.
	maxOAuthLoggedMismatches = 3
	// maxOAuthLoginID is the longest login ID.
	maxOAuthLoginID = 128
	// maxOAuthSecretExpiry is the latest expiry of a client secret, in
	// Unix seconds (the year 5138).
	maxOAuthSecretExpiry = 1e11
	// oauthCallbackPath is the path of the redirect URI.
	oauthCallbackPath = "/callback"
	// oauthLoopback is the address of the redirect URI.
	oauthLoopback = "127.0.0.1"
)

// The registration types of a record.
const (
	// oauthRegDocument is a client ID metadata document (auth.client_id
	// is an https URL).
	oauthRegDocument = "metadata_document"
	// oauthRegPreregistered is a client ID that the user gave.
	oauthRegPreregistered = "preregistered"
	// oauthRegDynamic is a client that OAuth registered (RFC 7591).
	oauthRegDynamic = "dynamic"
)

// The client authentication methods at the token endpoint.
const (
	oauthAuthNone  = "none"
	oauthAuthPost  = "client_secret_post"
	oauthAuthBasic = "client_secret_basic"
)

// oauthProbeBody is the body of the first request of a discovery: an MCP
// initialize request with no token. A server that needs a login answers it
// with HTTP 401.
const oauthProbeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18",` +
	`"capabilities":{},"clientInfo":{"name":"sandpit","version":"1"}}}`

// The pages of the loopback listener of a browser login. They have no text
// of the server and no link.
const (
	oauthPageDone   = "The login is complete|Sandpit saved the login of the MCP server. You can close this page."
	oauthPageFailed = "The login did not complete|Go back to Sandpit to see the error. You can close this page."
	oauthPageBad    = "This request is not valid|Sandpit did not use this request for the login."
	oauthPageUsed   = "This login has an answer|Sandpit already has an answer for this login. You can close this page."
)

// Errors of the MCP OAuth logins. No error text has a token, a code, a
// state value, a client secret or a body.
var (
	// ErrOAuthUnavailable tells that the MCP gateway has no OAuth login
	// (ServiceOptions.OAuth does not implement OAuthStarter).
	ErrOAuthUnavailable = errors.New("MCP OAuth logins are not available: the MCP gateway of the daemon has no OAuth login")
	// ErrNotApproved tells that the definition of the server waits for an
	// approval. A login needs an approved definition, because the login
	// connects the host to the server.
	ErrNotApproved = errors.New("the MCP server definition waits for approval")

	errOAuthScheme       = errors.New("an OAuth request must use https")
	errOAuthPrivate      = errors.New("the address is private; an OAuth login uses a private address only when the server URL has one")
	errOAuthProxy        = errors.New("the upstream proxy setting is not valid")
	errOAuthProxyChanged = errors.New("the upstream proxy setting changed during the request")
	errOAuthStore        = errors.New("the secret store of the host does not answer")
	errOAuthNoStore      = errors.New("the MCP gateway has no secret store, so it cannot keep OAuth tokens")
	errOAuthName         = errors.New("the scope and the name of the MCP server do not make a valid secret name")
	errOAuthLoginID      = errors.New("the login ID must be 1 to 128 letters, digits, '.', '_' or '-', and must not be the ID of a running login")
	errOAuthNoCode       = errors.New("the answer of the authorisation server has no code")
	errOAuthIssMissing   = errors.New("the answer of the authorisation server has no iss value, but its metadata says that it sends one (RFC 9207)")
	errOAuthIssMismatch  = errors.New("the answer of the authorisation server has the iss value of another issuer (RFC 9207)")
	errOAuthTokenAnswer  = errors.New("the token response of the authorisation server is not valid")
	errOAuthTokenType    = errors.New("the token response has a token type other than Bearer")
	errOAuthShortToken   = fmt.Errorf("the access token is shorter than %d bytes, so the MCP gateway cannot remove it from answers", credentials.MinScrubLen)
	errOAuthSave         = errors.New("cannot save the OAuth tokens in the secret store of the host")
	errOAuthLoginEnded   = errors.New("the login ended")
	errOAuthLoginRemoved = fmt.Errorf("%w: the OAuth login of the MCP server was removed", oauth.ErrLoginCancelled)
	errOAuthQuery        = errors.New("the query of the login redirect is not valid")
	errOAuthRecord       = errors.New("the OAuth record of the MCP server is not valid")
	errOAuthPKCE         = errors.New("the authorisation server does not support PKCE with S256, so the login cannot be safe")
	errOAuthCodeFlow     = errors.New("the authorisation server does not support the authorisation code flow")
	errOAuthIssuer       = errors.New("the issuer of the authorisation server metadata is not the URL of the authorisation server")
	errOAuthResource     = errors.New("the resource of the protected resource metadata is not the URL of the MCP server")
	errOAuthNoAuthServer = errors.New("the protected resource metadata names no authorisation server with a valid https URL")
	errOAuthAuthorizeURL = fmt.Errorf("the authorize URL is longer than %d bytes", oauth.MaxBrowserURL)
)

// errOAuthManual is the error of a manual answer that SubmitCode cannot
// read. It is oauth.ErrManualCode (errors.Is), with a text for an MCP
// login.
var errOAuthManual error = manualAnswerError{}

// manualAnswerError is the type of errOAuthManual.
type manualAnswerError struct{}

func (manualAnswerError) Error() string {
	return "the answer is not valid: give the full address that the browser shows after the login " +
		"(http://127.0.0.1:PORT/callback?code=...&state=...), or its query"
}

// Is makes errors.Is(errOAuthManual, oauth.ErrManualCode) true.
func (manualAnswerError) Is(target error) bool { return target == oauth.ErrManualCode }

// loginError is an error of a login request with a fixed text. errors.Is
// finds its kind, for example mcpdef.ErrInvalid or ErrNotApproved.
type loginError struct {
	kind error
	msg  string
}

func (e *loginError) Error() string { return e.msg }

// Is makes errors.Is find the kind of the error.
func (e *loginError) Is(target error) bool { return target == e.kind }

// oauthRefusedError is an error answer of the authorisation server. It is
// oauth.ErrProviderRefused (errors.Is). The code is cleaned.
type oauthRefusedError struct {
	code string
}

func (e *oauthRefusedError) Error() string {
	return "the authorisation server refused the request: " + e.code
}

// Is makes errors.Is(e, oauth.ErrProviderRefused) true.
func (e *oauthRefusedError) Is(target error) bool { return target == oauth.ErrProviderRefused }

// refused returns the error of an error code of the authorisation server.
func refused(code string) error { return &oauthRefusedError{code: shownErrorCode(code)} }

// oauthHTTPError is the error of a request that did not get a usable
// answer. It names the host and a reason, never the path or the query.
type oauthHTTPError struct {
	host   string
	reason string
	err    error
}

func (e *oauthHTTPError) Error() string {
	return "the OAuth request to " + e.host + " failed: " + e.reason
}

func (e *oauthHTTPError) Unwrap() error { return e.err }

// OAuthOptions configure NewOAuth.
type OAuthOptions struct {
	// Secrets keeps the OAuth records. With nil, each server needs a
	// login, and a login fails.
	Secrets secrets.Store
	// Proxy returns the upstream proxy for a URL, or nil for a direct
	// connection. Nil means no proxy.
	Proxy func(*url.URL) (*url.URL, error)
	// RootCAs are the roots of TLS. Nil means the roots of the system.
	RootCAs *x509.CertPool
	// Logger gets a line for each login, refresh and remove. Nil means no
	// log.
	Logger *slog.Logger
	// LoginTimeout changes the time limit of a login, for tests. Zero
	// means oauth.HostLoginTimeout.
	LoginTimeout time.Duration
}

// OAuthStarter starts the OAuth logins of servers on the host. OAuth
// implements it. The Service uses it for StartLogin and SubmitLoginCode
// when ServiceOptions.OAuth implements it.
type OAuthStarter interface {
	// StartLogin starts the login of srv with the method browser or
	// manual. id is the ID of the login: the ID of its operation. The
	// login runs until ctx ends, it completes, it fails or its time ends.
	// StartLogin returns when the user can open the authorize URL. The
	// channel gets one result. The text of an error holds no token, code
	// or state value.
	StartLogin(ctx context.Context, srv mcpdef.Server, method oauth.LoginMethod, id string) (*oauth.HostLogin, <-chan oauth.LoginResult, error)
	// SubmitCode gives the answer of the manual login id: the address
	// that the browser shows after the login, its query, or CODE#STATE.
	// An answer with the state value of another login gives
	// oauth.ErrStateMismatch, and the login still waits.
	SubmitCode(id, code string) error
}

// OAuth runs the OAuth logins of the remote MCP servers on the host and
// keeps their tokens (see the comment at the top of this file). It is
// safe for concurrent use.
type OAuth struct {
	store   secrets.Store
	log     *slog.Logger
	timeout time.Duration
	// now gives the time for the expiry of the tokens. Tests replace it.
	now func() time.Time
	// lookup finds the addresses of the host of a server URL. Tests
	// replace it.
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// public refuses private addresses. private allows them.
	public, private *http.Client

	// locks serialise the refreshes and the record changes of a server.
	// The key of a server picks the lock.
	locks [32]sync.Mutex

	mu sync.Mutex
	// logins are the running logins, by ID.
	logins map[string]*oauthLogin
	// servers are the running logins, by the key of the server.
	servers map[string]*oauthLogin
	// rejects are the tokens that the servers refused, by the key of the
	// server.
	rejects map[string]*oauthReject
	// failed is the time of the last refresh that failed, by the key of
	// the server.
	failed map[string]time.Time
}

var (
	_ OAuthTokens  = (*OAuth)(nil)
	_ OAuthStates  = (*OAuth)(nil)
	_ OAuthLogins  = (*OAuth)(nil)
	_ OAuthStarter = (*OAuth)(nil)
)

// oauthReject is the state of the refused tokens of a server.
type oauthReject struct {
	// hash is the SHA-256 hash of the last refused token.
	hash [32]byte
	// count is the number of different refused tokens in the window.
	count int
	// last is the time of the last refusal.
	last time.Time
}

// NewOAuth returns the OAuth logins of the gateway.
func NewOAuth(o OAuthOptions) *OAuth {
	lg := o.Logger
	if lg == nil {
		lg = slog.New(slog.DiscardHandler)
	}
	timeout := o.LoginTimeout
	if timeout <= 0 {
		timeout = oauth.HostLoginTimeout
	}
	return &OAuth{
		store:   o.Secrets,
		log:     lg,
		timeout: timeout,
		now:     time.Now,
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		public:  newOAuthClient(o.Proxy, o.RootCAs, false),
		private: newOAuthClient(o.Proxy, o.RootCAs, true),
		logins:  map[string]*oauthLogin{},
		servers: map[string]*oauthLogin{},
		rejects: map[string]*oauthReject{},
		failed:  map[string]time.Time{},
	}
}

// ---- Records ----

// oauthRecord is the OAuth login of one server in the secret store. It
// holds tokens: fmt and log/slog write only a summary.
type oauthRecord struct {
	Version int `json:"version"`
	// ServerURL, ConfigClientID and ConfigScopes are the URL,
	// auth.client_id and auth.scopes of the definition at the login.
	ServerURL      string   `json:"server_url"`
	ConfigClientID string   `json:"config_client_id,omitempty"`
	ConfigScopes   []string `json:"config_scopes,omitempty"`
	// Resource is the resource parameter (RFC 8707).
	Resource string `json:"resource,omitempty"`
	// Issuer and the endpoints come from the discovery.
	Issuer             string `json:"issuer"`
	TokenEndpoint      string `json:"token_endpoint"`
	RevocationEndpoint string `json:"revocation_endpoint,omitempty"`
	// Registration is oauthRegDocument, oauthRegPreregistered or
	// oauthRegDynamic.
	Registration string `json:"registration"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret,omitempty"`
	// ClientSecretExpiresAt is the expiry of the client secret in Unix
	// seconds, or zero for none.
	ClientSecretExpiresAt int64 `json:"client_secret_expires_at,omitempty"`
	// TokenAuth is the client authentication at the token endpoint.
	TokenAuth string `json:"token_auth"`
	// RedirectURI is the redirect URI of the login.
	RedirectURI  string    `json:"redirect_uri"`
	AccessToken  string    `json:"access_token"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	ExpiresAt    time.Time `json:"expires_at,omitzero"`
	// NeedsLogin tells that the tokens do not work any more.
	NeedsLogin bool      `json:"needs_login,omitempty"`
	UpdatedAt  time.Time `json:"updated_at,omitzero"`
}

// String returns a summary with no token and no client secret.
func (r oauthRecord) String() string {
	return fmt.Sprintf("mcpgw.oauthRecord{registration=%s refresh_token=%t expires_at=%s needs_login=%t}",
		r.Registration, r.RefreshToken != "", r.ExpiresAt.Format(time.RFC3339), r.NeedsLogin)
}

// GoString returns the same text as String.
func (r oauthRecord) GoString() string { return r.String() }

// Format writes the summary of String for each verb.
func (r oauthRecord) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, r.String()) }

// LogValue makes log/slog write the summary with no token.
func (r oauthRecord) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("registration", r.Registration),
		slog.Bool("refresh_token", r.RefreshToken != ""),
		slog.Time("expires_at", r.ExpiresAt),
		slog.Bool("needs_login", r.NeedsLogin),
	)
}

// forDefinition tells if the record is for the URL, the client ID and the
// scopes of the definition.
func (r *oauthRecord) forDefinition(srv mcpdef.Server) bool {
	return r.ServerURL == srv.URL && r.ConfigClientID == srv.Auth.ClientID && slices.Equal(r.ConfigScopes, srv.Auth.Scopes)
}

// expired tells if the access token expires before t.
func (r *oauthRecord) expired(t time.Time) bool {
	return !r.ExpiresAt.IsZero() && !t.Before(r.ExpiresAt)
}

// refreshDue tells if the access token needs a refresh at t: it expires
// within oauthRefreshEarly. A token that lives less than two times
// oauthRefreshEarly gets its refresh after half of its life, so that it
// does not get a refresh at each request.
func (r *oauthRecord) refreshDue(t time.Time) bool {
	if r.ExpiresAt.IsZero() {
		return false
	}
	early := oauthRefreshEarly
	if life := r.ExpiresAt.Sub(r.UpdatedAt); !r.UpdatedAt.IsZero() && life > 0 && life/2 < early {
		early = life / 2
	}
	return !t.Add(early).Before(r.ExpiresAt)
}

// parseOAuthRecord reads a record from the secret store: a JSON object of
// at most secrets.MaxValueSize bytes. Each field must be within its limit.
// The text of an error never quotes the record.
func parseOAuthRecord(b []byte) (*oauthRecord, error) {
	if len(b) > secrets.MaxValueSize {
		return nil, errOAuthRecord
	}
	var r oauthRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, errOAuthRecord
	}
	bad := func(field string) error { return fmt.Errorf("%w: %s", errOAuthRecord, field) }
	switch {
	case r.Version != oauthRecordVersion:
		return nil, bad("version")
	case r.ServerURL == "" || len(r.ServerURL) > mcpdef.MaxURL || !oauthVisible(r.ServerURL):
		return nil, bad("server_url")
	case len(r.ConfigClientID) > mcpdef.MaxClientID || !oauthVisible(r.ConfigClientID):
		return nil, bad("config_client_id")
	case len(r.ConfigScopes) > mcpdef.MaxOAuthScopes:
		return nil, bad("config_scopes")
	case len(r.Resource) > maxOAuthURL || !oauthVisible(r.Resource):
		return nil, bad("resource")
	case len(r.Issuer) > maxOAuthURL || !oauthVisible(r.Issuer):
		return nil, bad("issuer")
	case !validOAuthURL(r.TokenEndpoint):
		return nil, bad("token_endpoint")
	case r.RevocationEndpoint != "" && !validOAuthURL(r.RevocationEndpoint):
		return nil, bad("revocation_endpoint")
	case r.Registration != oauthRegDocument && r.Registration != oauthRegPreregistered && r.Registration != oauthRegDynamic:
		return nil, bad("registration")
	case r.ClientID == "" || len(r.ClientID) > max(maxOAuthClientID, mcpdef.MaxClientID) || !oauthVisible(r.ClientID):
		// The client ID of a client ID metadata document is the URL in
		// auth.client_id, which can be longer than a registered ID.
		return nil, bad("client_id")
	case len(r.ClientSecret) > maxOAuthClientSecret || !oauthVisible(r.ClientSecret):
		return nil, bad("client_secret")
	case r.ClientSecretExpiresAt < 0 || r.ClientSecretExpiresAt > maxOAuthSecretExpiry:
		return nil, bad("client_secret_expires_at")
	case r.TokenAuth != oauthAuthNone && r.TokenAuth != oauthAuthPost && r.TokenAuth != oauthAuthBasic:
		return nil, bad("token_auth")
	case r.TokenAuth != oauthAuthNone && r.ClientSecret == "":
		return nil, bad("client_secret")
	case len(r.RedirectURI) > maxOAuthURL || !oauthVisible(r.RedirectURI):
		return nil, bad("redirect_uri")
	case r.AccessToken == "" || len(r.AccessToken) > oauth.MaxAccessToken || !oauthVisible(r.AccessToken):
		return nil, bad("access_token")
	case len(r.RefreshToken) > oauth.MaxRefreshToken || !oauthVisible(r.RefreshToken):
		return nil, bad("refresh_token")
	}
	for _, sc := range r.ConfigScopes {
		if !validScope(sc) {
			return nil, bad("config_scopes")
		}
	}
	return &r, nil
}

// oauthSecretName returns the name of the secret of the OAuth record of
// srv, in the scope secrets.ScopeSystem.
func oauthSecretName(srv mcpdef.Server) (string, error) {
	name := oauthSecretPrefix + srv.Scope + "." + srv.Name
	if srv.Scope == "" || srv.Name == "" || !secrets.ValidName(name) {
		return "", errOAuthName
	}
	return name, nil
}

// readRecord reads the record with the name. It returns nil and no error
// when there is none. A record that is not valid gives errOAuthRecord.
func (o *OAuth) readRecord(name string) (*oauthRecord, error) {
	if o.store == nil {
		return nil, nil
	}
	b, err := o.store.Get(secrets.ScopeSystem, name)
	if errors.Is(err, secrets.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, errOAuthStore
	}
	return parseOAuthRecord(b)
}

// writeRecord saves the record with the name. The caller holds the lock of
// the server.
func (o *OAuth) writeRecord(name string, r *oauthRecord) error {
	if o.store == nil {
		return errOAuthNoStore
	}
	r.Version = oauthRecordVersion
	r.UpdatedAt = o.now().UTC().Truncate(time.Second)
	b, err := json.Marshal(r)
	if err != nil || len(b) > secrets.MaxValueSize {
		return errOAuthSave
	}
	if err := o.store.Set(secrets.ScopeSystem, name, b); err != nil {
		return errOAuthSave
	}
	return nil
}

// lock returns the lock of the server with the key.
func (o *OAuth) lock(key string) *sync.Mutex {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return &o.locks[h.Sum32()%uint32(len(o.locks))]
}

// ---- Tokens ----

// needsLogin returns the error of a server that needs a login.
func needsLogin(srv mcpdef.Server) error {
	return &gatewayError{state: StateNeedsLogin,
		msg: fmt.Sprintf("The MCP server %s needs an OAuth login. Log in on the host with sandpit mcp login.", srv.Key())}
}

// tokenFailed returns the error of a token that Token cannot give now.
func tokenFailed(srv mcpdef.Server, reason string) error {
	return &gatewayError{state: StateFailed,
		msg: fmt.Sprintf("The MCP gateway cannot refresh the OAuth token of the MCP server %s: %s", srv.Key(), reason)}
}

// Token implements OAuthTokens. It returns the access token of srv, and
// refreshes it first when it expires soon (refreshDue) or when the server
// refused it. When the refresh fails but does not end the login, it
// returns the old token until that token expires.
func (o *OAuth) Token(ctx context.Context, srv mcpdef.Server) (string, error) {
	if !srv.Auth.OAuth || o.store == nil {
		return "", needsLogin(srv)
	}
	name, err := oauthSecretName(srv)
	if err != nil {
		return "", needsLogin(srv)
	}
	key := srv.Key()
	rec, err := o.readRecord(name)
	switch {
	case errors.Is(err, errOAuthStore):
		return "", tokenFailed(srv, err.Error())
	case err != nil || rec == nil || !rec.forDefinition(srv) || rec.NeedsLogin:
		return "", needsLogin(srv)
	}
	if o.usable(key, rec) {
		return rec.AccessToken, nil
	}

	mu := o.lock(key)
	mu.Lock()
	defer mu.Unlock()
	// Another call can have refreshed the token while this one waited.
	rec, err = o.readRecord(name)
	switch {
	case errors.Is(err, errOAuthStore):
		return "", tokenFailed(srv, err.Error())
	case err != nil || rec == nil || !rec.forDefinition(srv) || rec.NeedsLogin:
		return "", needsLogin(srv)
	}
	if o.usable(key, rec) {
		return rec.AccessToken, nil
	}
	if o.dead(key, rec.AccessToken) {
		o.markNeedsLogin(name, rec, srv, "the MCP server refused two OAuth tokens in a row")
		return "", needsLogin(srv)
	}
	// The access token works until it expires, unless the server refused
	// it. A refresh that cannot run now does not stop such a token.
	valid := !rec.expired(o.now()) && !o.rejected(key, rec.AccessToken)
	if rec.RefreshToken == "" {
		if valid {
			return rec.AccessToken, nil
		}
		return "", needsLogin(srv)
	}
	o.mu.Lock()
	failedAt, failed := o.failed[key]
	o.mu.Unlock()
	if failed && time.Since(failedAt) < oauthRetryWait {
		if valid {
			return rec.AccessToken, nil
		}
		return "", tokenFailed(srv, "the last refresh failed a short time ago; try again later")
	}
	tok, err := o.refresh(ctx, name, rec, srv)
	var gerr *gatewayError
	if err != nil && valid && errors.As(err, &gerr) && gerr.state == StateFailed {
		// The authorisation server did not answer, but did not end the
		// login: the old token still works.
		return rec.AccessToken, nil
	}
	return tok, err
}

// usable tells if the access token of the record works now and needs no
// refresh (refreshDue), and the server did not refuse it.
func (o *OAuth) usable(key string, rec *oauthRecord) bool {
	return !rec.refreshDue(o.now()) && !o.rejected(key, rec.AccessToken)
}

// rejected tells if the server refused the token.
func (o *OAuth) rejected(key, token string) bool {
	h := sha256.Sum256([]byte(token))
	o.mu.Lock()
	defer o.mu.Unlock()
	r := o.rejects[key]
	return r != nil && r.hash == h
}

// dead tells if the server refused the token, and another token before
// it, within oauthRejectWindow.
func (o *OAuth) dead(key, token string) bool {
	h := sha256.Sum256([]byte(token))
	o.mu.Lock()
	defer o.mu.Unlock()
	r := o.rejects[key]
	return r != nil && r.hash == h && r.count >= 2
}

// markNeedsLogin saves the record with NeedsLogin. The caller holds the
// lock of the server.
func (o *OAuth) markNeedsLogin(name string, rec *oauthRecord, srv mcpdef.Server, reason string) {
	rec.NeedsLogin = true
	if err := o.writeRecord(name, rec); err != nil {
		o.log.Warn("cannot mark the OAuth login of an MCP server as expired", "server", srv.Key(), "error", err.Error())
	}
	o.log.Info("the OAuth login of an MCP server expired; it needs a new login", "server", srv.Key(), "reason", reason)
}

// refresh refreshes the access token of the record. The caller holds the
// lock of the server. The refresh does not stop when ctx ends, so that a
// new refresh token is never lost.
func (o *OAuth) refresh(ctx context.Context, name string, rec *oauthRecord, srv mcpdef.Server) (string, error) {
	key := srv.Key()
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthRequestTimeout)
	defer cancel()
	server, err := url.Parse(srv.URL)
	if err != nil {
		return "", needsLogin(srv)
	}
	c := o.clientFor(rctx, server)
	tok, err := o.tokenRequest(rctx, c, rec.client(), oauth.TokenRequest{
		Encoding:     oauth.EncodingForm,
		GrantType:    oauth.GrantRefreshToken,
		RefreshToken: rec.RefreshToken,
		Resource:     rec.Resource,
	})
	var rerr *oauthRefusedError
	switch {
	case errors.As(err, &rerr) && endsLogin(rerr.code):
		o.markNeedsLogin(name, rec, srv, "the authorisation server refused the refresh: "+rerr.code)
		return "", needsLogin(srv)
	case err != nil:
		o.mu.Lock()
		o.failed[key] = time.Now()
		o.mu.Unlock()
		o.log.Warn("the refresh of the OAuth token of an MCP server failed", "server", key, "error", err.Error())
		return "", tokenFailed(srv, err.Error())
	}
	rec.AccessToken = tok.AccessToken
	if tok.RefreshToken != "" {
		rec.RefreshToken = tok.RefreshToken
	}
	rec.ExpiresAt = time.Time{}
	if tok.ExpiresIn > 0 {
		rec.ExpiresAt = o.now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second).Truncate(time.Second)
	}
	if err := o.writeRecord(name, rec); err != nil {
		o.log.Warn("cannot save the refreshed OAuth token of an MCP server", "server", key, "error", err.Error())
		return "", tokenFailed(srv, err.Error())
	}
	o.mu.Lock()
	delete(o.failed, key)
	o.mu.Unlock()
	o.log.Info("refreshed the OAuth token of an MCP server", "server", key, "expires_at", rec.ExpiresAt)
	return rec.AccessToken, nil
}

// endsLogin tells if an error code of a refresh means that the refresh
// token does not work any more.
func endsLogin(code string) bool {
	switch code {
	case "invalid_grant", "invalid_client", "unauthorized_client", "invalid_scope", "invalid_target":
		return true
	}
	return false
}

// Rejected implements OAuthTokens. The next Token call refreshes the token.
// When the server refuses two different tokens within oauthRejectWindow,
// the server needs a new login.
func (o *OAuth) Rejected(srv mcpdef.Server, token string) {
	key := srv.Key()
	h := sha256.Sum256([]byte(token))
	now := time.Now()
	o.mu.Lock()
	r := o.rejects[key]
	if r == nil || now.Sub(r.last) > oauthRejectWindow {
		r = &oauthReject{}
		o.rejects[key] = r
	}
	if r.count == 0 || r.hash != h {
		r.count++
		r.hash = h
	}
	r.last = now
	count := r.count
	o.mu.Unlock()
	o.log.Debug("the MCP server refused its OAuth token", "server", key, "count", count)
}

// LoginState implements OAuthStates.
func (o *OAuth) LoginState(srv mcpdef.Server) string {
	name, err := oauthSecretName(srv)
	if err != nil || o.store == nil {
		return AuthLoginNeeded
	}
	rec, err := o.readRecord(name)
	switch {
	case errors.Is(err, errOAuthStore):
		return ""
	case err != nil || rec == nil || !rec.forDefinition(srv):
		return AuthLoginNeeded
	case rec.NeedsLogin, o.dead(srv.Key(), rec.AccessToken):
		return AuthLoginExpired
	case rec.RefreshToken == "" && (rec.expired(o.now()) || o.rejected(srv.Key(), rec.AccessToken)):
		return AuthLoginExpired
	}
	return AuthOAuth
}

// RemoveLogin implements OAuthLogins. It stops a login of the server that
// runs, revokes the refresh token when the authorisation server has a
// revocation endpoint (best effort), and removes the record.
func (o *OAuth) RemoveLogin(ctx context.Context, srv mcpdef.Server) error {
	name, err := oauthSecretName(srv)
	if err != nil {
		return err
	}
	key := srv.Key()
	o.mu.Lock()
	l := o.servers[key]
	o.mu.Unlock()
	if l != nil {
		l.cancel(errOAuthLoginRemoved)
		select {
		case <-l.done:
		case <-time.After(oauthReplaceWait):
		}
	}
	if o.store == nil {
		return nil
	}
	mu := o.lock(key)
	mu.Lock()
	defer mu.Unlock()
	rec, err := o.readRecord(name)
	if errors.Is(err, errOAuthStore) {
		return err
	}
	if rec != nil {
		o.revoke(ctx, srv, rec)
	}
	if err := o.store.Delete(secrets.ScopeSystem, name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return errOAuthStore
	}
	o.mu.Lock()
	delete(o.rejects, key)
	delete(o.failed, key)
	o.mu.Unlock()
	if rec != nil || errors.Is(err, errOAuthRecord) {
		o.log.Info("removed the OAuth login of an MCP server", "server", key)
	}
	return nil
}

// revoke revokes the refresh token of the record, else its access token
// (RFC 7009). It is best effort: an error goes to the debug log only.
func (o *OAuth) revoke(ctx context.Context, srv mcpdef.Server, rec *oauthRecord) {
	if rec.RevocationEndpoint == "" {
		return
	}
	token, hint := rec.RefreshToken, "refresh_token"
	if token == "" {
		token, hint = rec.AccessToken, "access_token"
	}
	server, err := url.Parse(srv.URL)
	if err != nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthRevokeTimeout)
	defer cancel()
	c := o.clientFor(rctx, server)
	cl := rec.client()
	form := url.Values{"token": {token}, "token_type_hint": {hint}}
	h := http.Header{}
	cl.authenticate(form, h)
	status, _, _, err := o.do(rctx, c, http.MethodPost, rec.RevocationEndpoint, []byte(form.Encode()), oauth.ContentTypeForm, h, 0)
	switch {
	case err != nil:
		o.log.Debug("cannot revoke the OAuth token of a removed MCP login", "server", srv.Key(), "error", err.Error())
	case status != http.StatusOK:
		o.log.Debug("the authorisation server did not revoke the OAuth token of a removed MCP login", "server", srv.Key(), "status", status)
	}
}

// ---- HTTP ----

// newOAuthClient returns the HTTP client of the requests of the logins and
// the refreshes. With private false, it refuses private addresses.
func newOAuthClient(proxy func(*url.URL) (*url.URL, error), roots *x509.CertPool, private bool) *http.Client {
	base := &http.Transport{
		TLSClientConfig:        &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    oauthDialTimeout,
		ResponseHeaderTimeout:  oauthRequestTimeout,
		MaxResponseHeaderBytes: maxOAuthHeader,
		IdleConnTimeout:        30 * time.Second,
		MaxIdleConns:           4,
		ForceAttemptHTTP2:      true,
	}
	t := &oauthTransport{proxy: proxy, private: private}
	t.direct = base.Clone()
	d := &net.Dialer{Timeout: oauthDialTimeout, KeepAlive: 30 * time.Second}
	if !private {
		d.ControlContext = func(_ context.Context, _, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || policy.IsPrivate(ap.Addr().Unmap()) {
				return errOAuthPrivate
			}
			return nil
		}
	}
	t.direct.DialContext = d.DialContext
	if proxy != nil {
		t.viaProxy = base.Clone()
		t.viaProxy.DialContext = (&net.Dialer{Timeout: oauthDialTimeout, KeepAlive: 30 * time.Second}).DialContext
		t.viaProxy.Proxy = func(r *http.Request) (*url.URL, error) {
			p, err := proxy(r.URL)
			switch {
			case err != nil:
				return nil, errOAuthProxy
			case p == nil:
				return nil, errOAuthProxyChanged
			}
			return p, nil
		}
	}
	return &http.Client{Transport: t, CheckRedirect: oauthCheckRedirect}
}

// oauthTransport sends a request through the upstream proxy when the proxy
// setting gives one, else directly. A direct connection checks the
// address after the DNS lookup. Through a proxy, the proxy does the
// lookup, so only an address in the URL is checked.
type oauthTransport struct {
	proxy    func(*url.URL) (*url.URL, error)
	private  bool
	direct   *http.Transport
	viaProxy *http.Transport
}

// RoundTrip implements http.RoundTripper.
func (t *oauthTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	fail := func(err error) (*http.Response, error) {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, err
	}
	if r.URL.Scheme != "https" || r.URL.Host == "" {
		return fail(errOAuthScheme)
	}
	if !t.private && privateHost(r.URL.Hostname()) {
		return fail(errOAuthPrivate)
	}
	if t.viaProxy != nil {
		p, err := t.proxy(r.URL)
		if err != nil {
			return fail(errOAuthProxy)
		}
		if p != nil {
			return t.viaProxy.RoundTrip(r)
		}
	}
	return t.direct.RoundTrip(r)
}

// privateHost tells if a host name is a private address or a name for the
// loopback address.
func privateHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return policy.IsPrivate(ip.Unmap())
	}
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

// oauthCheckRedirect lets a GET request follow at most maxOAuthRedirects
// redirects to https URLs. Another request follows no redirect.
func oauthCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) == 0 || via[0].Method != http.MethodGet || len(via) > maxOAuthRedirects || req.URL.Scheme != "https" {
		return http.ErrUseLastResponse
	}
	return nil
}

// clientFor returns the HTTP client for the server URL: the client that
// allows private addresses when the host of the URL is a private address
// or a name that has one.
func (o *OAuth) clientFor(ctx context.Context, server *url.URL) *http.Client {
	if o.privateAllowed(ctx, server) {
		return o.private
	}
	return o.public
}

// privateAllowed tells if the host of the server URL is a private address,
// or a name with a private address.
func (o *OAuth) privateAllowed(ctx context.Context, server *url.URL) bool {
	host := server.Hostname()
	if privateHost(host) {
		return true
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	lctx, cancel := context.WithTimeout(ctx, oauthLookupTimeout)
	defer cancel()
	addrs, err := o.lookup(lctx, host)
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if policy.IsPrivate(a.Unmap()) {
			return true
		}
	}
	return false
}

// do sends one request and reads the answer up to limit bytes. With limit
// 0, it does not read the body. The error names only the host.
func (o *OAuth) do(ctx context.Context, c *http.Client, method, target string, body []byte, contentType string, header http.Header, limit int64) (int, http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, oauthRequestTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return 0, nil, nil, &oauthHTTPError{host: "the server", reason: "the URL is not valid"}
	}
	host := cleanText(req.URL.Host, 256)
	for k, v := range header {
		req.Header[k] = v
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("User-Agent", "Sandpit")
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, nil, requestError(host, err)
	}
	defer resp.Body.Close()
	if limit <= 0 {
		return resp.StatusCode, resp.Header, nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return 0, nil, nil, &oauthHTTPError{host: host, reason: "the answer did not arrive in full", err: err}
	}
	if int64(len(b)) > limit {
		return 0, nil, nil, &oauthHTTPError{host: host, reason: fmt.Sprintf("the answer is larger than %d bytes", limit)}
	}
	return resp.StatusCode, resp.Header, b, nil
}

// requestError returns the error of a request that got no answer.
func requestError(host string, err error) error {
	reason := "cannot connect"
	var uerr *url.Error
	switch {
	case errors.Is(err, errOAuthPrivate):
		reason = errOAuthPrivate.Error()
	case errors.Is(err, errOAuthScheme):
		reason = errOAuthScheme.Error()
	case errors.Is(err, errOAuthProxy), errors.Is(err, errOAuthProxyChanged):
		reason = errOAuthProxy.Error()
	case errors.Is(err, context.DeadlineExceeded):
		reason = "no answer in time"
	case errors.Is(err, context.Canceled):
		reason = "the request was cancelled"
	case errors.As(err, &uerr):
		reason = cleanText(uerr.Err.Error(), 200)
	}
	return &oauthHTTPError{host: host, reason: reason, err: err}
}

// statusError returns the error of an answer with an unexpected status.
func statusError(what string, status int, body []byte) error {
	msg := fmt.Sprintf("%s answered HTTP %d", what, status)
	if code := oauthErrorCode(body); code != "" {
		msg += ": " + code
	}
	return errors.New(msg)
}

// oauthErrorCode returns the cleaned "error" field of a JSON error answer, or
// "". It never returns the error description.
func oauthErrorCode(body []byte) string {
	if len(body) == 0 || len(body) > maxOAuthErrorBody {
		return ""
	}
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil || e.Error == "" {
		return ""
	}
	return shownErrorCode(e.Error)
}

// shownErrorCode returns an error code for an error text: only letters,
// digits, '_', '-' and '.', at most maxOAuthShownCode bytes.
func shownErrorCode(code string) string {
	var b strings.Builder
	for i := 0; i < len(code) && b.Len() < maxOAuthShownCode; i++ {
		c := code[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "an unknown error"
	}
	return b.String()
}

// ---- Discovery ----

// oauthMeta is the result of the discovery of a login.
type oauthMeta struct {
	// resource is the resource parameter.
	resource string
	// issuer is the issuer of the authorisation server.
	issuer string
	// The endpoints. registration and revocation can be empty.
	authorize, token, registration, revocation string
	// issParam tells that the authorisation server sends iss (RFC 9207).
	issParam bool
	// document tells that the authorisation server takes client ID
	// metadata documents.
	document bool
	// offline tells that the authorisation server supports the scope
	// offline_access.
	offline bool
	// scopes are the scopes to ask for.
	scopes []string
}

// oauthChallenge is what the 401 answer of a server tells.
type oauthChallenge struct {
	metadata string
	scopes   []string
}

// oauthPRM is the protected resource metadata of a server (RFC 9728).
type oauthPRM struct {
	resource   string
	authServer string
	scopes     []string
}

// discover finds the authorisation server of the server and its metadata.
func (o *OAuth) discover(ctx context.Context, c *http.Client, srv mcpdef.Server, server *url.URL) (*oauthMeta, error) {
	ch, err := o.probe(ctx, c, srv)
	if err != nil {
		return nil, err
	}
	prm := o.resourceMetadata(ctx, c, server, ch.metadata)
	var asURL, resource string
	if prm != nil {
		asURL, resource = prm.authServer, prm.resource
	} else {
		// MCP 2025-03-26: the server is its own authorisation server.
		asURL, resource = "https://"+server.Host, canonicalResource(server)
	}
	meta, err := o.serverMetadata(ctx, c, asURL)
	if err != nil {
		return nil, err
	}
	meta.resource = resource
	switch {
	case len(srv.Auth.Scopes) > 0:
		meta.scopes = slices.Clone(srv.Auth.Scopes)
	case len(ch.scopes) > 0:
		meta.scopes = ch.scopes
	case prm != nil:
		meta.scopes = prm.scopes
	}
	if len(meta.scopes) > mcpdef.MaxOAuthScopes {
		meta.scopes = meta.scopes[:mcpdef.MaxOAuthScopes]
	}
	if meta.offline && !slices.Contains(meta.scopes, "offline_access") {
		meta.scopes = append(meta.scopes, "offline_access")
	}
	return meta, nil
}

// probe sends an MCP initialize request with no token to the server, and
// reads the WWW-Authenticate header of a 401 answer. Another answer gives
// an empty challenge: discovery then uses the well-known URLs.
func (o *OAuth) probe(ctx context.Context, c *http.Client, srv mcpdef.Server) (oauthChallenge, error) {
	h := http.Header{}
	for k, v := range srv.Headers {
		h.Set(k, v)
	}
	h.Set("Accept", "application/json, text/event-stream")
	status, hdr, _, err := o.do(ctx, c, http.MethodPost, srv.URL, []byte(oauthProbeBody), "application/json", h, 0)
	if err != nil {
		return oauthChallenge{}, err
	}
	if status != http.StatusUnauthorized {
		return oauthChallenge{}, nil
	}
	return parseChallenge(hdr.Values("WWW-Authenticate")), nil
}

// parseChallenge reads the Bearer challenge of WWW-Authenticate headers:
// the URL of the protected resource metadata and the scopes. Headers that
// are not valid give an empty challenge.
func parseChallenge(values []string) oauthChallenge {
	if len(values) > maxOAuthParams {
		values = values[:maxOAuthParams]
	}
	chs, err := oauthex.ParseWWWAuthenticate(values)
	if err != nil {
		return oauthChallenge{}
	}
	for _, ch := range chs {
		if ch.Scheme != "bearer" {
			continue
		}
		var out oauthChallenge
		if m := ch.Params["resource_metadata"]; validOAuthURL(m) {
			out.metadata = m
		}
		out.scopes = cleanScopes(strings.Fields(ch.Params["scope"]))
		return out
	}
	return oauthChallenge{}
}

// resourceMetadata reads the protected resource metadata of the server:
// from the URL of the challenge, else at the path of the server, else at
// the root. It returns nil when no URL has valid metadata.
func (o *OAuth) resourceMetadata(ctx context.Context, c *http.Client, server *url.URL, fromChallenge string) *oauthPRM {
	origin := "https://" + server.Host
	var urls []string
	if fromChallenge != "" {
		urls = append(urls, fromChallenge)
	}
	if p := strings.Trim(server.EscapedPath(), "/"); p != "" {
		urls = append(urls, origin+"/.well-known/oauth-protected-resource/"+p)
	}
	urls = append(urls, origin+"/.well-known/oauth-protected-resource")
	for _, u := range slices.Compact(urls) {
		status, _, body, err := o.do(ctx, c, http.MethodGet, u, nil, "", nil, maxOAuthMetadata)
		if err != nil {
			o.log.Debug("cannot read the protected resource metadata of an MCP server", "error", err.Error())
			continue
		}
		if status != http.StatusOK {
			continue
		}
		prm, err := parseResourceMetadata(body, server)
		if err != nil {
			o.log.Debug("the protected resource metadata of an MCP server is not valid", "error", err.Error())
			continue
		}
		return prm
	}
	return nil
}

// parseResourceMetadata reads protected resource metadata (RFC 9728). Its
// resource must be the server URL or a parent of it on the same origin,
// and it must name an authorisation server with an https URL. The text of
// an error never quotes the document.
func parseResourceMetadata(body []byte, server *url.URL) (*oauthPRM, error) {
	if len(body) > maxOAuthMetadata {
		return nil, errors.New("the protected resource metadata is too large")
	}
	var doc struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, errors.New("the protected resource metadata is not a valid JSON object")
	}
	res, err := checkOAuthURL(doc.Resource)
	if err != nil || !resourceMatches(res, server) {
		return nil, errOAuthResource
	}
	out := &oauthPRM{resource: doc.Resource, scopes: cleanScopes(doc.ScopesSupported)}
	for i, a := range doc.AuthorizationServers {
		if i >= maxOAuthAuthServers {
			break
		}
		if u, err := checkOAuthURL(a); err == nil && u.RawQuery == "" {
			out.authServer = a
			break
		}
	}
	if out.authServer == "" {
		return nil, errOAuthNoAuthServer
	}
	return out, nil
}

// resourceMatches tells if the resource is the server URL, or a parent of
// it on the same origin.
func resourceMatches(res, server *url.URL) bool {
	if !sameOrigin(res, server) || res.RawQuery != "" {
		return false
	}
	rp := strings.TrimSuffix(res.EscapedPath(), "/")
	sp := strings.TrimSuffix(server.EscapedPath(), "/")
	return rp == "" || rp == sp || strings.HasPrefix(sp, rp+"/")
}

// sameOrigin tells if two https URLs have the same host and port.
func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		return "443"
	}
	return strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

// canonicalResource returns the canonical form of the server URL for the
// resource parameter: https, the host in lower case, and the path with no
// "/" at the end. The query is not part of it.
func canonicalResource(server *url.URL) string {
	return "https://" + strings.ToLower(server.Host) + strings.TrimSuffix(server.EscapedPath(), "/")
}

// serverMetadata reads the metadata of the authorisation server (RFC 8414
// or OpenID Connect Discovery). An authorisation server with no metadata
// gets the default endpoints of MCP 2025-03-26.
func (o *OAuth) serverMetadata(ctx context.Context, c *http.Client, issuer string) (*oauthMeta, error) {
	iu, err := checkOAuthURL(issuer)
	if err != nil {
		return nil, errOAuthNoAuthServer
	}
	origin := "https://" + iu.Host
	var urls []string
	if p := strings.Trim(iu.EscapedPath(), "/"); p == "" {
		urls = []string{origin + "/.well-known/oauth-authorization-server", origin + "/.well-known/openid-configuration"}
	} else {
		urls = []string{origin + "/.well-known/oauth-authorization-server/" + p, origin + "/.well-known/openid-configuration/" + p,
			origin + "/" + p + "/.well-known/openid-configuration"}
	}
	for _, u := range urls {
		status, _, body, err := o.do(ctx, c, http.MethodGet, u, nil, "", nil, maxOAuthMetadata)
		if err != nil {
			return nil, err
		}
		if status >= 400 && status < 500 {
			continue
		}
		if status != http.StatusOK {
			return nil, statusError("the authorisation server metadata", status, nil)
		}
		return parseServerMetadata(body, issuer)
	}
	base := strings.TrimSuffix(issuer, "/")
	return &oauthMeta{issuer: base, authorize: base + "/authorize", token: base + "/token", registration: base + "/register"}, nil
}

// parseServerMetadata reads the metadata of an authorisation server. The
// issuer must be issuer, the endpoints must be https URLs, and PKCE with
// S256 must be supported. The text of an error never quotes the document.
func parseServerMetadata(body []byte, issuer string) (*oauthMeta, error) {
	if len(body) > maxOAuthMetadata {
		return nil, errors.New("the authorisation server metadata is too large")
	}
	var doc struct {
		Issuer                            string   `json:"issuer"`
		AuthorizationEndpoint             string   `json:"authorization_endpoint"`
		TokenEndpoint                     string   `json:"token_endpoint"`
		RegistrationEndpoint              string   `json:"registration_endpoint"`
		RevocationEndpoint                string   `json:"revocation_endpoint"`
		ScopesSupported                   []string `json:"scopes_supported"`
		ResponseTypesSupported            []string `json:"response_types_supported"`
		CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported"`
		AuthorizationResponseIssSupported bool     `json:"authorization_response_iss_parameter_supported"`
		ClientIDMetadataDocumentSupported bool     `json:"client_id_metadata_document_supported"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, errors.New("the authorisation server metadata is not a valid JSON object")
	}
	if doc.Issuer == "" || strings.TrimSuffix(doc.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
		return nil, errOAuthIssuer
	}
	field := func(name string) error {
		return fmt.Errorf("the authorisation server metadata has no valid %s: it must be an https URL", name)
	}
	if !validOAuthURL(doc.AuthorizationEndpoint) {
		return nil, field("authorization_endpoint")
	}
	if !validOAuthURL(doc.TokenEndpoint) {
		return nil, field("token_endpoint")
	}
	if doc.RegistrationEndpoint != "" && !validOAuthURL(doc.RegistrationEndpoint) {
		return nil, field("registration_endpoint")
	}
	if !slices.Contains(firstItems(doc.CodeChallengeMethodsSupported), "S256") {
		return nil, errOAuthPKCE
	}
	if len(doc.ResponseTypesSupported) > 0 && !slices.Contains(firstItems(doc.ResponseTypesSupported), "code") {
		return nil, errOAuthCodeFlow
	}
	out := &oauthMeta{
		issuer:       doc.Issuer,
		authorize:    doc.AuthorizationEndpoint,
		token:        doc.TokenEndpoint,
		registration: doc.RegistrationEndpoint,
		issParam:     doc.AuthorizationResponseIssSupported,
		document:     doc.ClientIDMetadataDocumentSupported,
		offline:      slices.Contains(firstItems(doc.ScopesSupported), "offline_access"),
	}
	// The revocation endpoint is only for a remove, so a bad one does not
	// stop the login.
	if validOAuthURL(doc.RevocationEndpoint) {
		out.revocation = doc.RevocationEndpoint
	}
	return out, nil
}

// firstItems returns at most maxOAuthListItems items of a list of metadata.
func firstItems(list []string) []string {
	if len(list) > maxOAuthListItems {
		return list[:maxOAuthListItems]
	}
	return list
}

// cleanScopes returns the valid scopes of a list from a server, with no
// duplicate, at most mcpdef.MaxOAuthScopes.
func cleanScopes(list []string) []string {
	var out []string
	for _, sc := range firstItems(list) {
		if validScope(sc) && !slices.Contains(out, sc) && len(out) < mcpdef.MaxOAuthScopes {
			out = append(out, sc)
		}
	}
	return out
}

// validScope tells if sc is a scope token (RFC 6749) of at most
// maxOAuthScope bytes.
func validScope(sc string) bool {
	if sc == "" || len(sc) > maxOAuthScope {
		return false
	}
	for i := 0; i < len(sc); i++ {
		c := sc[i]
		if c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// checkOAuthURL checks a URL of metadata: an https URL of at most
// maxOAuthURL bytes of visible ASCII, with a host and no user information,
// no fragment and no percent escape in the host.
func checkOAuthURL(raw string) (*url.URL, error) {
	if raw == "" || len(raw) > maxOAuthURL || !oauthVisible(raw) || strings.Contains(raw, "#") {
		return nil, errOAuthScheme
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.User != nil || u.Hostname() == "" || strings.Contains(u.Host, "%") {
		return nil, errOAuthScheme
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, errOAuthScheme
		}
	}
	return u, nil
}

// validOAuthURL tells if checkOAuthURL takes the URL.
func validOAuthURL(raw string) bool {
	_, err := checkOAuthURL(raw)
	return err == nil
}

// oauthVisible tells if s has only visible ASCII characters. An empty s is
// visible.
func oauthVisible(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// ---- Registration ----

// oauthClient is the OAuth client of a login.
type oauthClient struct {
	// kind is the registration type.
	kind string
	id   string
	// secret is the client secret, or "".
	secret string
	// secretExpires is the expiry of the secret in Unix seconds, or 0.
	secretExpires int64
	// auth is the client authentication at the token endpoint.
	auth string
	// endpoint is the token endpoint.
	endpoint string
}

// client returns the client of the record.
func (r *oauthRecord) client() oauthClient {
	return oauthClient{kind: r.Registration, id: r.ClientID, secret: r.ClientSecret, secretExpires: r.ClientSecretExpiresAt,
		auth: r.TokenAuth, endpoint: r.TokenEndpoint}
}

// authenticate adds the client authentication to the form or the header of
// a request to the token or the revocation endpoint.
func (c oauthClient) authenticate(form url.Values, h http.Header) {
	switch c.auth {
	case oauthAuthBasic:
		cred := url.QueryEscape(c.id) + ":" + url.QueryEscape(c.secret)
		h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(cred)))
	case oauthAuthPost:
		form.Set("client_id", c.id)
		form.Set("client_secret", c.secret)
	default:
		form.Set("client_id", c.id)
	}
}

// register returns the client of a login: a client ID metadata document,
// a pre-registered client, the earlier registration of old, or a new
// registration.
func (o *OAuth) register(ctx context.Context, c *http.Client, srv mcpdef.Server, meta *oauthMeta, old *oauthRecord, redirect string) (oauthClient, error) {
	cid := srv.Auth.ClientID
	isDoc := strings.Contains(cid, "://")
	switch {
	case isDoc && meta.document:
		return oauthClient{kind: oauthRegDocument, id: cid, auth: oauthAuthNone}, nil
	case cid != "" && !isDoc:
		return oauthClient{kind: oauthRegPreregistered, id: cid, auth: oauthAuthNone}, nil
	case meta.registration == "" && isDoc:
		return oauthClient{}, errors.New("the authorisation server takes no client ID metadata document (auth.client_id) and has no client registration")
	case meta.registration == "":
		return oauthClient{}, errors.New("the authorisation server has no client registration; set auth.client_id to a client ID that the authorisation server knows")
	}
	if old != nil && old.Registration == oauthRegDynamic && sameIssuer(old.Issuer, meta.issuer) && old.RedirectURI == redirect &&
		(old.ClientSecretExpiresAt == 0 || time.Unix(old.ClientSecretExpiresAt, 0).After(time.Now().Add(time.Minute))) {
		return old.client(), nil
	}
	body, err := json.Marshal(map[string]any{
		"client_name":                "Sandpit",
		"redirect_uris":              []string{redirect},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": oauthAuthNone,
		"application_type":           "native",
	})
	if err != nil {
		return oauthClient{}, err
	}
	status, _, rb, err := o.do(ctx, c, http.MethodPost, meta.registration, body, "application/json", nil, maxOAuthRegistration)
	if err != nil {
		return oauthClient{}, err
	}
	if status != http.StatusOK && status != http.StatusCreated {
		return oauthClient{}, statusError("the client registration of the authorisation server", status, rb)
	}
	cl, err := parseRegistration(rb)
	if err != nil {
		return oauthClient{}, err
	}
	o.log.Info("registered an OAuth client for MCP logins", "issuer", cleanText(meta.issuer, 256), "auth", cl.auth)
	return cl, nil
}

// sameIssuer tells if two issuer URLs are the same, with or without a "/"
// at the end.
func sameIssuer(a, b string) bool { return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/") }

// parseRegistration reads the answer of a client registration (RFC 7591).
// The text of an error never quotes the answer.
func parseRegistration(body []byte) (oauthClient, error) {
	if len(body) > maxOAuthRegistration {
		return oauthClient{}, errors.New("the client registration answer is too large")
	}
	var doc struct {
		ClientID                string   `json:"client_id"`
		ClientSecret            string   `json:"client_secret"`
		ClientSecretExpiresAt   *float64 `json:"client_secret_expires_at"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return oauthClient{}, errors.New("the client registration answer is not a valid JSON object")
	}
	bad := func(field string) error { return fmt.Errorf("the client registration answer has no valid %s", field) }
	if doc.ClientID == "" || len(doc.ClientID) > maxOAuthClientID || !oauthVisible(doc.ClientID) {
		return oauthClient{}, bad("client_id")
	}
	if len(doc.ClientSecret) > maxOAuthClientSecret || !oauthVisible(doc.ClientSecret) {
		return oauthClient{}, bad("client_secret")
	}
	out := oauthClient{kind: oauthRegDynamic, id: doc.ClientID, secret: doc.ClientSecret}
	if e := doc.ClientSecretExpiresAt; e != nil {
		if math.IsNaN(*e) || *e < 0 || *e > maxOAuthSecretExpiry {
			return oauthClient{}, bad("client_secret_expires_at")
		}
		out.secretExpires = int64(*e)
	}
	switch m := doc.TokenEndpointAuthMethod; {
	case m == "" && doc.ClientSecret != "":
		out.auth = oauthAuthBasic
	case m == "" || m == oauthAuthNone:
		out.auth, out.secret, out.secretExpires = oauthAuthNone, "", 0
	case m == oauthAuthPost || m == oauthAuthBasic:
		if doc.ClientSecret == "" {
			return oauthClient{}, bad("client_secret")
		}
		out.auth = m
	default:
		return oauthClient{}, bad("token_endpoint_auth_method")
	}
	return out, nil
}

// ---- Logins ----

// oauthLogin is a login that runs.
type oauthLogin struct {
	id     string
	key    string
	name   string
	srv    mcpdef.Server
	method oauth.LoginMethod
	// ctx ends with the login. cancel ends it with a cause.
	ctx    context.Context
	cancel context.CancelCauseFunc
	stop   context.CancelFunc
	// The parts of the login. prepare sets them before the login is
	// ready.
	info     *oauth.HostLogin
	meta     *oauthMeta
	client   oauthClient
	httpc    *http.Client
	redirect string
	state    string
	verifier string
	// ready tells that the login takes answers.
	ready atomic.Bool
	// taken tells that the login has its answer.
	taken atomic.Bool
	// answers has room for one answer.
	answers    chan oauthAnswer
	mismatches atomic.Int32
	ln         net.Listener
	port       int
	server     *http.Server
	done       chan struct{}
	endOnce    sync.Once
}

// oauthAnswer is the answer of the authorisation server to a login.
type oauthAnswer struct {
	code, state, iss, errCode string
	// reply gets the end of the login, or nil.
	reply chan error
}

// String returns a summary with no code and no state value.
func (a oauthAnswer) String() string {
	return "mcpgw.oauthAnswer{code=" + strconv.FormatBool(a.code != "") + " state=" + strconv.FormatBool(a.state != "") +
		" iss=" + strconv.FormatBool(a.iss != "") + " error=" + shownErrorCode(a.errCode) + "}"
}

// validLoginID tells if id is a valid login ID.
func validLoginID(id string) bool {
	if id == "" || len(id) > maxOAuthLoginID {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// loginURL checks that srv can have an OAuth login, and returns its URL.
func loginURL(srv mcpdef.Server) (*url.URL, error) {
	switch {
	case !srv.Auth.OAuth:
		return nil, &loginError{kind: mcpdef.ErrInvalid, msg: fmt.Sprintf("the MCP server %s has no OAuth login: set auth.oauth in its definition", srv.Key())}
	case !srv.Transport.Remote():
		return nil, &loginError{kind: mcpdef.ErrInvalid, msg: fmt.Sprintf("the MCP server %s is a local server; only a remote server has an OAuth login", srv.Key())}
	}
	u, err := url.Parse(srv.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, &loginError{kind: mcpdef.ErrInvalid, msg: fmt.Sprintf("the MCP server %s does not have an https URL; an OAuth login needs one", srv.Key())}
	}
	return u, nil
}

// StartLogin implements OAuthStarter. A new login of a server stops the old
// login of the same server.
func (o *OAuth) StartLogin(ctx context.Context, srv mcpdef.Server, method oauth.LoginMethod, id string) (*oauth.HostLogin, <-chan oauth.LoginResult, error) {
	if method != oauth.LoginBrowser && method != oauth.LoginManual {
		return nil, nil, fmt.Errorf("%w: an MCP login uses the method browser or manual", oauth.ErrMethodNotSupported)
	}
	if !validLoginID(id) {
		return nil, nil, errOAuthLoginID
	}
	server, err := loginURL(srv)
	if err != nil {
		return nil, nil, err
	}
	if o.store == nil {
		return nil, nil, errOAuthNoStore
	}
	name, err := oauthSecretName(srv)
	if err != nil {
		return nil, nil, err
	}
	expires := time.Now().Add(o.timeout)
	lctx, cancel := context.WithCancelCause(ctx)
	dctx, stop := context.WithDeadlineCause(lctx, expires, oauth.ErrLoginTimeout)
	l := &oauthLogin{id: id, key: srv.Key(), name: name, srv: srv.Clone(), method: method, ctx: dctx, cancel: cancel, stop: stop,
		answers: make(chan oauthAnswer, 1), done: make(chan struct{})}

	o.mu.Lock()
	switch {
	case o.logins[id] != nil:
		o.mu.Unlock()
		stop()
		cancel(nil)
		return nil, nil, errOAuthLoginID
	case len(o.logins) >= oauth.MaxHostLogins:
		o.mu.Unlock()
		stop()
		cancel(nil)
		return nil, nil, oauth.ErrTooManyHostLogins
	}
	old := o.servers[l.key]
	o.logins[id] = l
	o.servers[l.key] = l
	o.mu.Unlock()
	if old != nil {
		old.cancel(oauth.ErrLoginReplaced)
		select {
		case <-old.done:
		case <-time.After(oauthReplaceWait):
		}
	}

	pctx, pcancel := context.WithTimeout(dctx, oauthPrepareTimeout)
	err = o.prepare(pctx, l, server, expires)
	pcancel()
	if err != nil {
		if dctx.Err() != nil {
			err = loginEndCause(dctx)
		}
		o.endLogin(l)
		o.log.Info("an MCP OAuth login did not start", "id", id, "server", l.key, "error", err.Error())
		return nil, nil, err
	}
	l.ready.Store(true)
	results := make(chan oauth.LoginResult, 1)
	go o.run(l, results)
	info := *l.info
	o.log.Info("MCP OAuth login started", "login", info, "server", l.key, "registration", l.client.kind)
	return &info, results, nil
}

// prepare runs the discovery and the registration of a login, opens the
// listener of a browser login, and makes the authorize URL.
func (o *OAuth) prepare(ctx context.Context, l *oauthLogin, server *url.URL, expires time.Time) error {
	l.httpc = o.clientFor(ctx, server)
	meta, err := o.discover(ctx, l.httpc, l.srv, server)
	if err != nil {
		return err
	}
	// The earlier registration can give the port of the redirect URI.
	old, err := o.readRecord(l.name)
	if errors.Is(err, errOAuthStore) {
		return err
	}
	port := 0
	if old != nil && old.Registration == oauthRegDynamic && sameIssuer(old.Issuer, meta.issuer) {
		port = redirectPort(old.RedirectURI)
	}
	if l.method == oauth.LoginBrowser {
		ln, p, err := listenLoopback(port)
		if err != nil {
			return err
		}
		l.ln, port = ln, p
	} else if port == 0 {
		if port, err = freePort(); err != nil {
			return err
		}
	}
	l.port = port
	l.redirect = "http://" + oauthLoopback + ":" + strconv.Itoa(port) + oauthCallbackPath
	cl, err := o.register(ctx, l.httpc, l.srv, meta, old, l.redirect)
	if err != nil {
		return err
	}
	cl.endpoint = meta.token
	l.meta, l.client = meta, cl
	verifier, challenge := oauth.NewPKCE()
	l.verifier, l.state = verifier, oauth.NewState()
	authURL, err := authorizeURL(meta, cl.id, l.redirect, l.state, challenge)
	if err != nil {
		return err
	}
	l.info = &oauth.HostLogin{ID: l.id, Scope: l.srv.Scope, Service: l.srv.Name, Method: l.method, AuthorizeURL: authURL,
		RedirectURI: l.redirect, ExpiresAt: expires.UTC().Truncate(time.Second)}
	if l.ln != nil {
		l.server = &http.Server{
			Handler:           http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { o.serveCallback(l, w, r) }),
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			// The page waits for the code exchange, which can take
			// oauthRequestTimeout.
			WriteTimeout:   oauthRequestTimeout + 15*time.Second,
			MaxHeaderBytes: maxOAuthHeader,
			ErrorLog:       log.New(io.Discard, "", 0),
		}
		go func(srv *http.Server, ln net.Listener) { _ = srv.Serve(ln) }(l.server, l.ln)
	}
	return nil
}

// authorizeURL returns the authorize URL of a login. It keeps the query of
// the endpoint.
func authorizeURL(meta *oauthMeta, clientID, redirect, state, challenge string) (string, error) {
	u, err := checkOAuthURL(meta.authorize)
	if err != nil {
		return "", errors.New("the authorize endpoint of the authorisation server is not an https URL")
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirect)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	if len(meta.scopes) > 0 {
		q.Set("scope", strings.Join(meta.scopes, " "))
	}
	if meta.resource != "" {
		q.Set("resource", meta.resource)
	}
	u.RawQuery = q.Encode()
	s := u.String()
	if len(s) > oauth.MaxBrowserURL {
		return "", errOAuthAuthorizeURL
	}
	return s, nil
}

// redirectPort returns the port of a redirect URI of this package, or 0.
func redirectPort(redirect string) int {
	u, err := url.Parse(redirect)
	if err != nil || u.Scheme != "http" || u.Hostname() != oauthLoopback || u.Path != oauthCallbackPath {
		return 0
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil || p < 1024 || p > 65535 {
		return 0
	}
	return p
}

// listenLoopback listens on the port of 127.0.0.1, else on a free port.
func listenLoopback(port int) (net.Listener, int, error) {
	ln, err := net.Listen("tcp4", net.JoinHostPort(oauthLoopback, strconv.Itoa(port)))
	if err != nil && port != 0 {
		ln, err = net.Listen("tcp4", net.JoinHostPort(oauthLoopback, "0"))
	}
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %s", oauth.ErrPortInUse, cleanText(err.Error(), 200))
	}
	return ln, ln.Addr().(*net.TCPAddr).Port, nil
}

// freePort returns a port of 127.0.0.1 that is free now, for the redirect
// URI of a manual login.
func freePort() (int, error) {
	ln, p, err := listenLoopback(0)
	if err != nil {
		return 0, err
	}
	_ = ln.Close()
	return p, nil
}

// run waits for the answer or the end of the login, and sends the result.
func (o *OAuth) run(l *oauthLogin, results chan<- oauth.LoginResult) {
	var res oauth.LoginResult
	select {
	case a := <-l.answers:
		res.Err = o.complete(l, a)
		if a.reply != nil {
			a.reply <- res.Err
		}
	case <-l.ctx.Done():
		res.Err = loginEndCause(l.ctx)
	}
	o.endLogin(l)
	if res.Err != nil {
		o.log.Info("MCP OAuth login failed", "id", l.id, "server", l.key, "error", res.Err.Error())
	}
	results <- res
}

// loginEndCause returns the error of a login whose context ended.
func loginEndCause(ctx context.Context) error {
	cause := context.Cause(ctx)
	switch {
	case errors.Is(cause, oauth.ErrLoginTimeout), errors.Is(cause, oauth.ErrLoginCancelled):
		return cause
	}
	return oauth.ErrLoginCancelled
}

// endLogin ends a login: it removes the login from the maps and closes its
// listener.
func (o *OAuth) endLogin(l *oauthLogin) {
	l.endOnce.Do(func() {
		l.stop()
		l.cancel(errOAuthLoginEnded)
		o.mu.Lock()
		if o.logins[l.id] == l {
			delete(o.logins, l.id)
		}
		if o.servers[l.key] == l {
			delete(o.servers, l.key)
		}
		o.mu.Unlock()
		switch {
		case l.server != nil:
			ctx, cancel := context.WithTimeout(context.Background(), oauthCloseWait)
			_ = l.server.Shutdown(ctx)
			cancel()
			_ = l.server.Close()
		case l.ln != nil:
			_ = l.ln.Close()
		}
		close(l.done)
	})
}

// complete checks the answer of a login, exchanges the code for the tokens
// and saves them.
func (o *OAuth) complete(l *oauthLogin, a oauthAnswer) error {
	switch {
	case a.errCode != "":
		return refused(a.errCode)
	case a.code == "":
		return errOAuthNoCode
	}
	if err := checkIss(a.iss, l.meta); err != nil {
		return err
	}
	// The exchange runs to its end, also after a cancel: the code is used
	// once.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(l.ctx), oauthRequestTimeout)
	defer cancel()
	tok, err := o.tokenRequest(ctx, l.httpc, l.client, oauth.TokenRequest{
		Encoding:     oauth.EncodingForm,
		GrantType:    oauth.GrantAuthorizationCode,
		Code:         a.code,
		RedirectURI:  l.redirect,
		CodeVerifier: l.verifier,
		Resource:     l.meta.resource,
	})
	if err != nil {
		return err
	}
	rec := &oauthRecord{
		ServerURL:             l.srv.URL,
		ConfigClientID:        l.srv.Auth.ClientID,
		ConfigScopes:          slices.Clone(l.srv.Auth.Scopes),
		Resource:              l.meta.resource,
		Issuer:                l.meta.issuer,
		TokenEndpoint:         l.meta.token,
		RevocationEndpoint:    l.meta.revocation,
		Registration:          l.client.kind,
		ClientID:              l.client.id,
		ClientSecret:          l.client.secret,
		ClientSecretExpiresAt: l.client.secretExpires,
		TokenAuth:             l.client.auth,
		RedirectURI:           l.redirect,
		AccessToken:           tok.AccessToken,
		RefreshToken:          tok.RefreshToken,
	}
	if tok.ExpiresIn > 0 {
		rec.ExpiresAt = o.now().UTC().Add(time.Duration(tok.ExpiresIn) * time.Second).Truncate(time.Second)
	}
	mu := o.lock(l.key)
	mu.Lock()
	defer mu.Unlock()
	// A remove of the login while the exchange ran must win.
	if errors.Is(context.Cause(l.ctx), errOAuthLoginRemoved) {
		return errOAuthLoginRemoved
	}
	if err := o.writeRecord(l.name, rec); err != nil {
		return err
	}
	o.mu.Lock()
	delete(o.rejects, l.key)
	delete(o.failed, l.key)
	o.mu.Unlock()
	o.log.Info("MCP OAuth login complete", "id", l.id, "server", l.key, "record", rec)
	return nil
}

// checkIss checks the iss value of an answer (RFC 9207). When the
// authorisation server sends iss, the answer must have it. A value of
// another issuer always fails.
func checkIss(iss string, meta *oauthMeta) error {
	switch {
	case iss == "" && meta.issParam:
		return errOAuthIssMissing
	case iss != "" && !sameIssuer(iss, meta.issuer):
		return errOAuthIssMismatch
	}
	return nil
}

// tokenRequest sends a request to the token endpoint of the client. The
// answer must have a Bearer access token that the gateway can remove from
// the answers of the server.
func (o *OAuth) tokenRequest(ctx context.Context, c *http.Client, cl oauthClient, tr oauth.TokenRequest) (oauth.TokenResponse, error) {
	if !validOAuthURL(cl.endpoint) {
		return oauth.TokenResponse{}, errors.New("the token endpoint is not an https URL")
	}
	form := url.Values{}
	h := http.Header{}
	cl.authenticate(form, h)
	tr.ClientID, tr.ClientSecret = form.Get("client_id"), form.Get("client_secret")
	ct, body, err := tr.Encode()
	if err != nil {
		return oauth.TokenResponse{}, err
	}
	status, _, rb, err := o.do(ctx, c, http.MethodPost, cl.endpoint, body, ct, h, oauth.MaxTokenResponse)
	if err != nil {
		return oauth.TokenResponse{}, err
	}
	resp, perr := oauth.ParseTokenResponse(rb)
	switch {
	case perr == nil && resp.Error != "":
		return oauth.TokenResponse{}, refused(resp.Error)
	case status == http.StatusUnauthorized:
		return oauth.TokenResponse{}, refused("invalid_client")
	case status != http.StatusOK:
		return oauth.TokenResponse{}, statusError("the token endpoint", status, nil)
	case perr != nil, resp.AccessToken == "":
		return oauth.TokenResponse{}, errOAuthTokenAnswer
	case resp.TokenType != "" && !strings.EqualFold(resp.TokenType, "bearer"):
		return oauth.TokenResponse{}, errOAuthTokenType
	case len(resp.AccessToken) < credentials.MinScrubLen:
		return oauth.TokenResponse{}, errOAuthShortToken
	}
	return resp, nil
}

// SubmitCode implements OAuthStarter.
func (o *OAuth) SubmitCode(id, code string) error {
	o.mu.Lock()
	l := o.logins[id]
	o.mu.Unlock()
	switch {
	case l == nil || !l.ready.Load():
		return oauth.ErrHostLoginNotFound
	case l.method != oauth.LoginManual:
		return oauth.ErrNoCodeWanted
	}
	a, err := parseManualAnswer(code)
	if err != nil {
		return err
	}
	if !sameSecret(a.state, l.state) {
		o.logMismatch(l)
		return oauth.ErrStateMismatch
	}
	if !l.taken.CompareAndSwap(false, true) {
		return oauth.ErrNoCodeWanted
	}
	// answers has room for one answer, and only the first taker gets
	// here.
	l.answers <- a
	return nil
}

// serveCallback handles a request to the loopback listener of a browser
// login. It takes only a GET request of the callback path with a loopback
// Host header, and the first answer with the state value of the login.
func (o *OAuth) serveCallback(l *oauthLogin, w http.ResponseWriter, r *http.Request) {
	if !loopbackHost(r.Host, l.port) {
		// A page of another site can send a request to the port with a
		// name that resolves to 127.0.0.1 (DNS rebinding).
		writeLoginPage(w, http.StatusBadRequest, oauthPageBad)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeLoginPage(w, http.StatusMethodNotAllowed, oauthPageBad)
		return
	}
	if r.URL.Path != oauthCallbackPath || r.URL.RawPath != "" {
		writeLoginPage(w, http.StatusNotFound, oauthPageBad)
		return
	}
	a, err := parseCallbackQuery(r.URL.RawQuery)
	if err != nil {
		writeLoginPage(w, http.StatusBadRequest, oauthPageBad)
		return
	}
	if !sameSecret(a.state, l.state) {
		o.logMismatch(l)
		writeLoginPage(w, http.StatusBadRequest, oauthPageBad)
		return
	}
	if !l.taken.CompareAndSwap(false, true) {
		writeLoginPage(w, http.StatusConflict, oauthPageUsed)
		return
	}
	a.reply = make(chan error, 1)
	l.answers <- a
	var end error
	select {
	case end = <-a.reply:
	case <-l.ctx.Done():
		// The reply comes before the end of the login, when it comes.
		select {
		case end = <-a.reply:
		default:
			end = loginEndCause(l.ctx)
		}
	case <-r.Context().Done():
		return
	}
	if end != nil {
		writeLoginPage(w, http.StatusOK, oauthPageFailed)
		return
	}
	writeLoginPage(w, http.StatusOK, oauthPageDone)
}

// logMismatch logs an answer with the state value of another login. Only
// the first few get an info line, so that another program cannot fill the
// log.
func (o *OAuth) logMismatch(l *oauthLogin) {
	if l.mismatches.Add(1) <= maxOAuthLoggedMismatches {
		o.log.Info("the state value of an answer for an MCP OAuth login does not match; the login still waits", "id", l.id)
		return
	}
	o.log.Debug("the state value of an answer for an MCP OAuth login does not match", "id", l.id)
}

// writeLoginPage writes a static page of the loopback listener.
func writeLoginPage(w http.ResponseWriter, status int, page string) {
	title, text, _ := strings.Cut(page, "|")
	body := "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>Sandpit login</title></head>" +
		"<body><h1>" + title + "</h1><p>" + text + "</p></body></html>\n"
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// sameSecret compares a value with a secret of the login. The compare
// takes the same time for each value of the same length. An empty secret
// matches nothing.
func sameSecret(got, want string) bool {
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// loopbackHost tells if the Host header of a request names a loopback
// address and the port of the listener.
func loopbackHost(host string, port int) bool {
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != strconv.Itoa(port) {
		return false
	}
	switch strings.ToLower(h) {
	case "localhost", "127.0.0.1":
		return true
	}
	return false
}

// parseCallbackQuery reads the query of a login redirect. The query can
// have at most oauth.MaxCallbackQuery bytes and maxOAuthParams parameters.
// code, state, iss and error can each come one time, as visible ASCII
// within their limits. The other parameters are ignored, so the text of
// error_description is never read. The text of an error never quotes the
// query.
func parseCallbackQuery(raw string) (oauthAnswer, error) {
	if len(raw) > oauth.MaxCallbackQuery {
		return oauthAnswer{}, errOAuthQuery
	}
	vals, err := url.ParseQuery(raw)
	if err != nil || len(vals) > maxOAuthParams {
		return oauthAnswer{}, errOAuthQuery
	}
	get := func(k string, max int) (string, error) {
		v := vals[k]
		switch {
		case len(v) == 0:
			return "", nil
		case len(v) > 1, len(v[0]) > max, !oauthVisible(v[0]):
			return "", fmt.Errorf("%w: %s", errOAuthQuery, k)
		}
		return v[0], nil
	}
	var a oauthAnswer
	if a.code, err = get("code", maxOAuthCode); err != nil {
		return oauthAnswer{}, err
	}
	if a.state, err = get("state", maxOAuthState); err != nil {
		return oauthAnswer{}, err
	}
	if a.iss, err = get("iss", maxOAuthURL); err != nil {
		return oauthAnswer{}, err
	}
	if a.errCode, err = get("error", maxOAuthErrorCode); err != nil {
		return oauthAnswer{}, err
	}
	return a, nil
}

// parseManualAnswer reads the answer of a manual login: the address that
// the browser shows after the login, its query (with or without "?"), or
// CODE#STATE. It has at most oauth.MaxManualCode bytes. Spaces and line
// ends around it are removed. The answer must have a state value, and a
// code or an error code. The text of an error never quotes the input.
func parseManualAnswer(s string) (oauthAnswer, error) {
	if len(s) > oauth.MaxManualCode || !utf8.ValidString(s) {
		return oauthAnswer{}, errOAuthManual
	}
	s = strings.TrimSpace(s)
	var a oauthAnswer
	switch {
	case strings.Contains(s, "://"):
		u, err := url.Parse(s)
		if err != nil {
			return oauthAnswer{}, errOAuthManual
		}
		if a, err = parseCallbackQuery(u.RawQuery); err != nil {
			return oauthAnswer{}, errOAuthManual
		}
	case strings.Contains(s, "="):
		var err error
		if a, err = parseCallbackQuery(strings.TrimPrefix(s, "?")); err != nil {
			return oauthAnswer{}, errOAuthManual
		}
	default:
		code, state, ok := strings.Cut(s, "#")
		if !ok || code == "" || len(code) > maxOAuthCode || len(state) > maxOAuthState || strings.Contains(state, "#") ||
			!oauthVisible(code) || !oauthVisible(state) {
			return oauthAnswer{}, errOAuthManual
		}
		a = oauthAnswer{code: code, state: state}
	}
	if a.state == "" || (a.code == "" && a.errCode == "") {
		return oauthAnswer{}, errOAuthManual
	}
	return a, nil
}

// ---- Service ----

// LoginServer returns the definition scope/name, checked for an OAuth
// login: it must exist, be approved, and be a remote server with
// auth.oauth and an https URL. The error wraps mcpdef.ErrNotFound,
// mcpdef.ErrInvalid or ErrNotApproved.
func (s *Service) LoginServer(scope, name string) (mcpdef.Server, error) {
	srv, err := s.defs.Get(scope, name)
	if err != nil {
		return mcpdef.Server{}, err
	}
	if _, err := loginURL(srv); err != nil {
		return mcpdef.Server{}, err
	}
	if !srv.Approved {
		return mcpdef.Server{}, &loginError{kind: ErrNotApproved,
			msg: fmt.Sprintf("the MCP server %s waits for approval; a login connects the host to the server, so approve the server first", srv.Key())}
	}
	return srv, nil
}

// oauthStarter returns the login starter of the gateway.
func (s *Service) oauthStarter() (OAuthStarter, error) {
	st, ok := s.opts.OAuth.(OAuthStarter)
	if !ok || st == nil {
		return nil, ErrOAuthUnavailable
	}
	return st, nil
}

// StartLogin starts the OAuth login of the server scope/name on the host
// (see OAuthStarter.StartLogin and LoginServer). The error is
// ErrOAuthUnavailable when the gateway has no OAuth login.
func (s *Service) StartLogin(ctx context.Context, scope, name string, method oauth.LoginMethod, id string) (*oauth.HostLogin, <-chan oauth.LoginResult, error) {
	st, err := s.oauthStarter()
	if err != nil {
		return nil, nil, err
	}
	srv, err := s.LoginServer(scope, name)
	if err != nil {
		return nil, nil, err
	}
	return st.StartLogin(ctx, srv, method, id)
}

// SubmitLoginCode gives the answer of the manual login id (see
// OAuthStarter.SubmitCode).
func (s *Service) SubmitLoginCode(id, code string) error {
	st, err := s.oauthStarter()
	if err != nil {
		return err
	}
	return st.SubmitCode(id, code)
}

// DeleteLogin removes the OAuth tokens and the client registration of the
// server scope/name. A server with no login is not an error. The error
// wraps mcpdef.ErrNotFound when the definition does not exist.
func (s *Service) DeleteLogin(ctx context.Context, scope, name string) error {
	srv, err := s.defs.Get(scope, name)
	if err != nil {
		return err
	}
	l, ok := s.opts.OAuth.(OAuthLogins)
	if !ok || l == nil {
		return nil
	}
	if err := l.RemoveLogin(ctx, srv.Clone()); err != nil {
		return err
	}
	s.broker.ForgetServer(srv.Scope, srv.Name)
	return nil
}
