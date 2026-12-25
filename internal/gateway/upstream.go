package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// The upstream transport.
//
// A part of the daemon that sends requests to the network for a sandbox,
// such as the MCP gateway (package mcpgw), sends them through an
// UpstreamTransport. The requests then get the network policy of the
// sandbox, as the requests of the guest do:
//
//  1. The policy engine decides each request at PhaseHTTP, with the host,
//     the port, the method and the path, so that the HTTP rules of the host
//     apply.
//  2. When no rule matches the host (the default of the preset, or the
//     default deny of the kits of the sandbox), the ImplicitAllow of the
//     transport can allow it. The HTTP allow rules of the host still
//     narrow such an allow. A decision that is explicit never changes: a
//     deny rule, a rule of the organisation policy (also its closed mode),
//     a decision hook, and the built-in blocks of the private addresses,
//     the sandbox network and host services win. Another "ask" goes to the
//     approvals manager; an approval for one connection lasts for the life
//     of the transport.
//  3. The transport dials with dialUpstream: the addresses of a name are
//     resolved on the host and checked (IP and CIDR deny rules, the private
//     address block, published ports), and the upstream proxy, the
//     upstream connection limit of the sandbox and Options.UpstreamRootCAs
//     apply. Before each request, it closes the idle connections to an
//     address that the policy no longer allows.
//  4. It writes one audit record for each upstream connection, when the
//     connection closes, with the bytes and the duration, and one record
//     for each denied request. The rate limit of denied records applies.
//
// The transport never adds credentials, never follows a redirect (an
// http.RoundTripper does not) and never puts a header value or a body in
// a record, a log line or an error. The path of a request can hold a value
// that the user does not want to show (the URL of an MCP server
// definition can have a key in its path), so no record, log line or error
// has the path either.

// ImplicitAllow tells if a host and a port that no rule matches get an
// allow for the requests of an UpstreamTransport, and returns the rule ID
// of that allow. host is in lower case with no trailing dot, or the
// canonical text of an IP address. The MCP gateway gives the host and the
// port of the URL of an approved server definition, with the rule ID
// "mcp:<scope>/<name>". The function must be safe for concurrent use.
type ImplicitAllow func(host string, port uint16) (ruleID string, ok bool)

// UpstreamDenied is the error of a request of an UpstreamTransport that the
// policy of the sandbox does not allow, or that the gateway cannot dial
// for a reason of the policy (for example a name that resolves only to
// private addresses). Its text names the host, the port, the rule and the
// reason, and never the path, a header value or a body.
type UpstreamDenied struct {
	Host     string
	Port     uint16
	Decision policy.Decision
}

func (e *UpstreamDenied) Error() string {
	return fmt.Sprintf("Blocked by Sandpit policy: %s (rule %s). %s",
		net.JoinHostPort(e.Host, strconv.Itoa(int(e.Port))), e.Decision.RuleID, e.Decision.Reason)
}

// UpstreamTransport is an http.RoundTripper for the requests that the
// daemon sends for one sandbox. Gateway.UpstreamTransport makes it. It is
// safe for concurrent use.
type UpstreamTransport struct {
	g        *gw
	sb       *Sandbox
	pt       audit.PathType
	implicit ImplicitAllow
	tr       *http.Transport
	log      *slog.Logger

	mu sync.Mutex
	// once holds the destinations that the user allowed one time.
	once map[string]bool
	// dialled holds, for each "host:port", the addresses of the
	// connections that the transport opened. They can be in its pool.
	dialled map[string][]netip.Addr
}

// maxUpstreamOnce limits UpstreamTransport.once. Over the limit, the
// transport forgets the approvals for one connection, and asks again.
const maxUpstreamOnce = 64

// UpstreamTransport returns an http.RoundTripper that sends requests for
// the sandbox sb through the policy of the sandbox (see the comment at the
// top of upstream.go). pt is the path type of its audit records and
// approvals; empty means audit.PathMCP. implicit can be nil. Call
// CloseIdleConnections when the transport is no longer used.
func (g *Gateway) UpstreamTransport(sb *Sandbox, pt audit.PathType, implicit ImplicitAllow) *UpstreamTransport {
	return g.impl.upstreamTransport(sb, pt, implicit)
}

func (g *gw) upstreamTransport(sb *Sandbox, pt audit.PathType, implicit ImplicitAllow) *UpstreamTransport {
	if pt == "" {
		pt = audit.PathMCP
	}
	t := &UpstreamTransport{g: g, sb: sb, pt: pt, implicit: implicit, log: g.log}
	if sb != nil {
		t.log = g.log.With("sandbox", sb.Name)
	}
	t.tr = &http.Transport{
		Proxy:                 t.proxy,
		DialContext:           t.dial,
		TLSClientConfig:       &tls.Config{RootCAs: g.opts.UpstreamRootCAs, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          maxIdleConns,
		MaxIdleConnsPerHost:   maxIdleConnsPerHost,
		MaxConnsPerHost:       maxConnsPerHost,
		IdleConnTimeout:       idleConnTimeout,
		TLSHandshakeTimeout:   15 * time.Second,
		ExpectContinueTimeout: time.Second,
		// A tool call can take minutes, so there is no response header
		// timeout. The caller limits the time with the request context.
		MaxResponseHeaderBytes: 1 << 20,
		HTTP2: &http.HTTP2Config{
			MaxReceiveBufferPerStream:     upstreamStreamBuffer,
			MaxReceiveBufferPerConnection: upstreamConnBuffer,
		},
	}
	return t
}

// CloseIdleConnections closes the idle upstream connections of the
// transport. Their audit records are written then.
func (t *UpstreamTransport) CloseIdleConnections() { t.tr.CloseIdleConnections() }

// upstreamReq is the state of one request of an UpstreamTransport. The
// request context carries it to the dial and proxy functions.
type upstreamReq struct {
	u *upstream
	// proxy is the upstream proxy for a plain HTTP request that goes to
	// the proxy in absolute form, and proxyAddr is its "host:port".
	// RoundTrip sets them before the request starts.
	proxy     *url.URL
	proxyAddr string
}

type upstreamReqKey struct{}

func upstreamReqFrom(ctx context.Context) *upstreamReq {
	rq, _ := ctx.Value(upstreamReqKey{}).(*upstreamReq)
	return rq
}

// RoundTrip sends one request after the decision of the policy of the
// sandbox. A request that the policy refuses gets an *UpstreamDenied.
func (t *UpstreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	closeBody := func() {
		if req.Body != nil {
			req.Body.Close()
		}
	}
	if t.sb == nil || req.URL == nil {
		closeBody()
		return nil, errors.New("gateway: the upstream transport has no sandbox, or the request has no URL")
	}
	scheme := strings.ToLower(req.URL.Scheme)
	if scheme != "http" && scheme != "https" {
		closeBody()
		return nil, errors.New("gateway: the upstream transport sends only http and https requests")
	}
	host, port, ok := splitHost(req.URL.Host)
	if !ok || host == "" {
		closeBody()
		return nil, &UpstreamDenied{Host: cleanText(req.URL.Host, 260), Decision: policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleInvalidRequest,
			Reason: "The URL has no valid host.",
		}}
	}
	if port == 0 {
		port = 80
		if scheme == "https" {
			port = 443
		}
	}
	u := &upstream{host: host, ip: literal(host), port: port, tls: scheme == "https", path: requestPath(req)}
	if u.ip.IsValid() {
		u.host = ""
	}
	ctx := req.Context()
	preq := policy.Request{Sandbox: t.sb.Name, Host: host, Port: port, Method: req.Method, Path: u.path, Phase: policy.PhaseHTTP}
	u.dec = t.decide(ctx, preq)
	if u.dec.Action == policy.Allow && u.byName() {
		// The rules of the addresses that the gateway dials apply, and
		// not only the rules of the name.
		if t.implicit != nil {
			id, ok := t.implicit(host, port)
			u.approved = ok && id != "" && u.dec.RuleID == cleanText(id, 200)
		}
		addrs, err := t.g.checkedAddrs(ctx, t.sb, u)
		if err != nil {
			closeBody()
			return nil, t.failed(u, req.Method, err, start)
		}
		u.addrs = addrs
		if len(addrs) > 0 {
			u.dec = t.g.opts.Policy.DecideAddrs(preq, addrs, u.dec)
		} else {
			u.dec.Reason += proxyResolvesNote
		}
	}
	u.dec.Reason = hidePath(u.dec.Reason, u.path)
	if u.dec.Action != policy.Allow {
		closeBody()
		return nil, t.deny(u, req.Method, u.dec, start)
	}

	rq := &upstreamReq{u: u}
	if !u.tls {
		proxy, err := t.g.plainProxy(ctx, t.sb, u)
		if err != nil {
			closeBody()
			return nil, t.failed(u, req.Method, err, start)
		}
		if proxy != nil {
			rq.proxy, rq.proxyAddr = proxy, proxyAddr(proxy)
		}
	}
	ctx = context.WithValue(ctx, upstreamReqKey{}, rq)
	if u.byName() {
		t.dropDenied(ctx, u)
	}
	trace := &httptrace.ClientTrace{GotConn: func(ci httptrace.GotConnInfo) {
		if !ci.Reused || !u.byName() {
			return
		}
		// dropDenied closed the idle connections to addresses that the
		// policy no longer allows. This check is for a connection that
		// another request used at that time.
		if ip, ok := remoteIP(ci.Conn); ok {
			if _, err := t.g.checkAddrs(ctx, t.sb, u.label(), u.port, []netip.Addr{ip}); err != nil {
				t.log.Debug("gateway: upstream connection to a denied address closed", "host", u.label(), "port", u.port)
				_ = ci.Conn.Close()
			}
		}
	}}
	out := req.WithContext(httptrace.WithClientTrace(ctx, trace))
	if rq.proxy != nil {
		// The connections to the upstream proxy carry the plain HTTP
		// requests for all hosts. Each request gets its own connection, so
		// that the audit record of a connection names the right host.
		out.Close = true
	}
	resp, err := t.tr.RoundTrip(out)
	if err != nil {
		if dd := asDialDenied(err); dd != nil {
			// The dial wrote the record.
			return nil, &UpstreamDenied{Host: u.label(), Port: u.port, Decision: policy.Decision{Action: policy.Deny, RuleID: dd.ruleID, Reason: dd.reason}}
		}
		return nil, err
	}
	return resp, nil
}

// decide asks the policy engine for a request, then the ImplicitAllow of
// the transport, then the user. The result is Allow or Deny.
func (t *UpstreamTransport) decide(ctx context.Context, req policy.Request) policy.Decision {
	g := t.g
	d := g.opts.Policy.Decide(ctx, req)
	if d.Action == policy.Allow {
		return d
	}
	if t.implicit != nil && implicitDefault(d) {
		if id, ok := t.implicit(req.Host, req.Port); ok && id != "" {
			return t.implicitDecision(req, id)
		}
	}
	if d.Action != policy.Ask {
		return d
	}
	key := onceKey(req)
	if t.onceAllowed(key) {
		return t.onceDecision(req, d)
	}
	if g.opts.Approvals == nil {
		return policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleApprovalDenied,
			Reason: "No rule allows the destination, and the gateway has no approvals manager.",
		}
	}
	areq := approvals.Request{
		Sandbox:  t.sb.Name,
		Host:     req.Host,
		Port:     req.Port,
		PathType: string(t.pt),
	}
	if lit := literal(req.Host); lit.IsValid() {
		areq.Host, areq.IP = "", lit
	}
	action, ruleID := g.opts.Approvals.Ask(ctx, areq)
	if action != policy.Allow {
		return g.notApproved(ctx, ruleID)
	}
	if ruleID != policy.RuleApprovalOnce {
		// The answer added a rule. Decide again, so that HTTP rules and
		// the other rules apply.
		if d2 := g.opts.Policy.Decide(ctx, req); d2.Action != policy.Ask {
			return d2
		}
	}
	t.setOnce(key)
	return t.onceDecision(req, d)
}

// implicitDefault tells if an ImplicitAllow can replace the decision: no
// rule matched the destination, so the decision is the default of the
// preset (a deny or an "ask"), the default deny of the kits of the sandbox,
// or the deny of a request that a group or the preset does not have among
// the downloads of a host. Each other decision stays: an explicit rule, a
// decision hook, the organisation policy, or a built-in block.
func implicitDefault(d policy.Decision) bool {
	if d.Action == policy.Allow || d.Explicit {
		return false
	}
	return d.RuleID == policy.RulePresetDefault || d.RuleID == policy.RuleKitDefaultDeny || d.RuleID == policy.RuleHTTPNarrowed
}

// implicitDecision is the decision for a request that the ImplicitAllow of
// the transport allows with ruleID. The HTTP allow rules of the host still
// narrow it.
func (t *UpstreamTransport) implicitDecision(req policy.Request, ruleID string) policy.Decision {
	ruleID = cleanText(ruleID, 200)
	dest := destLabel(req)
	d := policy.Decision{Action: policy.Allow, RuleID: ruleID}
	if t.pt == audit.PathMCP {
		d.Reason = fmt.Sprintf("No rule matches %s. %s allows it, because it is the host of an approved MCP server definition.", dest, ruleID)
	} else {
		d.Reason = fmt.Sprintf("No rule matches %s. %s allows it for this connection of the daemon.", dest, ruleID)
	}
	if lit := literal(req.Host); lit.IsValid() {
		req.IP = lit
	}
	return narrowImplicit(t.g.opts.Policy.HostRules(t.sb.Name), req, d)
}

// narrowImplicit applies the HTTP allow rules of the host to an implicit
// allow, as narrowOnce does for an approval for one connection. Its
// reasons have no path.
func narrowImplicit(rules []policy.Rule, req policy.Request, base policy.Decision) policy.Decision {
	allows, orgOnly, found := httpAllows(rules, req)
	if found {
		base.HTTPRules = true
	}
	if req.Phase != policy.PhaseHTTP || len(allows) == 0 {
		return base
	}
	forms := pathForms(req.Path)
	for _, r := range allows {
		if requestMatches(r, req.Method, forms) {
			base.Reason += fmt.Sprintf(" HTTP rule %s allows the request.", r.ID)
			return base
		}
	}
	return policy.Decision{
		Action:    policy.Deny,
		RuleID:    narrowedRuleID(orgOnly),
		Reason:    fmt.Sprintf("The HTTP rules for %s do not allow this %s request.", destLabel(req), cleanText(req.Method, 16)),
		Explicit:  true,
		HTTPRules: true,
	}
}

// onceDecision is the decision for a destination that the user allowed
// one time. The HTTP allow rules of the host still apply (see narrowOnce).
func (t *UpstreamTransport) onceDecision(req policy.Request, ask policy.Decision) policy.Decision {
	d := policy.Decision{
		Action:    policy.Allow,
		RuleID:    policy.RuleApprovalOnce,
		Reason:    "The user allowed this connection one time.",
		HTTPRules: ask.HTTPRules,
	}
	if lit := literal(req.Host); lit.IsValid() {
		req.IP = lit
	} else {
		req.IP = netip.Addr{}
	}
	return narrowOnce(t.g.opts.Policy.HostRules(t.sb.Name), req, d)
}

func (t *UpstreamTransport) onceAllowed(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.once[key]
}

func (t *UpstreamTransport) setOnce(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.once == nil || len(t.once) >= maxUpstreamOnce {
		t.once = map[string]bool{}
	}
	t.once[key] = true
}

// hidePath removes the request path from a reason of the policy engine,
// of narrowOnce or of a decision hook. They show at most 200 bytes of the
// path, then "...". requestPath gives an escaped path, which has no
// control characters, so the reason has the path as it is.
func hidePath(reason, path string) string {
	if reason == "" || path == "" || path == "/" {
		return reason
	}
	shown := path
	if len(shown) > 200 {
		shown = shown[:200] + "..."
	}
	return strings.ReplaceAll(reason, shown, "[path]")
}

// record returns an audit record of the transport.
func (t *UpstreamTransport) record(u *upstream, d policy.Decision) audit.Record {
	r := audit.Record{
		Sandbox:  t.sb.Name,
		Host:     cleanText(u.label(), 260),
		IP:       addrString(u.ip),
		Port:     u.port,
		PathType: t.pt,
		Decision: string(policy.Deny),
		RuleID:   d.RuleID,
		Reason:   cleanText(d.Reason, 1000),
	}
	if d.Action == policy.Allow {
		r.Decision = string(policy.Allow)
	}
	return r
}

// deny writes the record of a denied request and returns its error.
func (t *UpstreamTransport) deny(u *upstream, method string, d policy.Decision, start time.Time) error {
	if d.Action == policy.Allow {
		d.Action = policy.Deny
	}
	r := t.record(u, d)
	r.Method = cleanText(method, 32)
	r.DurationMS = time.Since(start).Milliseconds()
	t.g.auditLimited(t.g.state(t.sb.ID), r)
	t.log.Debug("gateway: upstream request denied", "host", r.Host, "port", u.port, "rule", d.RuleID)
	return &UpstreamDenied{Host: u.label(), Port: u.port, Decision: d}
}

// failed writes the record of a request whose host the gateway cannot
// resolve or check, and returns its error.
func (t *UpstreamTransport) failed(u *upstream, method string, err error, start time.Time) error {
	if dd := asDialDenied(err); dd != nil {
		return t.deny(u, method, policy.Decision{Action: policy.Deny, RuleID: dd.ruleID, Reason: dd.reason}, start)
	}
	r := t.record(u, u.dec)
	r.Method = cleanText(method, 32)
	r.Reason = cleanText("The gateway allowed the connection, but the upstream dial failed: "+err.Error(), 500)
	r.DurationMS = time.Since(start).Milliseconds()
	t.auditFailure(r)
	return err
}

// dialFailed writes the record of a dial that failed.
func (t *UpstreamTransport) dialFailed(u *upstream, err error, start time.Time) {
	if dd := asDialDenied(err); dd != nil {
		r := t.record(u, policy.Decision{Action: policy.Deny, RuleID: dd.ruleID, Reason: dd.reason})
		r.DurationMS = time.Since(start).Milliseconds()
		t.g.auditLimited(t.g.state(t.sb.ID), r)
		return
	}
	r := t.record(u, u.dec)
	r.Reason = cleanText("The gateway allowed the connection, but the upstream dial failed: "+err.Error(), 500)
	r.DurationMS = time.Since(start).Milliseconds()
	t.auditFailure(r)
	t.log.Debug("gateway: upstream dial failed", "host", r.Host, "port", u.port, "err", r.Reason)
}

// auditFailure writes the record of a failed dial with the rate limit of
// the sandbox. A server that is down must not flood the log when the
// caller tries again and again.
func (t *UpstreamTransport) auditFailure(r audit.Record) {
	g := t.g
	if g.opts.Audit == nil {
		return
	}
	st := g.state(t.sb.ID)
	if st.limiter.bucket.take(time.Now(), auditRate, auditBurst) {
		g.audit(r)
		return
	}
	st.limiter.count(r, func() { g.flushAudit(r.Sandbox, st) })
}

// proxy is the Proxy function of the transport. A plain HTTP request for a
// name goes to the upstream proxy in absolute form (see plainProxy), when
// RoundTrip chose a proxy for it. The transport sends all other requests
// itself, through dialUpstream.
func (t *UpstreamTransport) proxy(req *http.Request) (*url.URL, error) {
	if rq := upstreamReqFrom(req.Context()); rq != nil && rq.proxy != nil {
		return rq.proxy, nil
	}
	return nil, nil
}

// dial is the dial function of the transport. The request context names
// the upstream that the decision allowed, or the upstream proxy that the
// Proxy function chose.
func (t *UpstreamTransport) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	rq := upstreamReqFrom(ctx)
	if rq == nil {
		return nil, &dialDenied{ruleID: policy.RuleInvalidRequest, reason: "The gateway has no decision for this destination."}
	}
	start := time.Now()
	if rq.proxy != nil && addr == rq.proxyAddr {
		c, err := t.g.dialProxyServer(ctx, t.sb, addr)
		if err != nil {
			t.dialFailed(rq.u, err, start)
			return nil, err
		}
		// The remote address is the address of the proxy, not of the
		// host, so the record keeps the address of the URL, if any.
		return t.track(c, rq.u, start, false), nil
	}
	// splitHost gives the host in the same form as in RoundTrip.
	host, port, ok := splitHost(addr)
	if !ok || host != rq.u.label() || port != rq.u.port {
		return nil, &dialDenied{ruleID: policy.RuleInvalidRequest, reason: "The gateway has no decision for this destination."}
	}
	up := *rq.u
	c, err := t.g.dialUpstream(ctx, t.sb, &up)
	if err != nil {
		t.dialFailed(&up, err, start)
		return nil, err
	}
	if ip, ok := remoteIP(c); ok && up.byName() {
		t.noteDial(strings.ToLower(up.hostPort()), ip)
	}
	return t.track(c, &up, start, true), nil
}

// noteDial keeps the address of a new connection to key ("host:port").
func (t *UpstreamTransport) noteDial(key string, ip netip.Addr) {
	t.mu.Lock()
	if t.dialled == nil {
		t.dialled = map[string][]netip.Addr{}
	}
	list := t.dialled[key]
	if slices.Contains(list, ip) {
		t.mu.Unlock()
		return
	}
	full := len(list) >= maxDialledAddrs || (list == nil && len(t.dialled) >= maxDialledHosts)
	if full {
		t.dialled = map[string][]netip.Addr{}
		list = nil
	}
	t.dialled[key] = append(list, ip)
	t.mu.Unlock()
	if full {
		// The transport forgot the addresses of the open connections, so
		// it closes those that are idle.
		t.tr.CloseIdleConnections()
	}
}

// dropDenied closes the idle connections of the transport when the policy
// no longer allows the address of one of its connections to the upstream,
// for example after a new IP deny rule. The transport then dials again
// with the addresses that the request checked.
func (t *UpstreamTransport) dropDenied(ctx context.Context, u *upstream) {
	key := strings.ToLower(u.hostPort())
	t.mu.Lock()
	ips := slices.Clone(t.dialled[key])
	t.mu.Unlock()
	var bad []netip.Addr
	for _, ip := range ips {
		if _, err := t.g.checkAddrs(ctx, t.sb, u.label(), u.port, []netip.Addr{ip}); err != nil {
			bad = append(bad, ip)
		}
	}
	if len(bad) == 0 {
		return
	}
	t.mu.Lock()
	t.dialled[key] = slices.DeleteFunc(t.dialled[key], func(a netip.Addr) bool { return slices.Contains(bad, a) })
	t.mu.Unlock()
	t.tr.CloseIdleConnections()
}

// track wraps a new upstream connection, so that its audit record is
// written when it closes. remote tells if the remote address of c is the
// address of the upstream (or of the tunnel to it).
func (t *UpstreamTransport) track(c net.Conn, u *upstream, start time.Time, remote bool) net.Conn {
	r := t.record(u, u.dec)
	if ip, ok := remoteIP(c); ok && remote && !u.isHostService() {
		r.IP = addrString(ip)
	}
	who := " The daemon opened this connection, not the guest."
	if t.pt == audit.PathMCP {
		who = " The MCP gateway of the daemon opened this connection, not the guest."
	}
	r.Reason = cleanText(strings.TrimSpace(r.Reason+who), 1000)
	uc := &upstreamConn{Conn: c, t: t, rec: r, start: start}
	// No text of the record comes from the guest, so there is nothing to
	// redact.
	uc.remove = t.g.state(t.sb.ID).open.add(r, start, nil, uc.live)
	return uc
}

// upstreamConn is an upstream connection of an UpstreamTransport. It
// counts the bytes, and writes the audit record of the connection when it
// closes.
type upstreamConn struct {
	net.Conn
	t     *UpstreamTransport
	rec   audit.Record
	start time.Time

	read, written atomic.Int64
	once          sync.Once
	// remove takes the connection out of the open connections.
	remove func()
}

func (c *upstreamConn) live(r *audit.Record) {
	r.BytesSent, r.BytesReceived = c.written.Load(), c.read.Load()
}

func (c *upstreamConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.read.Add(int64(n))
	return n, err
}

func (c *upstreamConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.written.Add(int64(n))
	return n, err
}

func (c *upstreamConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		c.remove()
		r := c.rec
		c.live(&r)
		r.DurationMS = time.Since(c.start).Milliseconds()
		// A record of an allowed connection has no rate limit, as for
		// the other paths: the upstream connection limit bounds them.
		c.t.g.audit(r)
	})
	return err
}
