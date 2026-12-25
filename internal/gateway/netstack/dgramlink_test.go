//go:build unix

package netstack

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// nopDispatcher takes the frames that a link gives to the stack, and drops
// them.
type nopDispatcher struct{}

func (nopDispatcher) DeliverNetworkPacket(tcpip.NetworkProtocolNumber, *tstack.PacketBuffer) {}
func (nopDispatcher) DeliverLinkPacket(tcpip.NetworkProtocolNumber, *tstack.PacketBuffer)    {}

// newTestDgramLink makes a datagram link on one end of a socket pair. It
// returns the link, its drop counter and the socket pair. The test closes
// the link and the sockets at the end.
func newTestDgramLink(t *testing.T, typ int, mtu uint32) (*dgramLink, *atomic.Uint64, [2]int) {
	t.Helper()
	fds := socketPair(t, typ)
	dropped := new(atomic.Uint64)
	l, err := newDgramLink(fds[0], mtu, guestMAC, dropped, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		l.Close()
		unix.Close(fds[0])
		unix.Close(fds[1])
	})
	return l, dropped, fds
}

// queuePacket gives one frame to the link as the stack does. It returns the
// number of frames that the link queued.
func queuePacket(l *dgramLink, b []byte) int {
	var pkts tstack.PacketBufferList
	pkts.PushBack(tstack.NewPacketBuffer(tstack.PacketBufferOptions{Payload: buffer.MakeWithData(b)}))
	n, _ := l.WritePackets(pkts)
	pkts.DecRef()
	return n
}

// readDatagram reads one datagram from fd. It waits at most d.
func readDatagram(t *testing.T, fd int, d time.Duration) []byte {
	t.Helper()
	deadline := time.Now().Add(d)
	buf := make([]byte, 65536)
	for time.Now().Before(deadline) {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 20)
		if err != nil && !errors.Is(err, unix.EINTR) {
			t.Fatal(err)
		}
		if n <= 0 {
			continue // Poll gives -1 with EINTR. A Read then would wait.
		}
		m, err := unix.Read(fd, buf)
		if err != nil {
			t.Fatal(err)
		}
		return append([]byte(nil), buf[:m]...)
	}
	t.Fatalf("no datagram within %s", d)
	return nil
}

func waitCount(t *testing.T, what string, c *atomic.Uint64, want uint64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for c.Load() != want {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d, want %d", what, c.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// arpRequest is an ARP request from the guest for the gateway address.
func arpRequest() []byte {
	b := make([]byte, header.ARPSize)
	a := header.ARP(b)
	a.SetIPv4OverEthernet()
	a.SetOp(header.ARPRequest)
	copy(a.HardwareAddressSender(), guestMAC)
	copy(a.ProtocolAddressSender(), guestIP4[:])
	gw := netconf.GatewayIP.As4()
	copy(a.ProtocolAddressTarget(), gw[:])
	return frame(header.ARPProtocolNumber, b)
}

// TestDgramLinkFrameLimits checks that the datagram link drops the frames
// from the guest that are too short or too long, and works on after them.
func TestDgramLinkFrameLimits(t *testing.T) {
	h := newHarness(t, LinkDgram)
	send := func(f []byte) {
		t.Helper()
		if _, err := unix.Write(h.guestFD, f); err != nil {
			t.Fatal(err)
		}
	}
	send(nil)
	send(make([]byte, header.EthernetMinimumSize-1))
	send(frame(header.IPv4ProtocolNumber, make([]byte, netconf.MTU+1)))
	h.waitStats("link drops", func(s Stats) bool { return s.LinkDropped == 3 })

	// A frame of the full MTU goes through the link. The filter drops it,
	// because it is not a good IPv4 packet.
	send(frame(header.IPv4ProtocolNumber, make([]byte, netconf.MTU)))
	h.waitStats("filter drop", func(s Stats) bool { return s.OtherDropped == 1 })

	// The link still works: the stack answers an ARP request. The filter
	// counts frames also before Run enables the NIC, so send the request
	// again until the answer comes.
	gwMAC, _ := net.ParseMAC(netconf.GatewayMAC)
	deadline := time.Now().Add(5 * time.Second)
	for replied := false; !replied; {
		if time.Now().After(deadline) {
			t.Fatal("no ARP reply")
		}
		send(arpRequest())
		for _, f := range h.readFrames(200 * time.Millisecond) {
			eth := header.Ethernet(f)
			if len(f) < header.EthernetMinimumSize+header.ARPSize || eth.Type() != header.ARPProtocolNumber {
				continue
			}
			a := header.ARP(f[header.EthernetMinimumSize:])
			if a.Op() != header.ARPReply || !bytes.Equal(a.HardwareAddressSender(), gwMAC) || eth.DestinationAddress() != guestMAC {
				t.Fatalf("bad ARP reply %x", f)
			}
			replied = true
		}
	}
	if s := h.st.Stats(); s.LinkDropped != 3 {
		t.Fatalf("stats %+v", s)
	}
}

// TestDgramLinkOutbound checks that the write pump writes each frame as one
// datagram, and drops a frame that is too short or too long.
func TestDgramLinkOutbound(t *testing.T) {
	const mtu = 1000
	l, dropped, fds := newTestDgramLink(t, unix.SOCK_DGRAM, mtu)
	l.Attach(nopDispatcher{})
	full := bytes.Repeat([]byte{0xab}, mtu+header.EthernetMinimumSize)
	small := []byte("0123456789abcdef")
	for _, b := range [][]byte{append(full, 1), small[:header.EthernetMinimumSize-1], full, small} {
		if n := queuePacket(l, b); n != 1 {
			t.Fatalf("queued %d frames, want 1", n)
		}
	}
	if got := readDatagram(t, fds[1], 5*time.Second); !bytes.Equal(got, full) {
		t.Fatalf("got %d bytes, want the frame of %d bytes", len(got), len(full))
	}
	if got := readDatagram(t, fds[1], 5*time.Second); !bytes.Equal(got, small) {
		t.Fatalf("got %q, want %q", got, small)
	}
	waitCount(t, "dropped", dropped, 2)
}

// TestDgramLinkQueueFull checks that the link counts the frames that do not
// fit in its queue.
func TestDgramLinkQueueFull(t *testing.T) {
	old := dgramQueueLen
	dgramQueueLen = 2
	t.Cleanup(func() { dgramQueueLen = old })
	l, dropped, _ := newTestDgramLink(t, unix.SOCK_DGRAM, netconf.MTU)
	// The link is not attached, so no pump empties the queue.
	got := 0
	for range 3 {
		got += queuePacket(l, make([]byte, 100))
	}
	if got != 2 || dropped.Load() != 1 {
		t.Fatalf("queued %d, dropped %d; want 2 and 1", got, dropped.Load())
	}
}

// TestDgramLinkClose checks that Close ends a write pump that waits for a
// full socket, and that the socket of the caller stays open.
func TestDgramLinkClose(t *testing.T) {
	fds := socketPair(t, unix.SOCK_DGRAM)
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])
	// Small buffers, and the peer does not read: the socket is full soon.
	if err := unix.SetsockoptInt(fds[0], unix.SOL_SOCKET, unix.SO_SNDBUF, 4096); err != nil {
		t.Fatal(err)
	}
	if err := unix.SetsockoptInt(fds[1], unix.SOL_SOCKET, unix.SO_RCVBUF, 4096); err != nil {
		t.Fatal(err)
	}
	var dropped atomic.Uint64
	l, err := newDgramLink(fds[0], netconf.MTU, guestMAC, &dropped, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	l.Attach(nopDispatcher{})
	const frames = 200
	for range frames {
		queuePacket(l, make([]byte, 1000))
	}
	deadline := time.Now().Add(5 * time.Second)
	for l.NumQueued() == frames && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if l.NumQueued() == 0 {
		t.Fatal("the write pump did not wait for the full socket")
	}

	done := make(chan struct{})
	go func() {
		l.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	l.Close() // A second Close does nothing.
	if l.NumQueued() != 0 {
		t.Fatalf("%d frames stay in the queue after Close", l.NumQueued())
	}

	// The socket of the caller is still open and works.
	if _, err := unix.FcntlInt(uintptr(fds[0]), unix.F_GETFD, 0); err != nil {
		t.Fatalf("the caller's socket was closed: %v", err)
	}
	readDatagram(t, fds[1], 5*time.Second) // Room for one more datagram.
	if _, err := unix.Write(fds[0], []byte("still open")); err != nil {
		t.Fatalf("write on the caller's socket: %v", err)
	}
}

// TestDupCloseOnExec checks that the copy of the file descriptor is a new
// file descriptor with the close-on-exec flag.
func TestDupCloseOnExec(t *testing.T) {
	fds := socketPair(t, unix.SOCK_DGRAM)
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])
	nfd, err := dupCloseOnExec(fds[0])
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(nfd)
	flags, err := unix.FcntlInt(uintptr(nfd), unix.F_GETFD, 0)
	if err != nil {
		t.Fatal(err)
	}
	if nfd == fds[0] || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("copy %d of %d has the flags %#x, want FD_CLOEXEC", nfd, fds[0], flags)
	}
}

// TestDgramLinkSend checks the retries on ENOBUFS, which macOS gives when the
// socket is full.
func TestDgramLinkSend(t *testing.T) {
	l, dropped, _ := newTestDgramLink(t, unix.SOCK_DGRAM, netconf.MTU)
	ctx := context.Background()
	calls, fails := 0, 3
	var failErr error = &os.SyscallError{Syscall: "write", Err: syscall.ENOBUFS}
	l.write = func(b []byte) (int, error) {
		calls++
		if calls <= fails {
			return 0, failErr
		}
		return len(b), nil
	}
	if err := l.send(ctx, []byte("x")); err != nil || calls != 4 {
		t.Fatalf("send after 3 ENOBUFS: %v, %d calls", err, calls)
	}

	calls, fails = 0, 1000
	if err := l.send(ctx, []byte("x")); !errors.Is(err, syscall.ENOBUFS) || calls != dgramRetries+1 {
		t.Fatalf("send with ENOBUFS only: %v, %d calls", err, calls)
	}

	calls, failErr = 0, syscall.EMSGSIZE
	if err := l.send(ctx, []byte("x")); !errors.Is(err, syscall.EMSGSIZE) || calls != 1 {
		t.Fatalf("send with EMSGSIZE: %v, %d calls; want no retry", err, calls)
	}

	calls, failErr = 0, syscall.ENOBUFS
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := l.send(cctx, []byte("x")); !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("send after the end of the context: %v, %d calls", err, calls)
	}

	// The write pump drops and counts a frame that it cannot write.
	calls, failErr = 0, syscall.EMSGSIZE
	l.Attach(nopDispatcher{})
	queuePacket(l, make([]byte, 100))
	waitCount(t, "dropped", dropped, 1)
}

// TestDgramLinkSeqpacket checks the datagram link on a SOCK_SEQPACKET socket
// pair. Not all systems have one.
func TestDgramLinkSeqpacket(t *testing.T) {
	probe, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET, 0)
	if err != nil {
		t.Skipf("no SOCK_SEQPACKET Unix sockets: %v", err)
	}
	unix.Close(probe[0])
	unix.Close(probe[1])
	h := newHarnessOn(t, LinkDgram, unix.SOCK_SEQPACKET)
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
}

// TestDgramLinkPeerClosed checks that the stack stops cleanly after the
// guest side of the socket closed.
func TestDgramLinkPeerClosed(t *testing.T) {
	for _, typ := range []struct {
		name string
		typ  int
	}{{"dgram", unix.SOCK_DGRAM}, {"seqpacket", unix.SOCK_SEQPACKET}} {
		t.Run(typ.name, func(t *testing.T) {
			fds, err := unix.Socketpair(unix.AF_UNIX, typ.typ, 0)
			if err != nil {
				t.Skipf("no socket pair: %v", err)
			}
			defer unix.Close(fds[0])
			st, err := New(Options{TapFD: fds[0], Link: LinkDgram, Session: func() *helperproto.Session { return nil }})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- st.Run(ctx) }()
			if _, err := unix.Write(fds[1], arpRequest()); err != nil {
				t.Fatal(err)
			}
			unix.Close(fds[1])
			time.Sleep(100 * time.Millisecond)
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Run did not return")
			}
		})
	}
}

// FuzzDgramFrame gives frames from the guest to a running stack through the
// datagram link. The stack has no daemon session.
func FuzzDgramFrame(f *testing.F) {
	tcpSYN := make([]byte, header.TCPMinimumSize)
	header.TCP(tcpSYN).Encode(&header.TCPFields{SrcPort: 40000, DstPort: 80, SeqNum: 1, DataOffset: header.TCPMinimumSize, Flags: header.TCPFlagSyn, WindowSize: 65535})
	f.Add(arpRequest())
	f.Add(frame(header.IPv4ProtocolNumber, ipv4Packet(netconf.GuestIP, netip.MustParseAddr("1.2.3.4"), header.TCPProtocolNumber, tcpSYN)))
	f.Add(frame(header.IPv4ProtocolNumber, ipv4Packet(netconf.GuestIP, netconf.GatewayIP, header.UDPProtocolNumber, make([]byte, 8))))
	f.Add(frame(header.IPv4ProtocolNumber, ipv4Packet(netconf.GuestIP, netconf.GatewayIP, header.ICMPv4ProtocolNumber, icmpEcho())))
	f.Add(frame(header.IPv6ProtocolNumber, make([]byte, header.IPv6MinimumSize)))
	f.Add([]byte{})
	f.Add(make([]byte, header.EthernetMinimumSize+netconf.MTU+1))

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		f.Fatal(err)
	}
	st, err := New(Options{TapFD: fds[0], Link: LinkDgram, Session: func() *helperproto.Session { return nil }})
	if err != nil {
		f.Fatal(err)
	}
	s := st.impl
	s.started.Store(true)
	ts, err := s.build()
	if err != nil {
		f.Fatal(err)
	}
	l := s.dgram
	// Read the answers of the stack, so that the socket does not fill.
	stopDrain := make(chan struct{})
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 65536)
		for {
			select {
			case <-stopDrain:
				return
			default:
			}
			pfd := []unix.PollFd{{Fd: int32(fds[1]), Events: unix.POLLIN}}
			if n, _ := unix.Poll(pfd, 20); n > 0 {
				_, _ = unix.Read(fds[1], buf)
			}
		}
	}()
	f.Cleanup(func() {
		// The same steps as at the end of Run.
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		ts.Close()
		s.wg.Wait()
		ts.Wait()
		close(stopDrain)
		<-drained
		unix.Close(fds[0])
		unix.Close(fds[1])
	})

	f.Fuzz(func(t *testing.T, b []byte) {
		before := s.linkDropped.Load()
		l.deliver(b)
		bad := len(b) < header.EthernetMinimumSize || len(b) > header.EthernetMinimumSize+netconf.MTU
		if bad && s.linkDropped.Load() == before {
			t.Fatalf("the link did not drop a frame of %d bytes", len(b))
		}
	})
}
