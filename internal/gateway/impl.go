package gateway

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// MaxStreams is the largest number of streams that one sandbox can have at
// a time. The gateway closes extra streams.
const MaxStreams = 1024

// Rule IDs of the gateway for decisions that the policy engine does not
// make.
const (
	// ruleStreamLimit is the rule ID of a stream that the gateway closes
	// because the sandbox has MaxStreams streams.
	ruleStreamLimit = "builtin:stream-limit"
	// ruleCredentialMisuse is the rule ID of a request that sends a
	// credential to a host outside its binding.
	ruleCredentialMisuse = "builtin:credential-misuse"
	// ruleNoInterception is the rule ID of a connection that needs TLS
	// interception or HTTP checks that the gateway cannot do.
	ruleNoInterception = "builtin:interception-required"
	// ruleDNSApprovals is the rule ID of a DNS answer that the gateway
	// gives because approvals are on.
	ruleDNSApprovals = "builtin:dns-approvals"

	// ruleUDPBlocked and ruleICMPBlocked are the rule IDs of packets that
	// the network stack dropped.
	ruleUDPBlocked  = "builtin:udp-blocked"
	ruleICMPBlocked = "builtin:icmp-blocked"
)

// streamLimit is MaxStreams. Tests change it.
var streamLimit int64 = MaxStreams

// closingLimit is the largest number of streams of a session that the
// gateway closed and that the helper did not end yet (see finish), over
// streamLimit. Tests change it.
var closingLimit int64 = MaxStreams

// upstreamLimit is the largest number of upstream connections that one
// sandbox can have at a time: spliced streams, connections of the HTTP
// transports (also idle ones) and connections to the upstream proxy. It
// stops one sandbox from using all file descriptors of the daemon. Tests
// change it.
var upstreamLimit int64 = MaxStreams

// Timeouts. They are variables so that tests can change them.
var (
	// sniffTimeout is the time that the client gets to send a complete
	// ClientHello or request line after its first byte. It is also the time
	// for the first byte when the gateway cannot wait longer (see
	// firstByteWait).
	sniffTimeout = 3 * time.Second
	// firstByteTimeout is the longest time that the client gets to send its
	// first byte. A client on a loaded computer can need some seconds
	// between the connection and its ClientHello.
	firstByteTimeout = 30 * time.Second
	// speakWait is the time that a transparent client gets to send its
	// first byte before the gateway dials an allowed destination (see
	// dialSilent). It is a part of the wait for the first byte.
	speakWait = 100 * time.Millisecond
	// dialTimeout is the default timeout of an upstream dial.
	dialTimeout = 15 * time.Second
	// spliceIdle closes a spliced connection with no data in either
	// direction for this time.
	spliceIdle = 30 * time.Minute
	// refuseTimeout is the time that the guest gets to take the answer of
	// a refused connection.
	refuseTimeout = 10 * time.Second
	// headTimeout is the time that the guest gets to send a request head.
	headTimeout = 30 * time.Second
	// keepAliveIdle closes a guest HTTP connection with no request for
	// this time.
	keepAliveIdle = 2 * time.Minute
	// handshakeTimeout is the time of a TLS handshake with the guest.
	handshakeTimeout = 15 * time.Second
	// dnsTimeout is the time for one DNS query of the guest. The resolvers
	// of glibc, musl and BusyBox wait 5 seconds, so a later answer has no
	// reader.
	dnsTimeout = 5 * time.Second
	// dnsAnswerTimeout is the time in which the gateway decides a DNS query
	// and makes the answer, with the decision hooks and all tries of the
	// lookup on the host. After it, the guest gets an error (SERVFAIL)
	// before it gives up.
	dnsAnswerTimeout = 4 * time.Second
	// lookupTimeout is the time of a host name lookup on the host for a
	// connection, with all tries.
	lookupTimeout = 7 * time.Second
	// lookupRetry is the time after which a lookup with no answer starts
	// again. The DNS client of Go asks again only after 5 seconds, so one
	// lost packet would use all the time of a DNS query.
	lookupRetry = time.Second
	// lookupLast is the shortest time of the last try, for a slow DNS
	// server, and for the case that the try joins a lookup of the same name
	// of another connection. With less time, there is no other try.
	lookupLast = 1500 * time.Millisecond
	// processLookupTimeout limits Sandbox.ProcessLookup.
	processLookupTimeout = 2 * time.Second
	// guestWriteStall ends an HTTP response, and a spliced connection that
	// the guest half-closed, when one write to the guest waits for this
	// time: the guest takes no data. The gateway then frees the upstream
	// connection and its buffers.
	guestWriteStall = 5 * time.Minute
)

type gw struct {
	opts    Options
	log     *slog.Logger
	httpLog *log.Logger
	res     Resolver
	// unresolved holds the names that the host cannot resolve (see
	// lookupUnlessProxy).
	unresolved nameCache
	dialFn     func(ctx context.Context, network, addr string) (net.Conn, error)
	hostFn     func(ctx context.Context, port uint16) (net.Conn, error)
	// mcp is the handler of the MCP gateway (see SetMCP), or nil.
	mcp     atomic.Pointer[mcpHolder]
	mu      sync.Mutex
	sandbox map[string]*sbState
}

// sbState is the state of one sandbox.
type sbState struct {
	dns     dnsMap
	streams atomic.Int64
	// upstreams counts the open upstream connections.
	upstreams atomic.Int64
	// limiter limits the rate of the audit records of the sandbox. It is nil
	// when the gateway has no audit log.
	limiter *audit.Limiter
	// misuse limits the reports of credential misuse.
	misuse credentials.MisuseLimiter
	// ownKeys has the time of the last own-credential alert for each host.
	ownKeyMu sync.Mutex
	ownKeys  map[string]time.Time
	// records limits the lookups of DNS records other than addresses.
	records tokenBucket
	// open holds the open connections.
	open openConns

	dropMu    sync.Mutex
	lastDrop  time.Time
	dropped   drops
	dropTimer *time.Timer
}

// drops counts the streams over the limit that no record has yet.
type drops struct {
	n     int
	since time.Time // the time of the first one
	hdr   helperproto.StreamHeader
	many  bool // the streams are for more than one destination
}

func newGateway(opts Options) (*Gateway, error) {
	if opts.Policy == nil {
		return nil, errors.New("gateway: the options have no policy engine")
	}
	g := &gw{opts: opts, sandbox: map[string]*sbState{}}
	g.log = opts.Logger
	if g.log == nil {
		g.log = slog.New(slog.DiscardHandler)
	}
	g.httpLog = slog.NewLogLogger(g.log.Handler(), slog.LevelDebug)
	g.res = opts.Resolver
	if g.res == nil {
		g.res = net.DefaultResolver
	}
	g.dialFn = opts.Dial
	if g.dialFn == nil {
		d := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
		g.dialFn = d.DialContext
	}
	g.hostFn = opts.HostServiceDial
	if g.hostFn == nil {
		g.hostFn = func(ctx context.Context, port uint16) (net.Conn, error) {
			d := &net.Dialer{Timeout: dialTimeout}
			return d.DialContext(ctx, "tcp", netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), port).String())
		}
	}
	return &Gateway{impl: g}, nil
}

// state returns the state of a sandbox, and makes it if necessary.
func (g *gw) state(id string) *sbState {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := g.sandbox[id]
	if st == nil {
		st = &sbState{limiter: g.newAuditLimiter()}
		g.sandbox[id] = st
	}
	return st
}

func (g *gw) forget(id string) {
	g.mu.Lock()
	st := g.sandbox[id]
	delete(g.sandbox, id)
	g.mu.Unlock()
	if st != nil {
		st.flushRecords()
	}
}

// flushRecords writes the summaries of the records that the limits of the
// sandbox held back.
func (st *sbState) flushRecords() {
	st.misuse.Flush()
	if st.limiter != nil {
		st.limiter.Flush()
	}
}

func (g *gw) flushRecords() {
	g.mu.Lock()
	states := slices.Collect(maps.Values(g.sandbox))
	g.mu.Unlock()
	for _, st := range states {
		st.flushRecords()
	}
}

// streamSet holds the open streams of one session.
type streamSet struct {
	mu sync.Mutex
	m  map[net.Conn]struct{}
}

func (s *streamSet) add(c net.Conn) {
	s.mu.Lock()
	s.m[c] = struct{}{}
	s.mu.Unlock()
}

func (s *streamSet) remove(c net.Conn) {
	s.mu.Lock()
	delete(s.m, c)
	s.mu.Unlock()
}

func (s *streamSet) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for c := range s.m {
		_ = c.SetDeadline(now)
		_ = c.Close()
	}
}

func (g *gw) serve(ctx context.Context, sb *Sandbox, sess *helperproto.Session) error {
	if sb == nil || sess == nil {
		return errors.New("gateway: Serve needs a sandbox and a session")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st := g.state(sb.ID)

	// Accept blocks until the session ends, so the end of ctx closes the
	// session.
	stop := context.AfterFunc(ctx, func() { _ = sess.Close() })
	defer stop()

	open := &streamSet{m: map[net.Conn]struct{}{}}
	// live has a place for each stream that the helper has not ended yet:
	// the streams that the gateway handles (at most streamLimit), and the
	// streams that it closed and drains (see finish). A yamux stream has
	// no close timer (see helperproto.FeatureHalfClose), so this bounds
	// the streams of a helper that does not end them: with no free place,
	// the gateway accepts no stream until one ends, and yamux resets the
	// new streams over its accept backlog.
	live := make(chan struct{}, streamLimit+closingLimit)
	var wg sync.WaitGroup
accept:
	for {
		select {
		case live <- struct{}{}:
		case <-sess.Done():
			break accept
		}
		h, conn, err := sess.Accept()
		if err != nil {
			<-live
			break
		}
		over := st.streams.Add(1) > streamLimit
		if over {
			st.streams.Add(-1)
			g.dropStream(sb, st, h)
		}
		open.add(conn)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-live }()
			defer open.remove(conn)
			if !over {
				guest := conn
				if sb.Traffic != nil {
					guest = &trafficConn{Conn: conn, t: sb.Traffic}
				}
				g.serveStream(ctx, sb, h, guest)
				st.streams.Add(-1)
			}
			finish(conn)
		}()
	}
	err := ctx.Err()
	cancel()
	open.closeAll()
	wg.Wait()
	g.flushDrops(sb, st)
	if g.opts.Mirror != nil {
		// The sandbox stopped: the mirror forgets its tag cache and the
		// repositories that its policy allowed.
		g.opts.Mirror.Forget(sb.Name)
	}
	return err
}

// dropGap is the shortest time between two records of dropStream. Tests
// change it.
var dropGap = time.Minute

// dropStream writes the audit record of a stream over the limit. It writes
// at most one record in each dropGap, with the number of dropped streams, so
// that a flood of connections does not flood the log. A timer writes the
// count of the streams that the gateway closed after the last record.
func (g *gw) dropStream(sb *Sandbox, st *sbState, h helperproto.StreamHeader) {
	st.dropMu.Lock()
	now := time.Now()
	d := &st.dropped
	if d.n == 0 {
		d.since = now
	} else if d.hdr.Dst != h.Dst {
		d.many = true
	}
	d.n++
	d.hdr = h
	if wait := dropGap - now.Sub(st.lastDrop); wait > 0 {
		if st.dropTimer == nil {
			st.dropTimer = time.AfterFunc(wait, func() { g.flushDrops(sb, st) })
		}
		st.dropMu.Unlock()
		return
	}
	rec := *d
	*d = drops{}
	st.lastDrop = now
	st.dropMu.Unlock()
	g.writeDrop(sb, rec)
}

// flushDrops writes the record of the streams that the gateway closed and
// that no record counts yet.
func (g *gw) flushDrops(sb *Sandbox, st *sbState) {
	st.dropMu.Lock()
	if st.dropTimer != nil {
		st.dropTimer.Stop()
		st.dropTimer = nil
	}
	d := st.dropped
	st.dropped = drops{}
	if d.n > 0 {
		st.lastDrop = time.Now()
	}
	st.dropMu.Unlock()
	if d.n > 0 {
		g.writeDrop(sb, d)
	}
}

func (g *gw) writeDrop(sb *Sandbox, d drops) {
	pt := audit.PathTCP
	if d.hdr.Type == helperproto.TypeDNS {
		pt = audit.PathDNS
	}
	r := audit.Record{
		Sandbox:  sb.Name,
		IP:       addrString(d.hdr.Dst.Addr()),
		Port:     d.hdr.Dst.Port(),
		PathType: pt,
		Decision: string(policy.Deny),
		RuleID:   ruleStreamLimit,
		Reason:   fmt.Sprintf("The sandbox has %d open connections, the limit. The gateway closed %d new connections.", streamLimit, d.n),
	}
	if d.n > 1 {
		r.Count, r.Since = d.n, d.since.UTC()
	}
	if d.many {
		r.Host, r.IP, r.Port = audit.ManyHosts, "", 0
	}
	g.audit(r)
	g.log.Warn("gateway: stream limit reached", "sandbox", sb.Name, "dropped", d.n)
}

func (g *gw) handleStream(ctx context.Context, sb *Sandbox, h helperproto.StreamHeader, conn net.Conn) {
	if conn == nil {
		return
	}
	defer finish(conn)
	g.serveStream(ctx, sb, h, conn)
}

// serveStream handles one stream, and leaves it to finish.
func (g *gw) serveStream(ctx context.Context, sb *Sandbox, h helperproto.StreamHeader, conn net.Conn) {
	if conn == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			name := ""
			if sb != nil {
				name = sb.Name
			}
			g.log.Error("gateway: panic in a stream handler", "sandbox", name, "type", h.Type, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
		}
	}()
	if sb == nil {
		return
	}
	st := g.state(sb.ID)
	switch h.Type {
	case helperproto.TypeDNS:
		g.handleDNS(ctx, sb, st, h, conn)
	case helperproto.TypeTCP:
		f := newFlow(ctx, g, sb, st, h)
		f.handleTCP(&guestConn{Conn: conn})
	case helperproto.TypeDrop:
		newFlow(ctx, g, sb, st, h).packetsDropped()
	default:
		g.log.Debug("gateway: stream of unknown type", "sandbox", sb.Name, "type", h.Type)
	}
}

// handleTCP routes a guest TCP connection by its destination.
func (f *flow) handleTCP(conn net.Conn) {
	dst := f.hdr.Dst
	ip := dst.Addr().WithZone("").Unmap()
	switch {
	case !dst.IsValid() || !ip.Is4() || dst.Port() == 0:
		f.denyConn(audit.PathTCP, "", ip, dst.Port(), policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleInvalidRequest,
			Reason: "The connection has no valid IPv4 destination.",
		})
	case ip == netconf.GatewayIP && dst.Port() == netconf.ProxyPort:
		f.serveForward(conn)
	case ip == netconf.GatewayIP && dst.Port() == netconf.MirrorPort:
		if d, ok := f.mirrorOff(netconf.MirrorPort, true); !ok {
			f.denyConn(audit.PathTCP, netconf.MirrorName, ip, dst.Port(), d)
			return
		}
		f.serveMirror(conn)
	case ip == netconf.GatewayIP && dst.Port() == netconf.MCPPort:
		f.serveMCPConn(conn)
	case ip == netconf.HostServicesIP:
		f.serveHostService(conn, dst.Port())
	case netconf.GuestPrefix.Contains(ip):
		f.denyConn(audit.PathTCP, "", ip, dst.Port(), policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleGateway,
			Reason: fmt.Sprintf("%s is an address of the sandbox network. It cannot be a destination.", netip.AddrPortFrom(ip, dst.Port())),
		})
	default:
		f.serveTransparent(conn, ip, dst.Port())
	}
}

// finish closes a guest stream. A yamux close only ends the write side, so
// it then reads, and drops, the data of the helper until the helper ends
// its side. The stream has no close timer (see helperproto.FeatureHalfClose),
// and a stream that the gateway no longer reads would keep up to one
// window of data: so it reads until the end. The helper ends its side when
// the guest closes the connection, or when the guest sends nothing for a
// time (netstack lingerIdle). A helper with no half-close feature has the
// close timer of yamux, which ends the stream after 5 minutes. The end of
// the session, or a deadline of Serve, also ends the read.
func finish(conn net.Conn) {
	_ = conn.Close()
	_ = conn.SetReadDeadline(time.Time{})
	buf := make([]byte, 4096)
	for {
		if _, err := conn.Read(buf); err != nil {
			return
		}
	}
}

// errLog is the logger of the HTTP servers and proxies. Their messages go
// to the debug level.
func (g *gw) errLog() *log.Logger { return g.httpLog }

// audit writes a record if the gateway has an audit log. The audit log
// also sends the network.decision event.
func (g *gw) audit(r audit.Record) {
	if g.opts.Audit == nil {
		return
	}
	g.opts.Audit.Write(r)
}

func addrString(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	return a.WithZone("").Unmap().String()
}
