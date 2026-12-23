//go:build linux

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// openForward makes an OpPortForward call to port, as the daemon does.
func openForward(g *testGuest, port uint16) (*guestproto.ForwardConn, error) {
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpPortForward, GuestPort: port})
	if err != nil {
		return nil, err
	}
	return guestproto.NewForwardConn(st), nil
}

// mustForward is openForward that fails the test on an error. The cleanup
// closes the forward.
func mustForward(t *testing.T, g *testGuest, port uint16) *guestproto.ForwardConn {
	t.Helper()
	fc, err := openForward(g, port)
	if err != nil {
		t.Fatalf("forward to port %d: %v", port, err)
	}
	t.Cleanup(func() { fc.Close() })
	return fc
}

// listenTCP listens on addr and returns the listener and its port. The
// cleanup closes the listener.
func listenTCP(t *testing.T, network, addr string) (net.Listener, uint16) {
	t.Helper()
	ln, err := net.Listen(network, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, uint16(ln.Addr().(*net.TCPAddr).Port)
}

// serveTCP calls handle in a new goroutine for each connection to ln,
// until ln closes. The cleanup waits for the handlers.
func serveTCP(t *testing.T, ln net.Listener, handle func(*net.TCPConn)) {
	t.Helper()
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
				handle(c.(*net.TCPConn))
			}()
		}
	}()
}

// echo sends back all data until EOF. Then it closes its write side.
func echo(c *net.TCPConn) {
	if _, err := io.Copy(c, c); err == nil {
		_ = c.CloseWrite()
	}
}

// echoServer starts an echo server on 127.0.0.1 and returns its port.
func echoServer(t *testing.T) uint16 {
	t.Helper()
	ln, port := listenTCP(t, "tcp4", "127.0.0.1:0")
	serveTCP(t, ln, echo)
	return port
}

// pingPong writes msg to fc and reads the same bytes back.
func pingPong(t *testing.T, fc *guestproto.ForwardConn, msg string) {
	t.Helper()
	if _, err := fc.Write([]byte(msg)); err != nil {
		t.Fatalf("write %q: %v", msg, err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(fc, got); err != nil {
		t.Fatalf("read the echo of %q: %v", msg, err)
	}
	if string(got) != msg {
		t.Fatalf("echo: got %q, want %q", got, msg)
	}
}

// closeForward ends fc correctly: it closes the write side, reads until
// io.EOF and closes fc. It returns the data that it read.
func closeForward(t *testing.T, fc *guestproto.ForwardConn) []byte {
	t.Helper()
	if err := fc.CloseWrite(); err != nil {
		t.Fatalf("close-write: %v", err)
	}
	data, err := readAllTimeout(t, fc)
	if err != nil {
		t.Fatalf("read until EOF: %v", err)
	}
	if err := fc.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return data
}

// readAllTimeout reads r until io.EOF or an error. It fails the test when
// that takes more than 10 seconds.
func readAllTimeout(t *testing.T, r io.Reader) ([]byte, error) {
	t.Helper()
	type result struct {
		data []byte
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(r)
		ch <- result{data, err}
	}()
	select {
	case res := <-ch:
		return res.data, res.err
	case <-time.After(10 * time.Second):
		t.Fatal("the read did not end")
		return nil, nil
	}
}

// waitForwards waits until the guest has n open forwards.
func waitForwards(t *testing.T, g *testGuest, n int) {
	t.Helper()
	waitFor(t, fmt.Sprintf("%d open port forwards", n), func() bool {
		return g.agent.portForwarder().active() == n
	})
}

// freePort returns a TCP port on which nothing listens on 127.0.0.1.
func freePort(t *testing.T) uint16 {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	ln.Close()
	return port
}

// listenIPv6 listens on [::1] and returns the listener and its port. When
// the host has no IPv6 loopback address, it skips the test. When
// SANDPIT_TEST_REQUIRE_IPV6 is set (to a value that is not empty), it fails
// the test instead.
func listenIPv6(t *testing.T) (net.Listener, uint16) {
	t.Helper()
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		msg := fmt.Sprintf("the host has no IPv6 loopback address (%v)", err)
		if os.Getenv("SANDPIT_TEST_REQUIRE_IPV6") != "" {
			t.Fatalf("%s; SANDPIT_TEST_REQUIRE_IPV6 is set, so this is a failure", msg)
		}
		t.Skipf("%s; set SANDPIT_TEST_REQUIRE_IPV6=1 to make this a failure", msg)
	}
	t.Cleanup(func() { ln.Close() })
	return ln, uint16(ln.Addr().(*net.TCPAddr).Port)
}

// The hello answer lists the port forward feature.
func TestPortForwardFeature(t *testing.T) {
	if !slices.Contains(features(), guestproto.FeaturePortForward) {
		t.Fatalf("features() = %q, want %q in it", features(), guestproto.FeaturePortForward)
	}
	g := startGuest(t, guestproto.Config{}, nil)
	resp := g.call(guestproto.Request{Op: guestproto.OpHello})
	if !slices.Contains(resp.Features, guestproto.FeaturePortForward) {
		t.Fatalf("hello lists the features %q, want %q in it", resp.Features, guestproto.FeaturePortForward)
	}
}

// A forward carries data in both directions, also data that is larger than
// one frame. The end of the data in one direction is a half-close.
func TestPortForwardEcho(t *testing.T) {
	port := echoServer(t)
	g := startGuest(t, guestproto.Config{}, nil)

	fc := mustForward(t, g, port)
	pingPong(t, fc, "ping")
	pingPong(t, fc, "pong")

	// Write more than the stream window and more than one frame, so that
	// the echo must flow while this side still writes.
	big := bytes.Repeat([]byte("0123456789abcdef"), 100_000)
	werr := make(chan error, 1)
	go func() {
		if _, err := fc.Write(big); err != nil {
			werr <- err
			return
		}
		werr <- fc.CloseWrite()
	}()
	got, err := readAllTimeout(t, fc)
	if err != nil {
		t.Fatalf("read the echo: %v", err)
	}
	if err := <-werr; err != nil {
		t.Fatalf("write: %v", err)
	}
	if !bytes.Equal(got, big) {
		t.Fatalf("the echo has %d bytes, want %d bytes", len(got), len(big))
	}
	if err := fc.Close(); err != nil {
		t.Fatal(err)
	}
	waitForwards(t, g, 0)

	// The session still works.
	if resp := g.call(guestproto.Request{Op: guestproto.OpHealth}); !resp.OK {
		t.Fatalf("health: %+v", resp)
	}
}

// Many forwards can be open at the same time.
func TestPortForwardParallel(t *testing.T) {
	port := echoServer(t)
	g := startGuest(t, guestproto.Config{}, nil)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fc, err := openForward(g, port)
			if err != nil {
				errs <- err
				return
			}
			defer fc.Close()
			msg := []byte(strings.Repeat(fmt.Sprintf("connection %d;", i), 1000))
			go func() {
				if _, err := fc.Write(msg); err == nil {
					_ = fc.CloseWrite()
				}
			}()
			got, err := io.ReadAll(fc)
			switch {
			case err != nil:
				errs <- fmt.Errorf("connection %d: %w", i, err)
			case !bytes.Equal(got, msg):
				errs <- fmt.Errorf("connection %d: the echo has %d bytes, want %d bytes", i, len(got), len(msg))
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	waitForwards(t, g, 0)
}

// The half-close works in both directions. A server can write after it
// reads EOF, and a client can write after it reads EOF.
func TestPortForwardHalfClose(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)

	t.Run("server writes after EOF", func(t *testing.T) {
		ln, port := listenTCP(t, "tcp4", "127.0.0.1:0")
		serveTCP(t, ln, func(c *net.TCPConn) {
			data, err := io.ReadAll(c)
			if err != nil {
				return
			}
			fmt.Fprintf(c, "got %d bytes: %s", len(data), data)
			_ = c.CloseWrite()
		})
		fc := mustForward(t, g, port)
		if _, err := fc.Write([]byte("request")); err != nil {
			t.Fatal(err)
		}
		if got, want := string(closeForward(t, fc)), "got 7 bytes: request"; got != want {
			t.Fatalf("reply %q, want %q", got, want)
		}
	})

	t.Run("client writes after EOF", func(t *testing.T) {
		ln, port := listenTCP(t, "tcp4", "127.0.0.1:0")
		received := make(chan string, 1)
		serveTCP(t, ln, func(c *net.TCPConn) {
			if _, err := io.WriteString(c, "greeting"); err != nil {
				return
			}
			if err := c.CloseWrite(); err != nil {
				return
			}
			data, err := io.ReadAll(c)
			if err != nil {
				received <- "error: " + err.Error()
				return
			}
			received <- string(data)
		})
		fc := mustForward(t, g, port)
		got, err := readAllTimeout(t, fc)
		if err != nil || string(got) != "greeting" {
			t.Fatalf("read %q and %v, want %q and EOF", got, err, "greeting")
		}
		if _, err := fc.Write([]byte("data after EOF")); err != nil {
			t.Fatalf("write after EOF: %v", err)
		}
		if err := fc.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		select {
		case s := <-received:
			if s != "data after EOF" {
				t.Fatalf("the server got %q, want %q", s, "data after EOF")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the server got no EOF")
		}
		if err := fc.Close(); err != nil {
			t.Fatal(err)
		}
	})
	waitForwards(t, g, 0)
}

// A port with no server gives OK false and a clear error. The session
// still works.
func TestPortForwardRefused(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	port := freePort(t)
	st, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpPortForward, GuestPort: port})
	if err == nil {
		st.Close()
		t.Fatalf("forward to a port with no server: no error")
	}
	want := fmt.Sprintf("connect to port %d in the guest: nothing listens on 127.0.0.1 or ::1", port)
	if resp.OK || resp.Error != want {
		t.Fatalf("got %+v, want OK false and %q", resp, want)
	}
	waitForwards(t, g, 0)
	if resp := g.call(guestproto.Request{Op: guestproto.OpHealth}); !resp.OK {
		t.Fatalf("health: %+v", resp)
	}
}

// Port 0 is refused before a connect.
func TestPortForwardPortZero(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpPortForward})
	want := "the guest port is 0; use a port from 1 to 65535"
	if err == nil || resp.OK || resp.Error != want {
		t.Fatalf("got %+v and %v, want OK false and %q", resp, err, want)
	}
}

// The guest agent refuses a forward over the limit. When a forward ends,
// a new forward can open.
func TestPortForwardLimit(t *testing.T) {
	if maxPortForwards != 1024 {
		t.Fatalf("maxPortForwards = %d, want 1024", maxPortForwards)
	}
	old := maxPortForwards
	maxPortForwards = 2
	t.Cleanup(func() { maxPortForwards = old })

	port := echoServer(t)
	g := startGuest(t, guestproto.Config{}, nil)
	fc1 := mustForward(t, g, port)
	fc2 := mustForward(t, g, port)
	pingPong(t, fc1, "one")
	pingPong(t, fc2, "two")
	waitForwards(t, g, 2)

	_, err := openForward(g, port)
	want := "the guest agent has 2 open port forwards, which is the limit"
	if err == nil || err.Error() != want {
		t.Fatalf("a third forward: got %v, want %q", err, want)
	}
	// The limit applies before the connect.
	if _, err := openForward(g, freePort(t)); err == nil || err.Error() != want {
		t.Fatalf("a third forward to a port with no server: got %v, want %q", err, want)
	}
	if !strings.Contains(g.log.String(), "port forward: 2 forwards are open; refused a new forward") {
		t.Errorf("the log has no line about the limit:\n%s", g.log.String())
	}

	closeForward(t, fc1)
	waitForwards(t, g, 1)
	fc3 := mustForward(t, g, port)
	pingPong(t, fc3, "three")
	closeForward(t, fc2)
	closeForward(t, fc3)
	waitForwards(t, g, 0)
}

// When 127.0.0.1 refuses the connection, the guest agent connects to
// [::1].
func TestPortForwardIPv6Fallback(t *testing.T) {
	ln, port := listenIPv6(t)
	// The fallback needs a port with no server on 127.0.0.1.
	if l4, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port)); err != nil {
		t.Skipf("port %d is in use on 127.0.0.1: %v", port, err)
	} else {
		l4.Close()
	}
	remote := make(chan string, 1)
	serveTCP(t, ln, func(c *net.TCPConn) {
		remote <- c.RemoteAddr().(*net.TCPAddr).IP.String()
		echo(c)
	})
	g := startGuest(t, guestproto.Config{}, nil)
	fc := mustForward(t, g, port)
	pingPong(t, fc, "over IPv6")
	if got := <-remote; got != "::1" {
		t.Errorf("the server got a connection from %s, want ::1", got)
	}
	closeForward(t, fc)
	waitForwards(t, g, 0)
}

// An abort of the stream resets the guest connection.
func TestPortForwardAbortResetsGuest(t *testing.T) {
	ln, port := listenTCP(t, "tcp4", "127.0.0.1:0")
	result := make(chan error, 1)
	serveTCP(t, ln, func(c *net.TCPConn) {
		_, err := io.ReadAll(c)
		result <- err
	})
	g := startGuest(t, guestproto.Config{}, nil)
	fc := mustForward(t, g, port)
	if _, err := fc.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	// Close before close-write is an abort.
	if err := fc.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("the server read ended with %v, want ECONNRESET", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the guest connection did not end")
	}
	waitForwards(t, g, 0)
}

// An abort after the close-write of the daemon also ends the forward when
// the guest server sends no more data. The guest server then gets a reset.
func TestPortForwardAbortAfterCloseWrite(t *testing.T) {
	ln, port := listenTCP(t, "tcp4", "127.0.0.1:0")
	gotEOF := make(chan struct{})
	check := make(chan struct{})
	result := make(chan error, 1)
	serveTCP(t, ln, func(c *net.TCPConn) {
		if _, err := io.ReadAll(c); err != nil {
			result <- err
			return
		}
		close(gotEOF)
		<-check
		// The reset can come after the first write.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := c.Write([]byte("late")); err != nil {
				result <- err
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		result <- nil
	})
	// This cleanup runs before the cleanup of serveTCP, which waits for the
	// handler.
	release := sync.OnceFunc(func() { close(check) })
	t.Cleanup(release)

	g := startGuest(t, guestproto.Config{}, nil)
	fc := mustForward(t, g, port)
	if err := fc.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-gotEOF:
	case err := <-result:
		t.Fatalf("the server read ended with %v, want EOF", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the server got no EOF")
	}
	// Close before the close-write of the guest is an abort.
	if err := fc.Close(); err != nil {
		t.Fatal(err)
	}
	waitForwards(t, g, 0)
	release()
	select {
	case err := <-result:
		if !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
			t.Fatalf("the server write after the abort gave %v, want EPIPE or ECONNRESET", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server write did not end")
	}
}

// A reset of the guest connection aborts the stream.
func TestPortForwardGuestReset(t *testing.T) {
	ln, port := listenTCP(t, "tcp4", "127.0.0.1:0")
	serveTCP(t, ln, func(c *net.TCPConn) {
		// Reset only after the forward is open. A reset before the end of
		// the connect makes the connect fail.
		var b [1]byte
		_, _ = io.ReadFull(c, b[:])
		_ = c.SetLinger(0)
	})
	g := startGuest(t, guestproto.Config{}, nil)
	fc := mustForward(t, g, port)
	if _, err := fc.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	_, err := readAllTimeout(t, fc)
	if !errors.Is(err, guestproto.ErrForwardAborted) {
		t.Fatalf("read: got %v, want an abort", err)
	}
	waitForwards(t, g, 0)
}

// A server that closes the connection without a half-close ends the
// direction to the daemon correctly.
func TestPortForwardServerCloses(t *testing.T) {
	ln, port := listenTCP(t, "tcp4", "127.0.0.1:0")
	serveTCP(t, ln, func(c *net.TCPConn) {
		_, _ = io.WriteString(c, "bye")
	})
	g := startGuest(t, guestproto.Config{}, nil)
	fc := mustForward(t, g, port)
	if got := string(closeForward(t, fc)); got != "bye" {
		t.Fatalf("read %q, want %q", got, "bye")
	}
	waitForwards(t, g, 0)
}

// A shutdown aborts the open forwards.
func TestPortForwardShutdown(t *testing.T) {
	port := echoServer(t)
	g := startGuest(t, guestproto.Config{}, nil)
	fc := mustForward(t, g, port)
	pingPong(t, fc, "before the shutdown")
	if resp := g.call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 1000}); !resp.OK {
		t.Fatalf("shutdown: %+v", resp)
	}
	_, err := readAllTimeout(t, fc)
	if !errors.Is(err, guestproto.ErrForwardAborted) {
		t.Fatalf("read after the shutdown: got %v, want an abort", err)
	}
}

// dialCall is one call of a fake dialFunc.
type dialCall struct {
	network, addr string
}

// fakeDial returns a dialFunc that gives the results in order, and the
// list of its calls. A nil error gives a connection.
func fakeDial(results ...error) (dialFunc, *[]dialCall) {
	var calls []dialCall
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		calls = append(calls, dialCall{network, addr})
		if len(calls) > len(results) {
			return nil, errors.New("too many dials")
		}
		if err := results[len(calls)-1]; err != nil {
			return nil, err
		}
		c1, c2 := net.Pipe()
		c2.Close()
		return c1, nil
	}
	return dial, &calls
}

// dialErr is an error like the error of net.Dialer for errno.
func dialErr(network string, errno syscall.Errno) error {
	return &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", errno)}
}

// dialLoopback tries 127.0.0.1, then [::1] only on ECONNREFUSED or
// EADDRNOTAVAIL. It tries no other address, and its errors have only fixed
// text.
func TestDialLoopback(t *testing.T) {
	const port = 3000
	v4 := dialCall{"tcp4", "127.0.0.1:3000"}
	v6 := dialCall{"tcp6", "[::1]:3000"}
	refused4 := dialErr("tcp4", syscall.ECONNREFUSED)
	refused6 := dialErr("tcp6", syscall.ECONNREFUSED)
	tests := []struct {
		name    string
		results []error
		calls   []dialCall
		err     string
	}{
		{"IPv4", []error{nil}, []dialCall{v4}, ""},
		{"IPv4 refused", []error{refused4, nil}, []dialCall{v4, v6}, ""},
		{"IPv4 not available", []error{dialErr("tcp4", syscall.EADDRNOTAVAIL), nil}, []dialCall{v4, v6}, ""},
		{"both refused", []error{refused4, refused6}, []dialCall{v4, v6},
			"connect to port 3000 in the guest: nothing listens on 127.0.0.1 or ::1"},
		{"no IPv6", []error{refused4, dialErr("tcp6", syscall.EAFNOSUPPORT)}, []dialCall{v4, v6},
			"connect to port 3000 in the guest: nothing listens on 127.0.0.1 or ::1"},
		{"IPv6 not available", []error{refused4, dialErr("tcp6", syscall.EADDRNOTAVAIL)}, []dialCall{v4, v6},
			"connect to port 3000 in the guest: nothing listens on 127.0.0.1 or ::1"},
		{"IPv4 not available and no IPv6",
			[]error{dialErr("tcp4", syscall.EADDRNOTAVAIL), dialErr("tcp6", syscall.ENETUNREACH)},
			[]dialCall{v4, v6},
			"connect to 127.0.0.1:3000 in the guest: " + syscall.EADDRNOTAVAIL.Error()},
		{"IPv6 error", []error{refused4, dialErr("tcp6", syscall.ECONNRESET)}, []dialCall{v4, v6},
			"connect to [::1]:3000 in the guest: " + syscall.ECONNRESET.Error()},
		{"IPv4 error", []error{dialErr("tcp4", syscall.ENETUNREACH)}, []dialCall{v4},
			"connect to 127.0.0.1:3000 in the guest: " + syscall.ENETUNREACH.Error()},
		{"other error", []error{errors.New("text\x1b[31m from somewhere")}, []dialCall{v4},
			"connect to 127.0.0.1:3000 in the guest: the connection failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dial, calls := fakeDial(tt.results...)
			c, err := dialLoopback(context.Background(), dial, port)
			if c != nil {
				c.Close()
			}
			if !slices.Equal(*calls, tt.calls) {
				t.Errorf("dials %v, want %v", *calls, tt.calls)
			}
			switch {
			case tt.err == "" && err != nil:
				t.Errorf("error %v, want none", err)
			case tt.err == "" && c == nil:
				t.Error("no connection")
			case tt.err != "" && (err == nil || err.Error() != tt.err):
				t.Errorf("error %v, want %q", err, tt.err)
			}
		})
	}
}

// A connect that takes too long gives a timeout error. A connect that
// stops at a shutdown gives a shutdown error.
func TestDialLoopbackContext(t *testing.T) {
	wait := func(ctx context.Context, network, addr string) (net.Conn, error) {
		<-ctx.Done()
		return nil, &net.OpError{Op: "dial", Net: network, Err: ctx.Err()}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err := dialLoopback(ctx, wait, 3000)
	if want := "connect to port 3000 in the guest: no answer in 5s"; err == nil || err.Error() != want {
		t.Errorf("timeout: got %v, want %q", err, want)
	}

	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	_, err = dialLoopback(ctx, wait, 3000)
	if want := "the guest is shutting down"; err == nil || err.Error() != want {
		t.Errorf("cancel: got %v, want %q", err, want)
	}
}

// dialTCP turns on TCP keepalive with the period portKeepAlive.
func TestDialTCPKeepAlive(t *testing.T) {
	ln, port := listenTCP(t, "tcp4", "127.0.0.1:0")
	serveTCP(t, ln, func(c *net.TCPConn) { _, _ = io.Copy(io.Discard, c) })
	ctx, cancel := context.WithTimeout(context.Background(), portDialTimeout)
	defer cancel()
	c, err := dialLoopback(ctx, dialTCP, port)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, err := c.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var on, idle int
	var oerr, ierr error
	if err := raw.Control(func(fd uintptr) {
		on, oerr = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_KEEPALIVE)
		idle, ierr = unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_KEEPIDLE)
	}); err != nil {
		t.Fatal(err)
	}
	if oerr != nil || ierr != nil {
		t.Fatalf("getsockopt: %v, %v", oerr, ierr)
	}
	if on != 1 || time.Duration(idle)*time.Second != portKeepAlive {
		t.Fatalf("SO_KEEPALIVE %d and TCP_KEEPIDLE %ds, want 1 and %v", on, idle, portKeepAlive)
	}
}
