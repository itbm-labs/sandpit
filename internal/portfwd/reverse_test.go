package portfwd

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
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/neterr"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// revCall is one OpPortReverse call that the fake guest answered with the
// first OK Response. The test plays the guest on st.
type revCall struct {
	req guestproto.PortReverse
	st  net.Conn
}

// accept writes the second OK Response, as the guest does when a guest
// program connects.
func (c *revCall) accept(t *testing.T) {
	t.Helper()
	if err := guestproto.WriteJSON(c.st, guestproto.Response{OK: true}); err != nil {
		t.Fatalf("write the second answer: %v", err)
	}
}

// revGuest is a fake guest agent for OpPortReverse. It answers each call
// with the first OK Response and gives the call to calls. refuse can
// refuse a call with an error text.
type revGuest struct {
	refuse func(guestproto.PortReverse) string
	calls  chan *revCall
}

func (g *revGuest) Serve(req guestproto.Request, st net.Conn) {
	switch req.Op {
	case guestproto.OpHello:
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true, Version: guestproto.Version,
			Features: []string{guestproto.FeaturePortReverse}})
		_ = st.Close()
	case guestproto.OpPortReverse:
		if req.Reverse == nil {
			_ = guestproto.WriteJSON(st, guestproto.Response{Error: "no reverse"})
			_ = st.Close()
			return
		}
		if g.refuse != nil {
			if msg := g.refuse(*req.Reverse); msg != "" {
				_ = guestproto.WriteJSON(st, guestproto.Response{Error: msg})
				_ = st.Close()
				return
			}
		}
		_ = guestproto.WriteJSON(st, guestproto.Response{OK: true})
		g.calls <- &revCall{req: *req.Reverse, st: st}
	default:
		_ = guestproto.WriteJSON(st, guestproto.Response{Error: "unknown operation"})
		_ = st.Close()
	}
}

// reverseSession starts g on one end of a pipe and a client on the other
// end. It returns a ReverseDialer that opens OpPortReverse calls, as the
// daemon does. The test closes the session.
func reverseSession(t *testing.T, g *revGuest) ReverseDialer {
	t.Helper()
	a, b := net.Pipe()
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = guestproto.Serve(b, g)
	}()
	c, _, err := guestproto.NewClient(a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		_ = b.Close()
		<-served
	})
	return ReverseDialerFunc(func(ctx context.Context, req guestproto.PortReverse) (net.Conn, error) {
		type result struct {
			st  net.Conn
			err error
		}
		ch := make(chan result, 1)
		go func() {
			st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpPortReverse, Reverse: &req})
			ch <- result{st, err}
		}()
		select {
		case r := <-ch:
			return r.st, r.err
		case <-ctx.Done():
			go func() {
				if r := <-ch; r.st != nil {
					r.st.Close()
				}
			}()
			return nil, ctx.Err()
		}
	})
}

// newRevGuest returns a fake guest with a queue for the calls.
func newRevGuest() *revGuest { return &revGuest{calls: make(chan *revCall, 64)} }

// nextCall waits for the next call of the Reverser.
func (g *revGuest) nextCall(t *testing.T) *revCall {
	t.Helper()
	select {
	case c := <-g.calls:
		t.Cleanup(func() { c.st.Close() })
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("the Reverser opened no call")
		return nil
	}
}

// results collects the results of a Reverser.
type results struct {
	mu  sync.Mutex
	all []ReverseResult
	ch  chan ReverseResult
}

func newResults() *results { return &results{ch: make(chan ReverseResult, 64)} }

func (r *results) done(res ReverseResult) {
	r.mu.Lock()
	r.all = append(r.all, res)
	r.mu.Unlock()
	r.ch <- res
}

// next waits for the next result.
func (r *results) next(t *testing.T) ReverseResult {
	t.Helper()
	select {
	case res := <-r.ch:
		return res
	case <-time.After(10 * time.Second):
		t.Fatal("no result")
		return ReverseResult{}
	}
}

// newReverser returns a Reverser that the test closes.
func newReverser(t *testing.T, d ReverseDialer, o ReverseOptions) *Reverser {
	t.Helper()
	r := NewReverser(d, o)
	t.Cleanup(r.CloseAll)
	return r
}

// openReverse opens m and fails the test on an error.
func openReverse(t *testing.T, r *Reverser, m ReverseMapping) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.Open(ctx, m); err != nil {
		t.Fatalf("open %s: %v", m, err)
	}
}

// tcpEchoServer starts an echo server on 127.0.0.1 and returns its port.
func tcpEchoServer(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		ln.Close()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer c.Close()
				if _, err := io.Copy(c, c); err == nil {
					_ = c.(*net.TCPConn).CloseWrite()
				}
			}()
		}
	}()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// udpEchoServer starts a UDP echo server on 127.0.0.1 and returns its
// port. It also sends back empty datagrams.
func udpEchoServer(t *testing.T) uint16 {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	growUDPBuffer(pc)
	done := make(chan struct{})
	t.Cleanup(func() {
		pc.Close()
		<-done
	})
	go func() {
		defer close(done)
		buf := make([]byte, 1<<16)
		for {
			n, src, err := pc.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			_, _ = pc.WriteToUDPAddrPort(buf[:n], src)
		}
	}()
	return uint16(pc.LocalAddr().(*net.UDPAddr).Port)
}

// readDatagram reads one datagram frame with a timeout.
func readDatagram(t *testing.T, st net.Conn) ([]byte, error) {
	t.Helper()
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer st.SetReadDeadline(time.Time{})
	d, err := ReadDatagram(st, make([]byte, guestproto.MaxReverseFrame))
	return slices.Clone(d), err
}

func TestReverseMappingValidate(t *testing.T) {
	m, err := ReverseMapping{Proto: guestproto.ReverseTCP, GuestPort: 18432, HostPort: 5432}.Validate()
	if err != nil || m.Family != FamilyIPv4 {
		t.Fatalf("Validate() = %+v, %v; want the family ipv4", m, err)
	}
	if got := m.String(); got != "5432->18432/tcp/ipv4" {
		t.Errorf("String() = %q", got)
	}
	// String uses the same form as the permission surface of a kit.
	if got := (ReverseMapping{Proto: "udp", GuestPort: 53, HostPort: 5353}).String(); got != "5353->53/udp/ipv4" {
		t.Errorf("String() with no family = %q", got)
	}
	for _, fam := range []string{FamilyIPv4, FamilyIPv6, FamilyDual} {
		if _, err := (ReverseMapping{Proto: "udp", GuestPort: 1, HostPort: 2, Family: fam}).Validate(); err != nil {
			t.Errorf("family %s: %v", fam, err)
		}
	}
	for _, bad := range []ReverseMapping{
		{Proto: "sctp", GuestPort: 1, HostPort: 1},
		{Proto: "", GuestPort: 1, HostPort: 1},
		{Proto: "tcp", GuestPort: 0, HostPort: 1},
		{Proto: "tcp", GuestPort: 1, HostPort: 0},
		{Proto: "tcp", GuestPort: 1, HostPort: 1, Family: "ipv5"},
		{Proto: "tcp\x1b[31m" + strings.Repeat("x", 100), GuestPort: 1, HostPort: 1},
	} {
		_, err := bad.Validate()
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("Validate(%+v) = %v, want ErrInvalid", bad, err)
			continue
		}
		if strings.ContainsRune(err.Error(), 0x1b) || len(err.Error()) > 200 {
			t.Errorf("the error of %+v is not clean: %q", bad, err)
		}
	}
}

func TestReverseMappingHostAddrs(t *testing.T) {
	a4 := netip.MustParseAddrPort("127.0.0.1:5432")
	a6 := netip.MustParseAddrPort("[::1]:5432")
	for _, tc := range []struct {
		proto, family string
		want          []netip.AddrPort
	}{
		{"tcp", FamilyIPv4, []netip.AddrPort{a4}},
		{"tcp", "", []netip.AddrPort{a4}},
		{"tcp", FamilyIPv6, []netip.AddrPort{a6}},
		{"tcp", FamilyDual, []netip.AddrPort{a4, a6}},
		{"udp", FamilyIPv4, []netip.AddrPort{a4}},
		{"udp", FamilyIPv6, []netip.AddrPort{a6}},
		{"udp", FamilyDual, []netip.AddrPort{a4}},
	} {
		got := ReverseMapping{Proto: tc.proto, GuestPort: 1, HostPort: 5432, Family: tc.family}.hostAddrs()
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s/%s: %v, want %v", tc.proto, tc.family, got, tc.want)
		}
	}
}

func TestDatagramRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	sizes := []int{0, 1, 0, 1500, guestproto.MaxReverseFrame}
	var sent [][]byte
	for i, n := range sizes {
		d := bytes.Repeat([]byte{byte(i + 1)}, n)
		sent = append(sent, d)
		before := buf.Len()
		if err := WriteDatagram(&buf, d); err != nil {
			t.Fatalf("write %d bytes: %v", n, err)
		}
		if got := buf.Len() - before; got != datagramHeader+n {
			t.Fatalf("a datagram of %d bytes takes %d bytes, want %d", n, got, datagramHeader+n)
		}
	}
	if err := WriteDatagramEnd(&buf); err != nil {
		t.Fatal(err)
	}
	rbuf := make([]byte, guestproto.MaxReverseFrame)
	for i, want := range sent {
		got, err := ReadDatagram(&buf, rbuf)
		if err != nil {
			t.Fatalf("datagram %d: %v", i, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("datagram %d: %d bytes, want %d", i, len(got), len(want))
		}
	}
	if _, err := ReadDatagram(&buf, rbuf); err != io.EOF {
		t.Fatalf("after the end frame: %v, want io.EOF", err)
	}
	if _, err := ReadDatagram(&buf, rbuf); err != io.ErrUnexpectedEOF {
		t.Fatalf("at the end of the stream: %v, want io.ErrUnexpectedEOF", err)
	}

	// A datagram that is too large gives an error, and nothing goes out.
	buf.Reset()
	if err := WriteDatagram(&buf, make([]byte, guestproto.MaxReverseFrame+1)); !errors.Is(err, ErrReverseFrame) || buf.Len() != 0 {
		t.Fatalf("a large datagram: %v and %d bytes written", err, buf.Len())
	}
}

// frame returns a frame header with the length n and the type typ, and
// then data.
func frame(n uint32, typ byte, data ...byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, n)
	b = append(b, typ)
	return append(b, data...)
}

// waitReverserGone waits until no goroutine of a Reverser runs.
func waitReverserGone(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		buf := make([]byte, 1<<20)
		stacks := string(buf[:runtime.Stack(buf, true)])
		if !strings.Contains(stacks, "portfwd.(*Reverser)") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("goroutines of a Reverser still run:\n%s", trimStacks(stacks))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReadDatagramErrors(t *testing.T) {
	big := uint32(guestproto.MaxReverseFrame + 2)
	for _, tc := range []struct {
		name string
		in   []byte
		buf  int
		want error
	}{
		{"no type", []byte{0, 0, 0, 0, 0}, guestproto.MaxReverseFrame, ErrReverseFrame},
		{"large", frame(big, guestproto.FrameFwdData), guestproto.MaxReverseFrame, ErrReverseFrame},
		{"length 2^32-1", frame(0xffffffff, guestproto.FrameFwdData), guestproto.MaxReverseFrame, ErrReverseFrame},
		{"end with data", frame(2, guestproto.FrameFwdCloseWrite, 'x'), guestproto.MaxReverseFrame, ErrReverseFrame},
		{"unknown type", frame(1, 99), guestproto.MaxReverseFrame, ErrReverseFrame},
		{"small buffer", frame(5, guestproto.FrameFwdData, 1, 2, 3, 4), 3, ErrReverseFrame},
		{"short header", []byte{0, 0}, guestproto.MaxReverseFrame, io.ErrUnexpectedEOF},
		{"short data", frame(10, guestproto.FrameFwdData, 1, 2), guestproto.MaxReverseFrame, io.ErrUnexpectedEOF},
		{"empty", nil, guestproto.MaxReverseFrame, io.ErrUnexpectedEOF},
	} {
		_, err := ReadDatagram(bytes.NewReader(tc.in), make([]byte, tc.buf))
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
	}
}

// FuzzReverseFrame reads datagram frames from the input. ReadDatagram must
// not panic, must not give a datagram over the limit, and must give only
// the errors of its contract. Each datagram must come back the same after
// WriteDatagram.
func FuzzReverseFrame(f *testing.F) {
	var seed bytes.Buffer
	_ = WriteDatagram(&seed, []byte("hello"))
	_ = WriteDatagram(&seed, nil)
	_ = WriteDatagramEnd(&seed)
	f.Add(seed.Bytes())
	f.Add([]byte{0, 0, 0, 0, 0})
	f.Add(frame(2, guestproto.FrameFwdCloseWrite, 'x'))
	f.Add(frame(uint32(guestproto.MaxReverseFrame+1), guestproto.FrameFwdData))
	f.Add(frame(1, guestproto.FrameFwdData))
	f.Add(frame(3, 7, 1, 2))
	f.Fuzz(func(t *testing.T, in []byte) {
		r := bytes.NewReader(in)
		buf := make([]byte, guestproto.MaxReverseFrame)
		for range 1000 {
			d, err := ReadDatagram(r, buf)
			if err != nil {
				if err != io.EOF && err != io.ErrUnexpectedEOF && !errors.Is(err, ErrReverseFrame) {
					t.Fatalf("unexpected error %v", err)
				}
				return
			}
			if len(d) > guestproto.MaxReverseFrame {
				t.Fatalf("a datagram of %d bytes", len(d))
			}
			var out bytes.Buffer
			if err := WriteDatagram(&out, d); err != nil {
				t.Fatalf("write back: %v", err)
			}
			back, err := ReadDatagram(&out, make([]byte, guestproto.MaxReverseFrame))
			if err != nil || !bytes.Equal(back, d) || out.Len() != 0 {
				t.Fatalf("round trip: %v", err)
			}
		}
	})
}

func TestReverserTCP(t *testing.T) {
	port := tcpEchoServer(t)
	g := newRevGuest()
	res := newResults()
	var checked []netip.AddrPort
	var mu sync.Mutex
	r := NewReverser(reverseSession(t, g), ReverseOptions{
		Done: res.done,
		Check: func(m ReverseMapping, addr netip.AddrPort) error {
			mu.Lock()
			checked = append(checked, addr)
			mu.Unlock()
			return nil
		},
	})
	m := ReverseMapping{Proto: guestproto.ReverseTCP, GuestPort: 18432, HostPort: port}
	openReverse(t, r, m)
	if got := r.Mappings(); len(got) != 1 || got[0] != (ReverseMapping{Proto: "tcp", GuestPort: 18432, HostPort: port, Family: FamilyIPv4}) {
		t.Fatalf("Mappings() = %v", got)
	}

	for i := range 3 {
		c := g.nextCall(t)
		if c.req != (guestproto.PortReverse{Proto: guestproto.ReverseTCP, GuestPort: 18432}) {
			t.Fatalf("call %d: request %+v", i, c.req)
		}
		c.accept(t)
		fc := guestproto.NewForwardConn(c.st)
		msg := fmt.Sprintf("ping %d", i)
		if _, err := fc.Write([]byte(msg)); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(msg))
		if _, err := io.ReadFull(fc, got); err != nil || string(got) != msg {
			t.Fatalf("echo: %q, %v", got, err)
		}
		if err := fc.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		if rest, err := io.ReadAll(fc); err != nil || len(rest) != 0 {
			t.Fatalf("read to the end: %q, %v", rest, err)
		}
		fc.Close()
		out := res.next(t)
		want := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port)
		if out.Addr != want || out.Denied != nil || out.Failed != "" || out.End != "closed" ||
			out.BytesToHost != int64(len(msg)) || out.BytesToGuest != int64(len(msg)) || out.Start.IsZero() {
			t.Fatalf("result %+v", out)
		}
	}
	// The Reverser keeps one call open for the next connection.
	c := g.nextCall(t)
	mu.Lock()
	if len(checked) != 3 {
		t.Errorf("Check ran %d times, want 3", len(checked))
	}
	mu.Unlock()
	r.CloseAll()
	// CloseAll ends the open call: the guest sees the end of the stream.
	_ = c.st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := c.st.Read(make([]byte, 1)); err == nil {
		t.Fatal("the call is still open after CloseAll")
	}
	if err := r.Open(context.Background(), m); !errors.Is(err, ErrClosed) {
		t.Fatalf("Open after CloseAll: %v, want ErrClosed", err)
	}
	r.CloseAll()
	c.st.Close()
	waitReverserGone(t)
}

func TestReverserUDP(t *testing.T) {
	port := udpEchoServer(t)
	g := newRevGuest()
	res := newResults()
	r := newReverser(t, reverseSession(t, g), ReverseOptions{Done: res.done})
	openReverse(t, r, ReverseMapping{Proto: guestproto.ReverseUDP, GuestPort: 53, HostPort: port})

	c := g.nextCall(t)
	if c.req.Proto != guestproto.ReverseUDP {
		t.Fatalf("request %+v", c.req)
	}
	c.accept(t)
	sizes := []int{5, 0, 1200, 60000}
	total := 0
	for i, n := range sizes {
		d := bytes.Repeat([]byte{byte('a' + i)}, n)
		total += n
		if err := WriteDatagram(c.st, d); err != nil {
			t.Fatal(err)
		}
		got, err := readDatagram(t, c.st)
		if err != nil || !bytes.Equal(got, d) {
			t.Fatalf("datagram %d of %d bytes: got %d bytes, %v", i, n, len(got), err)
		}
	}
	if err := WriteDatagramEnd(c.st); err != nil {
		t.Fatal(err)
	}
	out := res.next(t)
	if out.End != "closed" || out.BytesToHost != int64(total) || out.BytesToGuest != int64(total) ||
		out.Addr != netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), port) {
		t.Fatalf("result %+v", out)
	}
	// The next flow has its own call.
	c2 := g.nextCall(t)
	c2.accept(t)
	if err := WriteDatagram(c2.st, []byte("again")); err != nil {
		t.Fatal(err)
	}
	if got, err := readDatagram(t, c2.st); err != nil || string(got) != "again" {
		t.Fatalf("second flow: %q, %v", got, err)
	}
	// The Reverser gives the result of the first flow a moment before it
	// takes the flow off the count.
	waitFor(t, "one open flow", func() bool { return r.Active() == 1 })
}

// smallConn is a UDP connection with the limits of macOS: a datagram that
// is larger than the send buffer fails with EMSGSIZE.
type smallConn struct {
	net.Conn
	size  int
	fixed bool // SetWriteBuffer fails
}

func (c *smallConn) SetWriteBuffer(n int) error {
	if c.fixed {
		return syscall.ENOBUFS
	}
	c.size = n
	// The real socket has the same limit on macOS.
	if b, ok := c.Conn.(interface{ SetWriteBuffer(int) error }); ok {
		return b.SetWriteBuffer(n)
	}
	return nil
}

func (c *smallConn) Write(p []byte) (int, error) {
	if len(p) > c.size {
		return 0, &net.OpError{Op: "write", Net: "udp", Err: os.NewSyscallError("write", syscall.EMSGSIZE)}
	}
	return c.Conn.Write(p)
}

// On macOS, the default send buffer of a UDP socket has only 9216 bytes. The
// Reverser makes it larger. A datagram that is still too large is lost, but
// it does not end the flow.
func TestReverserUDPSmallBuffer(t *testing.T) {
	old := smallUDPBuffer
	smallUDPBuffer = true
	t.Cleanup(func() { smallUDPBuffer = old })
	for _, fixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("fixed=%v", fixed), func(t *testing.T) {
			port := udpEchoServer(t)
			g := newRevGuest()
			r := newReverser(t, reverseSession(t, g), ReverseOptions{
				Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
					var d net.Dialer
					c, err := d.DialContext(ctx, network, addr)
					if err != nil {
						return nil, err
					}
					return &smallConn{Conn: c, size: 9216, fixed: fixed}, nil
				},
			})
			openReverse(t, r, ReverseMapping{Proto: guestproto.ReverseUDP, GuestPort: 53, HostPort: port})
			c := g.nextCall(t)
			c.accept(t)
			want := []string{strings.Repeat("a", 60000), "small"}
			for _, d := range want {
				if err := WriteDatagram(c.st, []byte(d)); err != nil {
					t.Fatal(err)
				}
			}
			if fixed {
				want = want[1:]
			}
			for _, d := range want {
				if got, err := readDatagram(t, c.st); err != nil || string(got) != d {
					t.Fatalf("got %d bytes, %v; want %d bytes", len(got), err, len(d))
				}
			}
		})
	}
}

// refusedConn counts the reads that fail because no service listens.
type refusedConn struct {
	net.Conn
	refused *atomic.Int32
}

func (c *refusedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if neterr.Is(err, syscall.ECONNREFUSED) {
		c.refused.Add(1)
	}
	return n, err
}

// A UDP flow with no service on the host port stays open: a later
// datagram reaches the service when it runs.
func TestReverserUDPNoService(t *testing.T) {
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(pc.LocalAddr().(*net.UDPAddr).Port)
	pc.Close()

	g := newRevGuest()
	res := newResults()
	var refused atomic.Int32
	r := newReverser(t, reverseSession(t, g), ReverseOptions{
		Done: res.done,
		Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return &refusedConn{Conn: c, refused: &refused}, nil
		},
	})
	openReverse(t, r, ReverseMapping{Proto: guestproto.ReverseUDP, GuestPort: 53, HostPort: port})
	c := g.nextCall(t)
	c.accept(t)
	// The ICMP error of a datagram does not end the flow. The kernel can
	// give the error to the next write in place of the read, so the guest
	// sends until the read fails. On Windows, Go turns the error off.
	waittest.Until(t, "the host refuses a datagram", func() bool {
		if err := WriteDatagram(c.st, []byte("lost")); err != nil {
			t.Fatal(err)
		}
		return refused.Load() > 0 || runtime.GOOS == "windows"
	})
	pc2, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
	if err != nil {
		t.Skipf("cannot listen on the port again: %v", err)
	}
	defer pc2.Close()
	// The kernel gives the ICMP error to the next write, which then sends
	// nothing. So the guest sends its datagram again, as a DNS client does.
	// The first datagram can also come late, when the service listens.
	buf := make([]byte, 100)
	var src netip.AddrPort
	for deadline := time.Now().Add(waittest.Limit); ; {
		if err := WriteDatagram(c.st, []byte("found")); err != nil {
			t.Fatal(err)
		}
		_ = pc2.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		n, from, err := pc2.ReadFromUDPAddrPort(buf)
		if err == nil && string(buf[:n]) == "found" {
			src = from
			break
		}
		if err == nil && string(buf[:n]) != "lost" || time.Now().After(deadline) {
			t.Fatalf("the service got %q, %v", buf[:n], err)
		}
	}
	if _, err := pc2.WriteToUDPAddrPort([]byte("reply"), src); err != nil {
		t.Fatal(err)
	}
	if got, err := readDatagram(t, c.st); err != nil || string(got) != "reply" {
		t.Fatalf("reply: %q, %v", got, err)
	}
	select {
	case out := <-res.ch:
		t.Fatalf("the flow ended: %+v", out)
	default:
	}
}

func TestReverserUDPIdle(t *testing.T) {
	port := udpEchoServer(t)
	g := newRevGuest()
	res := newResults()
	r := NewReverser(reverseSession(t, g), ReverseOptions{Done: res.done})
	r.idle = 100 * time.Millisecond
	t.Cleanup(r.CloseAll)
	openReverse(t, r, ReverseMapping{Proto: guestproto.ReverseUDP, GuestPort: 53, HostPort: port})
	c := g.nextCall(t)
	c.accept(t)
	if err := WriteDatagram(c.st, []byte("x")); err != nil {
		t.Fatal(err)
	}
	if got, err := readDatagram(t, c.st); err != nil || string(got) != "x" {
		t.Fatalf("echo: %q, %v", got, err)
	}
	// With no datagram, the daemon ends the flow with an end frame.
	if _, err := readDatagram(t, c.st); err != io.EOF {
		t.Fatalf("after the idle time: %v, want io.EOF", err)
	}
	if out := res.next(t); out.End != "idle" || out.BytesToHost != 1 || out.BytesToGuest != 1 {
		t.Fatalf("result %+v", out)
	}
}

func TestReverserDenied(t *testing.T) {
	port := tcpEchoServer(t)
	g := newRevGuest()
	res := newResults()
	deny := errors.New("not in the approved permissions")
	r := newReverser(t, reverseSession(t, g), ReverseOptions{
		Done:  res.done,
		Check: func(ReverseMapping, netip.AddrPort) error { return deny },
		Dial: func(context.Context, string, string) (net.Conn, error) {
			t.Error("the Reverser connected after a denial")
			return nil, errors.New("no")
		},
	})
	openReverse(t, r, ReverseMapping{Proto: guestproto.ReverseTCP, GuestPort: 80, HostPort: port})
	c := g.nextCall(t)
	c.accept(t)
	fc := guestproto.NewForwardConn(c.st)
	_ = c.st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(fc); !errors.Is(err, guestproto.ErrForwardAborted) {
		t.Fatalf("read a denied connection: %v, want an abort", err)
	}
	out := res.next(t)
	if !errors.Is(out.Denied, deny) || out.End != "" || out.Addr.Port() != port {
		t.Fatalf("result %+v", out)
	}
	// The Reverser opens the next call.
	g.nextCall(t)
}

func TestReverserNoService(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()

	g := newRevGuest()
	res := newResults()
	r := newReverser(t, reverseSession(t, g), ReverseOptions{Done: res.done})
	openReverse(t, r, ReverseMapping{Proto: guestproto.ReverseTCP, GuestPort: 80, HostPort: port})
	c := g.nextCall(t)
	c.accept(t)
	_ = c.st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(guestproto.NewForwardConn(c.st)); !errors.Is(err, guestproto.ErrForwardAborted) {
		t.Fatalf("read: %v, want an abort", err)
	}
	out := res.next(t)
	if want := fmt.Sprintf("nothing listens on 127.0.0.1:%d", port); out.Failed != want || out.Denied != nil {
		t.Fatalf("result %+v, want Failed %q", out, want)
	}
	// A later connection reaches the service when it runs.
	ln2, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Skipf("cannot listen on the port again: %v", err)
	}
	defer ln2.Close()
	c2 := g.nextCall(t)
	c2.accept(t)
	hc, err := ln2.Accept()
	if err != nil {
		t.Fatal(err)
	}
	hc.Close()
}

func TestReverserDialFamilies(t *testing.T) {
	type dialCall struct{ network, addr string }
	for _, tc := range []struct {
		name   string
		m      ReverseMapping
		refuse map[string]bool
		want   []dialCall
		addr   string
	}{
		{"ipv6", ReverseMapping{Proto: "tcp", GuestPort: 1, HostPort: 7, Family: FamilyIPv6}, nil,
			[]dialCall{{"tcp6", "[::1]:7"}}, "[::1]:7"},
		{"dual first", ReverseMapping{Proto: "tcp", GuestPort: 1, HostPort: 7, Family: FamilyDual}, nil,
			[]dialCall{{"tcp4", "127.0.0.1:7"}}, "127.0.0.1:7"},
		{"dual fallback", ReverseMapping{Proto: "tcp", GuestPort: 1, HostPort: 7, Family: FamilyDual}, map[string]bool{"tcp4": true},
			[]dialCall{{"tcp4", "127.0.0.1:7"}, {"tcp6", "[::1]:7"}}, "[::1]:7"},
		{"dual udp", ReverseMapping{Proto: "udp", GuestPort: 1, HostPort: 7, Family: FamilyDual}, nil,
			[]dialCall{{"udp4", "127.0.0.1:7"}}, "127.0.0.1:7"},
		{"udp ipv6", ReverseMapping{Proto: "udp", GuestPort: 1, HostPort: 7, Family: FamilyIPv6}, nil,
			[]dialCall{{"udp6", "[::1]:7"}}, "[::1]:7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var calls []dialCall
			g := newRevGuest()
			res := newResults()
			r := newReverser(t, reverseSession(t, g), ReverseOptions{
				Done: res.done,
				Dial: func(_ context.Context, network, addr string) (net.Conn, error) {
					mu.Lock()
					calls = append(calls, dialCall{network, addr})
					mu.Unlock()
					if tc.refuse[network] {
						return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
					}
					a, b := net.Pipe()
					go func() {
						_, _ = io.Copy(io.Discard, b)
						b.Close()
					}()
					return a, nil
				},
			})
			openReverse(t, r, tc.m)
			c := g.nextCall(t)
			c.accept(t)
			if tc.m.Proto == "udp" {
				_ = WriteDatagramEnd(c.st)
			} else {
				fc := guestproto.NewForwardConn(c.st)
				_ = fc.Close()
			}
			out := res.next(t)
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(calls, tc.want) {
				t.Errorf("dial calls %v, want %v", calls, tc.want)
			}
			if out.Addr.String() != tc.addr || out.Failed != "" {
				t.Errorf("result %+v, want the address %s", out, tc.addr)
			}
		})
	}
}

// Another error than "refused" does not try the next address.
func TestReverserDialStops(t *testing.T) {
	g := newRevGuest()
	res := newResults()
	var n int
	var mu sync.Mutex
	r := newReverser(t, reverseSession(t, g), ReverseOptions{
		Done: res.done,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			mu.Lock()
			n++
			mu.Unlock()
			return nil, &net.OpError{Op: "dial", Err: syscall.EPERM}
		},
	})
	openReverse(t, r, ReverseMapping{Proto: "tcp", GuestPort: 1, HostPort: 7, Family: FamilyDual})
	c := g.nextCall(t)
	c.accept(t)
	out := res.next(t)
	mu.Lock()
	defer mu.Unlock()
	if n != 1 || out.Failed != "cannot connect to 127.0.0.1:7: "+syscall.EPERM.Error() {
		t.Fatalf("%d dial calls, result %+v", n, out)
	}
}

func TestReverserDialTimeout(t *testing.T) {
	g := newRevGuest()
	res := newResults()
	r := NewReverser(reverseSession(t, g), ReverseOptions{
		Done: res.done,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	r.dialTimeout = 50 * time.Millisecond
	t.Cleanup(r.CloseAll)
	openReverse(t, r, ReverseMapping{Proto: "tcp", GuestPort: 1, HostPort: 7})
	c := g.nextCall(t)
	c.accept(t)
	if out := res.next(t); out.Failed != "no answer from 127.0.0.1:7" {
		t.Fatalf("result %+v", out)
	}
}

func TestReverserOpenErrors(t *testing.T) {
	g := newRevGuest()
	g.refuse = func(req guestproto.PortReverse) string {
		if req.GuestPort == 99 {
			return "listen on 127.0.0.1:99/tcp in the guest: another guest program uses the port\x1b[31m"
		}
		return ""
	}
	r := newReverser(t, reverseSession(t, g), ReverseOptions{})
	err := r.Open(context.Background(), ReverseMapping{Proto: "tcp", GuestPort: 99, HostPort: 5})
	if err == nil || !strings.Contains(err.Error(), "another guest program uses the port") || strings.ContainsRune(err.Error(), 0x1b) {
		t.Fatalf("Open with a guest error: %v", err)
	}
	if len(r.Mappings()) != 0 {
		t.Fatalf("Mappings() = %v after a failed Open", r.Mappings())
	}
	if err := r.Open(context.Background(), ReverseMapping{Proto: "tcp", GuestPort: 0, HostPort: 5}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Open with port 0: %v", err)
	}

	m := ReverseMapping{Proto: "tcp", GuestPort: 80, HostPort: 5}
	openReverse(t, r, m)
	g.nextCall(t)
	// The same mapping again does nothing.
	openReverse(t, r, ReverseMapping{Proto: "tcp", GuestPort: 80, HostPort: 5, Family: FamilyIPv4})
	select {
	case <-g.calls:
		t.Fatal("the same mapping opened a second call")
	case <-time.After(50 * time.Millisecond):
	}
	// The same guest port with another host port is a conflict.
	if err := r.Open(context.Background(), ReverseMapping{Proto: "tcp", GuestPort: 80, HostPort: 6}); !errors.Is(err, ErrConflict) {
		t.Fatalf("a conflict: %v", err)
	}
	// UDP on the same port is another listener.
	openReverse(t, r, ReverseMapping{Proto: "udp", GuestPort: 80, HostPort: 6})
	g.nextCall(t)
	if got := r.Mappings(); len(got) != 2 || got[0].Proto != "tcp" || got[1].Proto != "udp" {
		t.Fatalf("Mappings() = %v", got)
	}
}

func TestReverserMappingLimit(t *testing.T) {
	g := newRevGuest()
	g.calls = make(chan *revCall, MaxReverseMappings+1)
	r := newReverser(t, reverseSession(t, g), ReverseOptions{})
	for i := range MaxReverseMappings {
		openReverse(t, r, ReverseMapping{Proto: "tcp", GuestPort: uint16(1000 + i), HostPort: 5})
	}
	if err := r.Open(context.Background(), ReverseMapping{Proto: "tcp", GuestPort: 999, HostPort: 5}); !errors.Is(err, ErrConflict) {
		t.Fatalf("Open over the limit: %v", err)
	}
	r.CloseAll()
	for range MaxReverseMappings {
		(<-g.calls).st.Close()
	}
}

func TestReverserOpenContext(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	dials := make(chan struct{}, 2)
	r := newReverser(t, ReverseDialerFunc(func(ctx context.Context, _ guestproto.PortReverse) (net.Conn, error) {
		dials <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}), ReverseOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := r.Open(ctx, ReverseMapping{Proto: "tcp", GuestPort: 1, HostPort: 2}); err == nil {
		t.Fatal("Open returned no error after the context ended")
	}
	<-dials
	// CloseAll stops an Open that waits.
	done := make(chan error, 1)
	go func() { done <- r.Open(context.Background(), ReverseMapping{Proto: "tcp", GuestPort: 3, HostPort: 2}) }()
	<-dials
	r.CloseAll()
	select {
	case err := <-done:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("Open during CloseAll: %v, want ErrClosed", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("CloseAll did not stop Open")
	}
}

// A call that fails after the first answer opens again, with a longer
// wait after each error.
func TestReverserRetry(t *testing.T) {
	g := newRevGuest()
	var logs lockedBuffer
	r := newReverser(t, reverseSession(t, g), ReverseOptions{
		Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	openReverse(t, r, ReverseMapping{Proto: "tcp", GuestPort: 80, HostPort: 5})
	c := g.nextCall(t)
	_ = guestproto.WriteJSON(c.st, guestproto.Response{Error: "the guest stops"})
	c.st.Close()
	c = g.nextCall(t)
	// The end of the stream before the second answer also opens again.
	c.st.Close()
	g.nextCall(t)
	waitFor(t, "a warning", func() bool { return strings.Contains(logs.String(), "the guest call failed") })
	if strings.Count(logs.String(), "the guest call failed") != 1 {
		t.Errorf("more than one warning:\n%s", logs.String())
	}

	// A failed listen also tries again.
	var mu sync.Mutex
	fails := 0
	g2 := newRevGuest()
	g2.refuse = func(guestproto.PortReverse) string {
		mu.Lock()
		defer mu.Unlock()
		fails++
		if fails >= 2 && fails <= 3 {
			return "not now"
		}
		return ""
	}
	r2 := newReverser(t, reverseSession(t, g2), ReverseOptions{})
	openReverse(t, r2, ReverseMapping{Proto: "tcp", GuestPort: 80, HostPort: 5})
	c = g2.nextCall(t)
	c.st.Close()
	g2.nextCall(t)
	mu.Lock()
	defer mu.Unlock()
	if fails != 4 {
		t.Fatalf("%d listen calls, want 4", fails)
	}
}

func TestReverserNextDelay(t *testing.T) {
	r := NewReverser(ReverseDialerFunc(func(context.Context, guestproto.PortReverse) (net.Conn, error) { return nil, errors.New("x") }), ReverseOptions{})
	d := time.Duration(0)
	var got []time.Duration
	for range 10 {
		d = r.nextDelay(d)
		got = append(got, d)
	}
	if got[0] != 50*time.Millisecond || got[1] != 100*time.Millisecond || got[9] != reverseRetryMax {
		t.Fatalf("delays %v", got)
	}
}

func TestReverserConnLimit(t *testing.T) {
	port := tcpEchoServer(t)
	g := newRevGuest()
	res := newResults()
	var logs lockedBuffer
	r := NewReverser(reverseSession(t, g), ReverseOptions{Done: res.done, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	r.maxConns = 1
	t.Cleanup(r.CloseAll)
	openReverse(t, r, ReverseMapping{Proto: "tcp", GuestPort: 80, HostPort: port})
	c1 := g.nextCall(t)
	c1.accept(t)
	fc1 := guestproto.NewForwardConn(c1.st)
	if _, err := fc1.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(fc1, make([]byte, 2)); err != nil {
		t.Fatal(err)
	}
	c2 := g.nextCall(t)
	c2.accept(t)
	_ = c2.st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(guestproto.NewForwardConn(c2.st)); !errors.Is(err, guestproto.ErrForwardAborted) {
		t.Fatalf("a connection over the limit: %v, want an abort", err)
	}
	out := res.next(t)
	if !strings.Contains(out.Failed, "1 open host port connections") {
		t.Fatalf("result %+v", out)
	}
	if !strings.Contains(logs.String(), "too many open connections") {
		t.Errorf("no warning:\n%s", logs.String())
	}
	// The first connection still works.
	if _, err := fc1.Write([]byte("yo")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(fc1, make([]byte, 2)); err != nil {
		t.Fatal(err)
	}
}

// CloseAll aborts the open connections and returns when they ended.
func TestReverserCloseAllAborts(t *testing.T) {
	tcpPort := tcpEchoServer(t)
	udpPort := udpEchoServer(t)
	g := newRevGuest()
	res := newResults()
	r := NewReverser(reverseSession(t, g), ReverseOptions{Done: res.done})
	openReverse(t, r, ReverseMapping{Proto: "tcp", GuestPort: 80, HostPort: tcpPort})
	ct := g.nextCall(t)
	openReverse(t, r, ReverseMapping{Proto: "udp", GuestPort: 80, HostPort: udpPort})
	cu := g.nextCall(t)
	if ct.req.Proto != "tcp" {
		ct, cu = cu, ct
	}
	ct.accept(t)
	cu.accept(t)
	fc := guestproto.NewForwardConn(ct.st)
	if _, err := fc.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(fc, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if err := WriteDatagram(cu.st, []byte("y")); err != nil {
		t.Fatal(err)
	}
	if _, err := readDatagram(t, cu.st); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "two open connections", func() bool { return r.Active() == 2 })
	done := make(chan struct{})
	go func() {
		r.CloseAll()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("CloseAll did not return")
	}
	_ = ct.st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(fc); !errors.Is(err, guestproto.ErrForwardAborted) {
		t.Fatalf("the TCP connection after CloseAll: %v, want an abort", err)
	}
	ends := map[string]string{}
	for range 2 {
		out := res.next(t)
		ends[out.Mapping.Proto] = out.End
	}
	if ends["tcp"] != "the sandbox stopped" || ends["udp"] != "the sandbox stopped" {
		t.Fatalf("ends %v", ends)
	}
	ct.st.Close()
	cu.st.Close()
	waitReverserGone(t)
}

// The log and the results never hold the data of a connection.
func TestReverserLogsNoData(t *testing.T) {
	const secret = "s3cr3t-payload-value"
	port := tcpEchoServer(t)
	g := newRevGuest()
	res := newResults()
	var logs lockedBuffer
	r := newReverser(t, reverseSession(t, g), ReverseOptions{
		Done:   res.done,
		Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	openReverse(t, r, ReverseMapping{Proto: "tcp", GuestPort: 80, HostPort: port})
	c := g.nextCall(t)
	c.accept(t)
	fc := guestproto.NewForwardConn(c.st)
	if _, err := fc.Write([]byte(secret)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(fc, make([]byte, len(secret))); err != nil {
		t.Fatal(err)
	}
	fc.Close()
	out := res.next(t)
	if strings.Contains(fmt.Sprintf("%+v", out), secret) {
		t.Errorf("the result has the data: %+v", out)
	}
	waitFor(t, "the debug line", func() bool { return strings.Contains(logs.String(), "host port connection") })
	if strings.Contains(logs.String(), secret) {
		t.Errorf("the log has the data:\n%s", logs.String())
	}
}
