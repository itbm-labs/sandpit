//go:build unix

package netstack

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// shortLinger makes the linger limits short. The cleanup runs after the
// cleanup of the harness, so no splice reads the values then.
func shortLinger(t *testing.T, stall, idle time.Duration) {
	oldStall, oldIdle := lingerStall, lingerIdle
	lingerStall, lingerIdle = stall, idle
	t.Cleanup(func() { lingerStall, lingerIdle = oldStall, oldIdle })
}

// streamEnd waits until the daemon side of a stream ends, and returns the
// bytes that it read and the time it took.
func streamEnd(c net.Conn, limit time.Duration) (int64, time.Duration, error) {
	start := time.Now()
	_ = c.SetReadDeadline(start.Add(limit))
	n, err := io.Copy(io.Discard, c)
	return n, time.Since(start), err
}

// TestLingerIdle checks that the helper ends a stream that the daemon
// closed when the guest keeps its side open and sends nothing: a yamux
// stream has no close timer with the half-close feature.
func TestLingerIdle(t *testing.T) { forEachLink(t, testLingerIdle) }

func testLingerIdle(t *testing.T, link LinkKind) {
	shortLinger(t, time.Minute, 300*time.Millisecond)
	h := newHarness(t, link)
	ended := make(chan error, 1)
	h.connect(func(hdr helperproto.StreamHeader, c net.Conn) {
		_, _ = c.Write([]byte("bye"))
		_ = c.Close() // The daemon closes its side, and reads on.
		_, d, err := streamEnd(c, 10*time.Second)
		if err == nil && d < 200*time.Millisecond {
			err = errors.New("the stream ended before lingerIdle")
		}
		ended <- err
	})
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:80"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if got, err := io.ReadAll(c); err != nil || string(got) != "bye" {
		t.Fatalf("got %q, %v", got, err)
	}
	// The guest neither sends nor closes.
	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the helper did not end the idle stream")
	}
}

// TestLingerStall checks that the helper ends a stream that the daemon
// closed and no longer reads, while the guest still sends.
func TestLingerStall(t *testing.T) { forEachLink(t, testLingerStall) }

func testLingerStall(t *testing.T, link LinkKind) {
	shortLinger(t, 300*time.Millisecond, time.Minute)
	h := newHarness(t, link)
	h.connect(func(hdr helperproto.StreamHeader, c net.Conn) {
		_ = c.Close() // The daemon closes its side, and never reads.
	})
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:80"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// Far more than the yamux window and the TCP buffers: the helper
	// cannot write it all to the stream.
	chunk := bytes.Repeat([]byte("x"), 64<<10)
	_ = c.SetWriteDeadline(time.Now().Add(15 * time.Second))
	start := time.Now()
	var werr error
	for i := 0; i < 1024 && werr == nil; i++ {
		_, werr = c.Write(chunk)
	}
	if werr == nil {
		t.Fatal("the guest wrote 64 MiB to a daemon that does not read")
	}
	var ne net.Error
	if errors.As(werr, &ne) && ne.Timeout() {
		t.Fatalf("the helper did not end the stream: %v after %s", werr, time.Since(start))
	}
}

// TestLingerReadingDaemon checks that a guest that still sends to a daemon
// that closed its side, and reads, is not stopped by the linger limits.
func TestLingerReadingDaemon(t *testing.T) { forEachLink(t, testLingerReadingDaemon) }

func testLingerReadingDaemon(t *testing.T, link LinkKind) {
	// The limits are 10 times the pause between two chunks. A busy test
	// machine can delay a frame or a goroutine by more than 200 ms.
	shortLinger(t, time.Second, time.Second)
	h := newHarness(t, link)
	got := make(chan int64, 1)
	h.connect(func(hdr helperproto.StreamHeader, c net.Conn) {
		_ = c.Close() // As the gateway does when the upstream half-closes.
		n, _, _ := streamEnd(c, 20*time.Second)
		got <- n
	})
	gs := h.guestStack()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := gonet.DialContextTCP(ctx, gs, fullAddr("1.2.3.4:80"), ipv4.ProtocolNumber)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadAll(c); err != nil {
		t.Fatal(err)
	}
	// 20 chunks over 2 s: two times as long as both limits, with no pause
	// as long as lingerIdle.
	chunk := bytes.Repeat([]byte("y"), 16<<10)
	for i := 0; i < 20; i++ {
		if _, err := c.Write(chunk); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case n := <-got:
		if n != 20*16<<10 {
			t.Fatalf("the daemon read %d bytes, want %d", n, 20*16<<10)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the stream did not end")
	}
}
