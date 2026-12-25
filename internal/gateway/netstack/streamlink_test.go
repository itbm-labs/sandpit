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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/arp"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// The tests of the stream link have no build tag, so that they also run on
// Windows. The other tests of the package need Unix sockets.

var streamGuestMAC = tcpip.LinkAddress("\x02\x00\x00\x00\x00\x03")

// streamPair returns the two ends of a TCP connection on the loopback
// address. It is a stream connection on all systems, as a vsock
// connection is.
func streamPair(t testing.TB) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ch := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			close(ch)
			return
		}
		ch <- c
	}()
	a, err := net.Dial("tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	b, ok := <-ch
	if !ok {
		a.Close()
		t.Fatal("accept failed")
	}
	t.Cleanup(func() {
		a.Close()
		b.Close()
	})
	return a, b
}

// streamHarness runs a Stack with the stream link.
type streamHarness struct {
	t       *testing.T
	st      *Stack
	sess    atomic.Pointer[helperproto.Session]
	headers chan helperproto.StreamHeader
}

func newStreamHarness(t *testing.T, opts Options) *streamHarness {
	t.Helper()
	h := &streamHarness{t: t, headers: make(chan helperproto.StreamHeader, 100)}
	opts.Link = LinkStream
	opts.Session = func() *helperproto.Session { return h.sess.Load() }
	st, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	h.st = st
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- st.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(20 * time.Second):
			t.Error("Run did not return")
		}
		if s := h.sess.Load(); s != nil {
			s.Close()
		}
	})
	return h
}

// connect starts a fake daemon session. serve handles each stream.
func (h *streamHarness) connect(serve func(helperproto.StreamHeader, net.Conn)) {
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

func (h *streamHarness) waitStats(what string, ok func(Stats) bool) {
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

// streamEcho answers a tcp stream with the bytes it read, the destination
// and the source address. It answers a dns stream with "answer:" and the
// query.
func streamEcho(hdr helperproto.StreamHeader, c net.Conn) {
	defer c.Close()
	switch hdr.Type {
	case helperproto.TypeTCP:
		data, err := io.ReadAll(c)
		if err != nil {
			return
		}
		if len(data) > 64 {
			_, _ = c.Write(data) // A large transfer comes back as it is.
			return
		}
		fmt.Fprintf(c, "got=%s dst=%s src=%s", data, hdr.Dst, hdr.Src.Addr())
	case helperproto.TypeDNS:
		q, err := helperproto.ReadFrame(c)
		if err != nil {
			return
		}
		_ = helperproto.WriteFrame(c, append([]byte("answer:"+hdr.Transport+":"), q...))
	}
}

// newStreamGuest makes a gVisor stack with the guest address on a stream
// link on c. It is the guest side of the tests.
func newStreamGuest(t *testing.T, c net.Conn) (*tstack.Stack, *streamLink) {
	t.Helper()
	var dropped atomic.Uint64
	gl := newStreamLink(netconf.MTU, streamGuestMAC, &dropped, slog.New(slog.DiscardHandler))
	if err := gl.attach(c); err != nil {
		t.Fatal(err)
	}
	gs := tstack.New(tstack.Options{
		NetworkProtocols:   []tstack.NetworkProtocolFactory{ipv4.NewProtocol, arp.NewProtocol},
		TransportProtocols: []tstack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	if e := gs.CreateNIC(1, gl.endpoint()); e != nil {
		t.Fatal(e)
	}
	if e := gs.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{Address: tcpip.AddrFrom4(netconf.GuestIP.As4()), PrefixLen: netconf.GuestPrefixLen},
	}, tstack.AddressProperties{}); e != nil {
		t.Fatal(e)
	}
	subnet, _ := tcpip.NewSubnet(tcpip.AddrFrom4([4]byte{192, 168, 127, 0}), tcpip.MaskFromBytes([]byte{255, 255, 255, 252}))
	gs.SetRouteTable([]tcpip.Route{
		{Destination: subnet, NIC: 1},
		{Destination: header.IPv4EmptySubnet, Gateway: tcpip.AddrFrom4(netconf.GatewayIP.As4()), NIC: 1},
	})
	t.Cleanup(func() {
		gs.Destroy()
		gl.Close()
	})
	return gs, gl
}

func streamAddr(s string) tcpip.FullAddress {
	ap := netip.MustParseAddrPort(s)
	return tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(ap.Addr().As4()), Port: ap.Port()}
}

// streamTCP sends data to dst from the guest stack, closes the write side
// and returns the answer.
func streamTCP(t *testing.T, gs *tstack.Stack, dst string, data []byte) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, streamAddr(dst), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go func() {
		_, _ = c.Write(data)
		_ = c.CloseWrite()
	}()
	_ = c.SetReadDeadline(time.Now().Add(20 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// streamBye sends "bye" and closes its side first, as an HTTP server without
// keep-alive.
func streamBye(_ helperproto.StreamHeader, c net.Conn) {
	_, _ = c.Write([]byte("bye"))
	c.Close()
}

// checkSourcePortReuse connects some times from the same source port of the
// guest stack gs, each time directly after the connection before closed.
// The daemon side is streamBye.
func checkSourcePortReuse(t *testing.T, gs *tstack.Stack) {
	t.Helper()
	src := tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(netconf.GuestIP.As4()), Port: 45565}
	for i := range 5 {
		start := time.Now()
		c := dialFrom(t, gs, src, "1.2.3.4:80")
		took := time.Since(start)
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		got, err := io.ReadAll(c)
		c.Close()
		if err != nil || string(got) != "bye" {
			t.Fatalf("connection %d: got %q, %v", i, got, err)
		}
		// The stack can drop a SYN on a busy machine, and the guest sends it
		// again after 1 s.
		if took > 8*time.Second {
			t.Fatalf("connection %d from the same source port took %s", i, took)
		}
	}
}

// dialFrom connects from the source address src. It waits while the guest
// stack itself still has the port of the connection before.
func dialFrom(t *testing.T, gs *tstack.Stack, src tcpip.FullAddress, dst string) *gonet.TCPConn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		c, err := gonet.DialTCPWithBind(ctx, gs, src, streamAddr(dst), ipv4.ProtocolNumber)
		if err == nil {
			return c
		}
		if ctx.Err() != nil {
			t.Fatalf("connect from port %d: %v", src.Port, err)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestStreamLinkSourcePortReuse is TestSourcePortReuse on the stream link of
// OpenVMM.
func TestStreamLinkSourcePortReuse(t *testing.T) {
	h := newStreamHarness(t, Options{})
	h.connect(streamBye)
	hostEnd, guestEnd := streamPair(t)
	if err := h.st.AttachConn(hostEnd); err != nil {
		t.Fatal(err)
	}
	gs, _ := newStreamGuest(t, guestEnd)
	checkSourcePortReuse(t, gs)
}

// A guest TCP connection goes through the stream link to a daemon stream,
// in both directions, also for a transfer of many frames.
func TestStreamLinkTCP(t *testing.T) {
	h := newStreamHarness(t, Options{})
	h.connect(streamEcho)
	hostEnd, guestEnd := streamPair(t)
	if err := h.st.AttachConn(hostEnd); err != nil {
		t.Fatal(err)
	}
	gs, _ := newStreamGuest(t, guestEnd)
	got := streamTCP(t, gs, "1.2.3.4:80", []byte("hello"))
	if want := "got=hello dst=1.2.3.4:80 src=192.168.127.2"; string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	hdr := <-h.headers
	if hdr.Type != helperproto.TypeTCP || hdr.Dst != netip.MustParseAddrPort("1.2.3.4:80") || hdr.Src.Addr() != netconf.GuestIP {
		t.Fatalf("header %+v", hdr)
	}
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<16) // 1 MiB
	if got := streamTCP(t, gs, "10.9.8.7:443", data); !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes, want %d", len(got), len(data))
	}
	h.waitStats("tcp flows", func(s Stats) bool { return s.TCPFlows == 2 })
}

// Options.Conn gives the first connection. DNS over UDP then works.
func TestStreamLinkOptionsConn(t *testing.T) {
	hostEnd, guestEnd := streamPair(t)
	h := newStreamHarness(t, Options{Conn: hostEnd, MTU: 1400})
	h.connect(streamEcho)
	gs, _ := newStreamGuest(t, guestEnd)
	dst := streamAddr("8.8.8.8:53")
	c, err := gonet.DialUDP(gs, nil, &dst, ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	buf := make([]byte, 1500)
	// The first query can go before the stack runs. Send it again until
	// the answer comes.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := c.Write([]byte("query")); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, err := c.Read(buf)
		if err == nil {
			if got := string(buf[:n]); got != "answer:udp:query" {
				t.Fatalf("answer %q", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no answer: %v", err)
		}
	}
}

// streamWire returns frames in the wire form of the stream link.
func streamWire(frames ...[]byte) []byte {
	var b bytes.Buffer
	for _, f := range frames {
		if err := guestproto.WriteNetFrame(&b, f); err != nil {
			panic(err)
		}
	}
	return b.Bytes()
}

// streamEthernet builds an Ethernet frame from the guest to the gateway.
func streamEthernet(etherType tcpip.NetworkProtocolNumber, payload []byte) []byte {
	gwMAC, _ := net.ParseMAC(netconf.GatewayMAC)
	b := make([]byte, header.EthernetMinimumSize+len(payload))
	header.Ethernet(b).Encode(&header.EthernetFields{SrcAddr: streamGuestMAC, DstAddr: tcpip.LinkAddress(gwMAC), Type: etherType})
	copy(b[header.EthernetMinimumSize:], payload)
	return b
}

// streamARPRequest is an ARP request from the guest for the gateway.
func streamARPRequest() []byte {
	b := make([]byte, header.ARPSize)
	a := header.ARP(b)
	a.SetIPv4OverEthernet()
	a.SetOp(header.ARPRequest)
	copy(a.HardwareAddressSender(), streamGuestMAC)
	guest := netconf.GuestIP.As4()
	copy(a.ProtocolAddressSender(), guest[:])
	gw := netconf.GatewayIP.As4()
	copy(a.ProtocolAddressTarget(), gw[:])
	return streamEthernet(header.ARPProtocolNumber, b)
}

// expectARPReply sends ARP requests on c until the stack answers. The
// filter counts frames also before Run enables the NIC, so the first
// request can get no answer.
func expectARPReply(t *testing.T, c net.Conn) {
	t.Helper()
	gwMAC, _ := net.ParseMAC(netconf.GatewayMAC)
	buf := make([]byte, guestproto.MaxNetFrame)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := c.Write(streamWire(streamARPRequest())); err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		for {
			n, err := guestproto.ReadNetFrame(c, buf)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					break
				}
				t.Fatalf("read: %v", err)
			}
			eth := header.Ethernet(buf[:n])
			if eth.Type() != header.ARPProtocolNumber {
				continue
			}
			a := header.ARP(buf[header.EthernetMinimumSize:n])
			if a.IsValid() && a.Op() == header.ARPReply && bytes.Equal(a.HardwareAddressSender(), gwMAC) {
				_ = c.SetReadDeadline(time.Time{})
				return
			}
		}
	}
	t.Fatal("no ARP reply")
}

// expectClosed checks that the other side closed c.
func expectClosed(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 4096)
	for {
		_, err := c.Read(buf)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				t.Fatal("the connection is still open")
			}
			return // A reset also ends the connection.
		}
	}
}

// A frame with a bad length ends the connection and counts as a dropped
// frame. A new connection then works.
func TestStreamLinkBadFrameEndsConnection(t *testing.T) {
	for _, tc := range []struct {
		name string
		wire []byte
	}{
		{"zero length", []byte{0, 0}},
		{"short", append([]byte{0, header.EthernetMinimumSize - 1}, make([]byte, header.EthernetMinimumSize-1)...)},
		{"long", binary.BigEndian.AppendUint16(nil, guestproto.MaxNetFrame+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newStreamHarness(t, Options{})
			hostEnd, guestEnd := streamPair(t)
			if err := h.st.AttachConn(hostEnd); err != nil {
				t.Fatal(err)
			}
			expectARPReply(t, guestEnd)
			if _, err := guestEnd.Write(tc.wire); err != nil {
				t.Fatal(err)
			}
			expectClosed(t, guestEnd)
			h.waitStats("link drop", func(s Stats) bool { return s.LinkDropped == 1 })
			hostEnd2, guestEnd2 := streamPair(t)
			if err := h.st.AttachConn(hostEnd2); err != nil {
				t.Fatal(err)
			}
			expectARPReply(t, guestEnd2)
		})
	}
}

// A frame that is longer than the MTU of the link, but not longer than
// MaxNetFrame, is dropped. The connection stays open.
func TestStreamLinkFrameOverMTU(t *testing.T) {
	h := newStreamHarness(t, Options{MTU: 1000})
	hostEnd, guestEnd := streamPair(t)
	if err := h.st.AttachConn(hostEnd); err != nil {
		t.Fatal(err)
	}
	expectARPReply(t, guestEnd)
	if _, err := guestEnd.Write(streamWire(streamEthernet(header.IPv4ProtocolNumber, make([]byte, 1001)))); err != nil {
		t.Fatal(err)
	}
	h.waitStats("link drop", func(s Stats) bool { return s.LinkDropped == 1 })
	expectARPReply(t, guestEnd)
}

// A new connection replaces the old one, and the link closes the old one.
// When the guest closes the connection, the link has no connection.
func TestStreamLinkReplace(t *testing.T) {
	h := newStreamHarness(t, Options{})
	host1, guest1 := streamPair(t)
	if err := h.st.AttachConn(host1); err != nil {
		t.Fatal(err)
	}
	expectARPReply(t, guest1)
	host2, guest2 := streamPair(t)
	if err := h.st.AttachConn(host2); err != nil {
		t.Fatal(err)
	}
	expectClosed(t, guest1)
	expectARPReply(t, guest2)
	guest2.Close()
	l := h.st.impl.stream
	deadline := time.Now().Add(5 * time.Second)
	for l.current() != nil {
		if time.Now().After(deadline) {
			t.Fatal("the link kept the closed connection")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// nopStreamDispatcher takes the frames that a link gives to the stack, and
// drops them.
type nopStreamDispatcher struct{}

func (nopStreamDispatcher) DeliverNetworkPacket(tcpip.NetworkProtocolNumber, *tstack.PacketBuffer) {}
func (nopStreamDispatcher) DeliverLinkPacket(tcpip.NetworkProtocolNumber, *tstack.PacketBuffer)    {}

func newTestStreamLink(t *testing.T) (*streamLink, *atomic.Uint64) {
	t.Helper()
	dropped := new(atomic.Uint64)
	l := newStreamLink(netconf.MTU, streamGuestMAC, dropped, slog.New(slog.DiscardHandler))
	t.Cleanup(l.Close)
	return l, dropped
}

// queueStreamPacket gives one frame to the link as the stack does. It
// returns the number of frames that the link queued.
func queueStreamPacket(l *streamLink, b []byte) int {
	var pkts tstack.PacketBufferList
	pkts.PushBack(tstack.NewPacketBuffer(tstack.PacketBufferOptions{Payload: buffer.MakeWithData(b)}))
	n, _ := l.WritePackets(pkts)
	pkts.DecRef()
	return n
}

func waitStreamCount(t *testing.T, what string, c *atomic.Uint64, want uint64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for c.Load() != want {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d, want %d", what, c.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// With no connection, the link drops the frames to the guest and counts
// them. A frame of a bad length is dropped also with a connection.
func TestStreamLinkNoConnection(t *testing.T) {
	l, dropped := newTestStreamLink(t)
	l.Attach(nopStreamDispatcher{})
	if n := queueStreamPacket(l, streamARPRequest()); n != 1 {
		t.Fatalf("queued %d", n)
	}
	waitStreamCount(t, "dropped", dropped, 1)
	hostEnd, guestEnd := streamPair(t)
	if err := l.attach(hostEnd); err != nil {
		t.Fatal(err)
	}
	queueStreamPacket(l, make([]byte, header.EthernetMinimumSize-1))
	queueStreamPacket(l, make([]byte, l.maxFrame()+1))
	queueStreamPacket(l, streamARPRequest())
	waitStreamCount(t, "dropped", dropped, 3)
	buf := make([]byte, guestproto.MaxNetFrame)
	_ = guestEnd.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := guestproto.ReadNetFrame(guestEnd, buf)
	if err != nil || !bytes.Equal(buf[:n], streamARPRequest()) {
		t.Fatalf("got %d bytes, %v", n, err)
	}
}

// When the queue is full, the link drops new frames and counts them.
func TestStreamLinkQueueFull(t *testing.T) {
	old := streamQueueLen
	streamQueueLen = 4
	t.Cleanup(func() { streamQueueLen = old })
	l, dropped := newTestStreamLink(t)
	// The pumps have not started, so the queue keeps the frames.
	for i := range 4 {
		if n := queueStreamPacket(l, streamARPRequest()); n != 1 {
			t.Fatalf("frame %d: queued %d", i, n)
		}
	}
	if n := queueStreamPacket(l, streamARPRequest()); n != 0 {
		t.Fatalf("queued %d into a full queue", n)
	}
	if dropped.Load() != 1 {
		t.Fatalf("dropped %d", dropped.Load())
	}
}

// failConn is a connection with a write that fails.
type failConn struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *failConn) Write([]byte) (int, error) { return 0, errors.New("write failed") }
func (c *failConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// A failed write closes the connection and counts the frame.
func TestStreamLinkWriteFails(t *testing.T) {
	l, dropped := newTestStreamLink(t)
	l.Attach(nopStreamDispatcher{})
	hostEnd, _ := streamPair(t)
	fc := &failConn{Conn: hostEnd, closed: make(chan struct{})}
	if err := l.attach(fc); err != nil {
		t.Fatal(err)
	}
	queueStreamPacket(l, streamARPRequest())
	select {
	case <-fc.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the link did not close the connection")
	}
	waitStreamCount(t, "dropped", dropped, 1)
	if l.current() != nil {
		t.Fatal("the link kept the connection")
	}
}

// New checks the options of the stream link. AttachConn needs the stream
// link and a running or new stack.
func TestStreamLinkOptions(t *testing.T) {
	if LinkStream.String() != "stream" {
		t.Fatalf("name %q", LinkStream.String())
	}
	session := func() *helperproto.Session { return nil }
	// The stream link does not use TapFD.
	st, err := New(Options{TapFD: -1, Link: LinkStream, Session: session})
	if err != nil {
		t.Fatal(err)
	}
	st.impl.stream.Close()

	hostEnd, guestEnd := streamPair(t)
	if _, err := New(Options{Link: LinkStream, Conn: hostEnd, MTU: netconf.MTU + 1, Session: session}); err == nil {
		t.Fatal("no error for an MTU over the stream link limit")
	}
	expectClosed(t, guestEnd)
	hostEnd, guestEnd = streamPair(t)
	if _, err := New(Options{Link: LinkStream, Conn: hostEnd}); err == nil {
		t.Fatal("no error for a nil Session")
	}
	expectClosed(t, guestEnd)

	// AttachConn on another link closes the connection.
	hostEnd, guestEnd = streamPair(t)
	if err := (&stack{}).attachConn(hostEnd); err == nil {
		t.Fatal("no error for AttachConn on another link")
	}
	expectClosed(t, guestEnd)
	if err := st.AttachConn(nil); err == nil {
		t.Fatal("no error for a nil connection")
	}

	// After Run returned, AttachConn closes the connection.
	st, err = New(Options{Link: LinkStream, Session: session})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := st.Run(ctx); err != nil {
		t.Fatal(err)
	}
	hostEnd, guestEnd = streamPair(t)
	if err := st.AttachConn(hostEnd); err == nil {
		t.Fatal("no error for AttachConn after Run")
	}
	expectClosed(t, guestEnd)
}

// Run closes the connection of the stream link when it returns.
func TestStreamLinkRunClosesConn(t *testing.T) {
	hostEnd, guestEnd := streamPair(t)
	st, err := New(Options{Link: LinkStream, Conn: hostEnd, Session: func() *helperproto.Session { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- st.Run(ctx) }()
	expectARPReply(t, guestEnd)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	expectClosed(t, guestEnd)
}

// fuzzConn is a connection that gives data to the reader, then io.EOF. It
// drops all writes.
type fuzzConn struct {
	mu     sync.Mutex
	data   []byte
	closed chan struct{}
	once   sync.Once
}

func newFuzzConn(data []byte) *fuzzConn {
	return &fuzzConn{data: data, closed: make(chan struct{})}
}

func (c *fuzzConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	// Small reads, so that frames cross the reads.
	n := copy(p[:min(len(p), 700)], c.data)
	c.data = c.data[n:]
	return n, nil
}

func (c *fuzzConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *fuzzConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}
func (c *fuzzConn) LocalAddr() net.Addr                { return &net.UnixAddr{Name: "fuzz", Net: "unix"} }
func (c *fuzzConn) RemoteAddr() net.Addr               { return &net.UnixAddr{Name: "fuzz", Net: "unix"} }
func (c *fuzzConn) SetDeadline(t time.Time) error      { return nil }
func (c *fuzzConn) SetReadDeadline(t time.Time) error  { return nil }
func (c *fuzzConn) SetWriteDeadline(t time.Time) error { return nil }

// streamModel returns the number of frames that the link gives to the
// stack for the data of one connection, and the number that it drops.
func streamModel(data []byte, maxFrame int) (frames, drops uint64) {
	for len(data) > 0 {
		if len(data) < 2 {
			return frames, drops + 1
		}
		n := int(binary.BigEndian.Uint16(data))
		if n < header.EthernetMinimumSize || n > guestproto.MaxNetFrame || len(data)-2 < n {
			return frames, drops + 1
		}
		if n > maxFrame {
			drops++
		} else {
			frames++
		}
		data = data[2+n:]
	}
	return frames, drops
}

// FuzzStreamLink gives the untrusted data of one guest connection to a
// running stack through the stream link. The stack has no daemon session.
// The link must give each good frame to the stack, drop the others, and
// close the connection at the end of the data or at a bad length.
func FuzzStreamLink(f *testing.F) {
	tcpSYN := make([]byte, header.TCPMinimumSize)
	header.TCP(tcpSYN).Encode(&header.TCPFields{SrcPort: 40000, DstPort: 80, SeqNum: 1, DataOffset: header.TCPMinimumSize, Flags: header.TCPFlagSyn, WindowSize: 65535})
	ip := func(proto tcpip.TransportProtocolNumber, payload []byte) []byte {
		b := make([]byte, header.IPv4MinimumSize+len(payload))
		h := header.IPv4(b)
		h.Encode(&header.IPv4Fields{
			TotalLength: uint16(len(b)), TTL: 64, Protocol: uint8(proto),
			SrcAddr: tcpip.AddrFrom4(netconf.GuestIP.As4()), DstAddr: tcpip.AddrFrom4([4]byte{1, 2, 3, 4}),
		})
		h.SetChecksum(^h.CalculateChecksum())
		copy(b[header.IPv4MinimumSize:], payload)
		return b
	}
	f.Add(streamWire(streamARPRequest()))
	f.Add(streamWire(streamARPRequest(), streamEthernet(header.IPv4ProtocolNumber, ip(header.TCPProtocolNumber, tcpSYN))))
	f.Add(streamWire(streamEthernet(header.IPv4ProtocolNumber, ip(header.UDPProtocolNumber, make([]byte, 8)))))
	f.Add(streamWire(streamEthernet(header.IPv4ProtocolNumber, ip(header.ICMPv4ProtocolNumber, make([]byte, 8)))))
	f.Add(streamWire(streamEthernet(header.IPv6ProtocolNumber, make([]byte, header.IPv6MinimumSize))))
	f.Add(streamWire(streamEthernet(header.IPv4ProtocolNumber, make([]byte, 1450))))
	f.Add([]byte{0, 0})
	f.Add([]byte{0xff, 0xff})
	f.Add([]byte{0, 20, 1, 2, 3})
	f.Add([]byte{})

	const mtu = 1400 // Less than netconf.MTU, so that some good frames are too long.
	st, err := New(Options{Link: LinkStream, MTU: mtu, Session: func() *helperproto.Session { return nil }})
	if err != nil {
		f.Fatal(err)
	}
	s := st.impl
	s.started.Store(true)
	ts, err := s.build()
	if err != nil {
		f.Fatal(err)
	}
	l := s.stream
	f.Cleanup(func() {
		// The same steps as at the end of Run.
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		ts.Close()
		s.wg.Wait()
		ts.Wait()
		l.Close()
	})

	f.Fuzz(func(t *testing.T, data []byte) {
		frames0, drops0 := l.rxFrames.Load(), l.rxDropped.Load()
		c := newFuzzConn(data)
		if err := l.attach(c); err != nil {
			t.Fatal(err)
		}
		select {
		case <-c.closed:
		case <-time.After(10 * time.Second):
			t.Fatal("the link did not close the connection")
		}
		wantFrames, wantDrops := streamModel(data, mtu+header.EthernetMinimumSize)
		if got := l.rxFrames.Load() - frames0; got != wantFrames {
			t.Fatalf("the link gave %d frames to the stack, want %d", got, wantFrames)
		}
		if got := l.rxDropped.Load() - drops0; got != wantDrops {
			t.Fatalf("the link dropped %d frames, want %d", got, wantDrops)
		}
	})
}
