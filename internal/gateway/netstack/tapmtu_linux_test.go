package netstack

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	"gvisor.dev/gvisor/pkg/tcpip/link/nested"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// tapGuest makes a stack with the MTU of the TAP device of the gVisor
// backend, and a guest stack on it.
func tapGuest(t *testing.T, serve func(helperproto.StreamHeader, net.Conn)) *tstack.Stack {
	t.Helper()
	h := newHarnessWith(t, unix.SOCK_DGRAM, Options{Link: LinkFDBased, MTU: netconf.TAPMTU})
	h.connect(serve)
	link, err := fdbased.New(&fdbased.Options{FDs: []int{h.guestFD}, MTU: netconf.TAPMTU, EthernetHeader: true, Address: guestMAC})
	if err != nil {
		t.Fatal(err)
	}
	return h.guestStackOn(newFlagLink(link))
}

// flagLink counts the UDP packets to the guest that have the "don't
// fragment" flag.
type flagLink struct {
	nested.Endpoint
}

// udpDF is the number of these packets, of all tests.
var udpDF atomic.Int64

func newFlagLink(child tstack.LinkEndpoint) *flagLink {
	l := &flagLink{}
	l.Endpoint.Init(child, l)
	return l
}

// DeliverNetworkPacket implements stack.NetworkDispatcher.
func (l *flagLink) DeliverNetworkPacket(protocol tcpip.NetworkProtocolNumber, pkt *tstack.PacketBuffer) {
	if b, ok := pkt.Data().PullUp(header.IPv4MinimumSize); ok && protocol == header.IPv4ProtocolNumber {
		ip := header.IPv4(b)
		if ip.TransportProtocol() == header.UDPProtocolNumber && ip.Flags()&header.IPv4FlagDontFragment != 0 {
			udpDF.Add(1)
		}
	}
	l.Endpoint.DeliverNetworkPacket(protocol, pkt)
}

// TestTAPMTU sends data in both directions with the MTU of the gVisor
// backend, and checks that the segments are large.
func TestTAPMTU(t *testing.T) {
	gs := tapGuest(t, func(_ helperproto.StreamHeader, c net.Conn) {
		defer c.Close()
		_, _ = io.Copy(c, c) // Echo until the guest half-closes.
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("10.9.8.7:443"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<19) // 8 MiB
	go func() {
		_, _ = c.Write(data)
		_ = c.CloseWrite()
	}()
	_ = c.SetReadDeadline(time.Now().Add(60 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes, want %d", len(got), len(data))
	}
	// With an MTU of 1500, the guest gets at least 5700 segments.
	if n := gs.Stats().TCP.ValidSegmentsReceived.Value(); n > 3000 {
		t.Errorf("the guest got %d segments for %d bytes", n, len(data))
	}
}

// TestTAPMTUSmallReceiveBuffer reads from the gateway with a receive buffer
// that is much smaller than a frame. Some guest programs set such a buffer.
func TestTAPMTUSmallReceiveBuffer(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<14) // 256 KiB
	gs := tapGuest(t, func(_ helperproto.StreamHeader, c net.Conn) {
		defer c.Close()
		_, _ = c.Write(data)
	})
	// gonet has no function to set the buffer before the connection opens.
	var wq waiter.Queue
	ep, e := gs.NewEndpoint(tcp.ProtocolNumber, ipv4.ProtocolNumber, &wq)
	if e != nil {
		t.Fatal(e)
	}
	ep.SocketOptions().SetReceiveBufferSize(8<<10, true)
	entry, up := waiter.NewChannelEntry(waiter.WritableEvents)
	wq.EventRegister(&entry)
	start := time.Now()
	if e := ep.Connect(fullAddr("10.9.8.7:443")); e != nil {
		if _, ok := e.(*tcpip.ErrConnectStarted); !ok {
			t.Fatal(e)
		}
	}
	select {
	case <-up:
	case <-time.After(20 * time.Second):
		t.Fatal("the connection did not open")
	}
	wq.EventUnregister(&entry)
	c := gonet.NewTCPConn(&wq, ep)
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(60 * time.Second))
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes, want %d", len(got), len(data))
	}
	t.Logf("%d bytes in %s", len(got), time.Since(start))
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the transfer took %s", d)
	}
}

// TestTAPMTUDNSAnswer checks that a DNS answer of the maximum size that the
// gateway sends over UDP reaches the guest in one piece, and that the guest
// can split it for a Docker network with a smaller MTU.
func TestTAPMTUDNSAnswer(t *testing.T) {
	answer := bytes.Repeat([]byte{0xa5}, 4096)
	gs := tapGuest(t, func(_ helperproto.StreamHeader, c net.Conn) {
		defer c.Close()
		if _, err := helperproto.ReadFrame(c); err != nil {
			t.Errorf("read the query: %v", err)
			return
		}
		if err := helperproto.WriteFrame(c, answer); err != nil {
			t.Errorf("write the answer: %v", err)
		}
	})
	c, err := gonet.DialUDP(gs, nil, ptr(fullAddr("8.8.8.8:53")), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte("query")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 65535)
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, err := c.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf[:n], answer) {
		t.Fatalf("answer of %d bytes, want %d", n, len(answer))
	}
	if udpDF.Load() != 0 {
		t.Error("the answer has the \"don't fragment\" flag, so a container on a Docker network does not get it")
	}
}
