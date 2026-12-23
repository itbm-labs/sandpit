//go:build linux

package agent

import (
	"context"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/ssh"
)

// The direct-tcpip channels of the SSH server (local forwarding, for
// example "ssh -L").
//
// A direct-tcpip channel connects to a TCP port of the guest. The target
// must be a loopback address of the guest: "localhost", an address in
// 127.0.0.0/8, or ::1. The server does not resolve other names, and it
// refuses all other addresses. Thus a client cannot use the guest to get
// to the network. "localhost" connects to 127.0.0.1, and then to ::1 when
// 127.0.0.1 refuses the connection, as the port forwards of the daemon do.

// directTCPIP serves a direct-tcpip channel until the forward ends.
func (c *sshServerConn) directTCPIP(nc ssh.NewChannel) {
	d, err := parseDirectTCPIP(nc.ExtraData())
	if err != nil {
		_ = nc.Reject(ssh.ConnectionFailed, "the direct-tcpip request is not valid")
		return
	}
	target, ok := sshForwardTarget(d.Host)
	if !ok {
		// The log has no host name: the name comes from the client.
		c.refuseLog.printf(c.a.log, "ssh: connection %d: refused a forward to an address that is not a loopback address", c.id)
		_ = nc.Reject(ssh.Prohibited, "the SSH server of the guest forwards only to the loopback addresses of the guest")
		return
	}
	tc, err := c.dialForward(target, uint16(d.Port))
	if err != nil {
		// The error has only fixed text, the address and the errno text.
		_ = nc.Reject(ssh.ConnectionFailed, clipText(err.Error(), sshErrText))
		return
	}
	ch, reqs, err := nc.Accept()
	if err != nil {
		_ = tc.Close()
		return
	}
	spliceSSH(c.srv.ctx, c.a.log, ch, reqs, tc)
}

// sshForwardTarget checks the host of a direct-tcpip request. It returns
// the address, or an address that is not valid for "localhost". It returns
// false for a name other than "localhost", for an address with a zone, and
// for an address that is not a loopback address.
func sshForwardTarget(host string) (netip.Addr, bool) {
	if strings.EqualFold(host, "localhost") {
		return netip.Addr{}, true
	}
	if len(host) > 2 && host[0] == '[' && host[len(host)-1] == ']' {
		host = host[1 : len(host)-1]
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	if addr.Is4() && addr.IsLoopback() || addr == loopback6 {
		return addr, true
	}
	return netip.Addr{}, false
}

// dialForward connects to port on target, or on the loopback addresses
// when target is not valid. The connect has a timeout of portDialTimeout,
// and it ends when the agent quits.
func (c *sshServerConn) dialForward(target netip.Addr, port uint16) (*net.TCPConn, error) {
	ctx, cancel := context.WithTimeout(c.srv.ctx, portDialTimeout)
	defer cancel()
	var conn net.Conn
	var err error
	if !target.IsValid() {
		conn, err = dialLoopback(ctx, dialTCP, port)
	} else {
		network := "tcp4"
		if target.Is6() {
			network = "tcp6"
		}
		addr := netip.AddrPortFrom(target, port).String()
		if conn, err = dialTCP(ctx, network, addr); err != nil {
			err = dialError(ctx, port, addr, err)
		}
	}
	if err != nil {
		return nil, err
	}
	return conn.(*net.TCPConn), nil
}

// spliceSSH carries bytes between the channel ch and the guest connection
// tc until both directions end, or until ctx is cancelled. Then it closes
// both.
//
// The end of the data in one direction closes the write side of the other
// end: EOF from the channel gives a TCP CloseWrite on tc, and EOF from tc
// gives ch.CloseWrite. Each other error is an abort: spliceSSH closes the
// channel and resets tc, so that the guest server gets ECONNRESET. When
// the client closes the channel before the guest server sent all its
// data, nothing can read the data, so that is an abort too.
func spliceSSH(ctx context.Context, lg *logger, ch ssh.Channel, reqs <-chan *ssh.Request, tc *net.TCPConn) {
	abort := sync.OnceFunc(func() {
		_ = ch.Close()
		resetTCP(tc)
	})
	stop := context.AfterFunc(ctx, abort)
	defer stop()

	// guestEOF is set when the guest server has sent all its data.
	var guestEOF atomic.Bool
	go func() {
		defer recoverLog(lg, "ssh forward")
		// A direct-tcpip channel has no requests. reqs closes when the
		// channel closes.
		for r := range reqs {
			if r.WantReply {
				_ = r.Reply(false, nil)
			}
		}
		if !guestEOF.Load() {
			abort()
		}
	}()

	// half carries one direction: it copies the data, then it closes the
	// write side of dst. An error or a panic aborts the forward.
	half := func(dst io.Writer, src io.Reader, eof func(), closeWrite func() error) {
		ok := false
		defer func() {
			if !ok {
				abort()
			}
		}()
		defer recoverLog(lg, "ssh forward")
		if _, err := io.Copy(dst, src); err == nil {
			eof()
			ok = closeWrite() == nil
		}
	}
	toGuest := make(chan struct{})
	go func() {
		defer close(toGuest)
		half(tc, ch, func() {}, tc.CloseWrite)
	}()
	half(ch, tc, func() { guestEOF.Store(true) }, ch.CloseWrite)
	<-toGuest
	_ = ch.Close()
	_ = tc.Close()
}
