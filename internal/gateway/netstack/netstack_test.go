//go:build unix

package netstack

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/checksum"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/helperproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

var guestMAC = tcpip.LinkAddress("\x02\x00\x00\x00\x00\x02")

// forEachLink runs test as a subtest for each link in testLinks.
func forEachLink(t *testing.T, test func(t *testing.T, link LinkKind)) {
	for _, link := range testLinks {
		t.Run(link.String(), func(t *testing.T) { test(t, link) })
	}
}

// socketPair makes a pair of connected Unix sockets of the given type with
// large buffers, as a TAP queue has: a full socket buffer drops frames, and
// TCP then waits for its retransmission timer.
func socketPair(t testing.TB, typ int) [2]int {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, typ, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		unix.CloseOnExec(fd)
		setTestBuffers(fd)
	}
	return [2]int{fds[0], fds[1]}
}

// harness runs a Stack on one end of a SOCK_DGRAM socket pair. The other
// end is the guest side: a second gVisor stack on the same kind of link, or
// raw frames.
type harness struct {
	t       *testing.T
	st      *Stack
	link    LinkKind
	guestFD int
	sess    atomic.Pointer[helperproto.Session]
	headers chan helperproto.StreamHeader
	cancel  context.CancelFunc
	done    chan error
}

func newHarness(t *testing.T, link LinkKind) *harness {
	t.Helper()
	return newHarnessOn(t, link, unix.SOCK_DGRAM)
}

// newHarnessOn is newHarness on a socket pair of type typ.
func newHarnessOn(t *testing.T, link LinkKind, typ int) *harness {
	t.Helper()
	return newHarnessWith(t, typ, Options{Link: link})
}

// newHarnessWith is newHarnessOn for a stack with the options o. It sets
// the file descriptor and the session of o.
func newHarnessWith(t *testing.T, typ int, o Options) *harness {
	t.Helper()
	fds := socketPair(t, typ)
	h := &harness{t: t, link: o.Link, guestFD: fds[1], headers: make(chan helperproto.StreamHeader, 100), done: make(chan error, 1)}
	o.TapFD, o.Session = fds[0], func() *helperproto.Session { return h.sess.Load() }
	st, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	h.st = st
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() { h.done <- st.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-h.done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("Run did not return")
		}
		if s := h.sess.Load(); s != nil {
			s.Close()
		}
		unix.Close(fds[0])
		unix.Close(fds[1])
	})
	return h
}

// connect starts a fake daemon session. serve handles each stream.
func (h *harness) connect(serve func(helperproto.StreamHeader, net.Conn)) {
	h.t.Helper()
	a, b := net.Pipe()
	type res struct {
		s   *helperproto.Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := helperproto.Server(a, helperproto.Hello{SandboxID: "test"})
		ch <- res{s, err}
	}()
	daemon, _, err := helperproto.Client(b)
	if err != nil {
		h.t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		h.t.Fatal(r.err)
	}
	h.sess.Store(r.s)
	h.t.Cleanup(func() { daemon.Close() })
	go func() {
		for {
			hdr, c, err := daemon.Accept()
			if err != nil {
				return
			}
			select {
			case h.headers <- hdr:
			default:
			}
			go serve(hdr, c)
		}
	}()
}

// newGuestLink makes the link of the guest stack on fd: the same kind of
// link as the stack under test.
func newGuestLink(t *testing.T, link LinkKind, fd int) tstack.LinkEndpoint {
	t.Helper()
	if link == LinkFDBased {
		return newFDGuestLink(t, fd)
	}
	var dropped atomic.Uint64
	l, err := newDgramLink(fd, netconf.MTU, guestMAC, &dropped, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return l.endpoint()
}

// guestStack makes a gVisor stack with the guest address on the guest end.
func (h *harness) guestStack() *tstack.Stack {
	h.t.Helper()
	return h.guestStackOn(newGuestLink(h.t, h.link, h.guestFD))
}

// guestStackOn is guestStack on the guest link link.
func (h *harness) guestStackOn(link tstack.LinkEndpoint) *tstack.Stack {
	h.t.Helper()
	gs := tstack.New(tstack.Options{
		NetworkProtocols:   []tstack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []tstack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	if e := gs.CreateNIC(1, link); e != nil {
		h.t.Fatal(e)
	}
	if e := gs.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{Address: tcpip.AddrFrom4(netconf.GuestIP.As4()), PrefixLen: netconf.GuestPrefixLen},
	}, tstack.AddressProperties{}); e != nil {
		h.t.Fatal(e)
	}
	subnet, _ := tcpip.NewSubnet(tcpip.AddrFrom4([4]byte{192, 168, 127, 0}), tcpip.MaskFromBytes([]byte{255, 255, 255, 252}))
	gs.SetRouteTable([]tcpip.Route{
		{Destination: subnet, NIC: 1},
		{Destination: header.IPv4EmptySubnet, Gateway: tcpip.AddrFrom4(netconf.GatewayIP.As4()), NIC: 1},
	})
	h.t.Cleanup(func() {
		gs.Close()
		link.Attach(nil) // before Wait, as in stack.run
		gs.Wait()
	})
	return gs
}

func fullAddr(s string) tcpip.FullAddress {
	ap := netip.MustParseAddrPort(s)
	return tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(ap.Addr().As4()), Port: ap.Port()}
}

func (h *harness) waitStats(what string, ok func(Stats) bool) {
	h.t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if ok(h.st.Stats()) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.t.Fatalf("%s: stats %+v", what, h.st.Stats())
}

// echoDaemon answers tcp streams with the bytes it read and the header, and
// dns streams with "answer:" and the query. The query "drop" gets an empty
// answer.
func echoDaemon(hdr helperproto.StreamHeader, c net.Conn) {
	defer c.Close()
	switch hdr.Type {
	case helperproto.TypeTCP:
		data, err := io.ReadAll(c) // Ends at the half-close of the guest.
		if err != nil {
			return
		}
		fmt.Fprintf(c, "got=%s dst=%s src=%s", data, hdr.Dst, hdr.Src.Addr())
	case helperproto.TypeDNS:
		q, err := helperproto.ReadFrame(c)
		if err != nil {
			return
		}
		if string(q) == "drop" {
			_ = helperproto.WriteFrame(c, nil)
			return
		}
		_ = helperproto.WriteFrame(c, append([]byte("answer:"+hdr.Transport+":"), q...))
	}
}

func TestTCPFlow(t *testing.T) { forEachLink(t, testTCPFlow) }

func testTCPFlow(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(echoDaemon)
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:80"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	if want := "got=hello dst=1.2.3.4:80 src=192.168.127.2"; string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	hdr := <-h.headers
	if hdr.Type != helperproto.TypeTCP || hdr.Dst != netip.MustParseAddrPort("1.2.3.4:80") || hdr.Src.Addr() != netconf.GuestIP || hdr.Src.Port() == 0 {
		t.Fatalf("header %+v", hdr)
	}
	h.waitStats("tcp flow", func(s Stats) bool { return s.TCPFlows == 1 })
}

func TestTCPLargeTransfer(t *testing.T) { forEachLink(t, testTCPLargeTransfer) }

func testTCPLargeTransfer(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(func(hdr helperproto.StreamHeader, c net.Conn) {
		defer c.Close()
		_, _ = io.Copy(c, c) // Echo until the guest half-closes.
	})
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("10.9.8.7:443"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	go func() {
		_, _ = c.Write(data)
		_ = c.CloseWrite()
	}()
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes, want %d", len(got), len(data))
	}
}

func TestTCPResetWithoutSession(t *testing.T) { forEachLink(t, testTCPResetWithoutSession) }

func testTCPResetWithoutSession(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:80"), ipv4.ProtocolNumber)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("dial without a session: %v", err)
	}
}

func TestTCPResetWhenOpenFails(t *testing.T) { forEachLink(t, testTCPResetWhenOpenFails) }

func testTCPResetWhenOpenFails(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(echoDaemon)
	h.sess.Load().Close() // The session is closed, so Open fails.
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:80"), ipv4.ProtocolNumber)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("dial with a closed session: %v", err)
	}
}

func TestDaemonCloseEndsGuestConnection(t *testing.T) {
	forEachLink(t, testDaemonCloseEndsGuestConnection)
}

func testDaemonCloseEndsGuestConnection(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(func(hdr helperproto.StreamHeader, c net.Conn) {
		_, _ = c.Write([]byte("bye"))
		c.Close()
	})
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:22"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "bye" {
		t.Fatalf("got %q, %v", got, err)
	}
	// The guest can still write after the daemon half-closed.
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatalf("write after daemon half-close: %v", err)
	}
}

func TestDNSOverUDP(t *testing.T) { forEachLink(t, testDNSOverUDP) }

func testDNSOverUDP(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(echoDaemon)
	gs := h.guestStack()
	c, err := gonet.DialUDP(gs, nil, ptr(fullAddr("8.8.8.8:53")), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("query1")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1500)
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, err := c.Read(buf) // A connected socket accepts only 8.8.8.8:53.
	if err != nil {
		t.Fatal(err)
	}
	if got := string(buf[:n]); got != "answer:udp:query1" {
		t.Fatalf("answer %q", got)
	}
	hdr := <-h.headers
	if hdr.Type != helperproto.TypeDNS || hdr.Transport != "udp" || hdr.Dst != netip.MustParseAddrPort("8.8.8.8:53") || hdr.Src.Addr() != netconf.GuestIP {
		t.Fatalf("header %+v", hdr)
	}

	// An empty answer means no answer.
	if _, err := c.Write([]byte("drop")); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if n, err := c.Read(buf); err == nil {
		t.Fatalf("dropped query got an answer %q", buf[:n])
	}
	h.waitStats("dns", func(s Stats) bool { return s.DNSQueries == 2 })
}

func ptr[T any](v T) *T { return &v }

func TestDNSOverTCP(t *testing.T) { forEachLink(t, testDNSOverTCP) }

func testDNSOverTCP(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(echoDaemon)
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("192.168.127.1:53"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	for _, q := range []string{"first", "drop", "second"} {
		msg := binary.BigEndian.AppendUint16(nil, uint16(len(q)))
		if _, err := c.Write(append(msg, q...)); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"answer:tcp:first", "answer:tcp:second"} {
		got, err := readDNSTCPMessage(c)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	hdr := <-h.headers
	if hdr.Type != helperproto.TypeDNS || hdr.Transport != "tcp" || hdr.Dst != netip.MustParseAddrPort("192.168.127.1:53") {
		t.Fatalf("header %+v", hdr)
	}
	if s := h.st.Stats(); s.TCPFlows != 0 {
		t.Fatalf("DNS over TCP counted as a TCP flow: %+v", s)
	}
}

func TestUDPOtherPortDropped(t *testing.T) { forEachLink(t, testUDPOtherPortDropped) }

func testUDPOtherPortDropped(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(echoDaemon)
	gs := h.guestStack()
	c, err := gonet.DialUDP(gs, nil, ptr(fullAddr("1.2.3.4:443")), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("quic")); err != nil {
		t.Fatal(err)
	}
	h.waitStats("udp drop", func(s Stats) bool { return s.UDPDropped == 1 })
	// The guest gets ICMP port unreachable, so that the program fails at
	// once. A Read of gonet that waits does not see an ICMP error: only a
	// new Read does.
	waittest.Until(t, "the end of the read", func() bool {
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Millisecond))
		_, err = c.Read(make([]byte, 10))
		var ne net.Error
		return !errors.As(err, &ne) || !ne.Timeout()
	})
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("read after a dropped packet: %v", err)
	}
	// The daemon gets a report with no data, once for the destination.
	hdr := <-h.headers
	if hdr.Type != helperproto.TypeDrop || hdr.Transport != "udp" || hdr.Dst != netip.MustParseAddrPort("1.2.3.4:443") || hdr.Src.Addr() != netconf.GuestIP || hdr.Count != 1 {
		t.Fatalf("report %+v", hdr)
	}
	_, _ = c.Write([]byte("quic"))
	h.waitStats("udp drop", func(s Stats) bool { return s.UDPDropped == 2 })
	select {
	case hdr := <-h.headers:
		t.Fatalf("dropped UDP made a stream %+v", hdr)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestDropReports checks the limits of the reports of dropped packets.
func TestDropReports(t *testing.T) {
	var d dropReporter
	now := time.Now()
	k := dropDest{transport: "udp", dst: netip.MustParseAddrPort("1.2.3.4:443")}
	if n := d.add(k, now); n != 1 {
		t.Fatalf("first packet: %d", n)
	}
	for range 5 {
		if n := d.add(k, now.Add(time.Second)); n != 0 {
			t.Fatalf("report before the interval: %d", n)
		}
	}
	if n := d.add(k, now.Add(dropInterval)); n != 6 {
		t.Fatalf("report after the interval: %d packets, want 6", n)
	}
	if n := d.add(dropDest{transport: "icmp", dst: k.dst}, now); n != 1 {
		t.Fatalf("another transport: %d", n)
	}
	// A scan of many destinations makes a limited number of reports, and
	// the map does not grow.
	total := uint64(0)
	for i := range 5000 {
		total += d.add(dropDest{transport: "udp", dst: netip.AddrPortFrom(k.dst.Addr(), uint16(i+1000))}, now.Add(dropInterval))
	}
	if total > maxDropDests || len(d.dests) > maxDropDests {
		t.Fatalf("%d reports, %d destinations", total, len(d.dests))
	}
	// The old destinations make place later.
	if n := d.add(dropDest{transport: "udp", dst: netip.MustParseAddrPort("9.9.9.9:9")}, now.Add(3*dropInterval)); n != 1 {
		t.Fatalf("a new destination later: %d", n)
	}
}

// TestDropReportOldDaemon checks that a daemon with no FeatureDropReport
// gets no report.
func TestDropReportOldDaemon(t *testing.T) {
	a, b := net.Pipe()
	ch := make(chan *helperproto.Session, 1)
	go func() {
		s, err := helperproto.Server(a, helperproto.Hello{SandboxID: "test"})
		if err != nil {
			t.Error(err)
		}
		ch <- s
	}()
	var hello helperproto.Hello
	if err := helperproto.ReadJSON(b, &hello); err != nil {
		t.Fatal(err)
	}
	if err := helperproto.WriteJSON(b, helperproto.HelloAck{Version: helperproto.Version}); err != nil {
		t.Fatal(err)
	}
	sess := <-ch
	defer sess.Close()
	s := &stack{opts: Options{Session: func() *helperproto.Session { return sess }}}
	s.drops.reports = make(chan helperproto.StreamHeader, 1)
	s.dropped("udp", netip.AddrPort{}, netip.MustParseAddrPort("1.2.3.4:443"))
	if len(s.drops.reports) != 0 {
		t.Fatal("a report for an old daemon")
	}
}

// frame builds an Ethernet frame from the guest to the gateway MAC.
func frame(etherType tcpip.NetworkProtocolNumber, payload []byte) []byte {
	gwMAC, _ := net.ParseMAC(netconf.GatewayMAC)
	b := make([]byte, header.EthernetMinimumSize+len(payload))
	header.Ethernet(b).Encode(&header.EthernetFields{SrcAddr: guestMAC, DstAddr: tcpip.LinkAddress(gwMAC), Type: etherType})
	copy(b[header.EthernetMinimumSize:], payload)
	return b
}

func ipv4Packet(src, dst netip.Addr, proto tcpip.TransportProtocolNumber, payload []byte) []byte {
	b := make([]byte, header.IPv4MinimumSize+len(payload))
	ip := header.IPv4(b)
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(len(b)), TTL: 64, Protocol: uint8(proto),
		SrcAddr: tcpip.AddrFrom4(src.As4()), DstAddr: tcpip.AddrFrom4(dst.As4()),
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	copy(b[header.IPv4MinimumSize:], payload)
	return b
}

func icmpEcho() []byte {
	b := make([]byte, header.ICMPv4MinimumSize+4)
	icmp := header.ICMPv4(b)
	icmp.SetType(header.ICMPv4Echo)
	copy(b[header.ICMPv4MinimumSize:], "ping")
	icmp.SetChecksum(^checksum.Checksum(b, 0))
	return b
}

// readFrames returns the frames that come to the guest end within d.
func (h *harness) readFrames(d time.Duration) [][]byte {
	var out [][]byte
	deadline := time.Now().Add(d)
	buf := make([]byte, 65536)
	for time.Now().Before(deadline) {
		fds := []unix.PollFd{{Fd: int32(h.guestFD), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 20)
		if err != nil && !errors.Is(err, unix.EINTR) {
			h.t.Fatal(err)
		}
		if n <= 0 {
			continue // Poll gives -1 with EINTR. A Read then would wait.
		}
		m, err := unix.Read(h.guestFD, buf)
		if err != nil {
			h.t.Fatal(err)
		}
		out = append(out, append([]byte(nil), buf[:m]...))
	}
	return out
}

func TestRawDrops(t *testing.T) { forEachLink(t, testRawDrops) }

func testRawDrops(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(echoDaemon)
	guest, other := netconf.GuestIP, netip.MustParseAddr("8.8.8.8")
	send := func(f []byte) {
		if _, err := unix.Write(h.guestFD, f); err != nil {
			t.Fatal(err)
		}
	}

	send(frame(header.IPv4ProtocolNumber, ipv4Packet(guest, other, header.ICMPv4ProtocolNumber, icmpEcho())))
	send(frame(header.IPv4ProtocolNumber, ipv4Packet(guest, netconf.GatewayIP, header.ICMPv4ProtocolNumber, icmpEcho())))
	h.waitStats("icmp", func(s Stats) bool { return s.ICMPDropped == 2 })
	want := map[netip.Addr]bool{other: true, netconf.GatewayIP: true}
	for len(want) > 0 {
		select {
		case hdr := <-h.headers:
			if hdr.Type != helperproto.TypeDrop || hdr.Transport != "icmp" || !want[hdr.Dst.Addr()] {
				t.Fatalf("report %+v", hdr)
			}
			delete(want, hdr.Dst.Addr())
		case <-time.After(10 * time.Second):
			t.Fatal("no report of a dropped ping")
		}
	}
	// No report for other ICMP messages, and for multicast and broadcast.
	unreachable := icmpEcho()
	unreachable[0] = byte(header.ICMPv4DstUnreachable)
	send(frame(header.IPv4ProtocolNumber, ipv4Packet(guest, other, header.ICMPv4ProtocolNumber, unreachable)))
	send(frame(header.IPv4ProtocolNumber, ipv4Packet(guest, netip.MustParseAddr("224.0.0.1"), header.ICMPv4ProtocolNumber, icmpEcho())))
	send(frame(header.IPv4ProtocolNumber, ipv4Packet(guest, netip.MustParseAddr("255.255.255.255"), header.ICMPv4ProtocolNumber, icmpEcho())))
	h.waitStats("icmp", func(s Stats) bool { return s.ICMPDropped == 5 })
	select {
	case hdr := <-h.headers:
		t.Fatalf("report %+v", hdr)
	case <-time.After(50 * time.Millisecond):
	}

	ipv6 := make([]byte, header.IPv6MinimumSize)
	ipv6[0] = 0x60
	send(frame(header.IPv6ProtocolNumber, ipv6))
	h.waitStats("ipv6", func(s Stats) bool { return s.OtherDropped == 1 })

	// A spoofed source address and an unknown IP protocol (GRE).
	send(frame(header.IPv4ProtocolNumber, ipv4Packet(netip.MustParseAddr("10.0.0.5"), other, header.TCPProtocolNumber, make([]byte, 20))))
	send(frame(header.IPv4ProtocolNumber, ipv4Packet(guest, other, 47, make([]byte, 8))))
	send(frame(0x88cc, make([]byte, 46))) // LLDP
	h.waitStats("other", func(s Stats) bool { return s.OtherDropped == 4 })

	// No echo reply (and nothing else) comes back.
	for _, f := range h.readFrames(300 * time.Millisecond) {
		eth := header.Ethernet(f)
		if eth.Type() == header.IPv4ProtocolNumber {
			ip := header.IPv4(f[header.EthernetMinimumSize:])
			t.Fatalf("unexpected IPv4 reply, protocol %d", ip.Protocol())
		}
	}
}

func TestNewChecks(t *testing.T) {
	sess := func() *helperproto.Session { return nil }
	if _, err := New(Options{TapFD: -1, Session: sess}); err == nil {
		t.Error("bad fd accepted")
	}
	if _, err := New(Options{TapFD: 3}); err == nil {
		t.Error("nil Session accepted")
	}
	if _, err := New(Options{TapFD: 3, Session: sess, MTU: 100}); err == nil {
		t.Error("bad MTU accepted")
	}
	if _, err := New(Options{TapFD: 3, Session: sess, Link: LinkKind(99)}); err == nil {
		t.Error("unknown link kind accepted")
	}
	if _, err := New(Options{TapFD: 3, Session: sess, Link: LinkFDBased}); (err == nil) != fdLinkSupported {
		t.Errorf("fdbased link: %v, want an error only without Linux", err)
	}

	// The datagram link checks the socket.
	dgram := socketPair(t, unix.SOCK_DGRAM)
	defer unix.Close(dgram[0])
	defer unix.Close(dgram[1])
	if _, err := New(Options{TapFD: dgram[0], Session: sess, Link: LinkDgram}); err != nil {
		t.Errorf("SOCK_DGRAM socket: %v", err)
	}
	stream, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(stream[0])
	defer unix.Close(stream[1])
	if _, err := New(Options{TapFD: stream[0], Session: sess, Link: LinkDgram}); err == nil {
		t.Error("SOCK_STREAM socket accepted")
	}
	var pipe [2]int
	if err := unix.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pipe[0])
	defer unix.Close(pipe[1])
	if _, err := New(Options{TapFD: pipe[0], Session: sess, Link: LinkDgram}); err == nil {
		t.Error("pipe accepted")
	}
	// A send buffer that cannot hold one frame of the MTU.
	small := socketPair(t, unix.SOCK_DGRAM)
	defer unix.Close(small[0])
	defer unix.Close(small[1])
	if err := unix.SetsockoptInt(small[0], unix.SOL_SOCKET, unix.SO_SNDBUF, 8192); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Options{TapFD: small[0], Session: sess, Link: LinkDgram, MTU: 65535}); err == nil || !strings.Contains(err.Error(), "SO_SNDBUF") {
		t.Errorf("small send buffer: %v", err)
	}
}

func TestLinkKindString(t *testing.T) {
	for k, want := range map[LinkKind]string{LinkAuto: "auto", LinkFDBased: "fdbased", LinkDgram: "dgram", 7: "unknown"} {
		if got := k.String(); got != want {
			t.Errorf("LinkKind(%d) = %q, want %q", int(k), got, want)
		}
	}
}

func TestRunTwice(t *testing.T) { forEachLink(t, testRunTwice) }

func testRunTwice(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	// Wait until the first Run has started.
	deadline := time.Now().Add(5 * time.Second)
	for !h.st.impl.started.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if err := h.st.Run(context.Background()); err == nil {
		t.Fatal("second Run did not fail")
	}
}

// TestRunEndsDuringFrame checks that Run returns when the read loop of the
// link has a frame of the guest while the stack ends. The stack needs its lock
// for the answer to the frame. With more than one processor, the read loop of
// the fdbased link gives the frames to other goroutines.
func TestRunEndsDuringFrame(t *testing.T) {
	procs := runtime.GOMAXPROCS(1)
	defer runtime.GOMAXPROCS(procs)
	forEachLink(t, func(t *testing.T, link LinkKind) {
		// The stack does not always need the lock.
		for range 10 {
			testRunEndsDuringFrame(t, link)
		}
	})
}

func testRunEndsDuringFrame(t *testing.T, link LinkKind) {
	t.Helper()
	fds := socketPair(t, unix.SOCK_DGRAM)
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])
	// The read loop asks for the session when it drops a UDP packet.
	got, hold := make(chan struct{}), make(chan struct{})
	first := sync.OnceFunc(func() { close(got) })
	st, err := New(Options{TapFD: fds[0], Link: link, Session: func() *helperproto.Session {
		first()
		<-hold
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- st.Run(ctx) }()

	dgram := header.UDP(make([]byte, header.UDPMinimumSize))
	dgram.Encode(&header.UDPFields{SrcPort: 40000, DstPort: 443, Length: header.UDPMinimumSize})
	pkt := frame(header.IPv4ProtocolNumber, ipv4Packet(netconf.GuestIP, netip.MustParseAddr("1.2.3.4"), header.UDPProtocolNumber, dgram))
	// The stack drops a frame that comes before its NIC is ready.
	waittest.Until(t, "the read loop has a frame", func() bool {
		if err := unix.Sendto(fds[1], pkt, unix.MSG_DONTWAIT, nil); err != nil && !errors.Is(err, unix.EAGAIN) {
			t.Fatal(err)
		}
		select {
		case <-got:
			return true
		default:
			return false
		}
	})
	cancel()
	wait := "netstack.(*dgramLink).Close"
	if link == LinkFDBased {
		wait = "fdbased.(*endpoint).Wait"
	}
	waittest.Blocked(t, 1, wait)
	close(hold)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(waittest.Limit):
		t.Fatal("Run did not return")
	}
}

func TestClassify(t *testing.T) {
	guest, other := netconf.GuestIP, netip.MustParseAddr("1.1.1.1")
	tests := []struct {
		name  string
		proto tcpip.NetworkProtocolNumber
		hdr   []byte
		want  verdict
	}{
		{"arp", header.ARPProtocolNumber, nil, pass},
		{"tcp", header.IPv4ProtocolNumber, ipv4Packet(guest, other, header.TCPProtocolNumber, nil), pass},
		{"udp", header.IPv4ProtocolNumber, ipv4Packet(guest, other, header.UDPProtocolNumber, nil), pass},
		{"icmp", header.IPv4ProtocolNumber, ipv4Packet(guest, other, header.ICMPv4ProtocolNumber, nil), dropICMP},
		{"igmp", header.IPv4ProtocolNumber, ipv4Packet(guest, other, 2, nil), dropOther},
		{"spoofed", header.IPv4ProtocolNumber, ipv4Packet(other, guest, header.TCPProtocolNumber, nil), dropOther},
		{"short", header.IPv4ProtocolNumber, []byte{0x45, 0}, dropOther},
		{"version 6 in ipv4", header.IPv4ProtocolNumber, append([]byte{0x65}, make([]byte, 19)...), dropOther},
		{"bad ihl", header.IPv4ProtocolNumber, append([]byte{0x41}, make([]byte, 19)...), dropOther},
		{"ipv6", header.IPv6ProtocolNumber, nil, dropOther},
		{"unknown", 0x1234, nil, dropOther},
	}
	for _, tt := range tests {
		if got := classify(tt.proto, tt.hdr); got != tt.want {
			t.Errorf("%s: classify = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func FuzzClassify(f *testing.F) {
	f.Add(uint16(header.IPv4ProtocolNumber), ipv4Packet(netconf.GuestIP, netconf.GatewayIP, header.ICMPv4ProtocolNumber, nil))
	f.Add(uint16(header.ARPProtocolNumber), []byte{})
	f.Add(uint16(header.IPv6ProtocolNumber), []byte{0x60})
	f.Fuzz(func(t *testing.T, proto uint16, hdr []byte) {
		v := classify(tcpip.NetworkProtocolNumber(proto), hdr)
		if v == pass && tcpip.NetworkProtocolNumber(proto) == header.IPv4ProtocolNumber {
			if len(hdr) < header.IPv4MinimumSize || header.IPv4(hdr).SourceAddress().As4() != guestIP4 {
				t.Fatalf("passed a bad IPv4 header %x", hdr)
			}
		}
	})
}

func FuzzEchoRequest(f *testing.F) {
	guest, other := netconf.GuestIP, netip.MustParseAddr("8.8.8.8")
	f.Add(ipv4Packet(guest, other, header.ICMPv4ProtocolNumber, icmpEcho()))
	f.Add(ipv4Packet(guest, other, header.ICMPv4ProtocolNumber, nil))
	f.Add([]byte{0x4f})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		pkt := tstack.NewPacketBuffer(tstack.PacketBufferOptions{Payload: buffer.MakeWithData(append([]byte(nil), b...))})
		defer pkt.DecRef()
		if _, dst, ok := echoRequest(pkt); ok && (len(b) <= header.IPv4MinimumSize || !dst.Addr().Is4()) {
			t.Fatalf("%x: %v", b, dst)
		}
	})
}

func FuzzReadDNSTCPMessage(f *testing.F) {
	f.Add([]byte{0, 3, 'a', 'b', 'c'})
	f.Add([]byte{0, 0})
	f.Add([]byte{0xff, 0xff, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		msg, err := readDNSTCPMessage(bytes.NewReader(data))
		if err != nil {
			return
		}
		if len(msg) == 0 || len(msg)+2 > len(data) || int(binary.BigEndian.Uint16(data)) != len(msg) {
			t.Fatalf("bad message %x from %x", msg, data)
		}
	})
}

// TestManyFlows checks that concurrent flows and the end of Run do not race.
func TestManyFlows(t *testing.T) { forEachLink(t, testManyFlows) }

func testManyFlows(t *testing.T, link LinkKind) {
	h := newHarness(t, link)
	h.connect(echoDaemon)
	gs := h.guestStack()
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			c, err := gonet.DialContextTCP(ctx, gs, fullAddr(fmt.Sprintf("10.0.0.%d:80", i+1)), ipv4.ProtocolNumber)
			if err != nil {
				errs <- err
				return
			}
			defer c.Close()
			_, _ = c.Write([]byte("x"))
			_ = c.CloseWrite()
			_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
			got, err := io.ReadAll(c)
			if err != nil || !strings.HasPrefix(string(got), "got=x dst=10.0.0.") {
				errs <- fmt.Errorf("got %q, %v", got, err)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	h.waitStats("flows", func(s Stats) bool { return s.TCPFlows == 20 })
}
