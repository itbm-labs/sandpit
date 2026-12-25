package mcpgw

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/net/http/httpguts"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The credentials of the remote servers.
//
// The host adds the credentials to each request of the gateway to a remote
// server, so the guest never sees one, not even a placeholder:
//
//   - With auth.secret, the upstream reads the value of the secret for
//     each request: from the scope of the sandbox first, then from the
//     global scope. It sends the value in the header of auth.kind.
//   - With auth.oauth, the upstream asks OAuthTokens for the access token
//     of the server, and sends "Authorization: Bearer <token>".
//   - The credential bindings of the sandbox get the check and the
//     injection of the proxy of the gateway (credentials.Values.Prepare).
//     A placeholder or a real value of a binding in a request to a host
//     outside its binding blocks the request, with a credential-misuse
//     record and an alert. A tool argument can carry such a value.
//   - Each binding whose value goes into the request takes one request
//     from its rate limit (credentials.rate_limits). Each message to the
//     server (a POST) also takes one request from the limit of the
//     credential of the server (binding "mcp:<server>"), all or nothing
//     with the other bindings. Over a limit, the gateway does not send
//     the request. The guest gets the error
//     CodeRateLimited, and the audit log gets a deny record with the rule
//     builtin:credential-rate-limit.
//
// The upstream removes the value of auth (and the encoded credentials of
// basic-password) and the real values of the bindings from each answer:
// from the header and from the body as a stream (credentials.Scrubber),
// and again from each decoded result, where a JSON escape can hide a
// value from the stream. A real value becomes its placeholder, and the
// value of auth becomes "[redacted]". A removed value gives a
// credential-misuse alert (Auditor.Scrubbed).
//
// The upstream also removes these values from the error texts of the
// server. No log line, error, event or record has a header value, a body
// or a secret.

// OAuthTokens gives the OAuth access tokens of the servers with
// auth.oauth. The OAuth login of the gateway implements it.
type OAuthTokens interface {
	// Token returns the access token of a server. It refreshes the token
	// on the host when the token expires soon. When the server has no
	// login, or when the refresh fails, it returns an error with a State
	// method (StateError) that gives StateNeedsLogin. The error text holds
	// no token.
	Token(ctx context.Context, srv mcpdef.Server) (string, error)
	// Rejected tells that the server answered HTTP 401 to a request with
	// token, so that the next Token call refreshes the token or asks for
	// a new login.
	Rejected(srv mcpdef.Server, token string)
}

// Internal limits of the HTTP upstreams.
const (
	// maxUpstreamRequest is the largest request body to a server. The
	// guest sends at most MaxRequestBody bytes, but the JSON of the
	// arguments can get longer when the go-sdk writes it again.
	maxUpstreamRequest = 32 << 20
	// maxSeenAuth is the number of auth values that an upstream keeps,
	// so that it can remove an old value from a late answer after the
	// secret or the token changed. A value of basic-password takes two.
	maxSeenAuth = 8
	// maxMethodName is the longest MCP method name in a record.
	maxMethodName = 64
)

// gatewayError is an error of the gateway for a request to a server. Its
// text holds no secret, header value or body.
type gatewayError struct {
	// state is the state of the server, or "".
	state State
	msg   string
	// base is a sentinel error that errors.Is finds, for example
	// context.Canceled, or nil.
	base error
}

func (e *gatewayError) Error() string { return e.msg }

// State implements StateError.
func (e *gatewayError) State() State { return e.state }

func (e *gatewayError) Unwrap() error { return e.base }

// Errors of the HTTP upstreams.
var (
	errSecretStore = &gatewayError{state: StateFailed,
		msg: "The MCP gateway cannot read the secret store, so it does not send the request. Check the secret store on the host."}
	errNoResultCheck = &gatewayError{state: StateFailed,
		msg: "The MCP gateway cannot read the secret store, so it cannot remove secret values from the answer. Check the secret store on the host."}
	errAnswerCompressed = &gatewayError{state: StateFailed,
		msg: "The MCP server sent a compressed answer or changed the protocol. The MCP gateway cannot remove secret values from such an answer."}
	errOtherAddress = &gatewayError{state: StateFailed,
		msg: "The MCP server sent the gateway to another address. The MCP gateway sends requests only to the scheme, host and port of the URL of the definition."}
	errRedirect = &gatewayError{state: StateFailed,
		msg: "The MCP server answered with a redirect. The MCP gateway does not follow redirects. Put the new URL in the definition."}
	errBadResult = &jsonrpc.Error{Code: jsonrpc.CodeInternalError,
		Message: "The MCP gateway cannot check the answer of the MCP server for secret values."}
	errRequestTooLarge = &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams,
		Message: fmt.Sprintf("The request to the MCP server is larger than the limit of the MCP gateway (%d bytes).", maxUpstreamRequest)}
)

// endpoint is the scheme, the host and the port of a URL.
type endpoint struct {
	scheme string
	host   string
	port   uint16
}

// endpointOf returns the endpoint of an http or https URL. The host is in
// lower case, and the port is 80 or 443 when the URL has none.
func endpointOf(u *url.URL) (endpoint, bool) {
	if u == nil {
		return endpoint{}, false
	}
	ep := endpoint{scheme: strings.ToLower(u.Scheme), host: strings.ToLower(u.Hostname())}
	switch ep.scheme {
	case "https":
		ep.port = 443
	case "http":
		ep.port = 80
	default:
		return endpoint{}, false
	}
	if ep.host == "" {
		return endpoint{}, false
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return endpoint{}, false
		}
		ep.port = uint16(n)
	}
	return ep, true
}

// hostPort returns "host:port" of the endpoint.
func (e endpoint) hostPort() string { return net.JoinHostPort(e.host, strconv.Itoa(int(e.port))) }

// credTransport is the http.RoundTripper of the HTTP upstream of one
// server in one sandbox. It adds the definition headers and the
// credentials to each request, checks the request for misused credentials,
// and scrubs each answer.
type credTransport struct {
	sb     Sandbox
	srv    mcpdef.Server
	origin endpoint
	base   http.RoundTripper
	opts   *HTTPOptions
	log    *slog.Logger

	mu sync.Mutex
	// seen are the auth values that the upstream sent, the newest last.
	seen [][]byte
}

// RoundTrip implements http.RoundTripper. A request that the gateway
// refuses gets an error that the go-sdk takes as a refused request, not as
// a broken connection. The Streamable HTTP client of the go-sdk does this
// for each error of the HTTP client, but the SSE client does not.
func (t *credTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.roundTrip(req)
	if err != nil {
		var gerr *gatewayError
		if errors.As(err, &gerr) || rpcError(err) != nil {
			return nil, fmt.Errorf("%w: %w", errRefused, err)
		}
	}
	return resp, err
}

// roundTrip sends one request to the server.
func (t *credTransport) roundTrip(req *http.Request) (*http.Response, error) {
	ep, ok := endpointOf(req.URL)
	if !ok || ep != t.origin {
		closeBody(req)
		return nil, errOtherAddress
	}
	body, hasBody, err := readBody(req.Body)
	if err != nil {
		return nil, err
	}
	method, tool := requestMethod(body)
	r := req.Clone(req.Context())
	r.Header.Del("Authorization")
	r.Header.Del("Proxy-Authorization")
	r.Header.Del("Cookie")
	for k, v := range t.srv.Headers {
		r.Header.Set(k, v)
	}
	// The gateway must get a body that it can scrub.
	r.Header.Set("Accept-Encoding", "identity")
	setBody(r, body, hasBody)

	// Each message to the server (a POST) takes one request from the rate
	// limit of the credential of the server, together with the bindings
	// of the sandbox that the request gets (all or nothing). The event
	// stream (a GET) and the end of a session (a DELETE) do not count:
	// they have no answer for the guest, and a refused event stream
	// breaks the session.
	var rate []string
	if r.Method == http.MethodPost && t.hasAuth() {
		rate = []string{credentials.MCPBindingName(t.srv.Name)}
	}
	vals, err := t.prepare(r, method, tool, rate)
	if err != nil {
		return nil, err
	}
	value, err := t.authValue(r.Context())
	if err != nil {
		closeBody(r)
		return nil, err
	}
	if value != nil {
		t.remember(t.setAuth(r, value)...)
	}
	t.log.Debug("mcp gateway: request to an MCP server", "sandbox", t.sb.Name, "server", t.srv.Key(),
		"method", method, "auth", t.authKind())

	resp, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		closeResponseBody(resp)
		return nil, t.unauthorized(value)
	}
	if r.Method == http.MethodPost && resp.Body != nil && resp.Body != http.NoBody {
		resp.Body = &limitBody{rc: resp.Body, left: MaxUpstreamAnswer}
	}
	if err := vals.Scrubber(t.secrets()...).Response(resp, t.found); err != nil {
		return nil, errAnswerCompressed
	}
	if resp.StatusCode == http.StatusSwitchingProtocols || !identityEncoding(resp.Header) {
		closeResponseBody(resp)
		return nil, errAnswerCompressed
	}
	return resp, nil
}

// prepare checks the request with the credential bindings of the sandbox
// and writes their values, as the proxy of the gateway does. It reads the
// body again after the check, so that a misused value in the body blocks
// the request before it goes out. rate are more bindings that take one
// request from their rate limits together with the bindings of the
// sandbox (see credentials.Values.PrepareRate). It returns the values that
// the scrub of the answer uses, or nil when the sandbox has no bindings.
func (t *credTransport) prepare(r *http.Request, method, tool string, rate []string) (*credentials.Values, error) {
	inj, creds := t.injector()
	if inj == nil {
		if err := t.opts.Injector.TakeRate(t.sb.Name, t.origin.hostPort(), rate...); err != nil {
			closeBody(r)
			return nil, t.rateLimited(method, tool, err)
		}
		return nil, nil
	}
	vals, err := inj.LoadContext(r.Context(), creds)
	if err != nil {
		closeBody(r)
		return nil, errSecretStore
	}
	m, err := vals.PrepareRate(r, t.origin.hostPort(), t.origin.scheme == "https", rate...)
	if err != nil {
		closeBody(r)
		var rl *credentials.RateLimitError
		if errors.As(err, &rl) {
			return nil, t.rateLimited(method, tool, rl)
		}
		return nil, &gatewayError{state: StateFailed,
			msg: "The MCP gateway cannot add the credentials of the sandbox to the request: " + cleanText(vals.Redact(err.Error()), maxErrorText)}
	}
	if m != nil {
		closeBody(r)
		return nil, t.misuse(method, tool, m)
	}
	if r.Body != nil && r.Body != http.NoBody {
		body, _, err := readBody(r.Body)
		if err != nil {
			var mu *credentials.Misuse
			if errors.As(err, &mu) {
				return nil, t.misuse(method, tool, mu)
			}
			return nil, err
		}
		setBody(r, body, true)
	}
	return vals, nil
}

// refusedError is the error of a request that the gateway did not send: it
// is over a rate limit, or it sends a credential to a host outside its
// binding. The Auditor wrote the deny record of the request, so the broker
// writes no mcp-call record: it would show an allowed call. A server cannot
// make this error, whatever code it answers with.
type refusedError struct{ err *jsonrpc.Error }

func (e *refusedError) Error() string { return e.err.Error() }
func (e *refusedError) Unwrap() error { return e.err }

// misuse records a blocked request and returns the error for the guest.
// The guest made the request, so the error is an answer to the request,
// not a state of the server.
func (t *credTransport) misuse(method, tool string, m *credentials.Misuse) error {
	t.opts.Auditor.Misuse(t.sb, t.srv, method, tool, m)
	return &refusedError{&jsonrpc.Error{Code: jsonrpc.CodeInvalidParams,
		Message: "The MCP gateway blocked the request, because it sends a credential of the sandbox to a host outside its binding (" + m.Error() + ")."}}
}

// CodeRateLimited is the JSON-RPC error of a request that the MCP gateway
// refuses, because a credential of the request is over its rate limit
// (credentials.rate_limits). The broker sends the error to the guest. The
// server stays ready.
const CodeRateLimited = -32003

// rateLimited records a request that the gateway refused because a
// credential binding is over its rate limit, and returns the error for
// the guest. The limiter of the credentials sends the alert.
func (t *credTransport) rateLimited(method, tool string, err error) error {
	var rl *credentials.RateLimitError
	if !errors.As(err, &rl) {
		return &gatewayError{state: StateFailed, msg: "The MCP gateway cannot check the rate limits of the credentials."}
	}
	t.opts.Auditor.RateLimited(t.sb, t.srv, method, tool, rl)
	return &refusedError{&jsonrpc.Error{Code: CodeRateLimited,
		Message: "The MCP gateway refused the request with the rule " + policy.RuleCredentialRateLimit + ", because " +
			cleanText(rl.Error(), maxErrorText) + "."}}
}

// RateLimited writes a deny record with the rule
// policy.RuleCredentialRateLimit for a request to a server that the HTTP
// upstream refused, because a credential binding of the request is over
// its rate limit. method and tool are the MCP method and the tool name of
// the request, or "". The guest can make such records at a high rate, so
// they are rate limited for each sandbox.
func (a *Auditor) RateLimited(sb Sandbox, srv mcpdef.Server, method, tool string, rl *credentials.RateLimitError) {
	if a == nil || a.opts.Log == nil || rl == nil {
		return
	}
	host, port := a.target(sb.Name, srv)
	r := audit.Record{
		Sandbox:   sb.Name,
		Host:      host,
		Port:      port,
		PathType:  audit.PathMCP,
		Decision:  string(policy.Deny),
		RuleID:    policy.RuleCredentialRateLimit,
		Reason:    rl.Error(),
		Kind:      audit.KindMCPCall,
		Status:    CodeRateLimited,
		MCPServer: srv.Key(),
		MCPMethod: recordName(method),
	}
	if method == "tools/call" {
		r.MCPTool = recordName(tool)
	}
	a.writeLimited(a.redact(r))
}

// injector returns the injector and the bindings of the sandbox, or nil
// when the sandbox has no bindings to check.
func (t *credTransport) injector() (*credentials.Injector, *credentials.Sandbox) {
	if t.opts.Injector == nil || t.opts.Credentials == nil {
		return nil, nil
	}
	creds := t.opts.Credentials(t.sb)
	if creds == nil {
		return nil, nil
	}
	return t.opts.Injector, creds
}

// hasAuth tells if the server has auth, so that authValue gives a value
// or an error.
func (t *credTransport) hasAuth() bool {
	return t.srv.Auth.OAuth || t.srv.Auth.Secret != ""
}

// authKind returns the kind of authentication of the server, for a log
// line.
func (t *credTransport) authKind() string {
	a := t.srv.Auth
	switch {
	case a.OAuth:
		return "oauth"
	case a.Secret == "":
		return "none"
	case a.Kind == "":
		return string(mcpdef.AuthBearer)
	}
	return string(a.Kind)
}

// authValue returns the value of auth for a request: the value of the
// secret, the OAuth access token, or nil when the server has no auth.
func (t *credTransport) authValue(ctx context.Context) ([]byte, error) {
	a := t.srv.Auth
	switch {
	case a.OAuth:
		return t.oauthToken(ctx)
	case a.Secret != "":
		return t.secretValue(a.Secret)
	}
	return nil, nil
}

// needsLogin returns the error of a server with no usable OAuth login.
func (t *credTransport) needsLogin() error {
	return &gatewayError{state: StateNeedsLogin,
		msg: fmt.Sprintf("The MCP server %s needs an OAuth login. Log in on the host with sandpit mcp login.", t.srv.Key())}
}

// oauthToken returns the OAuth access token of the server.
func (t *credTransport) oauthToken(ctx context.Context) ([]byte, error) {
	if t.opts.OAuth == nil {
		return nil, t.needsLogin()
	}
	tok, err := t.opts.OAuth.Token(ctx, t.srv.Clone())
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var serr StateError
		if errors.As(err, &serr) && serr.State() == StateNeedsLogin {
			return nil, t.needsLogin()
		}
		return nil, &gatewayError{state: StateFailed,
			msg: fmt.Sprintf("The MCP gateway cannot get the OAuth token of the MCP server %s.", t.srv.Key())}
	}
	tok = strings.TrimSpace(tok)
	if len(tok) < credentials.MinScrubLen || !httpguts.ValidHeaderFieldValue(tok) {
		return nil, t.needsLogin()
	}
	return []byte(tok), nil
}

// secretValue reads the value of a secret: from the scope of the sandbox
// first, then from the global scope or the account of the sandbox.
func (t *credTransport) secretValue(name string) ([]byte, error) {
	store := t.opts.Secrets
	missing := &gatewayError{state: StateFailed,
		msg: fmt.Sprintf("The MCP server %s needs the secret %s, which is not set. Set it on the host with sandpit secret set.", t.srv.Key(), name)}
	if store == nil {
		return nil, missing
	}
	for _, scope := range secrets.LookupScopes(store, t.sb.Name, name) {
		v, err := store.Get(scope, name)
		if errors.Is(err, secrets.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, errSecretStore
		}
		v = bytes.TrimSpace(v)
		if len(v) == 0 {
			continue
		}
		if svc, ok := credentials.LookupService(name); ok && credentials.ValueFormatOf(svc, v) != credentials.ValueText {
			return nil, &gatewayError{state: StateFailed,
				msg: fmt.Sprintf("The secret %s holds an OAuth login or an AWS key. The MCP gateway can send only a secret of one text.", name)}
		}
		if len(v) < credentials.MinScrubLen {
			return nil, &gatewayError{state: StateFailed,
				msg: fmt.Sprintf("The secret %s is shorter than %d bytes. The MCP gateway cannot remove so short a value from answers, so it does not send it.", name, credentials.MinScrubLen)}
		}
		if !httpguts.ValidHeaderFieldValue(string(v)) {
			return nil, &gatewayError{state: StateFailed,
				msg: fmt.Sprintf("The secret %s has characters that an HTTP header cannot have.", name)}
		}
		return v, nil
	}
	return nil, missing
}

// setAuth writes the value of auth into the request. It returns the forms
// of the value in the request, which the upstream removes from the
// answers: the value, and the encoded credentials of basic-password.
func (t *credTransport) setAuth(r *http.Request, value []byte) [][]byte {
	a := t.srv.Auth
	switch {
	case a.OAuth, a.Kind == "", a.Kind == mcpdef.AuthBearer:
		r.Header.Set("Authorization", "Bearer "+string(value))
	case a.Kind == mcpdef.AuthHeader:
		r.Header.Set(a.Header, string(value))
	case a.Kind == mcpdef.AuthBasicPassword:
		// The value is the password, with an empty user name.
		enc := base64.StdEncoding.EncodeToString(append([]byte(":"), value...))
		r.Header.Set("Authorization", "Basic "+enc)
		return [][]byte{value, []byte(enc)}
	}
	return [][]byte{value}
}

// unauthorized returns the error for an HTTP 401 answer of the server. The
// log line is at the debug level: the guest can repeat the request, and
// the broker logs the change of the state of the server.
func (t *credTransport) unauthorized(value []byte) error {
	a := t.srv.Auth
	t.log.Debug("mcp gateway: the MCP server refused the credentials", "sandbox", t.sb.Name, "server", t.srv.Key(),
		"auth", t.authKind())
	switch {
	case a.OAuth:
		if t.opts.OAuth != nil && value != nil {
			t.opts.OAuth.Rejected(t.srv.Clone(), string(value))
		}
		return &gatewayError{state: StateNeedsLogin,
			msg: fmt.Sprintf("The MCP server %s refused the OAuth token (HTTP 401). Log in again on the host with sandpit mcp login.", t.srv.Key())}
	case a.Secret != "":
		return &gatewayError{state: StateFailed,
			msg: fmt.Sprintf("The MCP server %s refused the value of the secret %s (HTTP 401). Check the value of the secret.", t.srv.Key(), a.Secret)}
	}
	return &gatewayError{state: StateFailed,
		msg: fmt.Sprintf("The MCP server %s needs authentication (HTTP 401). Give the definition auth.secret or auth.oauth.", t.srv.Key())}
}

// remember keeps the auth values that the upstream sent.
func (t *credTransport) remember(values ...[]byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, value := range values {
		if i := slices.IndexFunc(t.seen, func(v []byte) bool { return bytes.Equal(v, value) }); i >= 0 {
			t.seen = slices.Delete(t.seen, i, i+1)
		}
		t.seen = append(t.seen, bytes.Clone(value))
	}
	if len(t.seen) > maxSeenAuth {
		t.seen = slices.Delete(t.seen, 0, len(t.seen)-maxSeenAuth)
	}
}

// secrets returns the auth values that the upstream sent.
func (t *credTransport) secrets() [][]byte {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.seen)
}

// closeIdleConnections closes the idle connections of the RoundTripper of
// the server, if it has a CloseIdleConnections method.
func (t *credTransport) closeIdleConnections() {
	if c, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

// found tells the Auditor that an answer had a secret value.
func (t *credTransport) found() {
	t.opts.Auditor.Scrubbed(t.sb, t.srv)
}

// values returns the values of the credential bindings of the sandbox, or
// nil when the sandbox has no bindings. It reads the secret store.
func (t *credTransport) values() (*credentials.Values, error) {
	inj, creds := t.injector()
	if inj == nil {
		return nil, nil
	}
	return inj.Load(creds)
}

// scrubber returns the Scrubber of the answers: the real values of the
// bindings of the sandbox and the auth values that the upstream sent.
func (t *credTransport) scrubber() (*credentials.Scrubber, *credentials.Values, error) {
	vals, err := t.values()
	if err != nil {
		return nil, nil, err
	}
	return vals.Scrubber(t.secrets()...), vals, nil
}

// redactText removes the secret values from a text of the server, for an
// error or a progress message. It removes the auth values and the real
// values of the bindings, and the placeholders of the bindings. When it
// cannot cut a value out of the text, or when it cannot read the values,
// it returns "[redacted]".
func (t *credTransport) redactText(s string) string {
	if s == "" {
		return s
	}
	vals, err := t.values()
	if err != nil {
		return credentials.Redacted
	}
	return t.redactWith(vals, s)
}

// textRedactor returns a function that does what redactText does. It
// reads the secret store once, at its first text that is not empty, and
// not for each text. Use it for the texts of one request that can come
// at a high rate, for example progress messages. It is safe for
// concurrent use.
func (t *credTransport) textRedactor() func(string) string {
	var once sync.Once
	var vals *credentials.Values
	var err error
	return func(s string) string {
		if s == "" {
			return s
		}
		once.Do(func() { vals, err = t.values() })
		if err != nil {
			return credentials.Redacted
		}
		return t.redactWith(vals, s)
	}
}

// redactWith is redactText with the values of the bindings that the
// caller read. It uses the auth values that the upstream sent until now.
func (t *credTransport) redactWith(vals *credentials.Values, s string) string {
	seen := t.secrets()
	s = vals.Redact(vals.Scrubber(seen...).String(s))
	ls := strings.ToLower(s)
	for _, v := range seen {
		if strings.Contains(ls, strings.ToLower(string(v))) {
			return credentials.Redacted
		}
	}
	return s
}

// redactError returns an error of the server with the secret values
// removed from its text. An error of the gateway comes back as it is. A
// JSON-RPC error keeps its code and loses its data, and a refusedError stays
// one. Another error keeps
// its state and the sentinel errors that the broker tests for, but not the
// errors that it wraps, so that no text of the server stays in the chain.
func (t *credTransport) redactError(err error) error {
	if err == nil {
		return nil
	}
	var gerr *gatewayError
	if errors.As(err, &gerr) {
		return gerr
	}
	if werr := rpcError(err); werr != nil {
		out := &jsonrpc.Error{Code: werr.Code, Message: t.redactText(werr.Message)}
		if refused := (*refusedError)(nil); errors.As(err, &refused) {
			return &refusedError{out}
		}
		return out
	}
	out := &gatewayError{}
	var serr StateError
	if errors.As(err, &serr) {
		out.state = serr.State()
		out.msg = t.redactText(serr.Error())
	} else {
		out.msg = t.redactText(err.Error())
	}
	switch {
	case errors.Is(err, context.Canceled):
		out.base = context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		out.base = context.DeadlineExceeded
	case errors.Is(err, mcp.ErrConnectionClosed):
		out.base = mcp.ErrConnectionClosed
	}
	return out
}

// codeRejected is the code of the go-sdk error that marks a request that
// the HTTP client refused. The go-sdk wraps it around the error of the
// client, so it is not an answer of the server.
const codeRejected = -32005

// errRefused marks a request that the gateway refused. The go-sdk compares
// JSON-RPC errors by their code, so it takes errRefused as its own mark of
// a refused request (codeRejected): the request fails, and the connection
// stays.
var errRefused = &jsonrpc.Error{Code: codeRejected, Message: "rejected by transport"}

// maxErrorDepth limits the walk of an error chain.
const maxErrorDepth = 32

// rpcError returns the first JSON-RPC error in the chain of err, other
// than the mark of the go-sdk for a refused request. The error can be an
// answer of the server, or an answer of the gateway, such as a blocked
// request.
func rpcError(err error) *jsonrpc.Error {
	var found *jsonrpc.Error
	var walk func(e error, depth int) bool
	walk = func(e error, depth int) bool {
		if e == nil || depth > maxErrorDepth {
			return false
		}
		if w, ok := e.(*jsonrpc.Error); ok && w != nil && w.Code != codeRejected {
			found = w
			return true
		}
		switch x := e.(type) {
		case interface{ Unwrap() error }:
			return walk(x.Unwrap(), depth+1)
		case interface{ Unwrap() []error }:
			for _, c := range x.Unwrap() {
				if walk(c, depth+1) {
					return true
				}
			}
		}
		return false
	}
	walk(err, 0)
	return found
}

// redactResult returns r with each value of sc replaced in each string and
// each object key of its JSON form. It finds a value also when the server
// hid it with JSON escapes, because it looks at the decoded text. changed
// is true when it replaced a value; r itself does not change. A result
// with no value comes back as it is. An error means that the result
// cannot pass to the guest.
func redactResult[T any](r *T, sc *credentials.Scrubber) (out *T, changed bool, err error) {
	if r == nil || sc == nil {
		return r, false, nil
	}
	data, err := json.Marshal(r)
	if err != nil {
		return nil, false, errBadResult
	}
	// The encoder writes each string with the same escapes, character by
	// character, so a decoded string that holds a value holds it in the
	// HTML-safe JSON form, which the Scrubber knows.
	if !sc.ContainsBytes(data) {
		return r, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, false, errBadResult
	}
	data, err = json.Marshal(redactJSON(v, sc))
	if err != nil {
		return nil, false, errBadResult
	}
	out = new(T)
	if err := json.Unmarshal(data, out); err != nil {
		return nil, false, errBadResult
	}
	return out, true, nil
}

// redactJSON replaces the values of sc in each string and each object key
// of a decoded JSON value. When two keys become the same key, the first
// key in sorted order stays.
func redactJSON(v any, sc *credentials.Scrubber) any {
	switch x := v.(type) {
	case string:
		return sc.String(x)
	case []any:
		for i := range x {
			x[i] = redactJSON(x[i], sc)
		}
		return x
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(x))
		for _, k := range keys {
			nk := sc.String(k)
			if _, dup := out[nk]; dup {
				continue
			}
			out[nk] = redactJSON(x[k], sc)
		}
		return out
	}
	return v
}

// requestMethod returns the MCP method of a JSON-RPC request body, and the
// tool name of a tools/call request, for a record. It returns "" for a
// body that is not one request, and for names that are not valid.
func requestMethod(body []byte) (method, tool string) {
	if len(body) == 0 {
		return "", ""
	}
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil || !validMethod(msg.Method) {
		return "", ""
	}
	if msg.Method == "tools/call" && validName(msg.Params.Name) {
		tool = msg.Params.Name
	}
	return msg.Method, tool
}

// validMethod tells if s looks like an MCP method name: 1 to
// maxMethodName ASCII letters, digits, "/", "_", "." and "-".
func validMethod(s string) bool {
	if s == "" || len(s) > maxMethodName {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '/', c == '_', c == '.', c == '-':
		default:
			return false
		}
	}
	return true
}

// readBody reads and closes a request body of at most maxUpstreamRequest
// bytes. hasBody is false for no body.
func readBody(rc io.ReadCloser) (body []byte, hasBody bool, err error) {
	if rc == nil || rc == http.NoBody {
		return nil, false, nil
	}
	defer rc.Close()
	body, err = io.ReadAll(io.LimitReader(rc, maxUpstreamRequest+1))
	if err != nil {
		return nil, true, err
	}
	if len(body) > maxUpstreamRequest {
		return nil, true, errRequestTooLarge
	}
	return body, true, nil
}

// setBody gives the request a body in memory, with a known length and no
// trailer.
func setBody(r *http.Request, body []byte, hasBody bool) {
	r.TransferEncoding, r.Trailer = nil, nil
	if !hasBody {
		r.Body, r.GetBody, r.ContentLength = nil, nil, 0
		return
	}
	r.ContentLength = int64(len(body))
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }
}

// closeBody closes the body of a request that does not go out.
func closeBody(r *http.Request) {
	if r.Body != nil && r.Body != http.NoBody {
		_ = r.Body.Close()
	}
}

// closeResponseBody closes the body of an answer that the caller does not
// get.
func closeResponseBody(resp *http.Response) {
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
}

// identityEncoding tells if an answer has no content coding, or only the
// identity coding.
func identityEncoding(h http.Header) bool {
	for _, v := range h.Values("Content-Encoding") {
		for _, c := range strings.Split(v, ",") {
			if c = strings.TrimSpace(c); c != "" && !strings.EqualFold(c, "identity") {
				return false
			}
		}
	}
	return true
}

// errAnswerTooLarge is the read error of an answer over MaxUpstreamAnswer.
var errAnswerTooLarge = fmt.Errorf("the answer of the MCP server is larger than the limit of the MCP gateway (%d bytes)", MaxUpstreamAnswer)

// limitBody fails the read of an answer body after left bytes.
type limitBody struct {
	rc   io.ReadCloser
	left int64
}

func (b *limitBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.left <= 0 {
		// Look for one more byte: the body can end exactly at the limit.
		var one [1]byte
		n, err := b.rc.Read(one[:])
		if n > 0 {
			return 0, errAnswerTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	return n, err
}

func (b *limitBody) Close() error { return b.rc.Close() }
