package portfwd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/neterr"
)

// The daemon implements GuestConn with guestproto.ForwardConn.
var _ GuestConn = (*guestproto.ForwardConn)(nil)

// guestFunc handles the guest end of one OpPortForward stream.
type guestFunc func(port uint16, fc *guestproto.ForwardConn)

// fakeGuest is a fake guest agent. It answers OpHello, and gives each
// OpPortForward stream to fn after an OK Response. When refuse returns a
// non-empty text, the guest refuses the stream with that error.
type fakeGuest struct {
	fn     guestFunc
	refuse func(port uint16) string
}

func (g fakeGuest) Serve(req guestproto.Request, st net.Conn) {
	switch req.Op {
	case guestproto.OpHello:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version,
			Features: []string{guestproto.FeaturePortForward}})
		_ = st.Close()
	case guestproto.OpPortForward:
		if g.refuse != nil {
			if msg := g.refuse(req.GuestPort); msg != "" {
				_ = guestproto.WriteJSON(st, guestproto.Response{Error: msg})
				_ = st.Close()
				return
			}
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		fc := guestproto.NewForwardConn(st)
		defer fc.Close()
		g.fn(req.GuestPort, fc)
	default:
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "unknown operation"})
		_ = st.Close()
	}
}

// echoGuest sends back all data, and closes its write side after the
// close-write frame of the daemon.
func echoGuest(_ uint16, fc *guestproto.ForwardConn) {
	if _, err := io.Copy(fc, fc); err != nil {
		return
	}
	_ = fc.CloseWrite()
}

// guestSession starts g on one end of a pipe and a client with the window
// of the forward session on the other end. It returns a Dialer that opens
// OpPortForward streams, as the daemon does. The test closes the session.
func guestSession(t *testing.T, g fakeGuest) Dialer {
	t.Helper()
	a, b := net.Pipe()
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = guestproto.Serve(b, g)
	}()
	c, _, err := guestproto.NewClientWithConfig(a, guestproto.ClientConfig{MaxStreamWindow: 256 << 10})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		_ = b.Close()
		<-served
	})
	return DialerFunc(func(ctx context.Context, port uint16) (GuestConn, error) {
		st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpPortForward, GuestPort: port})
		if err != nil {
			return nil, err
		}
		return guestproto.NewForwardConn(st), nil
	})
}

// newForwarder returns a Forwarder with d and o. The test closes it.
func newForwarder(t *testing.T, d Dialer, o Options) *Forwarder {
	t.Helper()
	f := NewForwarder(d, o)
	t.Cleanup(f.CloseAll)
	return f
}

// openFree opens a mapping on a free port of 127.0.0.1 to guestPort, and
// returns it. Other tests can take a free port, so it tries again on a
// conflict.
func openFree(t *testing.T, f *Forwarder, ip netip.Addr, guestPort uint16) Mapping {
	t.Helper()
	var err error
	for range 10 {
		m := Mapping{HostIP: ip, HostPort: freePort(t, ip), GuestPort: guestPort}
		err = f.Open(context.Background(), m)
		if err == nil {
			m, _ = m.Validate()
			return m
		}
		f.Close(m.HostIP, m.HostPort)
		if !errors.Is(err, ErrConflict) {
			break
		}
	}
	t.Fatalf("open a free port: %v", err)
	return Mapping{}
}

// freePort returns a TCP port of ip that is free now.
func freePort(t *testing.T, ip netip.Addr) uint16 {
	t.Helper()
	network := "tcp4"
	if ip.Is6() {
		network = "tcp6"
	}
	if ip.IsUnspecified() && ip.Is6() {
		network = "tcp"
	}
	ln, err := net.Listen(network, netip.AddrPortFrom(ip, 0).String())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// dial connects to the host address of m.
func dial(t *testing.T, m Mapping) *net.TCPConn {
	t.Helper()
	return dialAddr(t, m.HostAddr())
}

// dialAddr connects to addr. An unspecified address gives the loopback
// address of its family.
func dialAddr(t *testing.T, addr netip.AddrPort) *net.TCPConn {
	t.Helper()
	ip := addr.Addr()
	if ip.IsUnspecified() {
		ip = DefaultHostIP()
		if addr.Addr().Is6() {
			ip = netip.IPv6Loopback()
		}
	}
	c, err := net.DialTimeout("tcp", netip.AddrPortFrom(ip, addr.Port()).String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	return c.(*net.TCPConn)
}

// wantReset reads c until an error, and checks that the error is a TCP
// reset.
func wantReset(t *testing.T, c net.Conn) {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 4096)
	for {
		_, err := c.Read(buf)
		if err == nil {
			continue
		}
		if !neterr.Is(err, syscall.ECONNRESET) {
			t.Fatalf("read: got %v, want a connection reset", err)
		}
		return
	}
}

// wantResetDial connects to addr and checks that the Forwarder resets the
// connection. The reset can come before connect returns, because the
// Forwarder can accept and reset a connection before the client reads the
// result of the handshake. Then the dial gives the reset.
func wantResetDial(t *testing.T, addr netip.AddrPort) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr.String(), 5*time.Second)
	if neterr.Is(err, syscall.ECONNRESET) {
		return
	}
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer c.Close()
	wantReset(t, c)
}

// waitFor waits until cond is true.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// statusOf returns the Status of the mapping on addr.
func statusOf(t *testing.T, f *Forwarder, addr netip.AddrPort) Status {
	t.Helper()
	for _, s := range f.Status() {
		if s.HostAddr() == addr {
			return s
		}
	}
	t.Fatalf("no status for %s in %v", addr, f.Status())
	return Status{}
}

// fakeListener is a listener for an injected Listen function. Accept gives
// the connections of conns, or the error of fail.
type fakeListener struct {
	addr  net.Addr
	conns chan net.Conn
	fail  chan error
	done  chan struct{}
	once  sync.Once
}

func newFakeListener(network, address string) *fakeListener {
	ap := netip.MustParseAddrPort(address)
	return &fakeListener{
		addr:  &net.TCPAddr{IP: ap.Addr().AsSlice(), Port: int(ap.Port())},
		conns: make(chan net.Conn),
		fail:  make(chan error, 1),
		done:  make(chan struct{}),
	}
}

func (l *fakeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case err := <-l.fail:
		return nil, err
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *fakeListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *fakeListener) Addr() net.Addr { return l.addr }

// fakeListen records the calls of a Listen function and returns fake
// listeners, or the error that errFor returns.
type fakeListen struct {
	mu     sync.Mutex
	calls  []string // "network address"
	ls     map[string]*fakeListener
	errFor func(network, address string) error
}

func (fl *fakeListen) listen(_ context.Context, network, address string) (net.Listener, error) {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	fl.calls = append(fl.calls, network+" "+address)
	if fl.errFor != nil {
		if err := fl.errFor(network, address); err != nil {
			return nil, err
		}
	}
	l := newFakeListener(network, address)
	if fl.ls == nil {
		fl.ls = make(map[string]*fakeListener)
	}
	fl.ls[address] = l
	return l, nil
}

func (fl *fakeListen) listener(address string) *fakeListener {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	return fl.ls[address]
}

func (fl *fakeListen) nCalls() int {
	fl.mu.Lock()
	defer fl.mu.Unlock()
	return len(fl.calls)
}

// bindError returns the error of a failed bind with errno, in the form
// of the net package.
func bindError(network, address string, errno syscall.Errno) error {
	return &net.OpError{Op: "listen", Net: network, Err: os.NewSyscallError("bind", errno),
		Addr: &net.TCPAddr{IP: netip.MustParseAddrPort(address).Addr().AsSlice()}}
}

// lockedBuffer is a bytes.Buffer that is safe for concurrent writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// requireIPv6 skips the test when the host has no IPv6 loopback address.
// When SANDPIT_TEST_REQUIRE_IPV6 is set (to a value that is not empty), it
// fails the test instead. CI sets the variable to 1.
func requireIPv6(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err == nil {
		ln.Close()
		return
	}
	msg := fmt.Sprintf("the host has no IPv6 loopback address (%v)", err)
	if os.Getenv("SANDPIT_TEST_REQUIRE_IPV6") != "" {
		t.Fatalf("%s; SANDPIT_TEST_REQUIRE_IPV6 is set, so this is a failure", msg)
	}
	t.Skipf("%s; set SANDPIT_TEST_REQUIRE_IPV6=1 to make this a failure", msg)
}

// checkGoroutines fails the test when the number of goroutines does not go
// back to before within a few seconds.
func checkGoroutines(t *testing.T, before int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for runtime.NumGoroutine() > before {
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			t.Fatalf("%d goroutines, want at most %d:\n%s", runtime.NumGoroutine(), before, trimStacks(string(buf[:n])))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// trimStacks keeps the stacks of the goroutines of this package.
func trimStacks(s string) string {
	var out []string
	for g := range strings.SplitSeq(s, "\n\n") {
		if strings.Contains(g, "portfwd") || strings.Contains(g, "guestproto") || strings.Contains(g, "yamux") {
			out = append(out, g)
		}
	}
	return strings.Join(out, "\n\n")
}
