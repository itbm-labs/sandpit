package gateway

import (
	"context"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// tcpPair returns the two ends of a loopback TCP connection.
func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	type result struct {
		c   net.Conn
		err error
	}
	ch := make(chan result, 1)
	go func() {
		c, err := ln.Accept()
		ch <- result{c, err}
	}()
	a, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	t.Cleanup(func() { a.Close(); r.c.Close() })
	return a, r.c
}

type spliceResult struct{ sent, received int64 }

func startSplice(ctx context.Context, guest, up net.Conn, idle time.Duration) <-chan spliceResult {
	ch := make(chan spliceResult, 1)
	go func() {
		var n byteCount
		splice(ctx, guest, up, idle, &n)
		ch <- spliceResult{n.sent.Load(), n.received.Load()}
	}()
	return ch
}

func waitSplice(t *testing.T, ch <-chan spliceResult) spliceResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(30 * time.Second):
		t.Fatal("splice did not end")
		return spliceResult{}
	}
}

func TestSpliceHalfClose(t *testing.T) {
	guest, gw := tcpPair(t)
	gwUp, upstream := tcpPair(t)
	done := startSplice(context.Background(), gw, gwUp, 5*time.Second)

	if _, err := guest.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	if err := guest.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = upstream.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err := io.ReadAll(upstream)
	if err != nil || string(got) != "request" {
		t.Fatalf("upstream read %q, %v", got, err)
	}
	// The guest ended its side, but the answer must still reach it.
	if _, err := upstream.Write([]byte("the answer")); err != nil {
		t.Fatal(err)
	}
	if err := upstream.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = guest.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err = io.ReadAll(guest)
	if err != nil || string(got) != "the answer" {
		t.Fatalf("guest read %q, %v", got, err)
	}
	r := waitSplice(t, done)
	if r.sent != 7 || r.received != 10 {
		t.Fatalf("bytes = %+v", r)
	}
}

func TestSpliceIdle(t *testing.T) {
	guest, gw := tcpPair(t)
	gwUp, upstream := tcpPair(t)
	start := time.Now()
	done := startSplice(context.Background(), gw, gwUp, 200*time.Millisecond)
	waitSplice(t, done)
	if d := time.Since(start); d < 200*time.Millisecond {
		t.Fatalf("splice ended after %v, before the idle time", d)
	}
	for _, c := range []net.Conn{guest, upstream} {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err == nil {
			t.Fatal("connection still open after the idle time")
		}
	}
}

func TestSpliceActiveDirection(t *testing.T) { synctest.Test(t, testSpliceActiveDirection) }

func testSpliceActiveDirection(t *testing.T) {
	// Data in one direction keeps the other direction open.
	guest, gw := net.Pipe()
	gwUp, upstream := net.Pipe()
	idle := 300 * time.Millisecond
	done := startSplice(context.Background(), gw, gwUp, idle)
	buf := make([]byte, 1)
	for range 6 {
		time.Sleep(idle / 3)
		if _, err := upstream.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		_ = guest.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(guest, buf); err != nil {
			t.Fatal(err)
		}
	}
	// The guest still can send after more than the idle time.
	if _, err := guest.Write([]byte("y")); err != nil {
		t.Fatal(err)
	}
	_ = upstream.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(upstream, buf); err != nil || buf[0] != 'y' {
		t.Fatalf("upstream read %q, %v", buf, err)
	}
	guest.Close()
	upstream.Close()
	r := waitSplice(t, done)
	if r.sent != 1 || r.received != 6 {
		t.Fatalf("bytes = %+v", r)
	}
}

func TestSpliceContext(t *testing.T) { synctest.Test(t, testSpliceContext) }

func testSpliceContext(t *testing.T) {
	_, gw := net.Pipe()
	gwUp, _ := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := startSplice(ctx, gw, gwUp, time.Hour)
	synctest.Wait() // both directions copy
	cancel()
	waitSplice(t, done)
}
