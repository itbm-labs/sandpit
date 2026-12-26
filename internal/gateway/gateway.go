// Package gateway is the egress proxy of the daemon. It is the only network
// path out of a sandbox.
//
// The jailed helper of each sandbox ends each guest TCP connection in its
// user-space network stack and sends the stream to the gateway with the
// destination IP address and port (see package helperproto). DNS queries
// come the same way. For each stream, the gateway:
//
//  1. Finds the host name. On the proxy port (gateway.sandpit.internal:3128)
//     it reads the CONNECT line or the absolute URL and Host header (path
//     type "forward"). On the transparent path it reads the TLS SNI or the
//     HTTP Host header ("transparent"). If it finds neither, it uses the DNS
//     map of the sandbox ("tcp"). When the first bytes are TLS or HTTP, the
//     stream never goes out as raw TCP: a ClientHello that is not complete
//     in time is denied, and an HTTP stream is served as HTTP.
//  2. Asks the policy engine for a decision. For "ask" it holds the
//     connection and asks the approvals manager.
//  3. For an allowed stream, it dials the upstream through the host network,
//     and through the upstream proxy if there is one. When the host name is
//     known, it resolves the name on the host and dials one of the results,
//     never the address that the guest chose, and it checks each address
//     against the private address block (this stops DNS rebinding). With
//     only an IP address, it dials that address. With an upstream proxy,
//     the gateway also resolves and checks the name first, and refuses a
//     name that does not resolve on the host. It sends CONNECT with the
//     checked address for TLS and raw TCP, and sends plain HTTP requests in
//     absolute form.
//  4. Decrypts TLS only for hosts that have a credential binding or an HTTP
//     rule ("intercepted"). It then serves HTTP/1.1 and HTTP/2 to the guest,
//     checks HTTP rules for each request, injects credentials, blocks
//     credential misuse and scrubs secrets from responses. All other TLS
//     stays end to end between the guest and the server.
//  5. Writes an audit record for each decision.
//
// OAuth endpoints: with Options.OAuth, the gateway gives the token, revoke
// and blocked endpoints of the OAuth provider of each credential service
// that the sandbox binds to the OAuth endpoints (see package oauth), after
// the credential check of the request and before the response scrub. The
// injector makes these hosts bound also when the binding has no secret, so
// the gateway decrypts TLS for the first login of an agent. A guest login
// then gives the guest placeholders, a refresh is answered on the host, and
// a request that would make a real credential for the guest gets an error
// answer with an audit record of the rule policy.RuleOAuthBlocked.
//
// DNS: the gateway answers all queries. In balanced and deny-all mode, it
// resolves only names that an allow rule can match, or that a decision
// hook allows at the DNS phase (policy.Engine.DecideDNS), and answers
// NXDOMAIN for other names. When approvals are on, a name that no
// allow rule can match gets a placeholder address in 198.18.0.0/15, and the
// gateway does not send the name to the DNS servers of the host. A
// connection to a placeholder address uses the name, and the gateway
// resolves the name only when the connection is allowed. A name that
// resolves to a loopback address of the host, which an IP rule opens, also
// gets a placeholder address. localhost names get
// NXDOMAIN with policy.RulePrivateAddress. The gateway gives only IPv4
// addresses, because the guest has no IPv6 route; an AAAA query for an
// allowed name gets an empty answer. It records each address in the DNS map
// of the sandbox. For a name that a rule or the preset allows, it also
// answers SRV, TXT, MX and CNAME queries, with limits (see RecordResolver);
// a rule for a host also covers its SRV names (_service._proto.HOST). All
// other types get an empty answer. gateway.sandpit.internal and
// host.sandpit.internal resolve to netconf.GatewayIP and
// netconf.HostServicesIP, and registry.sandpit.internal and
// mcp.sandpit.internal resolve to netconf.GatewayIP.
//
// UDP and ICMP: the network stack of the helper drops all UDP packets other
// than DNS and all ICMP packets. It reports each destination with a "drop"
// stream, and the gateway writes a denied record for it (path type "udp" or
// "icmp").
//
// Usage: with Options.Usage, the gateway counts the tokens of the requests
// to model APIs that it can read (see package usage and usage.go). The bytes
// of an answer go to the guest at once and with no change. A sandbox that
// used its budget gets an error in the format of the API, with an audit
// record of the rule policy.RuleUsageBudget.
//
// Host services: a connection to netconf.HostServicesIP:PORT goes to
// localhost:PORT on the host only when a rule allows
// host.sandpit.internal:PORT. The names of netconf.HostAliases are aliases
// of host.sandpit.internal: the gateway uses only the canonical name.
//
// Registry mirror: with Options.Mirror, the gateway serves the registry
// mirror (see package mirror) with plain HTTP/1.1 at
// registry.sandpit.internal:5000 (netconf.MirrorName and
// netconf.MirrorPort). The name resolves to netconf.GatewayIP. An
// absolute-form request and a CONNECT tunnel for the name on the forward
// proxy go to the mirror too. For each request of the mirror to a
// registry, also for each redirect and each token request, the gateway
// asks the policy of the sandbox for the host and the port (path type
// "mirror"), and checks the HTTP rules of the host. A host that the policy
// refuses makes the mirror answer 403 DENIED. The gateway dials the
// registry as it dials other upstreams (dialUpstream), but never adds
// credentials: the mirror adds the registry credentials of the host user
// itself. The gateway writes one audit record for each guest request. A
// request that the mirror answered with no request to a registry has the
// rule ID "builtin:mirror", and the rate limit of denied records applies
// to it. With no mirror, or for a sandbox with Sandbox.NoMirror, a
// connection to the mirror is denied with policy.RuleGateway.
//
// MCP gateway: with Gateway.SetMCP, the gateway serves the MCP gateway of
// the sandbox (see package mcpgw) with plain HTTP/1.1 at
// mcp.sandpit.internal:8811 (netconf.MCPName and netconf.MCPPort). The
// name resolves to netconf.GatewayIP. An absolute-form request and a
// CONNECT tunnel for the name on the forward proxy go to the MCP gateway
// too. With no MCP gateway, or for a sandbox with Sandbox.NoMCP, a
// connection to it is denied with policy.RuleGateway. The handler of the
// MCP gateway checks the token of the sandbox (Sandbox.MCPToken).
//
// Upstream transport: Gateway.UpstreamTransport returns an
// http.RoundTripper for the requests that the daemon sends for a sandbox,
// for example the requests of the MCP gateway to a remote MCP server. The
// policy of the sandbox decides each request, with the path type that the
// caller gives (audit.PathMCP for the MCP gateway). An ImplicitAllow can
// allow a host that no rule matches, for example the host of an approved
// MCP server definition; a deny rule, a built-in block, the private
// address block and the organisation policy still win. The transport
// dials as the other paths do (dialUpstream), never adds credentials and
// never follows a redirect. The gateway writes one audit record for each
// upstream connection and for each denied request, with no path.
//
// Published ports: a published port forwards a host address into a
// sandbox. The gateway refuses each upstream connection to the host
// address of a published port (Options.PublishedPorts), with the rule ID
// policy.RulePublishedPort, so that there is no route between sandboxes.
// The check applies at the dial to host.sandpit.internal (127.0.0.1 on
// the host), to an IP address, to each address of a host name, and to
// each address of a name that goes to the upstream proxy. An allow rule
// cannot open a published port. A name with other addresses goes to an
// address that is not published.
//
// The daemon API: the gateway refuses each upstream connection to the
// address of the TLS listener and of the HTTP listener of the daemon
// (Options.ReservedPort), with the rule ID policy.RuleDaemonAPI. The check
// applies on the same paths as the check for published ports. No rule can
// open a listener, so a sandbox cannot send requests to the daemon, also
// with a stolen client certificate or a stolen token.
//
// UDP and ICMP: UDP other than DNS and all ICMP never reach the gateway.
// The helper drops them and counts them. QUIC clients then use TCP.
//
// The sandbox network: a TCP connection to netconf.GatewayIP on a port
// other than netconf.ProxyPort and (with the service on) netconf.MirrorPort
// and netconf.MCPPort, or to another address of netconf.GuestPrefix, is
// denied with the rule ID policy.RuleGateway.
//
// Limits: each sandbox can have at most MaxStreams streams and MaxStreams
// upstream connections at a time. The gateway closes extra streams and
// refuses extra upstream connections, and writes audit records for them.
// A stream that the gateway closed keeps a place until the helper ends it
// (see helperproto.FeatureHalfClose), and the gateway reads and drops its
// data until then; at most MaxStreams such streams wait, over the streams
// that the gateway handles. A response or a half-closed spliced connection
// ends when one write to the guest waits for 5 minutes. The upstream
// HTTP/2 transport takes at most 1 MiB for each stream and 2 MiB for each
// connection that the guest has not read.
// It limits the rate of the DNS records and of the records of denied
// connections and requests of each sandbox, and writes a summary record
// that counts the records that it did not write. All data from the guest is
// untrusted: the gateway limits the size of request heads, sets read
// deadlines and never logs a header value or a secret.
package gateway

import (
	"context"
	"crypto/x509"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync/atomic"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/ca"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/mirror"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Sandbox is what the gateway needs to know about one sandbox.
type Sandbox struct {
	ID   string
	Name string
	// Creds are the credential bindings at the start of the sandbox. Nil
	// means no bindings. SetCreds replaces them in a running sandbox.
	Creds *credentials.Sandbox
	// ProcessLookup finds the guest process that owns a TCP source port, for
	// approval prompts. It can be nil.
	ProcessLookup func(ctx context.Context, srcPort uint16) *approvals.ProcessInfo
	// NoMirror turns the registry mirror off for this sandbox, also when
	// Options.Mirror is set. The gateway then denies connections to the
	// mirror with policy.RuleGateway, as with no mirror. The sandbox
	// manager sets it when mirror.enabled was off at the start of the
	// sandbox.
	NoMirror bool
	// LocalImages tells if the registry mirror answers from the template
	// store of the host first (mirror.Mirror.BuilderHandler). The sandbox
	// manager gives true for a builder sandbox. The gateway calls it for
	// each request, because a builder can become an ordinary sandbox. Nil
	// means false.
	LocalImages func() bool
	// NoMCP turns the MCP gateway off for this sandbox, also when
	// Gateway.SetMCP gave a handler. The gateway then denies connections
	// to mcp.sandpit.internal:8811 with policy.RuleGateway. The sandbox
	// manager sets it for a sandbox that starts with the MCP gateway off,
	// and for an MCP helper sandbox.
	NoMCP bool
	// Agent is the agent of the sandbox. The MCP gateway uses it: a
	// server definition with a list of agents applies only to these
	// agents.
	Agent string
	// MCPToken is the token that the guest sends to the MCP gateway in the
	// Authorization header (MCP_SENTINEL_TOKEN_NAME in the guest). The
	// handler of the MCP gateway checks it. The gateway never logs it and
	// never puts it in an audit record.
	MCPToken string
	// Traffic counts the bytes of all connections of the sandbox. Nil
	// means that nobody needs the count.
	Traffic *Traffic

	// creds are the bindings of SetCreds, or nil.
	creds atomic.Pointer[credentials.Sandbox]
}

// Traffic counts the bytes between a sandbox and the gateway: the data of
// its TCP connections, its UDP flows and its DNS queries. It is safe for
// concurrent use.
type Traffic struct{ received, sent atomic.Int64 }

// Received returns the bytes that the sandbox received.
func (t *Traffic) Received() int64 { return t.received.Load() }

// Sent returns the bytes that the sandbox sent.
func (t *Traffic) Sent() int64 { return t.sent.Load() }

// Add adds bytes to the counters. The gateway calls it. Tests use it too.
func (t *Traffic) Add(received, sent int64) {
	t.received.Add(received)
	t.sent.Add(sent)
}

// SetCreds gives the sandbox other credential bindings while the gateway
// serves it, for example after a new custom secret. A connection uses the
// bindings of its start, so the new bindings apply to the connections that
// start later. The caller must not change c after the call.
func (sb *Sandbox) SetCreds(c *credentials.Sandbox) { sb.creds.Store(c) }

// CurrentCreds returns the bindings of SetCreds, or Creds before the first
// SetCreds.
func (sb *Sandbox) CurrentCreds() *credentials.Sandbox {
	if c := sb.creds.Load(); c != nil {
		return c
	}
	return sb.Creds
}

// String names the sandbox. It holds no token, so that a format verb
// cannot print Sandbox.MCPToken.
func (sb *Sandbox) String() string {
	if sb == nil {
		return "sandbox <nil>"
	}
	return "sandbox " + sb.Name
}

// GoString is String for the %#v verb, which does not use String.
func (sb *Sandbox) GoString() string { return sb.String() }

// LogValue gives the ID and the name of the sandbox to a log line, and
// never Sandbox.MCPToken.
func (sb *Sandbox) LogValue() slog.Value {
	if sb == nil {
		return slog.StringValue("")
	}
	return slog.GroupValue(slog.String("id", sb.ID), slog.String("name", sb.Name))
}

// Resolver resolves host names on the host. *net.Resolver satisfies it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// PortLookup finds the published ports of the sandboxes.
// *portfwd.Registry satisfies it.
type PortLookup interface {
	// Lookup reports whether ip and port is the host address of a
	// published port, and returns the name of its sandbox. A port of a
	// stopped sandbox and a port in the state failed also count, because
	// the address stays reserved for that sandbox.
	Lookup(ip netip.Addr, port uint16) (string, bool)
}

// OAuthEndpoints handle the OAuth endpoints of the providers of the
// credential services that a sandbox binds. *oauth.Proxy satisfies it.
// The methods must be safe for concurrent use.
type OAuthEndpoints interface {
	// Match tells if the request goes to an OAuth endpoint that RoundTrip
	// handles. host is the host of the request with its port.
	Match(sb *oauth.Sandbox, host string, r *http.Request) bool
	// RoundTrip handles a request that Match accepts. next sends a
	// request upstream, as the gateway sends other requests. A
	// *oauth.BlockedError makes the gateway answer with its status and
	// body, and write an audit record of the rule
	// policy.RuleOAuthBlocked.
	RoundTrip(r *http.Request, sb *oauth.Sandbox, host string, next func(*http.Request) (*http.Response, error)) (*http.Response, error)
}

// Options configure a Gateway.
type Options struct {
	Policy    *policy.Engine
	Approvals *approvals.Manager
	Audit     *audit.Log
	Bus       *events.Bus
	Injector  *credentials.Injector
	CA        *ca.CA
	// Resolver resolves names on the host. Nil means net.DefaultResolver.
	// It can also be a RecordResolver.
	Resolver Resolver
	// Dial dials an upstream address "ip:port". Nil means a net.Dialer with
	// a 15 s timeout. Tests replace it.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// UpstreamProxy returns the proxy for an upstream URL, as
	// http.Transport.Proxy does. Nil means no upstream proxy. The daemon sets
	// it from settings or from the environment of the daemon.
	UpstreamProxy func(*url.URL) (*url.URL, error)
	// UpstreamProxyResolves tells if the upstream proxy resolves a name that
	// the host cannot resolve and that an allow rule names. The gateway then
	// cannot check the addresses of the name. Nil means false: the gateway
	// refuses the name.
	UpstreamProxyResolves func() bool
	// UpstreamRootCAs verify upstream TLS. Nil means the system roots.
	UpstreamRootCAs *x509.CertPool
	// HostServiceDial dials localhost:port on the host for
	// host.sandpit.internal. Nil means a dial to 127.0.0.1.
	HostServiceDial func(ctx context.Context, port uint16) (net.Conn, error)
	// PublishedPorts finds the published ports of all sandboxes. The
	// gateway refuses a connection to the host address of a published
	// port. For host.sandpit.internal, it checks 127.0.0.1. Nil turns the
	// check off.
	PublishedPorts PortLookup
	// ReservedPort tells if a connection to ip and port goes to the TLS
	// listener or the HTTP listener of the daemon. The gateway refuses
	// such a connection with the rule ID policy.RuleDaemonAPI, also when a
	// rule allows the address. For host.sandpit.internal, it checks
	// 127.0.0.1. Nil turns the check off.
	ReservedPort func(ip netip.Addr, port uint16) bool
	// OAuth handles the OAuth endpoints in the requests that the gateway
	// decrypts. Nil sends these requests upstream as other requests. The
	// gateway gives OAuth only TLS requests of a sandbox with credential
	// bindings, so it needs Injector.
	OAuth OAuthEndpoints
	// Mirror is the registry mirror that the gateway serves at
	// netconf.MirrorName:netconf.MirrorPort. Nil turns the mirror off: the
	// gateway then denies connections to it with policy.RuleGateway.
	Mirror *mirror.Mirror
	// Usage counts the tokens of the model APIs, and refuses requests of a
	// sandbox that used its budget. Nil counts nothing.
	Usage  UsageMeter
	Logger *slog.Logger
}

// Gateway is the egress proxy. It is safe for concurrent use.
type Gateway struct{ impl *gw }

// New returns a gateway.
func New(opts Options) (*Gateway, error) { return newGateway(opts) }

// Serve handles all streams of one helper session until the session ends or
// ctx ends. It returns nil when the session ends normally.
func (g *Gateway) Serve(ctx context.Context, sb *Sandbox, sess *helperproto.Session) error {
	return g.impl.serve(ctx, sb, sess)
}

// HandleStream handles one stream. Serve calls it for each stream; tests
// call it directly.
func (g *Gateway) HandleStream(ctx context.Context, sb *Sandbox, h helperproto.StreamHeader, conn net.Conn) {
	g.impl.handleStream(ctx, sb, h, conn)
}

// Connections returns the open connections of a sandbox, or of all sandboxes
// when sandbox is empty, oldest first: the connections and the HTTP requests
// that the gateway allowed and that did not end yet. The audit log has them
// after their end. Each record has the start as its time, and the bytes and
// the duration until now. A TLS connection that the gateway decrypts is in
// the list, and also each of its requests that runs. For each sandbox, the
// list has at most MaxOpenListed connections.
func (g *Gateway) Connections(sandbox string) []audit.Record { return g.impl.connections(sandbox) }

// Forget drops the DNS map of a sandbox.
func (g *Gateway) Forget(sandboxID string) { g.impl.forget(sandboxID) }

// FlushRecords writes the records, and sends the alerts, that the gateway only
// counted until now because of the limits of a sandbox. Call it when the
// daemon stops, before it closes the audit log and the event bus.
func (g *Gateway) FlushRecords() { g.impl.flushRecords() }

// BlockedPage is the HTTP status and body for a blocked forward-proxy or
// plain HTTP request. The body starts with "Blocked by Sandpit policy". The
// gateway itself also gives the port, the method, the path and the sandbox of
// the request, so its pages have a complete command.
func BlockedPage(host, ruleID, reason string) (int, http.Header, []byte) {
	return blockedPage(block{host: host, ruleID: ruleID, reason: reason})
}
