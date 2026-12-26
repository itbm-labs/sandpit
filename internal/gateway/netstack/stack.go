package netstack

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// Limits and timeouts. Variables, so that tests can change them.
var (
	// tcpReceiveWindow is the receive window of each guest connection. It
	// is the same as the yamux stream window, so that neither side waits
	// for the other.
	tcpReceiveWindow = 1 << 20
	// tcpMaxInFlight is the number of guest handshakes that wait for a
	// daemon stream at the same time. More SYNs are dropped, and the guest
	// sends them again.
	tcpMaxInFlight = 256
	// tcpTimeWait is the time that a closed guest connection keeps its
	// source port. gVisor uses 60 s, and it opens such a port again only
	// for a listener. This stack has a forwarder and no listener, so it
	// drops the SYN of a guest that uses the port again. That guest then
	// waits until the time ends: up to 63 s with its retries. A gVisor
	// guest takes its source ports at random, so this occurs often. The
	// guest is the only peer, on a link that keeps the order of the frames,
	// so no old segment can come later. The port is free at once.
	tcpTimeWait time.Duration
	// tcpSendBuffer is the largest send buffer of a guest connection, and so
	// the largest number of its bytes on the way to the guest. The TAP
	// device does not wait for the guest: it drops the frames that do not
	// fit in the receive buffer of the packet socket of runsc. In rootless
	// mode, that buffer holds two times net.core.rmem_max, by default 416
	// KiB with the overhead of the kernel. One download thus loses nothing.
	tcpSendBuffer = 256 << 10
	// tcpMinRTO is the shortest retransmission timeout. The guest is on the
	// same host, so the 200 ms of gVisor only make a wait longer.
	tcpMinRTO = 50 * time.Millisecond
	// maxTCPFlows is the number of open guest TCP connections. A new
	// connection above it gets a reset.
	maxTCPFlows int64 = 8192
	// maxDNSInFlight is the number of DNS queries that wait for the daemon.
	maxDNSInFlight = 256
	// maxDNSEndpoints is the number of open UDP DNS endpoints.
	maxDNSEndpoints int64 = 1024

	openTimeout   = 10 * time.Second
	dnsTimeout    = 10 * time.Second
	dnsUDPIdle    = 10 * time.Second
	dnsTCPIdle    = 30 * time.Second
	copyBufferLen = 32 << 10

	// lingerStall and lingerIdle end a guest connection after the daemon
	// closed its side of the stream, when one write to the daemon waits
	// for lingerStall (the daemon no longer reads), or when the guest
	// sends nothing for lingerIdle. A yamux stream has no close timer (see
	// helperproto.FeatureHalfClose), so this ends a stream that the daemon
	// closed while the guest keeps its side open: the daemon keeps a place
	// for the stream until it ends. A guest that still sends to a server
	// that half-closed, and a daemon that reads, are not stopped.
	lingerStall = time.Minute
	lingerIdle  = 5 * time.Minute
)

const nicID tcpip.NICID = 1

type stack struct {
	opts Options
	log  *slog.Logger
	mtu  uint32
	link LinkKind // LinkFDBased, LinkDgram or LinkStream, never LinkAuto.

	// dgram is the datagram link while the stack uses one. Tests use it.
	dgram *dgramLink
	// ts is the gVisor stack while the stack runs. Tests use it.
	ts atomic.Pointer[tstack.Stack]
	// stream is the stream link of LinkStream, from New on.
	stream *streamLink
	// nic is the endpoint of the NIC: the filter on the guest link.
	nic tstack.LinkEndpoint

	started atomic.Bool

	tcpFlows     atomic.Uint64
	dnsQueries   atomic.Uint64
	udpDropped   atomic.Uint64
	icmpDropped  atomic.Uint64
	otherDropped atomic.Uint64
	linkDropped  atomic.Uint64
	// drops reports the dropped packets to the daemon.
	drops dropReporter

	activeFlows atomic.Int64
	dnsEPs      atomic.Int64
	dnsSem      chan struct{}

	// mu guards closing and the Add calls of wg, so that no goroutine
	// starts after run has begun to wait.
	mu      sync.Mutex
	closing bool
	wg      sync.WaitGroup
}

// enter registers a goroutine that uses the stack. It returns false when the
// stack closes.
func (s *stack) enter() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.wg.Add(1)
	return true
}

func (s *stack) leave() { s.wg.Done() }

func newStack(opts Options) (*Stack, error) {
	st, err := makeStack(opts)
	if err != nil && opts.Link == LinkStream && opts.Conn != nil {
		// The stack owns the connection of the stream link.
		opts.Conn.Close()
	}
	return st, err
}

func makeStack(opts Options) (*Stack, error) {
	link := opts.Link
	if link == LinkAuto {
		link = defaultLink
	}
	if link != LinkStream && opts.TapFD < 0 {
		return nil, fmt.Errorf("netstack: bad link file descriptor %d", opts.TapFD)
	}
	if opts.Session == nil {
		return nil, errors.New("netstack: Session is nil")
	}
	mtu := opts.MTU
	if mtu == 0 {
		mtu = netconf.MTU
	}
	if mtu < 576 || mtu > 65535 {
		return nil, fmt.Errorf("netstack: bad MTU %d", mtu)
	}
	switch link {
	case LinkFDBased:
		if !fdLinkSupported {
			return nil, errors.New("netstack: the fdbased link needs Linux; use LinkDgram")
		}
	case LinkDgram:
		if err := checkDgramFD(opts.TapFD, uint32(mtu)); err != nil {
			return nil, err
		}
	case LinkStream:
		// A frame on the connection has at most guestproto.MaxNetFrame
		// bytes with the Ethernet header.
		if maxMTU := guestproto.MaxNetFrame - header.EthernetMinimumSize; mtu > maxMTU {
			return nil, fmt.Errorf("netstack: the MTU %d is larger than %d, the largest MTU of the stream link", mtu, maxMTU)
		}
	default:
		return nil, fmt.Errorf("netstack: unknown link kind %d", int(opts.Link))
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &stack{
		opts:   opts,
		log:    log,
		mtu:    uint32(mtu),
		link:   link,
		dnsSem: make(chan struct{}, maxDNSInFlight),
	}
	s.drops.reports = make(chan helperproto.StreamHeader, dropQueue)
	if link == LinkStream {
		mac, err := net.ParseMAC(netconf.GatewayMAC)
		if err != nil {
			return nil, err
		}
		s.stream = newStreamLink(s.mtu, tcpip.LinkAddress(mac), &s.linkDropped, log)
		if opts.Conn != nil {
			if err := s.stream.attach(opts.Conn); err != nil {
				return nil, err
			}
			// The stream link owns the connection now.
			s.opts.Conn = nil
		}
	}
	return &Stack{impl: s}, nil
}

func (s *stack) stats() Stats {
	return Stats{
		TCPFlows:     s.tcpFlows.Load(),
		DNSQueries:   s.dnsQueries.Load(),
		UDPDropped:   s.udpDropped.Load(),
		ICMPDropped:  s.icmpDropped.Load(),
		OtherDropped: s.otherDropped.Load(),
		LinkDropped:  s.linkDropped.Load(),
	}
}

func (s *stack) run(ctx context.Context) error {
	if !s.started.CompareAndSwap(false, true) {
		return errors.New("netstack: Run was already called")
	}
	ts, err := s.build()
	if err != nil {
		if s.stream != nil {
			s.stream.Close()
		}
		return err
	}
	s.ts.Store(ts)
	s.enter()
	go func() {
		defer s.leave()
		s.sendDrops(ctx)
	}()
	<-ctx.Done()
	// Close aborts all endpoints, so that the copy loops end; then wait for
	// the goroutines that use the stack before it goes away.
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	ts.Close()
	s.wg.Wait()
	if s.link == LinkFDBased {
		// On a computer with one processor, the read loop of this link gives
		// the frames to the stack itself. ts.Wait holds the lock of the gVisor
		// stack while it waits for the read loop, and the read loop can need
		// that lock for its last frame: then neither ends. So stop the read
		// loop first. The other links do not wait there (see dgramLink.Wait).
		s.nic.Attach(nil)
	}
	ts.Wait()
	// ts.Wait removes the NIC and closes its link endpoint. The stream link
	// owns its connection, so make sure that it is closed when Run
	// returns. A second Close does nothing.
	if s.stream != nil {
		s.stream.Close()
	}
	return nil
}

// build makes the gVisor stack on the guest link and starts it.
func (s *stack) build() (*tstack.Stack, error) {
	ts := tstack.New(tstack.Options{
		NetworkProtocols:   []tstack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []tstack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	fail := func(what string, e tcpip.Error) (*tstack.Stack, error) {
		ts.Destroy()
		return nil, fmt.Errorf("netstack: %s: %s", what, e)
	}
	sack := tcpip.TCPSACKEnabled(true)
	if e := ts.SetTransportProtocolOption(tcp.ProtocolNumber, &sack); e != nil {
		return fail("enable SACK", e)
	}
	// The TAP device drops a burst of frames when a busy guest does not read
	// them in time. After such a burst, the RACK recovery of gVisor sends
	// about two segments for each retransmission timeout, so a download
	// stands still for 20 s and more. The recovery of RFC 6675 sends all of
	// them again in some round trips.
	recovery := tcpip.TCPRecovery(0)
	if e := ts.SetTransportProtocolOption(tcp.ProtocolNumber, &recovery); e != nil {
		return fail("turn off RACK", e)
	}
	minRTO := tcpip.TCPMinRTOOption(tcpMinRTO)
	if e := ts.SetTransportProtocolOption(tcp.ProtocolNumber, &minRTO); e != nil {
		return fail("set the shortest retransmission timeout", e)
	}
	sendBuffer := tcpip.TCPSendBufferSizeRangeOption{Min: tcp.MinBufferSize, Default: tcpSendBuffer, Max: tcpSendBuffer}
	if e := ts.SetTransportProtocolOption(tcp.ProtocolNumber, &sendBuffer); e != nil {
		return fail("set the send buffer", e)
	}
	moderate := tcpip.TCPModerateReceiveBufferOption(true)
	if e := ts.SetTransportProtocolOption(tcp.ProtocolNumber, &moderate); e != nil {
		return fail("enable receive buffer tuning", e)
	}
	timeWait := tcpip.TCPTimeWaitTimeoutOption(tcpTimeWait)
	if e := ts.SetTransportProtocolOption(tcp.ProtocolNumber, &timeWait); e != nil {
		return fail("set the TIME_WAIT time", e)
	}

	// The handlers must be in place before packets come.
	tcpFwd := tcp.NewForwarder(ts, tcpReceiveWindow, tcpMaxInFlight, s.handleTCP)
	ts.SetTransportProtocolHandler(tcp.ProtocolNumber, tcpFwd.HandlePacket)
	udpFwd := udp.NewForwarder(ts, s.handleUDP)
	ts.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)

	mac, err := net.ParseMAC(netconf.GatewayMAC)
	if err != nil {
		ts.Destroy()
		return nil, err
	}
	link, err := s.newLink(tcpip.LinkAddress(mac))
	if err != nil {
		ts.Destroy()
		return nil, err
	}
	// The NIC starts disabled, and build enables it last. A frame that
	// comes before then is dropped. It never meets a NIC that has only a
	// part of its settings.
	s.nic = newFilter(link, s)
	if e := ts.CreateNICWithOptions(nicID, s.nic, tstack.NICOptions{Disabled: true}); e != nil {
		// The stack does not own a link that is not on a NIC.
		link.Close()
		return fail("create NIC", e)
	}
	// Promiscuous and spoofing mode: the NIC accepts packets for all
	// destinations and answers from the address that the guest asked for.
	if e := ts.SetPromiscuousMode(nicID, true); e != nil {
		return fail("promiscuous mode", e)
	}
	if e := ts.SetSpoofing(nicID, true); e != nil {
		return fail("spoofing mode", e)
	}
	gw := tcpip.AddrFrom4(netconf.GatewayIP.As4())
	if e := ts.AddProtocolAddress(nicID, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{Address: gw, PrefixLen: netconf.GuestPrefixLen},
	}, tstack.AddressProperties{}); e != nil {
		return fail("add gateway address", e)
	}
	ts.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: nicID}})
	if e := ts.EnableNIC(nicID); e != nil {
		return fail("enable NIC", e)
	}
	return ts, nil
}

// newLink makes the link endpoint on the file descriptor of the guest link.
// The endpoint reads and writes whole Ethernet frames. The NIC starts it.
func (s *stack) newLink(mac tcpip.LinkAddress) (tstack.LinkEndpoint, error) {
	switch s.link {
	case LinkFDBased:
		return newFDLink(s.opts.TapFD, s.mtu, mac)
	case LinkStream:
		// newStack made the stream link, so that AttachConn works before
		// Run.
		return s.stream.endpoint(), nil
	}
	l, err := newDgramLink(s.opts.TapFD, s.mtu, mac, &s.linkDropped, s.log)
	if err != nil {
		return nil, err
	}
	s.dgram = l
	return l.endpoint(), nil
}

func toAddrPort(a tcpip.Address, port uint16) netip.AddrPort {
	ip, _ := netip.AddrFromSlice(a.AsSlice())
	return netip.AddrPortFrom(ip.Unmap(), port)
}

// handleTCP runs in its own goroutine for each new guest connection.
func (s *stack) handleTCP(r *tcp.ForwarderRequest) {
	if !s.enter() {
		r.Complete(true)
		return
	}
	defer s.leave()
	id := r.ID()
	src := toAddrPort(id.RemoteAddress, id.RemotePort)
	dst := toAddrPort(id.LocalAddress, id.LocalPort)
	if !src.Addr().Is4() || !dst.Addr().Is4() {
		r.Complete(true)
		return
	}
	if s.activeFlows.Add(1) > maxTCPFlows {
		s.activeFlows.Add(-1)
		s.log.Warn("too many guest connections; reset", "dst", dst.String())
		r.Complete(true)
		return
	}
	defer s.activeFlows.Add(-1)

	sess := s.opts.Session()
	if sess == nil {
		r.Complete(true)
		return
	}
	if dst.Port() == netconf.DNSPort {
		conn, ok := s.accept(r)
		if !ok {
			return
		}
		s.serveDNSTCP(conn, src, dst)
		return
	}
	stream, err := openStream(sess, helperproto.StreamHeader{Type: helperproto.TypeTCP, Src: src, Dst: dst})
	if err != nil {
		s.log.Debug("open tcp stream", "dst", dst.String(), "err", err)
		r.Complete(true)
		return
	}
	conn, ok := s.accept(r)
	if !ok {
		stream.Close()
		return
	}
	s.tcpFlows.Add(1)
	splice(conn, stream)
}

// accept completes the handshake with the guest.
func (s *stack) accept(r *tcp.ForwarderRequest) (*gonet.TCPConn, bool) {
	var wq waiter.Queue
	ep, e := r.CreateEndpoint(&wq)
	if e != nil {
		r.Complete(true)
		return nil, false
	}
	r.Complete(false)
	ep.SocketOptions().SetKeepAlive(true)
	return gonet.NewTCPConn(&wq, ep), true
}

// openStream opens a daemon stream, with a timeout.
func openStream(sess *helperproto.Session, h helperproto.StreamHeader) (net.Conn, error) {
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := sess.Open(h)
		ch <- result{c, err}
	}()
	t := time.NewTimer(openTimeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.c, r.err
	case <-t.C:
		go func() {
			if r := <-ch; r.c != nil {
				r.c.Close()
			}
		}()
		return nil, errors.New("timeout")
	}
}

// halfCloser is a connection with a write side that closes on its own.
type halfCloser interface {
	net.Conn
	CloseWrite() error
}

// splice copies both ways between the guest connection and the daemon
// stream. An end of data in one direction closes only that direction. An
// error closes both. After the daemon closed its side, the copy from the
// guest has the limits lingerStall and lingerIdle.
func splice(guest halfCloser, stream net.Conn) {
	var once sync.Once
	abort := func() {
		once.Do(func() {
			now := time.Now()
			_ = guest.SetDeadline(now)
			_ = stream.SetDeadline(now)
			guest.Close()
			stream.Close()
		})
	}
	var lingering atomic.Bool
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if err := copyFromGuest(stream, guest, &lingering); err != nil {
			abort()
			return
		}
		// A yamux close is a half-close: the daemon reads EOF, and can
		// still write.
		stream.Close()
	}()
	go func() {
		defer wg.Done()
		buf := make([]byte, copyBufferLen)
		if _, err := io.CopyBuffer(onlyWriter{guest}, stream, buf); err != nil {
			abort()
			return
		}
		if err := guest.CloseWrite(); err != nil {
			abort()
			return
		}
		// The daemon closed its side. The guest can still send, within
		// the linger limits, also for a read or a write that waits now.
		lingering.Store(true)
		now := time.Now()
		_ = guest.SetReadDeadline(now.Add(lingerIdle))
		_ = stream.SetWriteDeadline(now.Add(lingerStall))
	}()
	wg.Wait()
	guest.Close()
	stream.Close()
}

// copyFromGuest copies from the guest to the daemon stream until the guest
// ends its side. Once lingering is set, each read waits at most lingerIdle
// and each write at most lingerStall.
func copyFromGuest(stream, guest net.Conn, lingering *atomic.Bool) error {
	buf := make([]byte, copyBufferLen)
	for {
		if lingering.Load() {
			_ = guest.SetReadDeadline(time.Now().Add(lingerIdle))
		}
		n, err := guest.Read(buf)
		if n > 0 {
			if lingering.Load() {
				_ = stream.SetWriteDeadline(time.Now().Add(lingerStall))
			}
			if _, werr := stream.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// onlyWriter hides other methods, so that io.CopyBuffer uses the buffer.
type onlyWriter struct{ io.Writer }

// handleUDP runs in the packet path, so it must not block.
func (s *stack) handleUDP(r *udp.ForwarderRequest) bool {
	id := r.ID()
	if id.LocalPort != netconf.DNSPort {
		s.udpDropped.Add(1)
		s.dropped(transportUDP, toAddrPort(id.RemoteAddress, id.RemotePort), toAddrPort(id.LocalAddress, id.LocalPort))
		// Not handled: the stack answers with ICMP port unreachable, so
		// that the program fails at once and does not wait for a timeout.
		// QUIC clients then use TCP. The stack sends no ICMP for a
		// multicast or broadcast packet.
		return false
	}
	if s.opts.Session() == nil {
		s.udpDropped.Add(1)
		return true
	}
	if !s.enter() {
		return true
	}
	if s.dnsEPs.Add(1) > maxDNSEndpoints {
		s.dnsEPs.Add(-1)
		s.leave()
		s.udpDropped.Add(1)
		return true
	}
	src := toAddrPort(id.RemoteAddress, id.RemotePort)
	dst := toAddrPort(id.LocalAddress, id.LocalPort)
	var wq waiter.Queue
	ep, e := r.CreateEndpoint(&wq)
	if e != nil {
		s.dnsEPs.Add(-1)
		s.leave()
		s.udpDropped.Add(1)
		return true
	}
	// A Docker network in the guest can have a smaller MTU than the guest
	// link. Without the "don't fragment" flag, the guest splits a large
	// answer for a container. With it, the guest drops the answer.
	if e := ep.SetSockOptInt(tcpip.MTUDiscoverOption, int(tcpip.PMTUDiscoveryDont)); e != nil {
		s.log.Warn("cannot turn off path MTU discovery for DNS answers", "err", e)
	}
	conn := gonet.NewUDPConn(&wq, ep)
	go func() {
		defer s.leave()
		defer s.dnsEPs.Add(-1)
		s.serveDNSUDP(conn, src, dst)
	}()
	return true
}

// serveDNSUDP answers the queries of one guest UDP socket until it is idle.
func (s *stack) serveDNSUDP(conn *gonet.UDPConn, src, dst netip.AddrPort) {
	defer conn.Close()
	var wg sync.WaitGroup
	defer wg.Wait()
	buf := make([]byte, 65535)
	for {
		_ = conn.SetReadDeadline(time.Now().Add(dnsUDPIdle))
		n, err := conn.Read(buf)
		if err != nil {
			return
		}
		if n == 0 {
			continue
		}
		select {
		case s.dnsSem <- struct{}{}:
		default:
			s.udpDropped.Add(1)
			continue
		}
		q := append([]byte(nil), buf[:n]...)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-s.dnsSem }()
			ans := s.queryDNS(q, src, dst, "udp")
			if len(ans) == 0 || len(ans) > header.UDPMaximumPacketSize-header.UDPMinimumSize-header.IPv4MinimumSize {
				return
			}
			_ = conn.SetWriteDeadline(time.Now().Add(dnsTimeout))
			_, _ = conn.Write(ans)
		}()
	}
}

// serveDNSTCP serves DNS over TCP: each message has a 2-byte length.
func (s *stack) serveDNSTCP(conn *gonet.TCPConn, src, dst netip.AddrPort) {
	defer conn.Close()
	for {
		_ = conn.SetReadDeadline(time.Now().Add(dnsTCPIdle))
		q, err := readDNSTCPMessage(conn)
		if err != nil {
			return
		}
		s.dnsSem <- struct{}{}
		ans := s.queryDNS(q, src, dst, "tcp")
		<-s.dnsSem
		if len(ans) == 0 {
			continue // The daemon dropped the query.
		}
		if len(ans) > 0xffff {
			return
		}
		out := make([]byte, 2+len(ans))
		binary.BigEndian.PutUint16(out, uint16(len(ans)))
		copy(out[2:], ans)
		_ = conn.SetWriteDeadline(time.Now().Add(dnsTimeout))
		if _, err := conn.Write(out); err != nil {
			return
		}
	}
}

// readDNSTCPMessage reads one length-prefixed DNS message. A zero length is
// an error, as in RFC 7766.
func readDNSTCPMessage(r io.Reader) ([]byte, error) {
	var lb [2]byte
	if _, err := io.ReadFull(r, lb[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(lb[:]))
	if n == 0 {
		return nil, errors.New("empty DNS message")
	}
	msg := make([]byte, n)
	if _, err := io.ReadFull(r, msg); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return msg, nil
}

// queryDNS sends one query to the daemon and returns the answer. It returns
// nil when there is no answer.
func (s *stack) queryDNS(q []byte, src, dst netip.AddrPort, transport string) []byte {
	sess := s.opts.Session()
	if sess == nil {
		return nil
	}
	st, err := openStream(sess, helperproto.StreamHeader{Type: helperproto.TypeDNS, Src: src, Dst: dst, Transport: transport})
	if err != nil {
		return nil
	}
	defer st.Close()
	s.dnsQueries.Add(1)
	_ = st.SetDeadline(time.Now().Add(dnsTimeout))
	if err := helperproto.WriteFrame(st, q); err != nil {
		return nil
	}
	ans, err := helperproto.ReadFrame(st)
	if err != nil {
		return nil
	}
	return ans
}
