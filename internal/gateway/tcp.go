package gateway

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/gateway/sniff"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// serveTransparent handles a connection that the guest made with no proxy
// settings. It finds the host name in the first bytes: the TLS SNI, the
// HTTP Host header, or else the DNS map of the sandbox. Data that a TLS or
// HTTP server can read never takes the raw path, because the gateway would
// then not check the SNI or the Host header.
//
// A placeholder address (see dnsMap.placeholder) is not a destination: the
// gateway decides on the name and resolves the name for the dial.
//
// When the guest is silent, the gateway dials an allowed destination and
// waits for the first side that speaks (see dialSilent).
func (f *flow) serveTransparent(conn net.Conn, ip netip.Addr, port uint16) {
	br := bufio.NewReaderSize(conn, sniff.MaxPeek)
	start := time.Now()
	name, placeholder := f.st.dns.entry(ip, time.Now())
	dst := ip
	if placeholder {
		dst = netip.Addr{}
	}
	guest := newPeekedConn(conn, br, conn)
	var early *earlyDial
	wait := firstByteTimeout
	spoke := guestSpeaks(conn, br, min(speakWait, wait))
	if !spoke {
		var first speaker
		var httpRules bool
		early, first, httpRules = f.dialSilent(conn, br, name, dst, port, start.Add(wait))
		switch first {
		case serverSpoke:
			f.splice(guest, early.up, early.u, audit.PathTCP)
			return
		case serverEnded:
			f.splice(guardSilent(guest, br, serverEndedFirst), early.up, early.u, audit.PathTCP)
			return
		}
		spoke = first == guestSpoke
		if early == nil || early.err != nil {
			// There is no server that can speak.
			wait = firstByteWait(port, httpRules)
			spoke = guestSpeaks(conn, br, untilEnd(start.Add(wait)))
		}
	}
	var res sniff.Result
	if spoke {
		res = sniff.Sniff(br, conn.SetReadDeadline, sniffTimeout)
	}
	switch {
	case res.Protocol == sniff.HTTP:
		early.close(f, "HTTP host", cmp.Or(transparentHost(res.Host), name, addrString(dst)))
		f.servePlain(guest, &plainTarget{pathType: audit.PathTransparent, ip: dst, mapIP: ip, port: port, early: early})
	case res.Protocol == sniff.TLS && res.Partial:
		early.close(f, "", cmp.Or(name, addrString(dst)))
		f.denyTLS(guest, audit.PathTransparent, name, dst, port, incompleteHello())
	case res.Protocol == sniff.TLS:
		host := transparentHost(res.Host)
		if host == "" {
			host = name
		}
		u := &upstream{host: host, ip: dst, port: port, tls: true}
		u.dec = f.decide(policy.Request{Host: host, IP: dst, Port: port}, audit.PathTransparent)
		if err := f.pinAddrs(u, true); err != nil {
			early.close(f, sniName, u.label())
			f.dialFailedTLS(guest, audit.PathTransparent, u, err)
			return
		}
		intercept := u.dec.Action == policy.Allow && f.needsIntercept(host, dst, port, u.dec)
		up := early.take(f, u, intercept, sniName)
		if u.dec.Action != policy.Allow {
			f.denyTLS(guest, audit.PathTransparent, host, dst, port, u.dec)
			return
		}
		if intercept {
			f.intercept(guest, u, audit.PathTransparent)
			return
		}
		if up != nil {
			f.splice(guest, up, u, audit.PathTransparent)
			return
		}
		if err := early.failed(u); err != nil {
			f.dialFailedTLS(guest, audit.PathTransparent, u, err)
			return
		}
		f.spliceTLS(guest, u, audit.PathTransparent)
	default:
		if early != nil {
			// The early dial has the decision of this path.
			if early.err != nil {
				f.dialFailed(audit.PathTCP, early.u, early.err)
				return
			}
			f.splice(guardSilent(guest, br, guestSilent(wait)), early.up, early.u, audit.PathTCP)
			return
		}
		u := &upstream{host: name, ip: dst, port: port, tls: true}
		u.dec = f.decide(policy.Request{Host: name, IP: dst, Port: port}, audit.PathTCP)
		if err := f.pinAddrs(u, false); err != nil {
			f.dialFailed(audit.PathTCP, u, err)
			return
		}
		if u.dec.Action == policy.Allow && u.dec.HTTPRules {
			u.dec = f.notHTTP(u)
		}
		if u.dec.Action != policy.Allow {
			f.denyConn(audit.PathTCP, name, dst, port, u.dec)
			return
		}
		f.spliceUpstream(guardSilent(guest, br, guestSilent(wait)), u, audit.PathTCP)
	}
}

// sniName is the place of the host name in a TLS ClientHello, for the text
// of a record.
const sniName = "TLS server name"

// errLateProtocol stops a raw stream whose guest sent TLS or HTTP after the
// stream went raw.
var errLateProtocol = errors.New("the guest sent TLS or HTTP on a raw stream")

// lateGuard is the guest side of a raw stream when the guest sent nothing
// before the stream went raw. The server can speak first (as in SMTP or
// MySQL). But a guest can also wait, and then send TLS or HTTP
// that the gateway did not check. When the guest sends its first bytes
// before the server sent anything, the guard reads them as Sniff does, and
// stops the stream for TLS or HTTP. A server that speaks first is not a
// TLS or HTTP server, so its clients are not stopped.
type lateGuard struct {
	net.Conn // the guest
	br       *bufio.Reader
	// why tells why the stream went raw, for the audit record.
	why string
	// upData tells if the upstream sent data. splice sets it.
	upData  func() bool
	checked bool
	blocked atomic.Bool
}

// guardSilent returns the guest for the raw path: a lateGuard when the
// guest sent nothing until now. br is the reader of the sniff. why tells why
// the stream goes raw (see guestSilent).
func guardSilent(guest net.Conn, br *bufio.Reader, why string) net.Conn {
	if br.Buffered() > 0 {
		return guest
	}
	return &lateGuard{Conn: guest, br: br, why: why}
}

// serverEndedFirst and guestSilent are the values of lateGuard.why.
const serverEndedFirst = "the server closed its side first"

func guestSilent(wait time.Duration) string {
	return fmt.Sprintf("the guest sent nothing for %s", wait)
}

func (g *lateGuard) Read(p []byte) (int, error) {
	if !g.checked {
		if _, err := g.br.Peek(1); err != nil {
			return 0, err
		}
		g.checked = true
		if g.upData == nil || !g.upData() {
			if res := sniff.Sniff(g.br, g.Conn.SetReadDeadline, sniffTimeout); res.Protocol != sniff.Unknown {
				g.blocked.Store(true)
				return 0, errLateProtocol
			}
		}
	}
	return g.Conn.Read(p)
}

func (g *lateGuard) CloseWrite() error { return closeWrite(g.Conn) }

// incompleteHello is the decision for a connection that starts as TLS, but
// with no complete and valid ClientHello. The gateway cannot check the
// server name, and the server can still read the data, so it denies the
// connection.
func incompleteHello() policy.Decision {
	return policy.Decision{
		Action: policy.Deny,
		RuleID: policy.RuleInvalidRequest,
		Reason: fmt.Sprintf("The connection starts as TLS, but the gateway did not get a complete and valid ClientHello in %s and %d KiB, so it cannot check the server name.", sniffTimeout, sniff.MaxPeek>>10),
	}
}

// transparentHost returns the host name from an SNI or a Host header on
// the transparent path. An IP literal is not a name: the gateway then
// uses the destination address. An alias of host.sandpit.internal gives that
// name.
func transparentHost(h string) string {
	if literal(h).IsValid() {
		return ""
	}
	return netconf.Canonical(h)
}

// noInterception is the decision for a connection to a host with HTTP
// rules that does not carry TLS or HTTP. The gateway cannot check the
// rules, so it denies the connection.
func noInterception(host string, port uint16) policy.Decision {
	return policy.Decision{
		Action: policy.Deny,
		RuleID: ruleNoInterception,
		Reason: fmt.Sprintf("HTTP rules apply to %s:%d, but the connection does not carry TLS or HTTP, so the gateway cannot check them.", host, port),
	}
}

// spliceUpstream dials the upstream and copies bytes both ways. It writes
// one audit record at the end, with the bytes and the duration.
func (f *flow) spliceUpstream(guest net.Conn, u *upstream, pt audit.PathType) {
	up, err := f.g.dialUpstream(f.ctx, f.sb, u)
	if err != nil {
		f.dialFailed(pt, u, err)
		return
	}
	f.splice(guest, up, u, pt)
}

// spliceTLS is spliceUpstream for a guest that started TLS.
func (f *flow) spliceTLS(guest net.Conn, u *upstream, pt audit.PathType) {
	up, err := f.g.dialUpstream(f.ctx, f.sb, u)
	if err != nil {
		f.dialFailedTLS(guest, pt, u, err)
		return
	}
	f.splice(guest, up, u, pt)
}

// dialFailed writes the audit record of a failed dial.
func (f *flow) dialFailed(pt audit.PathType, u *upstream, err error) {
	if dd := asDialDenied(err); dd != nil {
		f.denyConn(pt, u.label(), u.ip, u.port, policy.Decision{Action: policy.Deny, RuleID: dd.ruleID, Reason: dd.reason})
		return
	}
	r := f.record(pt, u.label(), u.ip, u.port, u.dec)
	r.Reason = cleanText("The gateway allowed the connection, but the upstream dial failed: "+err.Error(), 500)
	r.DurationMS = time.Since(f.start).Milliseconds()
	r = f.auditFailed(r)
	f.log.Debug("gateway: upstream dial failed", "host", r.Host, "port", u.port, "err", r.Reason)
}

// splice copies bytes between the guest and a dialled upstream, and writes
// the audit record.
func (f *flow) splice(guest, up net.Conn, u *upstream, pt audit.PathType) {
	f.countUnread(u)
	r := f.record(pt, u.label(), u.ip, u.port, u.dec)
	if ip, ok := remoteIP(up); ok && !u.isHostService() {
		r.IP = addrString(ip)
	}
	lg, _ := guest.(*lateGuard)
	if lg != nil {
		cc := &countConn{Conn: up}
		lg.upData = func() bool { return cc.read.Load() > 0 }
		up = cc
	}
	var n byteCount
	remove := f.opened(r, f.start, n.live)
	splice(f.ctx, guest, up, spliceIdle, &n)
	remove()
	n.live(&r)
	r.DurationMS = time.Since(f.start).Milliseconds()
	if lg != nil && lg.blocked.Load() {
		r.Decision = string(policy.Deny)
		r.RuleID = policy.RuleInvalidRequest
		r.Reason = fmt.Sprintf("The guest sent TLS or HTTP too late: the connection was raw TCP already, because %s. The gateway checks the server name and the Host header only at the start of a connection, so it closed the connection.", lg.why)
	}
	f.audit(r)
}

// serveHostService handles a connection to host.sandpit.internal. Only a
// rule for the port opens it.
func (f *flow) serveHostService(conn net.Conn, port uint16) {
	ip := netconf.HostServicesIP
	u := &upstream{host: netconf.HostName, ip: ip, port: port, tls: true}
	u.dec = f.decide(policy.Request{Host: netconf.HostName, IP: ip, Port: port}, audit.PathTCP)
	if u.dec.Action != policy.Allow {
		f.denyConn(audit.PathTCP, netconf.HostName, ip, port, u.dec)
		return
	}
	if !u.dec.HTTPRules {
		f.spliceUpstream(conn, u, audit.PathTCP)
		return
	}
	// HTTP rules apply: only plain HTTP can be checked.
	br := bufio.NewReaderSize(conn, sniff.MaxPeek)
	var res sniff.Result
	if guestSpeaks(conn, br, firstByteWait(port, true)) {
		res = sniff.Sniff(br, conn.SetReadDeadline, sniffTimeout)
	}
	if res.Protocol != sniff.HTTP {
		f.denyConn(audit.PathTCP, netconf.HostName, ip, port, noInterception(netconf.HostName, port))
		return
	}
	f.servePlain(newPeekedConn(conn, br, conn), &plainTarget{
		pathType: audit.PathTransparent, fixed: true, host: netconf.HostName, ip: ip, port: port,
	})
}

// serveForward serves the forward proxy (gateway.sandpit.internal:3128):
// CONNECT and absolute URLs. Requests for registry.sandpit.internal go to
// the registry mirror (see serveMirrorForward and connectMirror), and
// requests for mcp.sandpit.internal go to the MCP gateway (see
// serveMCPForward and connectMCP).
func (f *flow) serveForward(conn net.Conn) {
	f.servePlain(conn, &plainTarget{pathType: audit.PathForward, proxy: true})
}

// handleConnect handles one CONNECT request on the forward proxy.
func (f *flow) handleConnect(w http.ResponseWriter, r *http.Request) {
	host, port, ok := parseAuthority(r.Host)
	if !ok {
		const msg = "Sandpit gateway: CONNECT needs host:port."
		rec := f.record(audit.PathForward, cleanText(r.Host, 260), netip.Addr{}, 0, policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleInvalidRequest,
			Reason: msg,
		})
		rec.Method = http.MethodConnect
		rec.Status = http.StatusBadRequest
		rec.DurationMS = time.Since(f.start).Milliseconds()
		f.audit(rec)
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	if r.ProtoMajor != 1 {
		// An HTTP/2 stream cannot be taken over as a connection, so the
		// gateway refuses it before any decision or dial.
		const msg = "Sandpit gateway: CONNECT needs HTTP/1.1 on the forward proxy."
		rec := f.record(audit.PathForward, host, literal(host), port, policy.Decision{
			Action: policy.Deny,
			RuleID: policy.RuleInvalidRequest,
			Reason: "CONNECT needs HTTP/1.1 on the forward proxy. The guest sent it with HTTP/2.",
		})
		rec.Method = http.MethodConnect
		rec.Status = http.StatusNotImplemented
		rec.DurationMS = time.Since(f.start).Milliseconds()
		f.audit(rec)
		http.Error(w, msg, http.StatusNotImplemented)
		return
	}
	if host == netconf.MirrorName {
		f.connectMirror(w, port)
		return
	}
	if host == netconf.MCPName {
		f.connectMCP(w, port)
		return
	}
	u := &upstream{host: host, ip: literal(host), port: port, tls: true}
	if u.ip.IsValid() {
		u.host = ""
	}
	u.dec = f.decide(policy.Request{Host: host, Port: port}, audit.PathForward)
	if err := f.pinAddrs(u, true); err != nil {
		f.connectFailed(w, u, err)
		return
	}
	if u.dec.Action != policy.Allow {
		f.denyConn(audit.PathForward, u.label(), u.ip, port, u.dec)
		refuseBlocked(w, f.blocked(u, u.dec))
		return
	}
	intercept := f.needsIntercept(u.host, u.ip, port, u.dec)
	var up net.Conn
	if !intercept {
		// Dial first, so that a failure gets an HTTP answer.
		var err error
		up, err = f.g.dialUpstream(f.ctx, f.sb, u)
		if err != nil {
			f.connectFailed(w, u, err)
			return
		}
	}
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		if up != nil {
			r := f.record(audit.PathForward, u.label(), u.ip, u.port, u.dec)
			if ip, ok := remoteIP(up); ok {
				r.IP = addrString(ip)
			}
			r.Method = http.MethodConnect
			r.Status = http.StatusInternalServerError
			r.Reason = cleanText("The gateway connected to the upstream server, but it cannot take over the guest connection for the tunnel, so it closed both: "+err.Error(), 500)
			r.DurationMS = time.Since(f.start).Milliseconds()
			f.audit(r)
			up.Close()
		}
		http.Error(w, "Sandpit gateway: the connection cannot be tunnelled.", http.StatusInternalServerError)
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Time{})
	if _, err := conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		if up != nil {
			up.Close()
		}
		return
	}
	br := bufio.NewReaderSize(brw.Reader, sniff.MaxPeek)
	guest := newPeekedConn(conn, br, brw.Reader)
	f.tunnel(guest, br, u, up, intercept)
}

// connectFailed writes the record and the answer of a CONNECT that the
// gateway cannot dial.
func (f *flow) connectFailed(w http.ResponseWriter, u *upstream, err error) {
	f.dialFailed(audit.PathForward, u, err)
	if dd := asDialDenied(err); dd != nil {
		refuseBlocked(w, f.blockedDial(u, dd))
		return
	}
	h := http.Header{"Content-Type": {"text/plain; charset=utf-8"}}
	msg := "Sandpit gateway: the connection to the upstream server failed: " + cleanText(err.Error(), 300) + "\n"
	refuseConnect(w, http.StatusBadGateway, "Sandpit cannot connect to "+u.hostPort(), h, []byte(msg))
}

// tunnel handles the stream in a CONNECT tunnel. up is the dialled
// upstream, or nil when the gateway intercepts the tunnel.
func (f *flow) tunnel(guest net.Conn, br *bufio.Reader, u *upstream, up net.Conn, intercept bool) {
	wait, spoke := firstByteTimeout, false
	if up != nil {
		// The server can speak first (see serverfirst.go).
		var first speaker
		up, first = firstSpeaker(guest, br, up, time.Now().Add(wait))
		switch first {
		case serverSpoke:
			f.splice(guest, up, u, audit.PathForward)
			return
		case serverEnded:
			f.splice(guardSilent(guest, br, serverEndedFirst), up, u, audit.PathForward)
			return
		}
		spoke = first == guestSpoke
	} else {
		wait = firstByteWait(u.port, u.dec.HTTPRules)
		spoke = guestSpeaks(guest, br, wait)
	}
	var res sniff.Result
	if spoke {
		res = sniff.Sniff(br, guest.SetReadDeadline, sniffTimeout)
	}
	closeUp := func() {
		if up != nil {
			up.Close()
			up = nil
		}
	}
	switch {
	case res.Protocol == sniff.TLS && res.Partial:
		closeUp()
		f.denyTLS(guest, audit.PathForward, u.label(), u.ip, u.port, incompleteHello())
	case res.Protocol == sniff.TLS:
		if sni := transparentHost(res.Host); sni != "" && sni != u.host {
			// The SNI names another host than CONNECT. That host must
			// be allowed too, and its rules apply. The guest talks to the
			// SNI host, so the gateway sends the stream there, and the
			// SNI host alone tells if TLS must be decrypted.
			if up != nil {
				// The gateway dialled the CONNECT host before it saw
				// the SNI. It closes that connection with no byte sent,
				// and the record tells so.
				f.closedUnused(audit.PathForward, u, up, sniName, sni)
			}
			closeUp()
			d := f.decide(policy.Request{Host: sni, Port: u.port}, audit.PathForward)
			su := &upstream{host: sni, port: u.port, dec: d, tls: true}
			if err := f.pinAddrs(su, true); err != nil {
				f.dialFailedTLS(guest, audit.PathForward, su, err)
				return
			}
			d = su.dec
			if d.Action != policy.Allow {
				f.denyTLS(guest, audit.PathForward, sni, netip.Addr{}, u.port, d)
				return
			}
			if f.needsIntercept(sni, netip.Addr{}, u.port, d) {
				f.intercept(guest, su, audit.PathForward)
				return
			}
			f.spliceTLS(guest, su, audit.PathForward)
			return
		}
		if intercept {
			f.intercept(guest, u, audit.PathForward)
			return
		}
		f.splice(guest, up, u, audit.PathForward)
	case res.Protocol == sniff.HTTP:
		// Plain HTTP in a tunnel: check each request. Each request must
		// name the CONNECT host.
		closeUp()
		f.servePlain(guest, &plainTarget{pathType: audit.PathForward, fixed: true, tunnel: true, host: u.host, ip: u.ip, port: u.port})
	default:
		if u.dec.HTTPRules {
			closeUp()
			f.denyConn(audit.PathForward, u.label(), u.ip, u.port, f.notHTTP(u))
			return
		}
		guest = guardSilent(guest, br, guestSilent(wait))
		if up == nil {
			f.spliceUpstream(guest, u, audit.PathForward)
			return
		}
		f.splice(guest, up, u, audit.PathForward)
	}
}

// parseAuthority reads "host:port" of a CONNECT request. The host is in
// lower case with no trailing dot; an IPv6 literal has no brackets. An alias
// of host.sandpit.internal gives that name.
func parseAuthority(s string) (string, uint16, bool) {
	h, p, err := net.SplitHostPort(s)
	if err != nil || h == "" {
		return "", 0, false
	}
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil || n == 0 {
		return "", 0, false
	}
	if a := literal(h); a.IsValid() {
		return a.String(), uint16(n), true
	}
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	if h == "" {
		return "", 0, false
	}
	return netconf.Canonical(h), uint16(n), true
}

// writeBlocked writes the blocked page.
func writeBlocked(w http.ResponseWriter, b block, closeConn bool) {
	status, h, body := blockedPage(b)
	for k, v := range h {
		w.Header()[k] = v
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if closeConn {
		w.Header().Set("Connection", "close")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// refuseBlocked answers a CONNECT that the policy blocks. Most programs do
// not show the page of a failed CONNECT, but only its status, and many also
// the text of the status line. So this text names Sandpit and the rule.
func refuseBlocked(w http.ResponseWriter, b block) {
	status, h, body := blockedPage(b)
	refuseConnect(w, status, blockedTitle+" ("+asciiText(b.ruleID, 100)+")", h, body)
}

// refuseConnect answers a CONNECT with a status, a text for the status line,
// headers and a body, and closes the connection. An http.ResponseWriter has
// no function to set the text, so refuseConnect takes over the connection.
func refuseConnect(w http.ResponseWriter, status int, text string, h http.Header, body []byte) {
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Connection", "close")
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		for k, v := range h {
			w.Header()[k] = v
		}
		w.WriteHeader(status)
		_, _ = w.Write(body)
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(refuseTimeout))
	h.Set("Date", time.Now().UTC().Format(http.TimeFormat))
	var b bytes.Buffer
	fmt.Fprintf(&b, "HTTP/1.1 %d %s\r\n", status, asciiText(text, 200))
	_ = h.Write(&b)
	b.WriteString("\r\n")
	b.Write(body)
	_, _ = conn.Write(b.Bytes())
}

// alertAccessDenied is the TLS record of the fatal alert access_denied
// (RFC 8446, section 6). It is the same in all TLS versions.
var alertAccessDenied = []byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 49}

// denyTLS is denyConn for a guest that started TLS. The gateway cannot show
// a page without decryption. The guest gets the TLS alert access_denied, so
// that its error tells of a denied access and not of a broken connection.
func (f *flow) denyTLS(guest net.Conn, pt audit.PathType, host string, ip netip.Addr, port uint16, d policy.Decision) {
	writeDenied(guest)
	f.denyConn(pt, host, ip, port, d)
}

// writeDenied sends the TLS alert of denyTLS.
func writeDenied(guest net.Conn) {
	_ = guest.SetWriteDeadline(time.Now().Add(refuseTimeout))
	_, _ = guest.Write(alertAccessDenied)
}

// dialFailedTLS is dialFailed for a guest that started TLS: when the policy
// denies the dial, the guest gets the alert of denyTLS.
func (f *flow) dialFailedTLS(guest net.Conn, pt audit.PathType, u *upstream, err error) {
	if asDialDenied(err) != nil {
		writeDenied(guest)
	}
	f.dialFailed(pt, u, err)
}
