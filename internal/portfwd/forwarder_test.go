package portfwd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/neterr"
)

func TestForwarderDefaults(t *testing.T) {
	f := NewForwarder(DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }), Options{})
	defer f.CloseAll()
	if f.maxMappings != 32 || f.maxConns != 256 || f.dialTimeout != 10*time.Second {
		t.Errorf("limits = %d mappings, %d connections, %v dial; want 32, 256, 10s", f.maxMappings, f.maxConns, f.dialTimeout)
	}
	if MaxMappings != 32 || MaxConns != 256 || DialTimeout != 10*time.Second {
		t.Error("the exported limits changed")
	}
}

func TestForwarderEcho(t *testing.T) {
	var gotPort atomic.Uint32
	started := make(chan struct{}, 1)
	proceed := make(chan struct{})
	inner := guestSession(t, fakeGuest{fn: func(port uint16, fc *guestproto.ForwardConn) {
		gotPort.Store(uint32(port))
		started <- struct{}{}
		<-proceed
		echoGuest(port, fc)
	}})
	var closes atomic.Int32
	d := DialerFunc(func(ctx context.Context, port uint16) (GuestConn, error) {
		g, err := inner.DialGuestPort(ctx, port)
		if err != nil {
			return nil, err
		}
		return &countClose{GuestConn: g, n: &closes}, nil
	})
	f := newForwarder(t, d, Options{})
	m := openFree(t, f, DefaultHostIP(), 3000)
	if s := statusOf(t, f, m.HostAddr()); s.State != StateListening || s.Err != nil || s.Transient {
		t.Fatalf("status = %+v, want listening", s)
	}

	data := bytes.Repeat([]byte("0123456789abcdef"), 64<<10) // 1 MiB: more than one frame and one window
	c := dial(t, m)
	errc := make(chan error, 1)
	go func() {
		_, err := c.Write(data)
		if err == nil {
			err = c.CloseWrite()
		}
		errc <- err
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("no guest stream")
	}
	if n := statusOf(t, f, m.HostAddr()).Connections; n != 1 {
		t.Errorf("%d connections in the status, want 1", n)
	}
	close(proceed)
	got, err := io.ReadAll(c)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if err := <-errc; err != nil {
		t.Fatalf("write: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("got %d bytes back, want the %d bytes that were sent", len(got), len(data))
	}
	if p := gotPort.Load(); p != 3000 {
		t.Errorf("guest port = %d, want 3000", p)
	}
	waitFor(t, "no connections in the status", func() bool { return statusOf(t, f, m.HostAddr()).Connections == 0 })
	// The caller of a ForwardConn must always call Close, also after a
	// normal end.
	if n := closes.Load(); n != 1 {
		t.Errorf("%d Close calls of the guest stream, want 1", n)
	}
}

// countClose counts the Close calls of a GuestConn.
type countClose struct {
	GuestConn
	n *atomic.Int32
}

func (c *countClose) Close() error {
	c.n.Add(1)
	return c.GuestConn.Close()
}

// TestForwarderHalfCloseHost checks that the guest gets the end of the data
// of the client, and that the guest can still answer after that.
func TestForwarderHalfCloseHost(t *testing.T) {
	d := guestSession(t, fakeGuest{fn: func(_ uint16, fc *guestproto.ForwardConn) {
		b, err := io.ReadAll(fc)
		if err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
		_, _ = fc.Write(append([]byte("after EOF: "), b...))
		_ = fc.CloseWrite()
	}})
	f := newForwarder(t, d, Options{})
	m := openFree(t, f, DefaultHostIP(), 3000)
	c := dial(t, m)
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "after EOF: ping" {
		t.Fatalf("read = %q, %v; want the answer after EOF", got, err)
	}
}

// TestForwarderHalfCloseGuest checks that the client gets the end of the
// data of the guest, and that the client can still send after that.
func TestForwarderHalfCloseGuest(t *testing.T) {
	late := make(chan string, 1)
	d := guestSession(t, fakeGuest{fn: func(_ uint16, fc *guestproto.ForwardConn) {
		_, _ = fc.Write([]byte("hello"))
		_ = fc.CloseWrite()
		b, err := io.ReadAll(fc)
		if err != nil {
			late <- "error: " + err.Error()
			return
		}
		late <- string(b)
	}})
	f := newForwarder(t, d, Options{})
	m := openFree(t, f, DefaultHostIP(), 3000)
	c := dial(t, m)
	got, err := io.ReadAll(c)
	if err != nil || string(got) != "hello" {
		t.Fatalf("read = %q, %v; want hello and EOF", got, err)
	}
	if _, err := c.Write([]byte("late data")); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-late:
		if s != "late data" {
			t.Fatalf("guest got %q, want late data", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the guest got no data after its close-write")
	}
	waitFor(t, "no connections", func() bool { return statusOf(t, f, m.HostAddr()).Connections == 0 })
}

// TestForwarderResetOnAbort checks that the client gets a TCP reset when
// the guest stream aborts.
func TestForwarderResetOnAbort(t *testing.T) {
	d := guestSession(t, fakeGuest{fn: func(_ uint16, fc *guestproto.ForwardConn) {
		var b [1]byte
		_, _ = fc.Read(b[:])
		// Close with no close-write frame is an abort.
	}})
	var logs lockedBuffer
	f := newForwarder(t, d, Options{Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	m := openFree(t, f, DefaultHostIP(), 3000)
	c := dial(t, m)
	if _, err := c.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	wantReset(t, c)
	waitFor(t, "the log line", func() bool { return strings.Contains(logs.String(), "port connection") })
	if !strings.Contains(logs.String(), "aborted") {
		t.Errorf("log = %s, want the abort as the end", logs.String())
	}
	// The listener stays.
	if s := statusOf(t, f, m.HostAddr()); s.State != StateListening {
		t.Errorf("status = %+v, want listening", s)
	}
}

// TestForwarderHostReset checks that the guest sees an abort when the
// client resets the host connection, and that the listener stays.
func TestForwarderHostReset(t *testing.T) {
	guestErr := make(chan error, 1)
	d := guestSession(t, fakeGuest{fn: func(_ uint16, fc *guestproto.ForwardConn) {
		_, _ = fc.Write([]byte("ready"))
		_, err := io.Copy(io.Discard, fc)
		guestErr <- err
	}})
	f := newForwarder(t, d, Options{})
	m := openFree(t, f, DefaultHostIP(), 3000)
	c := dial(t, m)
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatal(err)
	}
	if err := c.SetLinger(0); err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
	select {
	case err := <-guestErr:
		if !errors.Is(err, guestproto.ErrForwardAborted) {
			t.Errorf("guest error = %v, want an abort", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the guest saw no abort")
	}
	waitFor(t, "no connections", func() bool { return statusOf(t, f, m.HostAddr()).Connections == 0 })
	if s := statusOf(t, f, m.HostAddr()); s.State != StateListening {
		t.Errorf("status = %+v, want listening", s)
	}
}

// TestForwarderDialFailure checks that a failed guest dial resets the
// client, that the listener stays, and that the guest text in the log is
// clean.
func TestForwarderDialFailure(t *testing.T) {
	var refuse atomic.Bool
	refuse.Store(true)
	d := guestSession(t, fakeGuest{
		fn: echoGuest,
		refuse: func(uint16) string {
			if refuse.Load() {
				return "dial tcp 127.0.0.1:3000: connection refused\x1b[31m\u202e"
			}
			return ""
		},
	})
	var logs lockedBuffer
	f := newForwarder(t, d, Options{Logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	m := openFree(t, f, DefaultHostIP(), 3000)
	wantResetDial(t, m.HostAddr())
	waitFor(t, "the log line", func() bool { return strings.Contains(logs.String(), "cannot open the guest stream") })
	if s := logs.String(); strings.Contains(s, `\u001b`) || strings.Contains(s, "\u202e") || strings.Contains(s, `\u202e`) {
		t.Errorf("log has a control character from the guest: %s", s)
	}

	refuse.Store(false)
	c := dial(t, m)
	if _, err := c.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	_ = c.CloseWrite()
	if got, err := io.ReadAll(c); err != nil || string(got) != "ok" {
		t.Fatalf("second connection: %q, %v", got, err)
	}
}

// TestForwarderDialTimeout checks the time limit of a guest dial.
func TestForwarderDialTimeout(t *testing.T) {
	deadlines := make(chan time.Duration, 1)
	d := DialerFunc(func(ctx context.Context, _ uint16) (GuestConn, error) {
		dl, ok := ctx.Deadline()
		if !ok {
			deadlines <- -1
		} else {
			deadlines <- time.Until(dl)
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	f := newForwarder(t, d, Options{})
	f.dialTimeout = 200 * time.Millisecond
	m := openFree(t, f, DefaultHostIP(), 3000)
	start := time.Now()
	c := dial(t, m)
	if left := <-deadlines; left <= 0 || left > 200*time.Millisecond {
		t.Errorf("the dial has %v left, want at most the time limit", left)
	}
	wantReset(t, c)
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Errorf("reset after %v, want it after the time limit", d)
	}
}

// TestForwarderCloseCutsConnections checks that Close resets the open
// connections of its mapping, and that the guest sees an abort.
func TestForwarderCloseCutsConnections(t *testing.T) {
	guestErr := make(chan error, 2)
	d := guestSession(t, fakeGuest{fn: func(_ uint16, fc *guestproto.ForwardConn) {
		_, _ = fc.Write([]byte("ready"))
		_, err := io.Copy(io.Discard, fc)
		guestErr <- err
	}})
	f := newForwarder(t, d, Options{})
	m := openFree(t, f, DefaultHostIP(), 3000)
	other := openFree(t, f, DefaultHostIP(), 4000)
	c := dial(t, m)
	c2 := dial(t, other)
	for _, x := range []net.Conn{c, c2} {
		buf := make([]byte, 5)
		if _, err := io.ReadFull(x, buf); err != nil {
			t.Fatal(err)
		}
	}
	if !f.Close(m.HostIP, m.HostPort) {
		t.Fatal("Close() = false")
	}
	wantReset(t, c)
	select {
	case err := <-guestErr:
		if !errors.Is(err, guestproto.ErrForwardAborted) {
			t.Errorf("guest error = %v, want an abort", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the guest saw no abort")
	}
	if _, err := net.DialTimeout("tcp", m.HostAddr().String(), time.Second); err == nil {
		t.Error("the listener is still open after Close")
	}
	if f.Close(m.HostIP, m.HostPort) {
		t.Error("second Close() = true")
	}
	// The other mapping and its connection stay.
	if st := f.Status(); len(st) != 1 || st[0].HostAddr() != other.HostAddr() || st[0].Connections != 1 {
		t.Errorf("status = %+v, want only the other mapping with one connection", st)
	}
	if _, err := c2.Write([]byte("still open")); err != nil {
		t.Errorf("write to the other connection: %v", err)
	}
}

func TestForwarderCloseAll(t *testing.T) {
	d := guestSession(t, fakeGuest{fn: func(_ uint16, fc *guestproto.ForwardConn) {
		_, _ = fc.Write([]byte("r"))
		_, _ = io.Copy(io.Discard, fc)
	}})
	f := NewForwarder(d, Options{})
	a := openFree(t, f, DefaultHostIP(), 3000)
	b := openFree(t, f, DefaultHostIP(), 4000)
	ca, cb := dial(t, a), dial(t, b)
	for _, c := range []net.Conn{ca, cb} {
		var x [1]byte
		if _, err := io.ReadFull(c, x[:]); err != nil {
			t.Fatal(err)
		}
	}
	f.CloseAll()
	wantReset(t, ca)
	wantReset(t, cb)
	if st := f.Status(); len(st) != 0 {
		t.Errorf("status after CloseAll = %+v", st)
	}
	if err := f.Open(context.Background(), a); !errors.Is(err, ErrClosed) {
		t.Errorf("Open() after CloseAll: error = %v, want ErrClosed", err)
	}
	f.CloseAll()
}

// TestForwarderConnLimit checks that the Forwarder resets a connection over
// the limit at once, and that it accepts connections again after one ends.
func TestForwarderConnLimit(t *testing.T) {
	release := make(chan struct{})
	d := guestSession(t, fakeGuest{fn: func(_ uint16, fc *guestproto.ForwardConn) {
		_, _ = fc.Write([]byte("r"))
		select {
		case <-release:
		case <-time.After(30 * time.Second):
		}
		_ = fc.CloseWrite()
		_, _ = io.Copy(io.Discard, fc)
	}})
	var logs lockedBuffer
	f := newForwarder(t, d, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	f.maxConns = 3
	a := openFree(t, f, DefaultHostIP(), 3000)
	b := openFree(t, f, DefaultHostIP(), 4000)
	var held []*net.TCPConn
	for _, m := range []Mapping{a, a, b} {
		c := dial(t, m)
		var x [1]byte
		if _, err := io.ReadFull(c, x[:]); err != nil {
			t.Fatal(err)
		}
		held = append(held, c)
	}
	// The limit counts the connections of all mappings.
	wantResetDial(t, a.HostAddr())
	wantResetDial(t, b.HostAddr())
	waitFor(t, "the warning", func() bool { return strings.Contains(logs.String(), "too many open connections") })
	if n := strings.Count(logs.String(), "too many open connections"); n != 1 {
		t.Errorf("%d warnings, want 1 in 10 seconds", n)
	}

	close(release)
	for _, c := range held {
		_ = c.CloseWrite()
		if _, err := io.ReadAll(c); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "no connections", func() bool {
		n := 0
		for _, s := range f.Status() {
			n += s.Connections
		}
		return n == 0
	})
	c := dial(t, a)
	var x [1]byte
	if _, err := io.ReadFull(c, x[:]); err != nil {
		t.Fatalf("connection after the others ended: %v", err)
	}
}

// winErrno returns the Winsock error win on Windows, else posix.
func winErrno(posix, win syscall.Errno) syscall.Errno {
	if runtime.GOOS == "windows" {
		return win
	}
	return posix
}

// TestForwarderBindErrors checks the typed errors of a failed bind through
// an injected Listen function. Root can bind port 80, so the EACCES case
// needs the injection.
func TestForwarderBindErrors(t *testing.T) {
	tests := []struct {
		addr  string
		errno syscall.Errno
		kind  error
		hint  string
	}{
		{"127.0.0.1:80", syscall.EACCES, ErrForbidden, "net.ipv4.ip_unprivileged_port_start"},
		{"0.0.0.0:443", syscall.EPERM, ErrForbidden, "from 1024 to 65535"},
		{"127.0.0.1:8080", syscall.EACCES, ErrForbidden, "security policy"},
		{"127.0.0.1:8080", syscall.EADDRINUSE, ErrConflict, "another host port"},
		{"192.0.2.9:8080", syscall.EADDRNOTAVAIL, ErrInvalid, "an address of this host"},
		{"[::1]:8080", syscall.EAFNOSUPPORT, ErrInvalid, "127.0.0.1"},
		{"127.0.0.1:8080", winErrno(syscall.EADDRINUSE, 10048), ErrConflict, "another host port"},
	}
	if runtime.GOOS == "windows" {
		// Windows has no privileged ports.
		tests[0].hint, tests[1].hint = "security policy", "security policy"
	}
	for _, tt := range tests {
		t.Run(tt.addr+" "+tt.errno.Error(), func(t *testing.T) {
			fl := &fakeListen{errFor: func(network, address string) error { return bindError(network, address, tt.errno) }}
			f := newForwarder(t, DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }),
				Options{Listen: fl.listen})
			m := mp(tt.addr, 3000)
			err := f.Open(context.Background(), m)
			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, tt.kind) || !errors.Is(err, tt.errno) {
				t.Fatalf("Open() error = %#v, want an *Error of kind %v that wraps %v", err, tt.kind, tt.errno)
			}
			if !strings.Contains(e.Hint, tt.hint) {
				t.Errorf("hint = %q, want %q in it", e.Hint, tt.hint)
			}
			if !strings.Contains(e.Message, netip.MustParseAddrPort(tt.addr).Addr().String()) {
				t.Errorf("message = %q, want the address in it", e.Message)
			}
			s := statusOf(t, f, m.HostAddr())
			if s.State != StateFailed || s.Err != err {
				t.Errorf("status = %+v, want failed with the error", s)
			}

			// Open tries the bind again.
			fl.errFor = nil
			if err := f.Open(context.Background(), m); err != nil {
				t.Fatalf("second Open(): %v", err)
			}
			if s := statusOf(t, f, m.HostAddr()); s.State != StateListening || s.Err != nil {
				t.Errorf("status = %+v, want listening", s)
			}
			if fl.nCalls() != 2 {
				t.Errorf("%d listen calls, want 2", fl.nCalls())
			}
		})
	}
}

// TestForwarderOtherBindError checks that an unknown errno gives an error
// with no kind.
func TestForwarderOtherBindError(t *testing.T) {
	fl := &fakeListen{errFor: func(network, address string) error { return bindError(network, address, syscall.ENOBUFS) }}
	f := newForwarder(t, DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }),
		Options{Listen: fl.listen})
	err := f.Open(context.Background(), mp("127.0.0.1:8080", 3000))
	if err == nil || errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalid) || errors.Is(err, ErrForbidden) {
		t.Fatalf("Open() error = %v, want an error with no kind", err)
	}
	if !neterr.Is(err, syscall.ENOBUFS) || !strings.Contains(err.Error(), "127.0.0.1:8080") {
		t.Errorf("Open() error = %v, want the cause and the address", err)
	}
	if !f.Close(DefaultHostIP(), 8080) {
		t.Error("Close() of a failed mapping = false")
	}
	if len(f.Status()) != 0 {
		t.Error("the failed mapping stays after Close")
	}
}

// TestForwarderRealBindErrors checks the errors of real binds.
func TestForwarderRealBindErrors(t *testing.T) {
	f := newForwarder(t, DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }), Options{})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	err = f.Open(context.Background(), Mapping{HostPort: port, GuestPort: 3000})
	if !errors.Is(err, ErrConflict) || !neterr.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "in use by another program") {
		t.Errorf("Open() of a port in use: error = %v, want a conflict", err)
	}
	err = f.Open(context.Background(), Mapping{HostIP: netip.MustParseAddr("192.0.2.9"), HostPort: 8080, GuestPort: 3000})
	if !errors.Is(err, ErrInvalid) || !neterr.Is(err, syscall.EADDRNOTAVAIL) {
		t.Errorf("Open() of an address that the host does not have: error = %v, want invalid", err)
	}
}

func TestForwarderListenNetwork(t *testing.T) {
	fl := &fakeListen{}
	f := newForwarder(t, DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }),
		Options{Listen: fl.listen})
	for _, a := range []string{"127.0.0.1:8080", "0.0.0.0:8081", "[::1]:8082", "[::]:8083", "[::ffff:192.0.2.1]:8084"} {
		if err := f.Open(context.Background(), mp(a, 3000)); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"tcp4 127.0.0.1:8080", "tcp4 0.0.0.0:8081", "tcp6 [::1]:8082", "tcp [::]:8083", "tcp4 192.0.2.1:8084"}
	if strings.Join(fl.calls, ",") != strings.Join(want, ",") {
		t.Errorf("listen calls = %v, want %v", fl.calls, want)
	}
	// Status is sorted.
	var got []string
	for _, s := range f.Status() {
		got = append(got, s.HostAddr().String())
	}
	if want := "0.0.0.0:8081 127.0.0.1:8080 192.0.2.1:8084 [::]:8083 [::1]:8082"; strings.Join(got, " ") != want {
		t.Errorf("status order = %v, want %s", got, want)
	}
}

// TestForwarderConflicts checks the mappings that Open refuses, and that
// the same mapping again binds no second listener.
func TestForwarderConflicts(t *testing.T) {
	fl := &fakeListen{}
	f := newForwarder(t, DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }),
		Options{Listen: fl.listen})
	ctx := context.Background()
	if err := f.Open(ctx, mp("0.0.0.0:8080", 3000)); err != nil {
		t.Fatal(err)
	}
	if err := f.Open(ctx, mp("0.0.0.0:8080", 3000)); err != nil {
		t.Errorf("Open() of the same mapping: %v", err)
	}
	if n := fl.nCalls(); n != 1 {
		t.Errorf("%d listen calls, want 1", n)
	}
	for _, m := range []Mapping{mp("0.0.0.0:8080", 4000), mp("127.0.0.1:8080", 3000), mp("[::]:8080", 3000)} {
		if err := f.Open(ctx, m); !errors.Is(err, ErrConflict) {
			t.Errorf("Open(%v): error = %v, want a conflict", m, err)
		}
	}
	if err := f.Open(ctx, mp("[::1]:8080", 3000)); err != nil {
		t.Errorf("Open() of IPv6 next to 0.0.0.0: %v", err)
	}
	if err := f.Open(ctx, Mapping{HostPort: 8080, GuestPort: 3000, Protocol: "udp"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("Open() of UDP: error = %v, want invalid", err)
	}
	if n := len(f.Status()); n != 2 {
		t.Errorf("%d mappings, want 2", n)
	}
}

func TestForwarderMappingLimit(t *testing.T) {
	fl := &fakeListen{}
	f := newForwarder(t, DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }),
		Options{Listen: fl.listen})
	ctx := context.Background()
	for i := range MaxMappings {
		if err := f.Open(ctx, Mapping{HostPort: uint16(10000 + i), GuestPort: 3000}); err != nil {
			t.Fatal(err)
		}
	}
	err := f.Open(ctx, Mapping{HostPort: 20000, GuestPort: 3000})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "32 published ports") {
		t.Errorf("Open() over the limit: error = %v", err)
	}
	if err := f.Open(ctx, Mapping{HostPort: 10000, GuestPort: 3000}); err != nil {
		t.Errorf("Open() of the same mapping at the limit: %v", err)
	}
	// A zero host address means DefaultHostIP, as in Validate.
	if !f.Close(netip.Addr{}, 10000) {
		t.Error("Close() with the zero address = false")
	}
	if err := f.Open(ctx, Mapping{HostPort: 20000, GuestPort: 3000}); err != nil {
		t.Errorf("Open() after Close: %v", err)
	}
}

func TestForwarderTransient(t *testing.T) {
	fl := &fakeListen{}
	f := newForwarder(t, DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }),
		Options{Listen: fl.listen})
	ctx := context.Background()
	login := mp("127.0.0.1:8085", 8085)
	if err := f.OpenTransient(ctx, login); err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, f, login.HostAddr()); !s.Transient || s.State != StateListening {
		t.Errorf("status = %+v, want a transient listener", s)
	}
	if err := f.Open(ctx, login); err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, f, login.HostAddr()); s.Transient {
		t.Error("Open() of a transient mapping keeps it transient")
	}
	saved := mp("127.0.0.1:8086", 8086)
	if err := f.Open(ctx, saved); err != nil {
		t.Fatal(err)
	}
	if err := f.OpenTransient(ctx, saved); err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, f, saved.HostAddr()); s.Transient {
		t.Error("OpenTransient() of a normal mapping makes it transient")
	}
	if n := fl.nCalls(); n != 2 {
		t.Errorf("%d listen calls, want 2", n)
	}
}

// TestForwarderAcceptFailure checks that a listener that stops because of
// an error goes to StateFailed, and that Open opens it again.
func TestForwarderAcceptFailure(t *testing.T) {
	fl := &fakeListen{}
	failures := make(chan Status, 1)
	f := newForwarder(t, DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }),
		Options{Listen: fl.listen, OnFailure: func(s Status) { failures <- s }})
	m := mp("127.0.0.1:8080", 3000)
	if err := f.Open(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	fl.listener("127.0.0.1:8080").fail <- errors.New("listener broke\x1b")
	var s Status
	select {
	case s = <-failures:
	case <-time.After(10 * time.Second):
		t.Fatal("no OnFailure call")
	}
	if s.State != StateFailed || s.Err == nil || !strings.Contains(s.Err.Error(), "127.0.0.1:8080") {
		t.Errorf("OnFailure status = %+v", s)
	}
	if got := statusOf(t, f, m.HostAddr()); got.State != StateFailed {
		t.Errorf("status = %+v, want failed", got)
	}
	if err := f.Open(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if got := statusOf(t, f, m.HostAddr()); got.State != StateListening {
		t.Errorf("status = %+v, want listening", got)
	}
}

// TestForwarderAcceptTemporary checks that a temporary error of Accept does
// not stop the listener.
func TestForwarderAcceptTemporary(t *testing.T) {
	fl := &fakeListen{}
	var failed atomic.Bool
	f := newForwarder(t, DialerFunc(func(context.Context, uint16) (GuestConn, error) { return nil, io.EOF }),
		Options{Listen: fl.listen, OnFailure: func(Status) { failed.Store(true) }})
	m := mp("127.0.0.1:8080", 3000)
	if err := f.Open(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	l := fl.listener("127.0.0.1:8080")
	l.fail <- &net.OpError{Op: "accept", Net: "tcp", Err: syscall.EMFILE}
	// The loop accepts again after the delay.
	a, b := net.Pipe()
	defer a.Close()
	select {
	case l.conns <- b:
	case <-time.After(10 * time.Second):
		t.Fatal("the accept loop stopped after a temporary error")
	}
	if failed.Load() {
		t.Error("OnFailure was called for a temporary error")
	}
	if s := statusOf(t, f, m.HostAddr()); s.State != StateListening {
		t.Errorf("status = %+v, want listening", s)
	}
}

// TestForwarderCloseDuringDial checks that Close stops a guest dial that
// waits.
func TestForwarderCloseDuringDial(t *testing.T) {
	dialing := make(chan struct{}, 1)
	d := DialerFunc(func(ctx context.Context, _ uint16) (GuestConn, error) {
		dialing <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	f := newForwarder(t, d, Options{})
	m := openFree(t, f, DefaultHostIP(), 3000)
	c := dial(t, m)
	<-dialing
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.Close(m.HostIP, m.HostPort)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waits for the dial")
	}
	wantReset(t, c)
}

// TestForwarderLateDial checks that a guest stream that comes after Close
// is closed.
func TestForwarderLateDial(t *testing.T) {
	g := &fakeGuestConn{}
	dialing := make(chan struct{}, 1)
	d := DialerFunc(func(ctx context.Context, _ uint16) (GuestConn, error) {
		dialing <- struct{}{}
		<-ctx.Done()
		return g, nil // the dial ignores the end of ctx
	})
	f := newForwarder(t, d, Options{})
	m := openFree(t, f, DefaultHostIP(), 3000)
	c := dial(t, m)
	<-dialing
	f.Close(m.HostIP, m.HostPort)
	wantReset(t, c)
	if !g.closed.Load() {
		t.Error("the late guest stream is not closed")
	}
}

// fakeGuestConn is a GuestConn that records Close.
type fakeGuestConn struct{ closed atomic.Bool }

func (g *fakeGuestConn) Read([]byte) (int, error)  { return 0, net.ErrClosed }
func (g *fakeGuestConn) Write([]byte) (int, error) { return 0, net.ErrClosed }
func (g *fakeGuestConn) CloseWrite() error         { return nil }
func (g *fakeGuestConn) Close() error              { g.closed.Store(true); return nil }

// TestForwarderLogsNoData checks that the log line of a connection has the
// counts, and no data of the connection.
func TestForwarderLogsNoData(t *testing.T) {
	d := guestSession(t, fakeGuest{fn: echoGuest})
	var logs lockedBuffer
	f := newForwarder(t, d, Options{Logger: slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	m := openFree(t, f, DefaultHostIP(), 3000)
	const secret = "payload-secret-4711"
	c := dial(t, m)
	if _, err := c.Write([]byte(secret)); err != nil {
		t.Fatal(err)
	}
	_ = c.CloseWrite()
	if got, err := io.ReadAll(c); err != nil || string(got) != secret {
		t.Fatalf("echo = %q, %v", got, err)
	}
	waitFor(t, "the log line", func() bool { return strings.Contains(logs.String(), "port connection") })
	s := logs.String()
	if strings.Contains(s, secret) {
		t.Fatalf("the log has the data of the connection: %s", s)
	}
	for _, want := range []string{`"bytes_to_guest":19`, `"bytes_to_host":19`, `"guest_port":3000`, `"end":"closed"`, m.HostAddr().String()} {
		if !strings.Contains(s, want) {
			t.Errorf("log = %s, want %s in it", s, want)
		}
	}
}

// TestForwarderIPv6 checks listeners on ::1 and on :: (dual stack).
func TestForwarderIPv6(t *testing.T) {
	requireIPv6(t)
	d := guestSession(t, fakeGuest{fn: echoGuest})
	f := newForwarder(t, d, Options{})
	echo := func(addr netip.AddrPort) {
		t.Helper()
		c := dialAddr(t, addr)
		if _, err := c.Write([]byte("v6")); err != nil {
			t.Fatal(err)
		}
		_ = c.CloseWrite()
		if got, err := io.ReadAll(c); err != nil || string(got) != "v6" {
			t.Fatalf("echo through %s = %q, %v", addr, got, err)
		}
	}
	m := openFree(t, f, netip.IPv6Loopback(), 3000)
	echo(m.HostAddr())
	all := openFree(t, f, netip.IPv6Unspecified(), 3000)
	echo(netip.AddrPortFrom(netip.IPv6Loopback(), all.HostPort))
	echo(netip.AddrPortFrom(DefaultHostIP(), all.HostPort))
}

// TestForwarderNoLeak checks that no goroutine stays after CloseAll and the
// end of the guest session.
func TestForwarderNoLeak(t *testing.T) {
	before := runtime.NumGoroutine()
	t.Run("work", func(t *testing.T) {
		hold := make(chan struct{})
		d := guestSession(t, fakeGuest{fn: func(port uint16, fc *guestproto.ForwardConn) {
			switch port {
			case 1:
				echoGuest(port, fc)
			case 2:
				var b [1]byte
				_, _ = fc.Read(b[:]) // then abort
			default:
				_, _ = fc.Write([]byte("r"))
				<-hold
			}
		}})
		f := NewForwarder(d, Options{})
		ctx := context.Background()
		var ms []Mapping
		for p := uint16(1); p <= 3; p++ {
			ms = append(ms, openFree(t, f, DefaultHostIP(), p))
		}
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c, err := net.Dial("tcp", ms[0].HostAddr().String())
				if err != nil {
					t.Error(err)
					return
				}
				defer c.Close()
				_, _ = c.Write([]byte("hello"))
				_ = c.(*net.TCPConn).CloseWrite()
				_, _ = io.ReadAll(c)
			}()
		}
		wg.Wait()
		c := dial(t, ms[1])
		_, _ = c.Write([]byte("x"))
		wantReset(t, c)
		held := dial(t, ms[2])
		var b [1]byte
		if _, err := io.ReadFull(held, b[:]); err != nil {
			t.Fatal(err)
		}
		// A failed mapping has no goroutines.
		fl := &fakeListen{errFor: func(n, a string) error { return bindError(n, a, syscall.EADDRINUSE) }}
		f.listen = fl.listen
		_ = f.Open(ctx, mp("127.0.0.1:1", 1))
		f.CloseAll()
		close(hold)
		wantReset(t, held)
	})
	checkGoroutines(t, before)
}
