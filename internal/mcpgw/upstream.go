package mcpgw

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Limits of the HTTP upstreams. A server is untrusted, so the upstream
// limits the size of what it reads.
const (
	// MaxUpstreamEvent is the largest server-sent event from a server,
	// in bytes.
	MaxUpstreamEvent = 8 << 20
	// MaxUpstreamAnswer is the largest body of the answer to one request
	// to a server, in bytes. An event stream that stays open (the stream
	// of a TransportSSE server, of HTTPOptions.StandaloneSSE or of a guest
	// session) has no total limit, but each of its events has the limit
	// MaxUpstreamEvent.
	MaxUpstreamAnswer = 64 << 20
)

// upstreamRetries is the number of times that the Streamable HTTP client
// connects again to a stream of a server that stopped.
const upstreamRetries = 2

// HTTPOptions configure the upstreams of the remote servers (TransportHTTP
// and TransportSSE). See the comment at the top of auth.go for the
// credentials.
type HTTPOptions struct {
	// Transport returns the http.RoundTripper of the requests of a
	// sandbox to a server. The daemon gives the transport of the gateway
	// of the sandbox, which checks the network policy and audits each
	// connection. The RoundTripper must not add credentials. The upstream
	// never follows a redirect. When the upstream closes, it calls the
	// CloseIdleConnections method of the RoundTripper, if it has one.
	// Nil, or a nil RoundTripper, fails the server.
	Transport func(sb Sandbox, srv mcpdef.Server) (http.RoundTripper, error)
	// Secrets is the secret store of the host. The upstream reads the
	// value of auth.secret from it for each request.
	Secrets secrets.Store
	// Injector checks each request with the credential bindings of the
	// sandbox and writes their values, as the proxy of the gateway does.
	// Nil, or a nil Credentials, skips the bindings.
	Injector *credentials.Injector
	// Credentials returns the credential bindings of a sandbox, or nil.
	// The upstream calls it for each request.
	Credentials func(sb Sandbox) *credentials.Sandbox
	// OAuth gives the access tokens of the servers with auth.oauth. With
	// nil, such a server needs a login (StateNeedsLogin).
	OAuth OAuthTokens
	// Auditor gets the credential-misuse records and alerts. Nil drops
	// them.
	Auditor *Auditor
	// Logger gets debug lines about the requests, with no header value
	// and no body. Nil means no log.
	Logger *slog.Logger
	// StandaloneSSE keeps the event stream of a Streamable HTTP server
	// open between requests, so that the server can send notifications.
	// The stateless broker does not use them, so the default is off.
	StandaloneSSE bool
	// NewSession makes the session of an upstream from the connect
	// function of the transport. Nil means NewSessionUpstream.
	NewSession func(connect func(ctx context.Context) (mcp.Transport, error)) Upstream
}

// NewHTTPUpstream returns the Upstream of a remote server for a sandbox. It
// connects at the first request. Its requests go through the RoundTripper
// of HTTPOptions.Transport, with the definition headers and the
// credentials of the server. It removes the secret values from each
// result and each error text of the server before it returns them.
func NewHTTPUpstream(sb Sandbox, srv mcpdef.Server, opts HTTPOptions) (Upstream, error) {
	if !srv.Transport.Remote() {
		return nil, errors.New("the MCP server is not a remote server")
	}
	u, err := url.Parse(srv.URL)
	if err != nil {
		return nil, errors.New("the URL of the MCP server is not valid")
	}
	origin, ok := endpointOf(u)
	if !ok || u.User != nil {
		return nil, errors.New("the URL of the MCP server is not valid")
	}
	if opts.Transport == nil {
		return nil, &gatewayError{state: StateFailed, msg: "The MCP gateway has no network path to remote MCP servers."}
	}
	base, err := opts.Transport(sb, srv.Clone())
	if err != nil {
		return nil, err
	}
	if base == nil {
		return nil, &gatewayError{state: StateFailed, msg: "The MCP gateway has no network path to remote MCP servers."}
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	tr := &credTransport{
		sb:     Sandbox{ID: sb.ID, Name: sb.Name, Agent: sb.Agent},
		srv:    srv.Clone(),
		origin: origin,
		base:   base,
		opts:   &opts,
		log:    log,
	}
	client := &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
	}
	endpoint := srv.URL
	transport := srv.Transport
	connect := func(ctx context.Context) (mcp.Transport, error) {
		if transport == mcpdef.TransportSSE {
			return &mcp.SSEClientTransport{Endpoint: endpoint, HTTPClient: client, MaxEventSize: MaxUpstreamEvent}, nil
		}
		// The upstream of a guest session keeps the event stream open, so
		// that the guest gets the notifications of the server.
		standalone := opts.StandaloneSSE || SessionHooksFrom(ctx) != nil
		return &mcp.StreamableClientTransport{
			Endpoint:             endpoint,
			HTTPClient:           client,
			MaxRetries:           upstreamRetries,
			DisableStandaloneSSE: !standalone,
			MaxEventSize:         MaxUpstreamEvent,
		}, nil
	}
	var inner Upstream
	if opts.NewSession != nil {
		inner = opts.NewSession(connect)
	}
	if inner == nil {
		inner = NewSessionUpstream(connect)
	}
	return &httpUpstream{inner: inner, tr: tr}, nil
}

// httpUpstream is the Upstream of a remote server. It removes the secret
// values from the results, the errors and the progress messages of its
// session.
type httpUpstream struct {
	inner Upstream
	tr    *credTransport
}

// Unwrap returns the session of the upstream.
func (u *httpUpstream) Unwrap() Upstream { return u.inner }

// checked removes the secret values from a result or an error of the
// server.
func checked[T any](u *httpUpstream, r *T, err error) (*T, error) {
	if err != nil {
		return nil, u.tr.redactError(err)
	}
	sc, _, err := u.tr.scrubber()
	if err != nil {
		return nil, errNoResultCheck
	}
	out, changed, err := redactResult(r, sc)
	if err != nil {
		return nil, err
	}
	if changed {
		u.tr.found()
	}
	return out, nil
}

// hooks returns ctx with SessionHooks that remove the secret values from
// the requests of the server to the guest, when ctx has hooks.
func (u *httpUpstream) hooks(ctx context.Context) context.Context {
	return redactHooks(ctx, u.tr.textRedactor)
}

// progress returns ctx with a progress function that removes the secret
// values from the messages of the server. A server can send progress
// notifications at a high rate, so the function reads the secret store
// once for each request, not for each message.
func (u *httpUpstream) progress(ctx context.Context) context.Context {
	f := ProgressFunc(ctx)
	if f == nil {
		return ctx
	}
	redact := u.tr.textRedactor()
	return context.WithValue(ctx, progressKey{}, func(progress, total float64, message string) {
		f(progress, total, redact(message))
	})
}

// ListTools implements Upstream.
func (u *httpUpstream) ListTools(ctx context.Context, cursor string) (*mcp.ListToolsResult, error) {
	r, err := u.inner.ListTools(u.hooks(ctx), cursor)
	return checked(u, r, err)
}

// CallTool implements Upstream.
func (u *httpUpstream) CallTool(ctx context.Context, params *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	r, err := u.inner.CallTool(u.hooks(u.progress(ctx)), params)
	return checked(u, r, err)
}

// ListPrompts implements Upstream.
func (u *httpUpstream) ListPrompts(ctx context.Context, cursor string) (*mcp.ListPromptsResult, error) {
	r, err := u.inner.ListPrompts(u.hooks(ctx), cursor)
	return checked(u, r, err)
}

// GetPrompt implements Upstream.
func (u *httpUpstream) GetPrompt(ctx context.Context, params *mcp.GetPromptParams) (*mcp.GetPromptResult, error) {
	r, err := u.inner.GetPrompt(u.hooks(u.progress(ctx)), params)
	return checked(u, r, err)
}

// ListResources implements Upstream.
func (u *httpUpstream) ListResources(ctx context.Context, cursor string) (*mcp.ListResourcesResult, error) {
	r, err := u.inner.ListResources(u.hooks(ctx), cursor)
	return checked(u, r, err)
}

// ListResourceTemplates implements Upstream.
func (u *httpUpstream) ListResourceTemplates(ctx context.Context, cursor string) (*mcp.ListResourceTemplatesResult, error) {
	r, err := u.inner.ListResourceTemplates(u.hooks(ctx), cursor)
	return checked(u, r, err)
}

// ReadResource implements Upstream.
func (u *httpUpstream) ReadResource(ctx context.Context, params *mcp.ReadResourceParams) (*mcp.ReadResourceResult, error) {
	r, err := u.inner.ReadResource(u.hooks(u.progress(ctx)), params)
	return checked(u, r, err)
}

// Close implements Upstream. It closes the session, and then the idle
// connections of the RoundTripper of the server, so that a closed
// upstream does not keep connections open.
func (u *httpUpstream) Close() error {
	err := u.inner.Close()
	u.tr.closeIdleConnections()
	return err
}
