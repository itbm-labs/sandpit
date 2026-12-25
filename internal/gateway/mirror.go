package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/mirror"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// The registry mirror.
//
// The gateway serves the mirror of Options.Mirror at
// netconf.MirrorName:netconf.MirrorPort, which is netconf.GatewayIP in the
// guest. Requests also come in absolute form (http://registry.sandpit.internal:5000/...)
// and in a CONNECT tunnel on the forward proxy, for clients that do not
// read NO_PROXY. The mirror is plain HTTP/1.1 on the private link.
//
// The mirror sends each request to a registry through a mirrorConn. For
// each request (also each redirect and each token request), the mirrorConn
// asks the policy of the sandbox for the host and port, with the path type
// audit.PathMirror. A host that the policy refuses gives a
// *mirror.DeniedError, and the mirror answers 403 DENIED. The mirrorConn
// dials with dialUpstream, so the private address block, the published
// port block, the upstream proxy and the connection limit apply. Before
// each request, it checks the addresses of its open connections to the
// host again, so that a new IP deny rule also ends an open connection. It
// never uses the credential injector: the mirror adds the registry
// credentials of the host user itself.
//
// The gateway writes one audit record for each guest request.

// ruleMirror is the rule ID of a mirror request that the mirror answered
// with no request to a registry: the version check, a cache hit, or a
// request that the mirror does not serve.
const ruleMirror = "builtin:mirror"

// mirrorReqKey is the context key of the state of one guest request to
// the mirror.
type mirrorReqKey struct{}

// mirrorUpKey is the context key of the upstream of one request of the
// mirror to a registry. The dial function reads it.
type mirrorUpKey struct{}

// mirrorHop is the policy decision for one request of the mirror to a
// registry, a token server or a redirect host.
type mirrorHop struct {
	label string
	ip    netip.Addr
	port  uint16
	dec   policy.Decision
}

// mirrorReq is the state of one guest request to the mirror.
type mirrorReq struct {
	start time.Time

	mu sync.Mutex
	// hops counts the requests to registries, and connected tells that one
	// of them got a connection.
	hops      int
	connected bool
	// allow is the first allowed hop, the registry itself. deny is the
	// first denied hop.
	allow, deny *mirrorHop
	// remote is the address of the last connection to the host of allow.
	// A connection to a token server or a redirect host does not change
	// it, because the audit record names the host of allow.
	remote netip.Addr
	access *mirror.Access
}

func newMirrorReq() *mirrorReq { return &mirrorReq{start: time.Now()} }

func mirrorReqFrom(ctx context.Context) *mirrorReq {
	rq, _ := ctx.Value(mirrorReqKey{}).(*mirrorReq)
	return rq
}

// note records the decision for one hop.
func (rq *mirrorReq) note(h mirrorHop) {
	if rq == nil {
		return
	}
	rq.mu.Lock()
	defer rq.mu.Unlock()
	rq.hops++
	switch {
	case h.dec.Action != policy.Allow && rq.deny == nil:
		rq.deny = &h
	case h.dec.Action == policy.Allow && rq.allow == nil:
		rq.allow = &h
	}
}

// setConnected tells that a request got a connection to a registry.
func (rq *mirrorReq) setConnected() {
	if rq == nil {
		return
	}
	rq.mu.Lock()
	rq.connected = true
	rq.mu.Unlock()
}

// setRemote keeps ip, the address of a connection to label and port, when
// they are the host and the port of the first allowed hop.
func (rq *mirrorReq) setRemote(label string, port uint16, ip netip.Addr) {
	if rq == nil {
		return
	}
	rq.mu.Lock()
	if rq.allow != nil && rq.allow.label == label && rq.allow.port == port {
		rq.remote = ip
	}
	rq.mu.Unlock()
}

// live writes the registry of the request into the record of an open
// connection, when the mirror asked one.
func (rq *mirrorReq) live(r *audit.Record) {
	rq.mu.Lock()
	defer rq.mu.Unlock()
	if rq.allow == nil {
		return
	}
	r.Host, r.Port, r.RuleID = cleanText(rq.allow.label, 260), rq.allow.port, rq.allow.dec.RuleID
	r.IP = addrString(rq.remote)
}

// setAccess keeps the Access that the mirror gives at the end of the
// request.
func (rq *mirrorReq) setAccess(a mirror.Access) {
	rq.mu.Lock()
	rq.access = &a
	rq.mu.Unlock()
}

// mirrorConn is the upstream transport of the mirror for one guest
// connection. It is an http.RoundTripper.
type mirrorConn struct {
	f  *flow
	tr *http.Transport

	// serial makes the requests of the connection handler (see serveMirror)
	// run one at a time, so that recCurrent gives each Access to the right
	// request.
	serial sync.Mutex

	mu  sync.Mutex
	cur *mirrorReq
	// dialled holds, for each "host:port", the addresses of the
	// connections that the transport opened. They can be in its pool.
	dialled map[string][]netip.Addr
}

// Limits of mirrorConn.dialled. Over a limit, the gateway closes the idle
// connections and forgets the addresses.
const (
	maxDialledHosts = 64
	maxDialledAddrs = 64
)

func newMirrorConn(f *flow) *mirrorConn {
	mc := &mirrorConn{f: f}
	mc.tr = &http.Transport{
		DialContext:         mc.dial,
		TLSClientConfig:     &tls.Config{RootCAs: f.g.opts.UpstreamRootCAs, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        maxIdleConns,
		MaxIdleConnsPerHost: maxIdleConnsPerHost,
		MaxConnsPerHost:     maxConnsPerHost,
		IdleConnTimeout:     idleConnTimeout,
		TLSHandshakeTimeout: 15 * time.Second,
		// The mirror limits the time to the response headers itself.
		MaxResponseHeaderBytes: 1 << 20,
		HTTP2: &http.HTTP2Config{
			MaxReceiveBufferPerStream:     upstreamStreamBuffer,
			MaxReceiveBufferPerConnection: upstreamConnBuffer,
		},
	}
	return mc
}

func (mc *mirrorConn) close() { mc.tr.CloseIdleConnections() }

// noteDial keeps the address of a new connection to key ("host:port").
func (mc *mirrorConn) noteDial(key string, ip netip.Addr) {
	mc.mu.Lock()
	if mc.dialled == nil {
		mc.dialled = map[string][]netip.Addr{}
	}
	list := mc.dialled[key]
	if slices.Contains(list, ip) {
		mc.mu.Unlock()
		return
	}
	full := len(list) >= maxDialledAddrs || (list == nil && len(mc.dialled) >= maxDialledHosts)
	if full {
		mc.dialled = map[string][]netip.Addr{}
		list = nil
	}
	mc.dialled[key] = append(list, ip)
	mc.mu.Unlock()
	if full {
		// The gateway forgot the addresses of the open connections, so
		// it closes those that are idle. A connection that a request
		// uses now gets the check when the transport takes it again
		// (see RoundTrip).
		mc.tr.CloseIdleConnections()
	}
}

// dropDenied checks the addresses of the connections to the upstream that
// the transport opened before. When the policy no longer allows one of
// them, for example after a new IP deny rule, it closes the idle
// connections, so that the transport dials again with the addresses that
// the request checked. This runs before the request, because a
// connection that closes while the transport gives it to a request can
// make the request fail.
func (mc *mirrorConn) dropDenied(ctx context.Context, u *upstream) {
	key := strings.ToLower(u.hostPort())
	mc.mu.Lock()
	ips := slices.Clone(mc.dialled[key])
	mc.mu.Unlock()
	var bad []netip.Addr
	for _, ip := range ips {
		if _, err := mc.f.g.checkAddrs(ctx, mc.f.sb, u.label(), u.port, []netip.Addr{ip}); err != nil {
			bad = append(bad, ip)
		}
	}
	if len(bad) == 0 {
		return
	}
	mc.mu.Lock()
	mc.dialled[key] = slices.DeleteFunc(mc.dialled[key], func(a netip.Addr) bool { return slices.Contains(bad, a) })
	mc.mu.Unlock()
	mc.tr.CloseIdleConnections()
}

// setCurrent sets the request of the connection handler that runs now.
func (mc *mirrorConn) setCurrent(rq *mirrorReq) {
	mc.mu.Lock()
	mc.cur = rq
	mc.mu.Unlock()
}

// recCurrent is the rec function of the connection handler. It gives the
// Access to the request that runs now.
func (mc *mirrorConn) recCurrent(a mirror.Access) {
	mc.mu.Lock()
	rq := mc.cur
	mc.mu.Unlock()
	if rq != nil {
		rq.setAccess(a)
	}
}

// RoundTrip sends one request of the mirror to a registry. It checks the
// policy of the sandbox for the host first, and returns a
// *mirror.DeniedError when the policy refuses it.
func (mc *mirrorConn) RoundTrip(req *http.Request) (*http.Response, error) {
	f := mc.f
	closeBody := func() {
		if req.Body != nil {
			req.Body.Close()
		}
	}
	if req.URL == nil || req.URL.Scheme != "https" {
		closeBody()
		return nil, errors.New("the gateway sends only HTTPS requests for the registry mirror")
	}
	host, port, ok := splitHost(req.URL.Host)
	if !ok || host == "" {
		closeBody()
		return nil, &mirror.DeniedError{Host: cleanText(req.URL.Host, 260), RuleID: policy.RuleInvalidRequest, Reason: "The URL has no valid host."}
	}
	if port == 0 {
		port = 443
	}
	rq := mirrorReqFrom(req.Context())
	u := &upstream{host: host, ip: literal(host), port: port, tls: true}
	if u.ip.IsValid() {
		u.host = ""
	}
	path := requestPath(req)
	u.dec = f.decide(policy.Request{Host: host, Port: port}, audit.PathMirror)
	if err := f.pinAddrs(u, false); err != nil {
		closeBody()
		if asDialDenied(err) == nil {
			// The policy allowed the host, but the gateway cannot
			// resolve it. The audit record has the decision of the
			// policy and the error of the mirror.
			rq.note(mirrorHop{label: u.label(), ip: u.ip, port: port, dec: u.dec})
		}
		return nil, mc.dialError(rq, u, err)
	}
	if u.dec.Action == policy.Allow && u.dec.HTTPRules {
		// The gateway makes the request itself, so it checks the HTTP
		// rules of the host for the method and the path, with the
		// addresses that it dials.
		hreq := policy.Request{Host: host, Port: port, Method: req.Method, Path: path, Phase: policy.PhaseHTTP}
		d := f.decide(hreq, audit.PathMirror)
		if d.Action == policy.Allow && len(u.addrs) > 0 {
			d = f.decideAddrs(hreq, u.addrs, d)
		}
		if d.Action != policy.Allow {
			u.dec = d
		}
	}
	hop := mirrorHop{label: u.label(), ip: u.ip, port: port, dec: u.dec}
	rq.note(hop)
	if u.dec.Action != policy.Allow {
		closeBody()
		f.log.Debug("gateway: mirror request denied", "host", hop.label, "port", port, "rule", u.dec.RuleID)
		return nil, &mirror.DeniedError{Host: hop.label, RuleID: u.dec.RuleID, Reason: u.dec.Reason}
	}
	ctx := context.WithValue(req.Context(), mirrorUpKey{}, u)
	if !u.isHostService() {
		mc.dropDenied(ctx, u)
	}
	trace := &httptrace.ClientTrace{GotConn: func(ci httptrace.GotConnInfo) {
		rq.setConnected()
		ip, ok := remoteIP(ci.Conn)
		if !ok || u.isHostService() {
			// A connection through the upstream proxy for a name has no
			// IP address (see proxyConn). A host service has no address
			// to check.
			return
		}
		rq.setRemote(u.label(), port, ip)
		if ci.Reused {
			// dropDenied closed the idle connections to addresses that
			// the policy no longer allows. This check is for a
			// connection that another request used at that time: the
			// gateway ends it, and the request can fail.
			if _, err := f.g.checkAddrs(ctx, f.sb, u.label(), port, []netip.Addr{ip}); err != nil {
				f.log.Debug("gateway: mirror connection to a denied address closed", "host", u.label(), "port", port)
				_ = ci.Conn.Close()
			}
		}
	}}
	resp, err := mc.tr.RoundTrip(req.WithContext(httptrace.WithClientTrace(ctx, trace)))
	if err != nil {
		return nil, mc.dialError(rq, u, err)
	}
	return resp, nil
}

// dialError returns the error of a request whose dial failed. A dial that
// the policy refuses (for example a name with only private addresses)
// gives a *mirror.DeniedError. The upstream connection limit is not a
// policy decision: it gives a plain error, so that the mirror answers 502
// and Docker Engine can try again.
func (mc *mirrorConn) dialError(rq *mirrorReq, u *upstream, err error) error {
	dd := asDialDenied(err)
	if dd == nil {
		return err
	}
	if dd.ruleID == ruleStreamLimit {
		return errors.New(dd.reason)
	}
	d := policy.Decision{Action: policy.Deny, RuleID: dd.ruleID, Reason: dd.reason}
	rq.note(mirrorHop{label: u.label(), ip: u.ip, port: u.port, dec: d})
	return &mirror.DeniedError{Host: u.label(), RuleID: dd.ruleID, Reason: dd.reason}
}

// dial is the dial function of the transport. The request context names
// the upstream that the decision allowed.
func (mc *mirrorConn) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	u, _ := ctx.Value(mirrorUpKey{}).(*upstream)
	// splitHost gives the host in the same form as in RoundTrip: lower
	// case, no trailing dot, and the canonical text of an IP address.
	host, port, ok := splitHost(addr)
	if u == nil || !ok || host != u.label() || port != u.port {
		return nil, &dialDenied{ruleID: policy.RuleInvalidRequest, reason: "The gateway has no decision for this destination."}
	}
	up := *u
	c, err := mc.f.g.dialUpstream(ctx, mc.f.sb, &up)
	if err != nil {
		return nil, err
	}
	if ip, ok := remoteIP(c); ok && !u.isHostService() {
		mc.noteDial(strings.ToLower(u.hostPort()), ip)
	}
	return c, nil
}

// serveMirror serves the registry mirror on one guest connection: a
// connection to netconf.GatewayIP:netconf.MirrorPort, or a CONNECT tunnel
// to netconf.MirrorName:netconf.MirrorPort. It serves HTTP/1.1 only, so
// the requests of the connection come one at a time.
func (f *flow) serveMirror(conn net.Conn) {
	mc := newMirrorConn(f)
	defer mc.close()
	h := f.mirrorHandler(mc, mc.recCurrent)
	tracked := newTrackedConn(conn)
	var active activeCount
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			active.add()
			defer active.done()
			mc.serial.Lock()
			defer mc.serial.Unlock()
			rq := newMirrorReq()
			mc.setCurrent(rq)
			defer mc.setCurrent(nil)
			f.serveMirrorRequest(w, r, h, rq)
		}),
		ReadHeaderTimeout: headTimeout,
		IdleTimeout:       keepAliveIdle,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          f.g.errLog(),
		BaseContext:       func(net.Listener) context.Context { return f.ctx },
	}
	var protos http.Protocols
	protos.SetHTTP1(true)
	srv.Protocols = &protos
	stop := context.AfterFunc(f.ctx, func() { _ = tracked.Close() })
	defer stop()
	_ = srv.Serve(newOneConnListener(tracked, tracked.done))
	active.wait()
}

// serveMirrorRequest gives one guest request to the mirror handler h, and
// writes its audit record. rq gets the Access of the request.
func (f *flow) serveMirrorRequest(w http.ResponseWriter, r *http.Request, h http.Handler, rq *mirrorReq) {
	cw := &countWriter{ResponseWriter: w}
	ctx, cancel := context.WithCancel(context.WithValue(r.Context(), mirrorReqKey{}, rq))
	defer cancel()
	stopWatch := cw.watch(guestWriteStall, cancel)
	defer stopWatch()
	// The record is written also when the handler panics.
	defer f.auditMirror(rq, r, cw)
	open := f.record(audit.PathMirror, netconf.MirrorName, netip.Addr{}, netconf.MirrorPort, policy.Decision{Action: policy.Allow, RuleID: ruleMirror})
	open.Method = cleanText(r.Method, 32)
	open.Path = cleanText(requestPath(r), 2048)
	defer f.opened(open, rq.start, func(rec *audit.Record) {
		rq.live(rec)
		rec.BytesReceived = cw.n.Load()
	})()
	h.ServeHTTP(cw, r.WithContext(ctx))
}

// serveMirrorForward serves an absolute-form request for
// netconf.MirrorName on the forward proxy. The request has its own
// handler and transport, because the requests of one proxy connection can
// run at the same time (HTTP/2).
func (f *flow) serveMirrorForward(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	_, port, _ := splitHost(r.URL.Host)
	scheme := strings.ToLower(r.URL.Scheme)
	if port == 0 {
		port = 80
		if scheme == "https" {
			port = 443
		}
	}
	if d, ok := f.mirrorOff(port, scheme == "http"); !ok {
		rec := f.record(audit.PathForward, netconf.MirrorName, netip.Addr{}, port, d)
		rec.Method = cleanText(r.Method, 32)
		rec.Path = cleanText(requestPath(r), 2048)
		rec.Status = http.StatusForbidden
		rec.DurationMS = time.Since(start).Milliseconds()
		f.audit(rec)
		writeBlocked(w, block{host: netconf.MirrorName, ruleID: d.RuleID, reason: d.Reason}, false)
		return
	}
	mc := newMirrorConn(f)
	defer mc.close()
	rq := newMirrorReq()
	h := f.mirrorHandler(mc, rq.setAccess)
	f.serveMirrorRequest(w, r, h, rq)
}

// mirrorHandler returns the handler of the mirror for the sandbox.
func (f *flow) mirrorHandler(up http.RoundTripper, rec func(mirror.Access)) http.Handler {
	h := f.g.opts.Mirror.SandboxHandler(f.sb.Name, up, rec)
	if f.sb.LocalImages == nil {
		return h
	}
	builder := f.g.opts.Mirror.BuilderHandler(f.sb.Name, up, rec)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.sb.LocalImages() {
			builder.ServeHTTP(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// connectMirror handles CONNECT to netconf.MirrorName on the forward
// proxy: it serves the mirror in the tunnel.
func (f *flow) connectMirror(w http.ResponseWriter, port uint16) {
	if d, ok := f.mirrorOff(port, true); !ok {
		f.denyConn(audit.PathForward, netconf.MirrorName, netip.Addr{}, port, d)
		refuseBlocked(w, block{host: netconf.MirrorName, ruleID: d.RuleID, reason: d.Reason})
		return
	}
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "Sandpit gateway: the connection cannot be tunnelled.", http.StatusInternalServerError)
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Time{})
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		return
	}
	f.serveMirror(newPeekedConn(conn, brw.Reader, conn))
}

// mirrorOff returns the deny decision for a request to netconf.MirrorName
// that the mirror cannot serve: the mirror is off, or the request is not
// plain HTTP to netconf.MirrorPort. ok is true when the mirror can serve
// the request.
func (f *flow) mirrorOff(port uint16, plain bool) (policy.Decision, bool) {
	switch {
	case f.g.opts.Mirror == nil || (f.sb != nil && f.sb.NoMirror):
		return policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleGateway,
			Reason: fmt.Sprintf("The registry mirror is off, so %s does not answer.", netconf.MirrorName),
		}, false
	case port != netconf.MirrorPort || !plain:
		return policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleGateway,
			Reason: fmt.Sprintf("%s is the registry mirror of the gateway. It serves only plain HTTP on port %d.", netconf.MirrorName, netconf.MirrorPort),
		}, false
	}
	return policy.Decision{}, true
}

// isMirrorHost tells if a URL host names the registry mirror.
func isMirrorHost(urlHost string) bool {
	host, _, ok := splitHost(urlHost)
	return ok && host == netconf.MirrorName
}

// auditMirror writes the audit record of one guest request to the mirror.
// A request that went to a registry has the decision of the policy for the
// registry, or the first deny. A request that the mirror answered with no
// request to a registry has the rule ruleMirror. The rate limit of the sandbox
// applies to each request with no connection to a registry, because it costs
// the guest almost nothing.
func (f *flow) auditMirror(rq *mirrorReq, r *http.Request, cw *countWriter) {
	rq.mu.Lock()
	var a mirror.Access
	if rq.access != nil {
		a = *rq.access
	}
	hops, connected, allow, deny, remote := rq.hops, rq.connected, rq.allow, rq.deny, rq.remote
	rq.mu.Unlock()

	host, port := netconf.MirrorName, uint16(netconf.MirrorPort)
	if a.Registry != "" {
		if h, p, ok := splitHost(a.Registry); ok && h != "" {
			host, port = h, 443
			if p != 0 {
				port = p
			}
		}
	}
	what := mirrorWhat(a)
	var rec audit.Record
	switch {
	case deny != nil:
		rec = f.record(audit.PathMirror, deny.label, deny.ip, deny.port, deny.dec)
		rec.Reason = deny.dec.Reason + fmt.Sprintf(" The registry mirror needed %s:%d for %s.", deny.label, deny.port, what)
	case allow != nil:
		rec = f.record(audit.PathMirror, allow.label, allow.ip, allow.port, allow.dec)
		n := "1 request"
		if hops != 1 {
			n = fmt.Sprintf("%d requests", hops)
		}
		rec.Reason = allow.dec.Reason + fmt.Sprintf(" The registry mirror sent %s to registries for %s.", n, what)
		if a.Cached {
			rec.Reason += " It sent the data from its cache."
		}
	default:
		rec = f.record(audit.PathMirror, host, netip.Addr{}, port, policy.Decision{Action: policy.Allow, RuleID: ruleMirror})
		switch {
		case a.Kind == mirror.KindPing:
			rec.Reason = "The registry mirror answered the version check itself."
		case a.Local:
			rec.Reason = fmt.Sprintf("The registry mirror sent %s from the template store of the host, with no request to a registry.", what)
		case a.Cached:
			rec.Reason = fmt.Sprintf("The registry mirror sent %s from its cache, with no request to a registry. The policy of the sandbox let the mirror reach this repository in the last %s.", what, mirror.TagTTL)
		case a.Kind == mirror.KindOther || a.Kind == "":
			rec.Reason = "The registry mirror does not serve this request. Docker Engine then gets the data from the registry itself, through the policy."
		default:
			rec.Reason = fmt.Sprintf("The registry mirror sent no request to a registry for %s.", what)
		}
	}
	switch {
	case a.Error != "" && cw.status >= 400:
		rec.Reason += fmt.Sprintf(" The mirror answered %d: %s.", cw.status, a.Error)
	case a.Error != "":
		// The response stopped after it started, for example when the
		// data did not agree with its digest or the guest closed the
		// connection.
		rec.Reason += fmt.Sprintf(" The response stopped before the end: %s.", a.Error)
	}
	if cw.stalled.Load() {
		rec.Reason += fmt.Sprintf(" The guest took no data for %s, so the gateway ended the response.", guestWriteStall)
	}
	rec.Reason = cleanText(strings.TrimSpace(rec.Reason), 1000)
	if remote.IsValid() && deny == nil {
		rec.IP = addrString(remote)
	}
	rec.Method = cleanText(r.Method, 32)
	rec.Path = cleanText(requestPath(r), 2048)
	rec.Status = cw.status
	rec.BytesReceived = cw.n.Load()
	rec.DurationMS = time.Since(rq.start).Milliseconds()
	switch {
	case connected || deny != nil:
		rec = f.audit(rec)
	case hops > 0 && cw.status >= 400:
		rec = f.auditFailed(rec)
	default:
		rec = f.auditRateLimited(rec)
	}
	f.log.Debug("gateway: mirror request", "host", rec.Host, "kind", a.Kind, "status", rec.Status, "cached", a.Cached, "rule", rec.RuleID)
}

// auditRateLimited writes a record of the flow with the rate limit of the
// sandbox, also for an allow decision.
func (f *flow) auditRateLimited(r audit.Record) audit.Record {
	r = f.redact(r)
	f.g.auditCounted(f.st, r)
	return r
}

// mirrorWhat names the object of a mirror request for an audit record. The
// mirror checked the registry, the repository and the reference, so they
// hold no control characters and no query.
func mirrorWhat(a mirror.Access) string {
	ref := a.Registry + "/" + a.Repo
	if strings.HasPrefix(a.Ref, "sha256:") {
		ref += "@" + a.Ref
	} else if a.Ref != "" {
		ref += ":" + a.Ref
	}
	switch a.Kind {
	case mirror.KindPing:
		return "the version check (/v2/)"
	case mirror.KindManifest:
		return "the manifest " + cleanText(ref, 600)
	case mirror.KindBlob:
		return "the blob " + cleanText(ref, 600)
	}
	return "a request that it does not serve"
}
