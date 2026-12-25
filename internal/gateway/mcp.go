package gateway

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// The route of the MCP gateway.
//
// The gateway serves the MCP gateway of each sandbox at
// netconf.MCPName:netconf.MCPPort, which is netconf.GatewayIP in the
// guest. Gateway.SetMCP gives the handler (the broker of package mcpgw).
// Requests come in three ways, and all go to the same handler:
//
//   - a connection to netconf.GatewayIP:netconf.MCPPort;
//   - an absolute-form request for http://mcp.sandpit.internal:8811/ on
//     the forward proxy, from a client that does not read NO_PROXY;
//   - a CONNECT tunnel to mcp.sandpit.internal:8811 on the forward proxy.
//
// The route is plain HTTP/1.1 on the private link. The handler checks the
// Host header, the Origin header and the token of the sandbox. With no
// handler, or for a sandbox with Sandbox.NoMCP, the gateway denies each
// way with policy.RuleGateway. A request that is not plain HTTP to port
// netconf.MCPPort is denied with the same rule.
//
// The gateway writes no audit record for a request that the handler
// serves: the broker writes one record for each call to a tool, a prompt
// or a resource, and the UpstreamTransport writes one record for each
// connection to an MCP server.

// MCPHandler is the MCP gateway of the daemon. The broker of package
// mcpgw satisfies it through an adapter. Its methods must be safe for
// concurrent use.
type MCPHandler interface {
	// Handler returns the HTTP handler of the MCP gateway of one sandbox.
	// The gateway calls it for each guest request to the MCP gateway, and
	// sends the request to the handler. sb has the agent and the MCP token
	// of the sandbox. The handler must check the token. A nil handler
	// denies the request.
	Handler(sb *Sandbox) http.Handler
}

// mcpHeadTimeout is the time that the guest gets to send a request head to
// the MCP gateway.
const mcpHeadTimeout = 15 * time.Second

// mcpHolder holds the MCP handler, so that an atomic pointer can hold the
// interface.
type mcpHolder struct{ h MCPHandler }

// SetMCP sets the MCP gateway that the gateway serves at
// netconf.MCPName:netconf.MCPPort. Nil turns the MCP gateway off: the
// gateway then denies connections to it with policy.RuleGateway. SetMCP
// is safe for concurrent use. A request that runs keeps the handler that
// it got. The next request, also on a guest connection that is open, gets
// the new handler, or the deny.
func (g *Gateway) SetMCP(h MCPHandler) { g.impl.setMCP(h) }

func (g *gw) setMCP(h MCPHandler) {
	if h == nil {
		g.mcp.Store(nil)
		return
	}
	g.mcp.Store(&mcpHolder{h: h})
}

// mcpHandler returns the MCP handler, or nil.
func (g *gw) mcpHandler() MCPHandler {
	if p := g.mcp.Load(); p != nil {
		return p.h
	}
	return nil
}

// isMCPHost tells if a URL host names the MCP gateway.
func isMCPHost(urlHost string) bool {
	host, _, ok := splitHost(urlHost)
	return ok && host == netconf.MCPName
}

// mcpOff returns the deny decision for a request to netconf.MCPName.
func mcpOff() policy.Decision {
	return policy.Decision{
		Action: policy.Deny,
		RuleID: policy.RuleGateway,
		Reason: fmt.Sprintf("The MCP gateway is off for this sandbox, so %s does not answer.", netconf.MCPName),
	}
}

// mcpRoute returns the handler of the MCP gateway of the sandbox for a
// request to netconf.MCPName on port. plain tells that the request is
// plain HTTP. It returns a deny decision and false when the gateway cannot
// serve the request: the MCP gateway is off, or the request is not plain
// HTTP to netconf.MCPPort.
func (f *flow) mcpRoute(port uint16, plain bool) (http.Handler, policy.Decision, bool) {
	mh := f.g.mcpHandler()
	if mh == nil || f.sb.NoMCP {
		return nil, mcpOff(), false
	}
	if port != netconf.MCPPort || !plain {
		return nil, policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleGateway,
			Reason: fmt.Sprintf("%s is the MCP gateway of the sandbox. It serves only plain HTTP on port %d.", netconf.MCPName, netconf.MCPPort),
		}, false
	}
	h := mh.Handler(f.sb)
	if h == nil {
		return nil, mcpOff(), false
	}
	return h, policy.Decision{}, true
}

// serveMCPConn handles a guest connection to
// netconf.GatewayIP:netconf.MCPPort.
func (f *flow) serveMCPConn(conn net.Conn) {
	if _, d, ok := f.mcpRoute(netconf.MCPPort, true); !ok {
		f.denyConn(audit.PathTCP, netconf.MCPName, netconf.GatewayIP, netconf.MCPPort, d)
		return
	}
	f.serveMCP(conn, audit.PathTCP, netconf.GatewayIP)
}

// serveMCP serves the MCP gateway on one guest connection: a connection
// to netconf.GatewayIP:netconf.MCPPort, or a CONNECT tunnel to
// netconf.MCPName:netconf.MCPPort. It serves HTTP/1.1 only. pt and ip are
// the path type and the address of the audit record of a denied request.
//
// The gateway finds the handler again for each request, so that
// Gateway.SetMCP with nil also stops the requests of a connection that is
// open. The deny then closes the connection.
func (f *flow) serveMCP(conn net.Conn, pt audit.PathType, ip netip.Addr) {
	tracked := newTrackedConn(conn)
	var active activeCount
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			active.add()
			defer active.done()
			start := time.Now()
			h, d, ok := f.mcpRoute(netconf.MCPPort, true)
			if !ok {
				f.denyMCPRequest(w, r, pt, ip, netconf.MCPPort, d, start, true)
				return
			}
			f.serveMCPRequest(w, r, h)
		}),
		ReadHeaderTimeout: mcpHeadTimeout,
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

// serveMCPRequest gives one guest request to the handler of the MCP
// gateway. The request ends when the guest takes no data for
// guestWriteStall (see countWriter.watch), so that a guest that does not
// read cannot hold the buffers of the broker.
func (f *flow) serveMCPRequest(w http.ResponseWriter, r *http.Request, h http.Handler) {
	cw := &countWriter{ResponseWriter: w}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopWatch := cw.watch(guestWriteStall, cancel)
	defer stopWatch()
	start := time.Now()
	defer func() {
		// No header value and no path: the path can name a server, and
		// the log has no guest data that it does not need.
		f.log.Debug("gateway: MCP gateway request", "method", cleanText(r.Method, 32), "status", cw.status,
			"bytes", cw.n.Load(), "stalled", cw.stalled.Load(), "duration", time.Since(start).Round(time.Millisecond))
	}()
	h.ServeHTTP(cw, r.WithContext(ctx))
}

// serveMCPForward serves an absolute-form request for netconf.MCPName on
// the forward proxy. The handler gets the request in origin form.
func (f *flow) serveMCPForward(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	_, port, _ := splitHost(r.URL.Host)
	scheme := strings.ToLower(r.URL.Scheme)
	if port == 0 {
		port = 80
		if scheme == "https" {
			port = 443
		}
	}
	h, d, ok := f.mcpRoute(port, scheme == "http")
	if !ok {
		f.denyMCPRequest(w, r, audit.PathForward, netip.Addr{}, port, d, start, false)
		return
	}
	in := r.Clone(r.Context())
	in.URL.Scheme, in.URL.Host = "", ""
	in.RequestURI = r.URL.RequestURI()
	in.Header.Del("Proxy-Authorization")
	in.Header.Del("Proxy-Connection")
	f.serveMCPRequest(w, in, h)
}

// denyMCPRequest refuses one request to the MCP gateway with d, and writes
// its audit record, with no path. closeConn closes the guest connection
// after the answer.
func (f *flow) denyMCPRequest(w http.ResponseWriter, r *http.Request, pt audit.PathType, ip netip.Addr, port uint16, d policy.Decision, start time.Time, closeConn bool) {
	rec := f.record(pt, netconf.MCPName, ip, port, d)
	rec.Method = cleanText(r.Method, 32)
	rec.Status = http.StatusForbidden
	rec.DurationMS = time.Since(start).Milliseconds()
	f.audit(rec)
	writeBlocked(w, block{host: netconf.MCPName, ruleID: d.RuleID, reason: d.Reason}, closeConn)
}

// connectMCP handles CONNECT to netconf.MCPName on the forward proxy: it
// serves the MCP gateway in the tunnel.
func (f *flow) connectMCP(w http.ResponseWriter, port uint16) {
	_, d, ok := f.mcpRoute(port, true)
	if !ok {
		f.denyConn(audit.PathForward, netconf.MCPName, netip.Addr{}, port, d)
		refuseBlocked(w, block{host: netconf.MCPName, ruleID: d.RuleID, reason: d.Reason})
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
	f.serveMCP(newPeekedConn(conn, brw.Reader, conn), audit.PathForward, netip.Addr{})
}
