package gateway

import (
	"bufio"
	"fmt"
	"net"
	"net/netip"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Protocols where the server speaks first.
//
// The client of MySQL, SMTP, FTP or SSH can wait for the first bytes of the
// server. The gateway cannot find a host name in the first bytes of such a
// client. If it only waits for them, each connection starts after the full
// wait.
//
// So the gateway looks at both sides. When the guest is silent for
// speakWait, the gateway dials the destination that the DNS map or the
// address gives, and waits for the first side that speaks:
//
//   - The guest speaks first: the gateway reads the bytes as for any other
//     connection. The SNI or the Host header decides, and not the early
//     dial.
//   - The server speaks first: it is not a TLS or HTTP server, so there is
//     no name to check. The stream goes raw.
//   - No side speaks in firstByteTimeout: the stream goes raw with the guard
//     of guardSilent. The gateway does not do this earlier: a guest on a
//     loaded computer can need some seconds for its ClientHello, and the
//     gateway cannot check a name in a raw stream.
//
// The early dial needs the same decision as the raw path. The gateway makes
// it only when the policy allows the destination with no question to the
// user, no HTTP rule and no credential for the host. Before one side speaks,
// the gateway sends no byte to the server.

// speaker tells which side of a connection spoke first.
type speaker int

const (
	// noSpeaker: both sides were silent until the end of the wait.
	noSpeaker speaker = iota
	guestSpoke
	serverSpoke
	// serverEnded: the server closed the connection with no data.
	serverEnded
)

// earlyDial is the upstream that the gateway dialled before the guest
// spoke. A nil *earlyDial is no early dial.
type earlyDial struct {
	u  *upstream
	up net.Conn
	// err tells why the dial failed. Then up is nil.
	err error
}

// failed returns the error of an early dial to the destination of u, so
// that the gateway does not dial the same destination again: with a server
// that drops the packets, the guest would wait two times for the end of
// dialTimeout.
func (e *earlyDial) failed(u *upstream) error {
	if e == nil || e.err == nil || !e.same(u) {
		return nil
	}
	return e.err
}

// same tells if u is the destination of the early dial.
func (e *earlyDial) same(u *upstream) bool {
	return e.u.host == u.host && e.u.ip == u.ip && e.u.port == u.port
}

// firstByteWait returns the time that a silent guest gets for its first byte
// when the gateway has no connection to the server. After this time, the
// raw path decides: it can deny the connection, ask the user, or connect to a
// server that speaks first. On the ports of HTTPS and HTTP, the guest speaks
// first, so a long wait delays no protocol. With HTTP rules, the raw path
// refuses the connection, so an earlier end does not help the guest.
func firstByteWait(port uint16, httpRules bool) time.Duration {
	if port == 443 || port == 80 || httpRules {
		return firstByteTimeout
	}
	return min(sniffTimeout, firstByteTimeout)
}

// untilEnd returns the time that is left until end. It is never zero or
// less, so that bytes of the guest that are there already count.
func untilEnd(end time.Time) time.Duration {
	return max(time.Until(end), time.Millisecond)
}

// guestSpeaks waits up to wait for the first byte of the guest. It returns
// false only when the guest is silent for that time: a guest that closed
// its side has nothing more to say.
func guestSpeaks(conn net.Conn, br *bufio.Reader, wait time.Duration) bool {
	_ = conn.SetReadDeadline(time.Now().Add(wait))
	_, err := br.Peek(1)
	_ = conn.SetReadDeadline(time.Time{})
	return err == nil || !isTimeout(err)
}

// dialSilent dials the destination of a transparent connection whose guest
// is silent, and waits until end for the first side that speaks. name is
// the host name of the DNS map, and dst the address that the guest chose.
// It returns nil when the policy does not allow an early dial. When the dial
// failed, the result has only the error (see earlyDial.failed). In these two
// cases, dialSilent does not wait for the guest. httpRules tells that HTTP
// rules apply to the destination (see firstByteWait).
func (f *flow) dialSilent(conn net.Conn, br *bufio.Reader, name string, dst netip.Addr, port uint16, end time.Time) (early *earlyDial, first speaker, httpRules bool) {
	req := policy.Request{Sandbox: f.sb.Name, Host: name, IP: dst, Port: port}
	d := f.g.opts.Policy.Decide(f.ctx, req)
	if d.Action != policy.Allow || f.needsIntercept(name, dst, port, d) {
		return nil, noSpeaker, d.HTTPRules
	}
	u := &upstream{host: name, ip: dst, port: port, tls: true, dec: d}
	if f.pinAddrs(u, false) != nil || u.dec.Action != policy.Allow || u.dec.HTTPRules {
		return nil, noSpeaker, u.dec.HTTPRules
	}
	up, err := f.g.dialUpstream(f.ctx, f.sb, u)
	if err != nil {
		// The normal path writes the record, with the name that the guest
		// sends.
		f.log.Debug("gateway: early dial failed", "port", port, "err", cleanText(err.Error(), 500))
		return &earlyDial{u: u, err: err}, noSpeaker, false
	}
	up, first = firstSpeaker(conn, br, up, end)
	return &earlyDial{u: u, up: up}, first, false
}

// firstSpeaker waits until end for the first byte of the guest or of the
// upstream. When both spoke, the guest counts, because the gateway must
// check its bytes. The returned connection gives the bytes that
// firstSpeaker read from up. br is the reader of the guest: it keeps the
// bytes of the guest.
func firstSpeaker(guest net.Conn, br *bufio.Reader, up net.Conn, end time.Time) (net.Conn, speaker) {
	if br.Buffered() > 0 {
		return up, guestSpoke
	}
	ur := bufio.NewReaderSize(up, 4<<10)
	_ = guest.SetReadDeadline(end)
	_ = up.SetReadDeadline(end)
	past := time.Unix(1, 0)
	upErr := make(chan error, 1)
	go func() {
		_, err := ur.Peek(1)
		if !isTimeout(err) {
			_ = guest.SetReadDeadline(past) // Stop the read of the guest.
		}
		upErr <- err
	}()
	_, guestErr := br.Peek(1)
	if !isTimeout(guestErr) {
		_ = up.SetReadDeadline(past) // Stop the read of the upstream.
	}
	err := <-upErr
	_ = guest.SetReadDeadline(time.Time{})
	_ = up.SetReadDeadline(time.Time{})
	up = newPeekedConn(up, ur, up)
	switch {
	case br.Buffered() > 0 || !isTimeout(guestErr):
		return up, guestSpoke
	case ur.Buffered() > 0:
		return up, serverSpoke
	case !isTimeout(err):
		return up, serverEnded
	}
	return up, noSpeaker
}

// take gives the early connection to the upstream u, when u is the same
// allowed destination and the gateway does not intercept it. Else it closes
// the connection and returns nil. named tells where the guest named the
// host of u (see closedUnused).
func (e *earlyDial) take(f *flow, u *upstream, intercept bool, named string) net.Conn {
	if e == nil || e.up == nil {
		return nil
	}
	if intercept || u.dec.Action != policy.Allow || !e.same(u) {
		e.close(f, named, u.label())
		return nil
	}
	up := e.up
	e.up = nil
	return up
}

// close closes an early connection that the gateway does not use, with no
// byte sent. host is the host that the guest named. When it is another
// host, the audit log gets a record of the connection.
func (e *earlyDial) close(f *flow, named, host string) {
	if e == nil || e.up == nil {
		return
	}
	if host != e.u.label() {
		f.closedUnused(audit.PathTransparent, e.u, e.up, named, host)
	}
	_ = e.up.Close()
	e.up = nil
}

// closedUnused writes the record of a connection to u that the gateway made
// before it saw the host that the guest names in its first bytes, and that
// it closes with no data. named tells where the guest named host: the TLS
// server name or the HTTP host.
func (f *flow) closedUnused(pt audit.PathType, u *upstream, up net.Conn, named, host string) {
	r := f.record(pt, u.label(), u.ip, u.port, u.dec)
	if ip, ok := remoteIP(up); ok {
		r.IP = addrString(ip)
	}
	host = cleanText(host, 260)
	r.Reason = fmt.Sprintf("The gateway connected to %s, but the %s of the guest is %s, so it closed this connection with no data. The connection to %s has its own record.", cleanText(u.label(), 260), named, host, host)
	r.DurationMS = time.Since(f.start).Milliseconds()
	f.audit(r)
}
