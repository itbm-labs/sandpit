package helperproto

import (
	"bytes"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// shortCloseTimer makes the close timer of sessions with no half-close
// feature short.
func shortCloseTimer(t *testing.T, d time.Duration) {
	old := streamCloseTimeout
	streamCloseTimeout = d
	t.Cleanup(func() { streamCloseTimeout = old })
}

var tcpHeader = StreamHeader{Type: TypeTCP, Src: netip.MustParseAddrPort("192.168.127.2:40000"), Dst: netip.MustParseAddrPort("1.2.3.4:80")}

// halfClosedTransfer opens a stream on the helper, writes a request and
// closes the stream (a half-close), as a guest that calls shutdown(SHUT_WR)
// after its request. The daemon then sends n chunks, one every gap. It
// returns the bytes that the helper read, the read error, and the write
// error of the daemon.
func halfClosedTransfer(t *testing.T, daemon, helper *Session, n int, gap time.Duration) (int, error, error) {
	t.Helper()
	type res struct {
		n   int
		err error
	}
	got := make(chan res, 1)
	go func() {
		c, err := helper.Open(tcpHeader)
		if err != nil {
			got <- res{0, err}
			return
		}
		defer c.Close()
		if _, err := c.Write([]byte("request")); err != nil {
			got <- res{0, err}
			return
		}
		_ = c.Close() // The half-close.
		_ = c.SetReadDeadline(time.Now().Add(time.Duration(n)*gap + 10*time.Second))
		b, err := io.ReadAll(c)
		got <- res{len(b), err}
	}()
	_, c, err := daemon.Accept()
	if err != nil {
		t.Fatal(err)
	}
	req, err := io.ReadAll(c)
	if err != nil || string(req) != "request" {
		t.Fatalf("request %q: %v", req, err)
	}
	chunk := bytes.Repeat([]byte("x"), 1024)
	var werr error
	for i := 0; i < n && werr == nil; i++ {
		_, werr = c.Write(chunk)
		time.Sleep(gap)
	}
	_ = c.Close()
	r := <-got
	return r.n, r.err, werr
}

// TestHalfCloseNoTimer checks that a half-closed stream keeps its data
// after the close timer of yamux (review finding: the timer reset a stream
// 5 minutes after its half-close, and the guest saw a clean end of a
// truncated download).
func TestHalfCloseNoTimer(t *testing.T) {
	shortCloseTimer(t, 200*time.Millisecond)
	daemon, helper := pair(t)
	defer daemon.Close()
	defer helper.Close()
	const chunks = 30 // 30 KiB in 1.5 s, much longer than the timer
	n, rerr, werr := halfClosedTransfer(t, daemon, helper, chunks, 50*time.Millisecond)
	if werr != nil || rerr != nil || n != chunks*1024 {
		t.Fatalf("helper read %d bytes (%v), daemon write error %v; want %d bytes", n, rerr, werr, chunks*1024)
	}
}

// oldDaemon is a daemon of an older version: its HelloAck has no
// features, and its sessions have the close timer.
func oldDaemon(t *testing.T, conn net.Conn) *Session {
	t.Helper()
	var h Hello
	if err := readJSON(conn, &h); err != nil {
		t.Fatal(err)
	}
	if len(h.Features) == 0 {
		t.Fatal("the helper sent no features")
	}
	if err := writeJSON(conn, HelloAck{Version: Version}); err != nil {
		t.Fatal(err)
	}
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.StreamCloseTimeout = streamCloseTimeout
	ys, err := yamux.Client(conn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &Session{impl: &session{ys: ys, conn: conn}}
}

// TestHalfCloseWithOldDaemon checks that a session with a daemon of an
// older version, with no half-close feature, keeps the close timer that
// this daemon expects: the daemon ends its streams only by a close.
func TestHalfCloseWithOldDaemon(t *testing.T) {
	shortCloseTimer(t, 200*time.Millisecond)
	a, b := net.Pipe()
	type res struct {
		s   *Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := Server(b, Hello{SandboxID: "abc"})
		ch <- res{s, err}
	}()
	daemon := oldDaemon(t, a)
	defer daemon.Close()
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	helper := r.s
	defer helper.Close()
	// The helper has the timer too: it resets the half-closed stream, and
	// the daemon cannot write all chunks.
	n, _, werr := halfClosedTransfer(t, daemon, helper, 30, 50*time.Millisecond)
	if werr == nil && n == 30*1024 {
		t.Fatal("the stream with an old daemon had no close timer")
	}
	if werr != nil && !errors.Is(werr, yamux.ErrConnectionReset) {
		t.Errorf("write error %v, want a reset", werr)
	}
}
