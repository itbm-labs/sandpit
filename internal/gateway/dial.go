package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// upstream is the destination of an allowed stream.
type upstream struct {
	// host is the host name in lower case, or "" when only the address is
	// known. It can also be an IP literal.
	host string
	// ip is the destination address: the address that the guest chose on
	// the transparent path, or the IP literal of a forward request. It can
	// be invalid.
	ip   netip.Addr
	port uint16
	// dec is the decision that allowed the stream.
	dec policy.Decision
	// tls tells that the stream carries TLS (or other TCP), not plain HTTP.
	// It selects the URL for the upstream proxy.
	tls bool
	// path is the request path for plain HTTP, for the upstream proxy URL.
	path string
	// addrs are the addresses of host that the gateway resolved and
	// checked for the decision (see checkedAddrs), when it dials by name.
	// The dial uses only these addresses, so that the rules that the
	// decision applied to them hold for the connection.
	addrs []netip.Addr
	// approved tells that the user approved the host itself, with no rule:
	// the host of an approved MCP server definition.
	approved bool
	// proxyCheck is the time when the gateway resolved addrs for an upstream
	// proxy: addrs are then all addresses of host (see proxyNameAddrs). It is
	// zero for addresses that the gateway dials itself.
	proxyCheck time.Time
}

// proxyCheckAge is the largest age of upstream.proxyCheck. The upstream proxy
// resolves the name again, so an old check says nothing about the address
// that it connects to. The age is the time from the decision for a request to
// the dial, with a margin.
const proxyCheckAge = 5 * time.Second

// byName tells if the gateway dials the upstream by its host name: it
// resolves the name on the host and does not dial the address that the
// guest chose. It is false for host services, an IP literal, no host
// name, and a decision by the address.
func (u *upstream) byName() bool {
	if u.isHostService() {
		return false
	}
	host, _, err := u.target()
	return err == nil && host != ""
}

// hostPort returns "host:port" for the upstream, with the address when
// there is no host name.
func (u *upstream) hostPort() string {
	h := u.host
	if h == "" {
		h = addrString(u.ip)
	}
	return net.JoinHostPort(h, strconv.Itoa(int(u.port)))
}

// label returns the host name, or the address, for audit records and
// pages.
func (u *upstream) label() string {
	if u.host != "" {
		return u.host
	}
	return addrString(u.ip)
}

// isHostService tells if the upstream is host.sandpit.internal.
func (u *upstream) isHostService() bool {
	return u.host == netconf.HostName || u.ip.WithZone("").Unmap() == netconf.HostServicesIP
}

// dialDenied is the error of a dial that the policy does not allow, for
// example when all addresses of a name are private.
type dialDenied struct {
	ruleID string
	reason string
}

func (e *dialDenied) Error() string { return e.reason }

// literal returns the address of an IP literal host, or an invalid
// address.
func literal(host string) netip.Addr {
	h := host
	if len(h) > 2 && h[0] == '[' && h[len(h)-1] == ']' {
		h = h[1 : len(h)-1]
	}
	a, err := netip.ParseAddr(h)
	if err != nil || a.Zone() != "" {
		return netip.Addr{}
	}
	return a.Unmap()
}

// errUpstreamLimit is the error of a dial over the upstream connection
// limit of the sandbox.
func errUpstreamLimit() *dialDenied {
	return &dialDenied{
		ruleID: ruleStreamLimit,
		reason: fmt.Sprintf("The sandbox has %d upstream connections, the limit. The gateway did not open a new one.", upstreamLimit),
	}
}

// dialUpstream is the one dial function of all paths. It dials the
// upstream of an allowed stream:
//
//   - host.sandpit.internal goes to HostServiceDial.
//   - With ByAddress, or with no host name, it dials the address. A private
//     address must have an explicit IP or CIDR rule.
//   - Else it dials the addresses that the decision checked (upstream.addrs),
//     or with none, it resolves the host name on the host. It never dials
//     the address that the guest chose. It drops each address that an IP
//     or CIDR deny rule matches, and each private address that no IP or
//     CIDR rule allows. This stops DNS rebinding.
//   - With an upstream proxy and a host name, it first resolves the name on
//     the host, or uses the addresses of the decision when they are new
//     (checkNameForProxy). No address may match an IP or CIDR deny rule,
//     each address must be public or allowed by an IP or CIDR rule, and a
//     name that the host cannot resolve is refused. Then it sends CONNECT
//     for the name, because proxies apply their own rules to names and many
//     refuse CONNECT to an IP address. The proxy resolves the name again: a
//     DNS answer that changes between the two lookups is a residual risk.
//     With no host name, it sends CONNECT for the address. For networks
//     where only the proxy resolves names, see proxyresolve.go.
//   - On all these paths, it refuses the host address of a published port
//     (see publishedDenied) and the address of the TLS listener of the
//     daemon (see daemonAPIDenied), also when a rule allows the address.
//
// Each connection counts against the upstream connection limit of the
// sandbox until it closes.
func (g *gw) dialUpstream(ctx context.Context, sb *Sandbox, u *upstream) (net.Conn, error) {
	if u.dec.Action != policy.Allow {
		return nil, &dialDenied{ruleID: u.dec.RuleID, reason: "The policy does not allow the destination."}
	}
	st := g.state(sb.ID)
	if st.upstreams.Add(1) > upstreamLimit {
		st.upstreams.Add(-1)
		return nil, errUpstreamLimit()
	}
	c, err := g.dialChecked(ctx, sb, u)
	if err != nil {
		st.upstreams.Add(-1)
		return nil, err
	}
	return &budgetConn{Conn: c, release: func() { st.upstreams.Add(-1) }}, nil
}

// dialChecked is dialUpstream with no connection limit.
func (g *gw) dialChecked(ctx context.Context, sb *Sandbox, u *upstream) (net.Conn, error) {
	if u.isHostService() {
		if d := g.hostPortDenied(netconf.HostName, hostServiceAddr, u.port); d != nil {
			return nil, d
		}
		return g.hostFn(ctx, u.port)
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	host, ip, err := u.target()
	if err != nil {
		return nil, err
	}
	if host == "" {
		if policy.IsPrivate(ip) && !g.privateAllowed(ctx, sb, ip, u.port) {
			return nil, &dialDenied{
				ruleID: policy.RulePrivateAddress,
				reason: fmt.Sprintf("%s is a private, loopback, link-local or metadata address. Only an IP or CIDR rule can allow it.", ip),
			}
		}
		// Also through the upstream proxy: the proxy can be on the
		// host, or can connect to an address of the host.
		if d := g.hostPortDenied("", ip, u.port); d != nil {
			return nil, d
		}
		addr := netip.AddrPortFrom(ip, u.port).String()
		proxy, err := g.proxyFor(addr, u)
		if err != nil {
			return nil, err
		}
		if proxy != nil {
			return g.dialProxy(ctx, proxy, addr, netip.AddrPortFrom(ip, u.port))
		}
		return g.dialFn(ctx, "tcp", addr)
	}

	// The proxy choice (NO_PROXY, PAC) is made on the name.
	proxy, err := g.proxyFor(net.JoinHostPort(host, strconv.Itoa(int(u.port))), u)
	if err != nil {
		return nil, err
	}
	if proxy != nil {
		if err := g.checkNameForProxy(ctx, sb, u, host); err != nil {
			return nil, err
		}
		return g.dialProxy(ctx, proxy, net.JoinHostPort(host, strconv.Itoa(int(u.port))), netip.AddrPort{})
	}
	var keep []netip.Addr
	if len(u.addrs) > 0 {
		// The addresses of the decision, with no second lookup. The
		// policy can have changed since, so they are checked again.
		keep, err = g.checkAddrs(ctx, sb, host, u.port, u.addrs)
	} else {
		keep, err = g.resolveChecked(ctx, sb, host, u.port)
	}
	if err != nil {
		return nil, err
	}
	var lastErr error
	for i, a := range keep {
		actx := ctx
		var acancel context.CancelFunc
		if left := len(keep) - i; left > 1 {
			// Give each address a part of the time, so that one
			// address that does not answer cannot use all of it.
			if dl, ok := ctx.Deadline(); ok {
				part := max(time.Until(dl)/time.Duration(left), 2*time.Second)
				actx, acancel = context.WithTimeout(ctx, part)
			}
		}
		c, err := g.dialFn(actx, "tcp", netip.AddrPortFrom(a, u.port).String())
		if acancel != nil {
			acancel()
		}
		if err == nil {
			return c, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}

// target returns the name to resolve, or the address to dial when there is
// no name to resolve (ByAddress, an IP literal, or no host name).
func (u *upstream) target() (string, netip.Addr, error) {
	host := u.host
	ip := u.ip.WithZone("").Unmap()
	if lit := literal(host); lit.IsValid() {
		if ip.IsValid() && ip != lit {
			return "", netip.Addr{}, &dialDenied{ruleID: policy.RuleInvalidRequest, reason: "The host address and the destination address differ."}
		}
		host, ip = "", lit
	}
	if u.dec.ByAddress || host == "" {
		if !ip.IsValid() {
			return "", netip.Addr{}, &dialDenied{ruleID: policy.RuleInvalidRequest, reason: "The destination has no address."}
		}
		return "", ip, nil
	}
	return host, netip.Addr{}, nil
}

// resolveChecked resolves host on the host and returns the addresses that
// the gateway may dial, IPv4 first. It drops each address that an IP or
// CIDR deny rule matches, and each private address that no IP or CIDR rule
// allows.
func (g *gw) resolveChecked(ctx context.Context, sb *Sandbox, host string, port uint16) ([]netip.Addr, error) {
	addrs, err := g.lookupHost(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	return g.checkAddrs(ctx, sb, host, port, addrs)
}

// checkAddrs is resolveChecked for the addresses of host that the gateway
// already has. It also drops the host address of each published port and
// the address of the TLS listener of the daemon.
func (g *gw) checkAddrs(ctx context.Context, sb *Sandbox, host string, port uint16, addrs []netip.Addr) ([]netip.Addr, error) {
	var keep []netip.Addr
	var dropped netip.Addr
	var denied, published *dialDenied
	for _, a := range addrs {
		a = a.WithZone("").Unmap()
		if !a.IsValid() || slices.Contains(keep, a) {
			continue
		}
		if d := g.addrDenied(sb, host, a, port); d != nil {
			denied = d
			continue
		}
		if policy.IsPrivate(a) && !g.privateAllowed(ctx, sb, a, port) {
			dropped = a
			continue
		}
		if d := g.hostPortDenied(host, a, port); d != nil {
			published = d
			continue
		}
		keep = append(keep, a)
	}
	if len(keep) == 0 {
		if denied != nil {
			return nil, denied
		}
		if published != nil {
			return nil, published
		}
		if dropped.IsValid() {
			return nil, rebindDenied(host, dropped)
		}
		return nil, fmt.Errorf("resolve %s: no addresses", host)
	}
	// IPv4 first: many hosts have no IPv6 route.
	slices.SortStableFunc(keep, func(a, b netip.Addr) int {
		switch {
		case a.Is4() && !b.Is4():
			return -1
		case !a.Is4() && b.Is4():
			return 1
		}
		return 0
	})
	return keep, nil
}

// plainProxy returns the upstream proxy for a plain HTTP request, or nil.
// The request then goes to the proxy in absolute form with the host name,
// because common proxies refuse CONNECT to port 80. The proxy resolves the
// name, so the gateway first checks that the name resolves on the host and
// that no address of it is blocked. A request that must go to one address
// (ByAddress, or no host name) gets nil: dialUpstream then sends CONNECT for
// the address.
func (g *gw) plainProxy(ctx context.Context, sb *Sandbox, u *upstream) (*url.URL, error) {
	if g.opts.UpstreamProxy == nil || u.tls || u.isHostService() {
		return nil, nil
	}
	host, _, err := u.target()
	if err != nil || host == "" {
		return nil, nil
	}
	proxy, err := g.proxyFor(net.JoinHostPort(host, strconv.Itoa(int(u.port))), u)
	if err != nil || proxy == nil || isSOCKS(proxy) {
		// A SOCKS proxy knows no requests: dialUpstream opens a tunnel.
		return nil, err
	}
	if err := g.checkNameForProxy(ctx, sb, u, host); err != nil {
		return nil, err
	}
	return proxy, nil
}

// checkNameForProxy checks a name before the gateway sends it to the
// upstream proxy, which resolves it again. The name must resolve on the
// host, no address may match an IP or CIDR deny rule (the proxy chooses
// the address), each address must be public or allowed by an IP or CIDR
// rule, and no address may be the host address of a published port. host is
// the name of u (see target). With Options.UpstreamProxyResolves, some names
// need no address (see proxyMayResolve).
//
// The addresses of the decision (upstream.addrs) need no second lookup when
// they are new (proxyCheckAge). The policy can have changed since, so they are
// checked again.
func (g *gw) checkNameForProxy(ctx context.Context, sb *Sandbox, u *upstream, host string) error {
	var err error
	if len(u.addrs) > 0 && !u.proxyCheck.IsZero() && time.Since(u.proxyCheck) < proxyCheckAge {
		_, err = g.checkProxyAddrs(ctx, sb, host, u.port, u.addrs)
	} else {
		_, err = g.proxyNameAddrs(ctx, sb, u, host)
	}
	return err
}

// proxyNameAddrs resolves a name for checkNameForProxy, and returns all
// addresses of the name: the upstream proxy can connect to any of them. It
// returns no addresses and no error for a name that only the proxy resolves.
func (g *gw) proxyNameAddrs(ctx context.Context, sb *Sandbox, u *upstream, host string) ([]netip.Addr, error) {
	port := u.port
	addrs, err := g.lookupUnlessProxy(ctx, sb, "ip", host, port, u.approved || u.dec.RuleID == policy.RuleApprovalOnce)
	if errors.Is(err, errProxyResolves) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return g.checkProxyAddrs(ctx, sb, host, port, addrs)
}

// checkProxyAddrs is proxyNameAddrs for the addresses of host that the
// gateway already has.
func (g *gw) checkProxyAddrs(ctx context.Context, sb *Sandbox, host string, port uint16, addrs []netip.Addr) ([]netip.Addr, error) {
	var all []netip.Addr
	for _, a := range addrs {
		a = a.WithZone("").Unmap()
		if !a.IsValid() || slices.Contains(all, a) {
			continue
		}
		if d := g.addrDenied(sb, host, a, port); d != nil {
			return nil, d
		}
		if policy.IsPrivate(a) && !g.privateAllowed(ctx, sb, a, port) {
			return nil, rebindDenied(host, a)
		}
		if d := g.hostPortDenied(host, a, port); d != nil {
			return nil, d
		}
		all = append(all, a)
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("resolve %s: no addresses", host)
	}
	return all, nil
}

// checkedAddrs resolves the host name of an upstream that the gateway
// dials by name (see upstream.byName), and returns the addresses that it
// can connect to: those that resolveChecked keeps, or with an upstream
// proxy, all addresses after the checks of checkNameForProxy. The policy
// then decides with these addresses (policy.Engine.DecideAddrs). The
// decision for the name must allow u before: the gateway resolves only
// names that the policy allows. It returns no addresses and no error for a
// name that only the upstream proxy resolves (see proxyresolve.go). It sets
// u.proxyCheck, and the caller sets u.addrs.
func (g *gw) checkedAddrs(ctx context.Context, sb *Sandbox, u *upstream) ([]netip.Addr, error) {
	host, _, err := u.target()
	if err != nil {
		return nil, err
	}
	proxy, err := g.proxyFor(net.JoinHostPort(host, strconv.Itoa(int(u.port))), u)
	if err != nil {
		return nil, err
	}
	u.proxyCheck = time.Time{}
	if proxy != nil {
		at := time.Now()
		addrs, err := g.proxyNameAddrs(ctx, sb, u, host)
		if err == nil {
			u.proxyCheck = at
		}
		return addrs, err
	}
	return g.resolveChecked(ctx, sb, host, u.port)
}

// dialProxyServer dials the upstream proxy itself, for a plain HTTP request
// that the transport sends to the proxy. The connection counts against the
// upstream connection limit, and it has no destination address.
func (g *gw) dialProxyServer(ctx context.Context, sb *Sandbox, addr string) (net.Conn, error) {
	st := g.state(sb.ID)
	if st.upstreams.Add(1) > upstreamLimit {
		st.upstreams.Add(-1)
		return nil, errUpstreamLimit()
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	c, err := g.dialFn(ctx, "tcp", addr)
	if err != nil {
		st.upstreams.Add(-1)
		return nil, fmt.Errorf("dial the upstream proxy: %w", err)
	}
	return &budgetConn{Conn: &proxyConn{Conn: c}, release: func() { st.upstreams.Add(-1) }}, nil
}

// proxyAddr returns "host:port" of a proxy URL, with the default port of
// its scheme.
func proxyAddr(proxy *url.URL) string {
	if proxy.Port() != "" {
		return proxy.Host
	}
	port := "80"
	switch {
	case proxy.Scheme == "https":
		port = "443"
	case isSOCKS(proxy):
		port = "1080"
	}
	return net.JoinHostPort(proxy.Hostname(), port)
}

func rebindDenied(host string, a netip.Addr) *dialDenied {
	return &dialDenied{
		ruleID: policy.RulePrivateAddress,
		reason: fmt.Sprintf("%s resolves to %s, a private, loopback, link-local or metadata address. Only an IP or CIDR rule can allow it.", host, a),
	}
}

// hostServiceAddr is the host address that the default HostServiceDial
// connects to for host.sandpit.internal.
var hostServiceAddr = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// hostPortDenied returns the error for a connection to ip and port when
// they are the address of the TLS listener of the daemon (see
// daemonAPIDenied) or the host address of a published port (see
// publishedDenied), or nil. No rule can allow either of them.
func (g *gw) hostPortDenied(host string, ip netip.Addr, port uint16) *dialDenied {
	if d := g.daemonAPIDenied(host, ip, port); d != nil {
		return d
	}
	return g.publishedDenied(host, ip, port)
}

// daemonAPIDenied returns the error for a connection to ip and port when
// Options.ReservedPort tells that they go to the TLS listener of the
// daemon, or nil. A sandbox must never send requests to the daemon API.
// host is as for publishedDenied.
func (g *gw) daemonAPIDenied(host string, ip netip.Addr, port uint16) *dialDenied {
	if g.opts.ReservedPort == nil || !ip.IsValid() || !g.opts.ReservedPort(ip, port) {
		return nil
	}
	const why = "A sandbox cannot connect to the API of the Sandpit daemon."
	addr := netip.AddrPortFrom(ip, port)
	var reason string
	switch host {
	case netconf.HostName:
		reason = fmt.Sprintf("%s:%d is the TLS listener of the Sandpit daemon. %s", netconf.HostName, port, why)
	case "":
		reason = fmt.Sprintf("%s is the TLS listener of the Sandpit daemon. %s", addr, why)
	default:
		reason = fmt.Sprintf("%s resolves to %s, and %s is the TLS listener of the Sandpit daemon. %s", host, ip, addr, why)
	}
	return &dialDenied{ruleID: policy.RuleDaemonAPI, reason: reason}
}

// publishedDenied returns the error for a connection to ip and port when
// they are the host address of a published port (Options.PublishedPorts),
// or nil. A published port leads into a sandbox, so the connection would
// be a route between sandboxes. host is the name that resolves to ip,
// netconf.HostName for a host service, or "" for an address. The reason
// names no sandbox, because the guest sees it on the blocked page.
func (g *gw) publishedDenied(host string, ip netip.Addr, port uint16) *dialDenied {
	if g.opts.PublishedPorts == nil || !ip.IsValid() {
		return nil
	}
	if _, ok := g.opts.PublishedPorts.Lookup(ip, port); !ok {
		return nil
	}
	const why = "A sandbox cannot connect to a published port, so that there is no route between sandboxes."
	addr := netip.AddrPortFrom(ip, port)
	var reason string
	switch host {
	case netconf.HostName:
		reason = fmt.Sprintf("%s:%d is a published port of a sandbox. %s", netconf.HostName, port, why)
	case "":
		reason = fmt.Sprintf("%s is the host address of a published port of a sandbox. %s", addr, why)
	default:
		reason = fmt.Sprintf("%s resolves to %s, and %s is the host address of a published port of a sandbox. %s", host, ip, addr, why)
	}
	return &dialDenied{ruleID: policy.RulePublishedPort, reason: reason}
}

// addrDenied returns the error for an address of host that an IP or CIDR
// deny rule matches, or nil. A deny rule always wins (step 2), also for the
// addresses that the gateway resolves on the host, which the decision for
// the name did not see.
func (g *gw) addrDenied(sb *Sandbox, host string, a netip.Addr, port uint16) *dialDenied {
	r := g.opts.Policy.DeniedAddr(sb.Name, a, port)
	if r == nil {
		return nil
	}
	return &dialDenied{
		ruleID: r.ID,
		reason: fmt.Sprintf("%s resolves to %s, which rule %s denies.", host, a, r.ID),
	}
}

// privateAllowed tells if an explicit IP or CIDR rule allows a private
// address. A name rule, a preset or a host services rule never does.
func (g *gw) privateAllowed(ctx context.Context, sb *Sandbox, ip netip.Addr, port uint16) bool {
	d := g.opts.Policy.Decide(ctx, policy.Request{Sandbox: sb.Name, IP: ip, Port: port})
	return explicitIPAllow(d, ip, port)
}

// explicitIPAllow tells if the decision is an allow by an IP or CIDR
// pattern that matches the address and the port.
func explicitIPAllow(d policy.Decision, ip netip.Addr, port uint16) bool {
	if d.Action != policy.Allow || d.Rule == nil {
		return false
	}
	for _, h := range d.Rule.Hosts {
		p, err := policy.ParsePattern(h)
		if err == nil && p.IsIP() && p.MatchIP(ip, port) {
			return true
		}
	}
	return false
}

// proxyFor returns the upstream proxy for the stream to hostPort, or nil.
// The URL is https://host:port for TLS and other TCP, and
// http://host:port/path for plain HTTP.
func (g *gw) proxyFor(hostPort string, u *upstream) (*url.URL, error) {
	if g.opts.UpstreamProxy == nil {
		return nil, nil
	}
	target := &url.URL{Scheme: "https", Host: hostPort}
	if !u.tls {
		target.Scheme = "http"
		target.Path = u.path
		if target.Path == "" {
			target.Path = "/"
		}
	}
	p, err := g.opts.UpstreamProxy(target)
	if err != nil {
		// The error can hold the proxy setting with its password, so
		// it is not passed on.
		return nil, errors.New("upstream proxy: the proxy setting is not valid")
	}
	if p == nil || p.Host == "" {
		return nil, nil
	}
	switch p.Scheme {
	case "http", "https", "socks5", "socks5h":
		return p, nil
	default:
		return nil, fmt.Errorf("upstream proxy: the scheme %q is not supported; use http, https or socks5h", p.Scheme)
	}
}

// proxyConn is a connection through an upstream proxy. It keeps the bytes
// that the proxy sent after its CONNECT answer. Its remote address is the
// address that the proxy connects to, or no IP address when the proxy
// chooses it.
type proxyConn struct {
	net.Conn
	r      *bufio.Reader
	target netip.AddrPort
}

func (c *proxyConn) Read(p []byte) (int, error) {
	if c.r == nil {
		return c.Conn.Read(p)
	}
	return c.r.Read(p)
}

func (c *proxyConn) CloseWrite() error { return closeWrite(c.Conn) }

func (c *proxyConn) RemoteAddr() net.Addr {
	if c.target.IsValid() {
		return net.TCPAddrFromAddrPort(c.target)
	}
	return upstreamProxyAddr{}
}

// upstreamProxyAddr is the remote address of a connection to the upstream
// proxy that carries requests for names. It is not an IP address, so that
// no audit record names the proxy as the destination.
type upstreamProxyAddr struct{}

func (upstreamProxyAddr) Network() string { return "tcp" }
func (upstreamProxyAddr) String() string  { return "upstream-proxy" }

// remoteIP returns the IP address at the other end of an upstream
// connection, if it is known.
func remoteIP(c net.Conn) (netip.Addr, bool) {
	if c == nil {
		return netip.Addr{}, false
	}
	ap, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil {
		return netip.Addr{}, false
	}
	return ap.Addr().WithZone("").Unmap(), true
}

// dialProxy opens a tunnel to t ("host:port") through an HTTP CONNECT
// proxy or a SOCKS proxy (dialSOCKS). target is the address when t is an address, else it is not valid.
// The proxy URL can have a user name and a password for
// Proxy-Authorization.
func (g *gw) dialProxy(ctx context.Context, proxy *url.URL, t string, target netip.AddrPort) (net.Conn, error) {
	if isSOCKS(proxy) {
		return g.dialSOCKS(ctx, proxy, t, target)
	}
	c, err := g.dialFn(ctx, "tcp", proxyAddr(proxy))
	if err != nil {
		return nil, fmt.Errorf("dial the upstream proxy: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	if dl, has := ctx.Deadline(); has {
		_ = c.SetDeadline(dl)
	}
	if proxy.Scheme == "https" {
		tc := tls.Client(c, &tls.Config{ServerName: proxy.Hostname(), RootCAs: g.opts.UpstreamRootCAs, MinVersion: tls.VersionTLS12})
		if err := tc.HandshakeContext(ctx); err != nil {
			return nil, fmt.Errorf("TLS with the upstream proxy: %w", err)
		}
		c = tc
	}
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: t},
		Host:   t,
		Header: http.Header{},
	}
	if u := proxy.User; u != nil {
		pw, _ := u.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+pw)))
	}
	if err := req.Write(c); err != nil {
		return nil, fmt.Errorf("write CONNECT to the upstream proxy: %w", err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, fmt.Errorf("read the answer of the upstream proxy: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the upstream proxy refused the connection to %s: %s", t, resp.Status)
	}
	_ = c.SetDeadline(time.Time{})
	ok = true
	return &proxyConn{Conn: c, r: br, target: target}, nil
}

// asDialDenied returns the dialDenied error in err, or nil.
func asDialDenied(err error) *dialDenied {
	var d *dialDenied
	if errors.As(err, &d) {
		return d
	}
	return nil
}
