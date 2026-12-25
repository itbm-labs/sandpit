package agent

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/gateway/netstack"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// bridgeNet is the network configuration of the bridge tests.
var bridgeNet = guestproto.NetConfig{
	MAC:       "02:00:00:00:00:02",
	Address:   netconf.GuestIP.String() + "/30",
	Gateway:   netconf.GatewayIP.String(),
	MTU:       netconf.MTU,
	Transport: guestproto.NetTransportVsock,
}

// The bridge makes a network device, so it runs only as PID 1.
func TestStartNetBridgeNeedsPID1(t *testing.T) {
	err := startNetBridge(bridgeNet)
	if err == nil || !strings.Contains(err.Error(), "PID 1") {
		t.Fatalf("got %v", err)
	}
}

// chanListener is a listener that gives the connections of its channel.
type chanListener struct {
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener() *chanListener {
	return &chanListener{ch: make(chan net.Conn), closed: make(chan struct{})}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return otherAddr{netw: "test"} }

// unixStreamPair returns the two ends of a Unix stream socket pair.
func unixStreamPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	var conns [2]net.Conn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "stream")
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		conns[i] = c
		t.Cleanup(func() { c.Close() })
	}
	return conns[0], conns[1]
}

// fakeTAP returns a file that acts as a TAP device, and the other end,
// where the test acts as the kernel. Both are ends of a SOCK_SEQPACKET
// pair, so that each read and each write is one frame.
func fakeTAP(t *testing.T) (*os.File, int) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.SetNonblock(fds[1], false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(fds[1]) })
	return os.NewFile(uintptr(fds[0]), "tap"), fds[1]
}

// fakeBridge is a bridge on a fake TAP device and a channel listener.
type fakeBridge struct {
	b      *netBridge
	kernel int // The kernel end of the fake TAP device.
	ln     *chanListener
	log    *testWriter
	calls  []string
	accept atomic.Bool
}

func newFakeBridge(t *testing.T) *fakeBridge {
	t.Helper()
	tap, kernel := fakeTAP(t)
	fb := &fakeBridge{kernel: kernel, ln: newChanListener(), log: &testWriter{}}
	fb.accept.Store(true)
	b, err := newNetBridge(bridgeNet, bridgeSys{
		openTAP: func(name string) (*os.File, error) {
			fb.calls = append(fb.calls, "open "+name)
			return tap, nil
		},
		setMAC: func(name string, hw net.HardwareAddr) error {
			fb.calls = append(fb.calls, "mac "+name+" "+hw.String())
			return nil
		},
		configure: func(n guestproto.NetConfig) error {
			fb.calls = append(fb.calls, "configure "+n.Address)
			return nil
		},
		listen: func() (net.Listener, error) { return fb.ln, nil },
		accept: func(net.Conn) bool { return fb.accept.Load() },
	}, newLogger(fb.log))
	if err != nil {
		t.Fatal(err)
	}
	fb.b = b
	t.Cleanup(b.close)
	want := []string{"open eth0", "mac eth0 02:00:00:00:00:02", "configure 192.168.127.2/30"}
	if !slices.Equal(fb.calls, want) {
		t.Fatalf("calls %q", fb.calls)
	}
	return fb
}

// connect gives the bridge a new host connection and returns the host end.
func (fb *fakeBridge) connect(t *testing.T) net.Conn {
	t.Helper()
	host, guest := unixStreamPair(t)
	fb.ln.ch <- guest
	return host
}

// testFrame returns an Ethernet frame of n bytes that starts with tag.
func testFrame(tag byte, n int) []byte {
	b := bytes.Repeat([]byte{tag}, n)
	return b
}

// readHostFrame reads one frame on the host end.
func readHostFrame(t *testing.T, c net.Conn) []byte {
	t.Helper()
	buf := make([]byte, guestproto.MaxNetFrame)
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := guestproto.ReadNetFrame(c, buf)
	if err != nil {
		t.Fatalf("read a frame from the bridge: %v", err)
	}
	return buf[:n]
}

// readKernelFrame reads one frame that the bridge wrote to the TAP device.
func readKernelFrame(t *testing.T, fd int) []byte {
	t.Helper()
	buf := make([]byte, 65536)
	pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		n, err := unix.Poll(pfd, 50)
		if err != nil && !errors.Is(err, unix.EINTR) {
			t.Fatal(err)
		}
		if n <= 0 {
			continue
		}
		m, err := unix.Read(fd, buf)
		if err != nil {
			t.Fatal(err)
		}
		return buf[:m]
	}
	t.Fatal("no frame on the TAP device")
	return nil
}

// sendKernelFrame writes a frame to the TAP device, as the kernel sends it.
func sendKernelFrame(t *testing.T, fd int, f []byte) {
	t.Helper()
	if _, err := unix.Write(fd, f); err != nil {
		t.Fatal(err)
	}
}

func waitBridgeDropped(t *testing.T, b *netBridge, want uint64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for b.dropped.Load() != want {
		if time.Now().After(deadline) {
			t.Fatalf("dropped %d, want %d", b.dropped.Load(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The bridge copies frames both ways, one frame for each read and write of
// the TAP device.
func TestNetBridgeFrames(t *testing.T) {
	fb := newFakeBridge(t)
	// With no host connection, the bridge drops the frames.
	sendKernelFrame(t, fb.kernel, testFrame(1, 60))
	waitBridgeDropped(t, fb.b, 1)

	host := fb.connect(t)
	waitFor(t, "the connection", func() bool { return fb.b.current() != nil })
	for _, n := range []int{minEthernetFrame, 60, guestproto.MaxNetFrame} {
		sendKernelFrame(t, fb.kernel, testFrame(2, n))
		if got := readHostFrame(t, host); !bytes.Equal(got, testFrame(2, n)) {
			t.Fatalf("got %d bytes, want %d", len(got), n)
		}
	}
	// The kernel never sends such frames. The bridge drops them.
	sendKernelFrame(t, fb.kernel, testFrame(3, minEthernetFrame-1))
	sendKernelFrame(t, fb.kernel, testFrame(3, guestproto.MaxNetFrame+1))
	waitBridgeDropped(t, fb.b, 3)

	// Frames from the host go to the TAP device, also many in one write.
	var wire bytes.Buffer
	for _, n := range []int{minEthernetFrame, 100, guestproto.MaxNetFrame} {
		if err := guestproto.WriteNetFrame(&wire, testFrame(4, n)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := host.Write(wire.Bytes()); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{minEthernetFrame, 100, guestproto.MaxNetFrame} {
		if got := readKernelFrame(t, fb.kernel); !bytes.Equal(got, testFrame(4, n)) {
			t.Fatalf("got %d bytes, want %d", len(got), n)
		}
	}
	if strings.Contains(fb.log.String(), "\x04") {
		t.Fatal("the log has frame data")
	}
}

// A frame with a bad length from the host closes the connection. The host
// can then connect again.
func TestNetBridgeBadFrame(t *testing.T) {
	fb := newFakeBridge(t)
	host := fb.connect(t)
	if _, err := host.Write([]byte{0, 3, 1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	expectEOF(t, host)
	waitFor(t, "end of the connection", func() bool { return fb.b.current() == nil })
	if log := fb.log.String(); !strings.Contains(log, "network frame length") {
		t.Fatalf("log:\n%s", log)
	}
	host = fb.connect(t)
	waitFor(t, "the connection", func() bool { return fb.b.current() != nil })
	sendKernelFrame(t, fb.kernel, testFrame(5, 60))
	if got := readHostFrame(t, host); !bytes.Equal(got, testFrame(5, 60)) {
		t.Fatalf("got %x", got)
	}
}

// A new host connection replaces the old one. The bridge closes the old
// one, and sends the frames on the new one.
func TestNetBridgeReplace(t *testing.T) {
	fb := newFakeBridge(t)
	host1 := fb.connect(t)
	waitFor(t, "the connection", func() bool { return fb.b.current() != nil })
	first := fb.b.current()
	host2 := fb.connect(t)
	waitFor(t, "the new connection", func() bool { c := fb.b.current(); return c != nil && c != first })
	expectEOF(t, host1)
	sendKernelFrame(t, fb.kernel, testFrame(6, 60))
	if got := readHostFrame(t, host2); !bytes.Equal(got, testFrame(6, 60)) {
		t.Fatalf("got %x", got)
	}
	if log := fb.log.String(); !strings.Contains(log, "replaces the old one") {
		t.Fatalf("log:\n%s", log)
	}
	// When the host closes the connection, the bridge has no connection.
	host2.Close()
	waitFor(t, "end of the connection", func() bool { return fb.b.current() == nil })
}

// The bridge closes a connection that accept refuses, and logs only the
// first one.
func TestNetBridgeRefused(t *testing.T) {
	fb := newFakeBridge(t)
	fb.accept.Store(false)
	for range 3 {
		host := fb.connect(t)
		expectEOF(t, host)
	}
	if fb.b.current() != nil {
		t.Fatal("the bridge took a refused connection")
	}
	if n := strings.Count(fb.log.String(), "refused a connection"); n != 1 {
		t.Fatalf("%d log lines:\n%s", n, fb.log.String())
	}
}

// A vsock connection from the host has context ID 2. A connection from a
// guest process through the vsock loopback has another context ID.
func TestNetBridgeFromHost(t *testing.T) {
	conn := func(a net.Addr) net.Conn { return addrConn{remote: a} }
	for _, tc := range []struct {
		addr net.Addr
		want bool
	}{
		{vsockAddr{cid: unix.VMADDR_CID_HOST, port: 1234}, true},
		{vsockAddr{cid: unix.VMADDR_CID_LOCAL, port: 1234}, false},
		{vsockAddr{cid: 3, port: 1234}, false},
		{otherAddr{netw: "unix", s: "/x"}, false},
	} {
		if got := fromHost(conn(tc.addr)); got != tc.want {
			t.Errorf("%v: got %v", tc.addr, got)
		}
	}
}

type addrConn struct {
	net.Conn
	remote net.Addr
}

func (c addrConn) RemoteAddr() net.Addr { return c.remote }

// When a step of the start fails, the bridge closes the TAP device, so the
// kernel removes it.
func TestNetBridgeStartErrors(t *testing.T) {
	for _, step := range []string{"mac", "configure", "listen"} {
		t.Run(step, func(t *testing.T) {
			tap, kernel := fakeTAP(t)
			fail := func(s string) error {
				if s == step {
					return errors.New(step + " failed")
				}
				return nil
			}
			_, err := newNetBridge(bridgeNet, bridgeSys{
				openTAP:   func(string) (*os.File, error) { return tap, nil },
				setMAC:    func(string, net.HardwareAddr) error { return fail("mac") },
				configure: func(guestproto.NetConfig) error { return fail("configure") },
				listen: func() (net.Listener, error) {
					if err := fail("listen"); err != nil {
						return nil, err
					}
					return newChanListener(), nil
				},
				accept: func(net.Conn) bool { return true },
			}, newLogger(io.Discard))
			if err == nil || !strings.Contains(err.Error(), step+" failed") {
				t.Fatalf("got %v", err)
			}
			// The other end reads the end of the socket.
			buf := make([]byte, 16)
			if n, err := unix.Read(kernel, buf); n != 0 || err != nil {
				t.Fatalf("the TAP device is still open: %d, %v", n, err)
			}
		})
	}
	// The MAC address is needed.
	n := bridgeNet
	n.MAC = ""
	opened := false
	_, err := newNetBridge(n, bridgeSys{openTAP: func(string) (*os.File, error) { opened = true; return nil, errors.New("no") }}, newLogger(io.Discard))
	if err == nil || opened {
		t.Fatalf("got %v, opened %v", err, opened)
	}
}

// bridgeHost is the host side of TestNetBridge: a netstack with the stream
// link and a fake daemon session that echoes TCP streams.
type bridgeHost struct {
	st      *netstack.Stack
	headers chan helperproto.StreamHeader
	stop    func()
}

func newBridgeHost() (*bridgeHost, error) {
	h := &bridgeHost{headers: make(chan helperproto.StreamHeader, 100)}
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
		return nil, err
	}
	r := <-ch
	if r.err != nil {
		daemon.Close()
		return nil, r.err
	}
	sess := r.s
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
			go func() {
				defer c.Close()
				data, err := io.ReadAll(c)
				if err != nil {
					return
				}
				fmt.Fprintf(c, "got=%s dst=%s src=%s", data, hdr.Dst, hdr.Src.Addr())
			}()
		}
	}()
	st, err := netstack.New(netstack.Options{Link: netstack.LinkStream, Session: func() *helperproto.Session { return sess }})
	if err != nil {
		daemon.Close()
		sess.Close()
		return nil, err
	}
	h.st = st
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- st.Run(ctx) }()
	h.stop = func() {
		cancel()
		<-done
		sess.Close()
		daemon.Close()
	}
	return h, nil
}

func (h *bridgeHost) waitStats(what string, ok func(netstack.Stats) bool) error {
	deadline := time.Now().Add(30 * time.Second)
	for !ok(h.st.Stats()) {
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: stats %+v", what, h.st.Stats())
		}
		time.Sleep(10 * time.Millisecond)
	}
	return nil
}

// bridgeTCP sends data to dst from the network namespace of the calling
// thread, and checks the answer of the fake daemon.
func bridgeTCP(dst string, data string) error {
	c, err := net.DialTimeout("tcp4", dst, 10*time.Second)
	if err != nil {
		return fmt.Errorf("dial %s: %w", dst, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Write([]byte(data)); err != nil {
		return err
	}
	if err := c.(*net.TCPConn).CloseWrite(); err != nil {
		return err
	}
	got, err := io.ReadAll(c)
	if err != nil {
		return err
	}
	if want := fmt.Sprintf("got=%s dst=%s src=%s", data, dst, netconf.GuestIP); string(got) != want {
		return fmt.Errorf("got %q, want %q", got, want)
	}
	return nil
}

// icmpEchoRequest returns an ICMP echo request with a checksum.
func icmpEchoRequest(seq uint16) []byte {
	b := []byte{8, 0, 0, 0, 0x12, 0x34, byte(seq >> 8), byte(seq), 'p', 'i', 'n', 'g'}
	var sum uint32
	for i := 0; i < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	for sum > 0xffff {
		sum = sum>>16 + sum&0xffff
	}
	binary.BigEndian.PutUint16(b[2:], ^uint16(sum))
	return b
}

// bridgeICMP sends ICMP echo requests to the gateway and to another
// address, and checks that no echo reply comes.
func bridgeICMP(h *bridgeHost) error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.IPPROTO_ICMP)
	if err != nil {
		return fmt.Errorf("raw ICMP socket: %w", err)
	}
	defer unix.Close(fd)
	before := h.st.Stats().ICMPDropped
	for i, dst := range []netip.Addr{netconf.GatewayIP, netip.MustParseAddr("1.2.3.4")} {
		if err := unix.Sendto(fd, icmpEchoRequest(uint16(i)), 0, &unix.SockaddrInet4{Addr: dst.As4()}); err != nil {
			return fmt.Errorf("send ICMP to %s: %w", dst, err)
		}
	}
	if err := h.waitStats("ICMP drops", func(s netstack.Stats) bool { return s.ICMPDropped >= before+2 }); err != nil {
		return err
	}
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Usec: 300000}); err != nil {
		return err
	}
	buf := make([]byte, 2048)
	for {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) {
			return nil // No answer within the time.
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n < 20 {
			continue
		}
		ihl := int(buf[0]&0xf) * 4
		if n > ihl && buf[ihl] == 0 {
			return errors.New("an ICMP echo reply came back")
		}
	}
}

// TestNetBridge runs the real bridge on a TAP device in a new network
// namespace. The host side is a netstack with the stream link, on a Unix
// stream socket in place of vsock. A TCP connection from the namespace
// reaches the gateway, and the network stack drops UDP and ICMP.
func TestNetBridge(t *testing.T) {
	if _, err := os.Stat(tunDevice); err != nil {
		t.Skipf("no %s: %v", tunDevice, err)
	}
	sock := filepath.Join(t.TempDir(), "net.sock")
	log := &testWriter{}
	defer func() {
		if t.Failed() {
			t.Logf("bridge log:\n%s", log.String())
		}
	}()
	inNewNetNS(t, func() error {
		ln, err := net.Listen("unix", sock)
		if err != nil {
			return err
		}
		b, err := newNetBridge(bridgeNet, bridgeSys{
			openTAP:   openTAP,
			setMAC:    setLinkMAC,
			configure: configureNet,
			listen:    func() (net.Listener, error) { return ln, nil },
			accept:    func(net.Conn) bool { return true },
		}, newLogger(log))
		if err != nil {
			ln.Close()
			if errors.Is(err, unix.EPERM) || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENODEV) {
				return errSkip{err}
			}
			return err
		}
		defer b.close()

		// sandpit-init made eth0 with the MAC address, and configured it.
		ifc, err := net.InterfaceByName("eth0")
		if err != nil {
			return err
		}
		if ifc.HardwareAddr.String() != bridgeNet.MAC {
			return fmt.Errorf("eth0 has the MAC address %s", ifc.HardwareAddr)
		}
		if err := checkNet(netconf.MTU); err != nil {
			return err
		}

		h, err := newBridgeHost()
		if err != nil {
			return err
		}
		defer h.stop()
		hc, err := net.Dial("unix", sock)
		if err != nil {
			return err
		}
		if err := h.st.AttachConn(hc); err != nil {
			return err
		}

		// TCP reaches the gateway: the proxy address and any other
		// address go to daemon streams with the right destination.
		for _, dst := range []string{netconf.GatewayIP.String() + ":3128", "1.2.3.4:80"} {
			if err := bridgeTCP(dst, "hello"); err != nil {
				return err
			}
			select {
			case hdr := <-h.headers:
				if hdr.Type != helperproto.TypeTCP || hdr.Dst.String() != dst || hdr.Src.Addr() != netconf.GuestIP {
					return fmt.Errorf("header %+v", hdr)
				}
			case <-time.After(5 * time.Second):
				return errors.New("no daemon stream")
			}
		}

		// UDP to a port other than 53 is dropped. The daemon gets only one
		// report of it, with no data.
		u, err := net.Dial("udp4", "1.2.3.4:443")
		if err != nil {
			return err
		}
		defer u.Close()
		if _, err := u.Write([]byte("quic")); err != nil {
			return err
		}
		if err := h.waitStats("UDP drop", func(s netstack.Stats) bool { return s.UDPDropped >= 1 }); err != nil {
			return err
		}
		select {
		case hdr := <-h.headers:
			if hdr.Type != helperproto.TypeDrop || hdr.Transport != "udp" || hdr.Dst.String() != "1.2.3.4:443" || hdr.Src.Addr() != netconf.GuestIP || hdr.Count != 1 {
				return fmt.Errorf("report of the dropped UDP packet %+v", hdr)
			}
		case <-time.After(5 * time.Second):
			return errors.New("no report of the dropped UDP packet")
		}
		select {
		case hdr := <-h.headers:
			return fmt.Errorf("dropped UDP made a stream %+v", hdr)
		case <-time.After(100 * time.Millisecond):
		}

		// ICMP is dropped, and nothing answers it.
		if err := bridgeICMP(h); err != nil {
			return err
		}

		// A new host connection replaces the old one, and TCP still works.
		// The netstack closes the old connection when it attaches the new
		// one. Thus the bridge can see the end of the old connection
		// before it accepts the new one, and then it logs no replacement.
		// The test waits for the new connection, not for a log line.
		first := b.current()
		hc2, err := net.Dial("unix", sock)
		if err != nil {
			return err
		}
		if err := h.st.AttachConn(hc2); err != nil {
			return err
		}
		deadline := time.Now().Add(5 * time.Second)
		for c := b.current(); c == nil || c == first; c = b.current() {
			if time.Now().After(deadline) {
				return errors.New("the bridge did not take the new connection")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := bridgeTCP("10.0.0.1:443", "again"); err != nil {
			return err
		}
		if s := h.st.Stats(); s.TCPFlows != 3 {
			return fmt.Errorf("stats %+v", s)
		}
		return nil
	})
}
