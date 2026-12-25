//go:build linux

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// openReverse makes an OpPortReverse call, as the daemon does. It returns
// the stream after the first OK answer.
func openReverse(g *testGuest, proto string, port uint16) (net.Conn, error) {
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpPortReverse,
		Reverse: &guestproto.PortReverse{Proto: proto, GuestPort: port}})
	return st, err
}

// mustReverse is openReverse that fails the test on an error. The cleanup
// closes the stream.
func mustReverse(t *testing.T, g *testGuest, proto string, port uint16) net.Conn {
	t.Helper()
	st, err := openReverse(g, proto, port)
	if err != nil {
		t.Fatalf("reverse %d/%s: %v", port, proto, err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// secondAnswer reads the second answer of a call: the guest program
// connected.
func secondAnswer(t *testing.T, st net.Conn) {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer st.SetReadDeadline(time.Time{})
	var resp guestproto.Response
	if err := guestproto.ReadJSON(st, &resp); err != nil || !resp.OK {
		t.Fatalf("the second answer: %+v, %v", resp, err)
	}
}

// noAnswer checks that no second answer comes for d.
func noAnswer(t *testing.T, st net.Conn, d time.Duration) {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(d))
	defer st.SetReadDeadline(time.Time{})
	var resp guestproto.Response
	err := guestproto.ReadJSON(st, &resp)
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("a second answer came: %+v, %v", resp, err)
	}
}

// freeUDPPort returns a UDP port on which nothing listens on 127.0.0.1.
func freeUDPPort(t *testing.T) uint16 {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	return uint16(pc.LocalAddr().(*net.UDPAddr).Port)
}

// udpClient is a guest program with a UDP socket on 127.0.0.1.
func udpClient(t *testing.T) *net.UDPConn {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	return pc
}

// recvUDP reads one datagram of pc and checks that it comes from port on
// 127.0.0.1.
func recvUDP(t *testing.T, pc *net.UDPConn, port uint16) []byte {
	t.Helper()
	_ = pc.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 1<<16)
	n, src, err := pc.ReadFromUDPAddrPort(buf)
	if err != nil {
		t.Fatalf("read a datagram: %v", err)
	}
	if want := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port); src != want {
		t.Fatalf("a datagram from %s, want %s", src, want)
	}
	return buf[:n]
}

// sendUDP sends d from pc to port on 127.0.0.1.
func sendUDP(t *testing.T, pc *net.UDPConn, port uint16, d []byte) {
	t.Helper()
	if _, err := pc.WriteToUDPAddrPort(d, netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)); err != nil {
		t.Fatalf("send a datagram: %v", err)
	}
}

// readFrame reads one datagram frame of st.
func readFrame(t *testing.T, st net.Conn) ([]byte, error) {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer st.SetReadDeadline(time.Time{})
	d, err := portfwd.ReadDatagram(st, make([]byte, guestproto.MaxReverseFrame))
	return slices.Clone(d), err
}

// cancelReverse ends a call before a guest program connects, as the
// daemon does when the sandbox stops. It waits until the guest agent ended
// the call. The test must have no other call open. A connection that
// comes at the same time as the end can go to the ended call, and then it
// gets a reset.
func cancelReverse(t *testing.T, st net.Conn) {
	t.Helper()
	st.Close()
	waitFor(t, "the end of the call", func() bool {
		buf := make([]byte, 1<<20)
		return !strings.Contains(string(buf[:runtime.Stack(buf, true)]), "(*agent).portReverse")
	})
}

// The hello answer lists the reverse port feature.
func TestPortReverseFeature(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	resp := g.call(guestproto.Request{Op: guestproto.OpHello})
	if !slices.Contains(resp.Features, guestproto.FeaturePortReverse) {
		t.Fatalf("hello lists %q, want %q", resp.Features, guestproto.FeaturePortReverse)
	}
}

func TestPortReverseTCP(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	port := freePort(t)
	for i := range 3 {
		st := mustReverse(t, g, guestproto.ReverseTCP, port)
		c, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatalf("connect %d: %v", i, err)
		}
		defer c.Close()
		secondAnswer(t, st)
		fc := guestproto.NewForwardConn(st)

		// The guest program sends first.
		if _, err := c.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, 5)
		if _, err := io.ReadFull(fc, got); err != nil || string(got) != "hello" {
			t.Fatalf("the daemon got %q, %v", got, err)
		}
		if _, err := fc.Write([]byte("world")); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(c, got); err != nil || string(got) != "world" {
			t.Fatalf("the guest program got %q, %v", got, err)
		}
		// Each side closes its write side.
		if err := c.(*net.TCPConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if rest, err := readAllTimeout(t, fc); err != nil || len(rest) != 0 {
			t.Fatalf("the daemon read to the end: %q, %v", rest, err)
		}
		if err := fc.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if rest, err := readAllTimeout(t, c); err != nil || len(rest) != 0 {
			t.Fatalf("the guest program read to the end: %q, %v", rest, err)
		}
		fc.Close()
	}
}

// The daemon sends the first data of a connection before the guest
// program: the data is not lost.
func TestPortReverseTCPDaemonFirst(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	port := freePort(t)
	st := mustReverse(t, g, guestproto.ReverseTCP, port)
	c, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	secondAnswer(t, st)
	fc := guestproto.NewForwardConn(st)
	big := bytes.Repeat([]byte("0123456789abcdef"), 1<<14)
	go func() {
		_, _ = fc.Write(big)
		_ = fc.CloseWrite()
	}()
	got, err := readAllTimeout(t, c)
	if err != nil || !bytes.Equal(got, big) {
		t.Fatalf("the guest program got %d bytes, %v; want %d", len(got), err, len(big))
	}
}

// An abort of the daemon resets the guest connection.
func TestPortReverseAbortResets(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	port := freePort(t)
	st := mustReverse(t, g, guestproto.ReverseTCP, port)
	c, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	secondAnswer(t, st)
	st.Close()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("read after the abort: %v, want ECONNRESET", err)
	}
}

func TestPortReverseErrors(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	ln, port := listenTCP(t, "tcp4", "127.0.0.1:0")
	defer ln.Close()
	_, err := openReverse(g, guestproto.ReverseTCP, port)
	if err == nil || !strings.Contains(err.Error(), "another guest program uses the port") {
		t.Fatalf("reverse on a used port: %v", err)
	}
	for _, req := range []*guestproto.PortReverse{nil, {Proto: "sctp", GuestPort: 1}, {Proto: "tcp", GuestPort: 0}} {
		_, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpPortReverse, Reverse: req})
		if err == nil {
			t.Errorf("reverse %+v: no error", req)
		}
	}
	// The session still works.
	if resp := g.call(guestproto.Request{Op: guestproto.OpHealth}); !resp.OK {
		t.Fatalf("health: %+v", resp)
	}
}

// A connection waits in the queue until a call takes it. A call that the
// daemon ends before a connection does not take one.
func TestPortReverseQueue(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	port := freePort(t)
	// The daemon ends the call before a guest program connects.
	cancelReverse(t, mustReverse(t, g, guestproto.ReverseTCP, port))

	var conns []net.Conn
	for i := range 2 {
		c, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatalf("connect %d: %v", i, err)
		}
		defer c.Close()
		fmt.Fprintf(c, "conn %d", i)
		conns = append(conns, c)
	}
	for i := range 2 {
		st := mustReverse(t, g, guestproto.ReverseTCP, port)
		secondAnswer(t, st)
		fc := guestproto.NewForwardConn(st)
		got := make([]byte, 6)
		if _, err := io.ReadFull(fc, got); err != nil || string(got) != fmt.Sprintf("conn %d", i) {
			t.Fatalf("call %d got %q, %v", i, got, err)
		}
	}
	// A call with no connection waits.
	st := mustReverse(t, g, guestproto.ReverseTCP, port)
	noAnswer(t, st, 100*time.Millisecond)
}

// A connection that no call takes for reverseMaxWait gets a reset.
func TestPortReverseExpire(t *testing.T) {
	saved := reverseMaxWait
	reverseMaxWait = 100 * time.Millisecond
	t.Cleanup(func() { reverseMaxWait = saved })
	g := startGuest(t, guestproto.Config{}, nil)
	port := freePort(t)
	cancelReverse(t, mustReverse(t, g, guestproto.ReverseTCP, port))
	c, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("read: %v, want ECONNRESET", err)
	}
	waitFor(t, "the log line", func() bool { return strings.Contains(g.log.String(), "waited") })
}

func TestPortReverseUDP(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	port := freeUDPPort(t)
	st := mustReverse(t, g, guestproto.ReverseUDP, port)
	a := udpClient(t)
	sendUDP(t, a, port, []byte("one"))
	secondAnswer(t, st)
	if d, err := readFrame(t, st); err != nil || string(d) != "one" {
		t.Fatalf("the daemon got %q, %v", d, err)
	}
	// Empty and large datagrams in both directions.
	for _, d := range [][]byte{{}, bytes.Repeat([]byte("x"), 60000), []byte("two")} {
		sendUDP(t, a, port, d)
		if got, err := readFrame(t, st); err != nil || !bytes.Equal(got, d) {
			t.Fatalf("the daemon got %d bytes, %v; want %d", len(got), err, len(d))
		}
		if err := portfwd.WriteDatagram(st, d); err != nil {
			t.Fatal(err)
		}
		if got := recvUDP(t, a, port); !bytes.Equal(got, d) {
			t.Fatalf("the guest program got %d bytes, want %d", len(got), len(d))
		}
	}

	// Another source is another flow, with its own call.
	b := udpClient(t)
	sendUDP(t, b, port, []byte("from b"))
	noAnswer(t, st, 50*time.Millisecond)
	st2 := mustReverse(t, g, guestproto.ReverseUDP, port)
	secondAnswer(t, st2)
	if d, err := readFrame(t, st2); err != nil || string(d) != "from b" {
		t.Fatalf("the second flow got %q, %v", d, err)
	}
	if err := portfwd.WriteDatagram(st2, []byte("to b")); err != nil {
		t.Fatal(err)
	}
	if got := recvUDP(t, b, port); string(got) != "to b" {
		t.Fatalf("b got %q", got)
	}

	// The daemon ends the first flow. A new datagram of a starts a new
	// flow.
	if err := portfwd.WriteDatagramEnd(st); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the end of the flow", func() bool {
		return reverseFlows(g, port) == 1
	})
	sendUDP(t, a, port, []byte("again"))
	st3 := mustReverse(t, g, guestproto.ReverseUDP, port)
	secondAnswer(t, st3)
	if d, err := readFrame(t, st3); err != nil || string(d) != "again" {
		t.Fatalf("the new flow got %q, %v", d, err)
	}
}

// reverseFlows returns the number of UDP flows of port.
func reverseFlows(g *testGuest, port uint16) int {
	s := g.agent.reverseState()
	s.mu.Lock()
	l := s.ls[reverseKey{proto: guestproto.ReverseUDP, port: port}]
	s.mu.Unlock()
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.flows)
}

// When the guest agent stops, it ends the open flows with an end frame.
func TestPortReverseUDPShutdown(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	port := freeUDPPort(t)
	st := mustReverse(t, g, guestproto.ReverseUDP, port)
	a := udpClient(t)
	sendUDP(t, a, port, []byte("x"))
	secondAnswer(t, st)
	if _, err := readFrame(t, st); err != nil {
		t.Fatal(err)
	}
	g.stop()
	if _, err := readFrame(t, st); err == nil {
		t.Fatal("the flow is still open after the guest agent stopped")
	}
}

// The guest agent drops the datagrams of a new flow when too many flows
// wait for the daemon.
func TestPortReverseUDPQueueLimit(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	port := freeUDPPort(t)
	cancelReverse(t, mustReverse(t, g, guestproto.ReverseUDP, port))
	for range reverseQueue + 4 {
		sendUDP(t, udpClient(t), port, []byte("x"))
	}
	// The guest agent reads the datagrams in their order, so all the flows
	// that it takes are there when it refuses the first one.
	waitFor(t, "the log line", func() bool { return strings.Contains(g.log.String(), "too many flows") })
	if n := reverseFlows(g, port); n != reverseQueue {
		t.Fatalf("%d flows, want %d", n, reverseQueue)
	}
}

// A Reverser of the daemon and the guest agent together carry TCP
// connections and UDP datagrams between a guest program and a host
// service.
func TestPortReverseWithReverser(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	hostTCP := echoServer(t)
	hostUDP, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer hostUDP.Close()
	go func() {
		buf := make([]byte, 1<<16)
		for {
			n, src, err := hostUDP.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			_, _ = hostUDP.WriteToUDPAddrPort(buf[:n], src)
		}
	}()
	hostUDPPort := uint16(hostUDP.LocalAddr().(*net.UDPAddr).Port)

	var mu sync.Mutex
	var results []portfwd.ReverseResult
	r := portfwd.NewReverser(portfwd.ReverseDialerFunc(func(ctx context.Context, req guestproto.PortReverse) (net.Conn, error) {
		st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpPortReverse, Reverse: &req})
		return st, err
	}), portfwd.ReverseOptions{Done: func(res portfwd.ReverseResult) {
		mu.Lock()
		results = append(results, res)
		mu.Unlock()
	}})
	defer r.CloseAll()
	guestTCP, guestUDP := freePort(t), freeUDPPort(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Open(ctx, portfwd.ReverseMapping{Proto: guestproto.ReverseTCP, GuestPort: guestTCP, HostPort: hostTCP}); err != nil {
		t.Fatal(err)
	}
	if err := r.Open(ctx, portfwd.ReverseMapping{Proto: guestproto.ReverseUDP, GuestPort: guestUDP, HostPort: hostUDPPort}); err != nil {
		t.Fatal(err)
	}

	for i := range 3 {
		c, err := net.Dial("tcp4", fmt.Sprintf("127.0.0.1:%d", guestTCP))
		if err != nil {
			t.Fatal(err)
		}
		msg := fmt.Sprintf("ping %d", i)
		if _, err := c.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
		_ = c.(*net.TCPConn).CloseWrite()
		got, err := readAllTimeout(t, c)
		c.Close()
		if err != nil || string(got) != msg {
			t.Fatalf("echo %d: %q, %v", i, got, err)
		}
	}
	u := udpClient(t)
	for _, d := range [][]byte{[]byte("dgram"), {}, []byte("end")} {
		sendUDP(t, u, guestUDP, d)
		if got := recvUDP(t, u, guestUDP); !bytes.Equal(got, d) {
			t.Fatalf("UDP echo: %q, want %q", got, d)
		}
	}
	waitFor(t, "three TCP results", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(results) >= 3
	})
	r.CloseAll()
	mu.Lock()
	defer mu.Unlock()
	var tcp, udp int
	for _, res := range results {
		switch res.Mapping.Proto {
		case guestproto.ReverseTCP:
			tcp++
			if res.End != "closed" || res.BytesToHost != 6 || res.BytesToGuest != 6 {
				t.Errorf("TCP result %+v", res)
			}
		case guestproto.ReverseUDP:
			udp++
			if res.BytesToHost != 8 || res.BytesToGuest != 8 {
				t.Errorf("UDP result %+v", res)
			}
		}
	}
	if tcp != 3 || udp != 1 {
		t.Fatalf("%d TCP and %d UDP results, want 3 and 1", tcp, udp)
	}
}
