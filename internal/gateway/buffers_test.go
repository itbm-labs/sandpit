package gateway

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// shortStall makes guestWriteStall short.
func shortStall(t *testing.T, d time.Duration) {
	old := guestWriteStall
	guestWriteStall = d
	t.Cleanup(func() { guestWriteStall = old })
}

// bigUpstream starts an HTTP/2 upstream that sends up to 64 MiB to each
// request, and counts the bytes that its writes took and the requests that
// ended.
func bigUpstream(h *harness) (sent, ended *atomic.Int64, proto *atomic.Int32) {
	sent, ended, proto = new(atomic.Int64), new(atomic.Int64), new(atomic.Int32)
	chunk := make([]byte, 32<<10)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer ended.Add(1)
		proto.Store(int32(r.ProtoMajor))
		w.WriteHeader(http.StatusOK)
		for i := 0; i < 2048; i++ {
			n, err := w.Write(chunk)
			sent.Add(int64(n))
			if err != nil || r.Context().Err() != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}), "allowed.example")
	return sent, ended, proto
}

// TestUpstreamH2Window checks that the upstream HTTP/2 transport of the
// gateway does not take much more data than the guest reads (review
// finding: the default windows of 4 MiB for each stream and 1 GiB for each
// connection let one guest connection that does not read keep up to 4 MiB
// in the daemon, for each request).
func TestUpstreamH2Window(t *testing.T) {
	// The stall time ends the response after the test, so that the
	// upstream server can close.
	shortStall(t, 2*time.Second)
	h := newHarness(t, testPolicy)
	sent, _, proto := bigUpstream(h)
	c := h.open("192.168.127.1:3128")
	if _, err := io.WriteString(c, "GET https://allowed.example/big HTTP/1.1\r\nHost: allowed.example\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	// The guest never reads. Wait until the upstream stops.
	var last int64 = -1
	for i := 0; i < 50; i++ {
		time.Sleep(100 * time.Millisecond)
		n := sent.Load()
		if n == last && n > 0 {
			break
		}
		last = n
	}
	if proto.Load() != 2 {
		t.Fatalf("the upstream request used HTTP/%d", proto.Load())
	}
	// The window of the upstream stream, the yamux window of the guest
	// stream, and small buffers: about 2 MiB. The default windows of the
	// HTTP/2 transport let the upstream send more than 5 MiB.
	if n := sent.Load(); n > 3<<20+512<<10 {
		t.Fatalf("the upstream sent %d bytes to a guest that does not read", n)
	}
}

// TestGuestWriteStall checks that the gateway ends a response that the
// guest takes no data of, and cancels the upstream request, which frees
// its buffers (review finding).
func TestGuestWriteStall(t *testing.T) {
	shortStall(t, 500*time.Millisecond)
	h := newHarness(t, testPolicy)
	_, ended, _ := bigUpstream(h)
	c := h.open("192.168.127.1:3128")
	if _, err := io.WriteString(c, "GET https://allowed.example/stall HTTP/1.1\r\nHost: allowed.example\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	// The guest never reads.
	r := h.waitRecord("stall", func(r audit.Record) bool {
		return r.Host == "allowed.example" && r.Path == "/stall" && strings.Contains(r.Reason, "took no data")
	})
	if r.Decision != "allow" || r.Status != http.StatusOK {
		t.Fatalf("record %+v", r)
	}
	deadline := time.Now().Add(5 * time.Second)
	for ended.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the upstream request did not end")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestGuestReadsSlowly checks that a guest that reads, slowly, is not
// stopped by guestWriteStall.
func TestGuestReadsSlowly(t *testing.T) {
	// The guest reads for more than stall. On a computer with much load, a
	// read can need some hundred milliseconds more, so stall is not
	// shorter.
	const stall = 2 * time.Second
	shortStall(t, stall)
	h := newHarness(t, testPolicy)
	const size = 4 << 20
	h.upstreamTLS(ipAllowed, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("z"), size))
	}), "allowed.example")
	c := h.open("192.168.127.1:3128")
	_ = c.SetDeadline(time.Now().Add(60 * time.Second))
	if _, err := io.WriteString(c, "GET https://allowed.example/slow HTTP/1.1\r\nHost: allowed.example\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	buf := make([]byte, 32<<10)
	start := time.Now()
	for {
		m, err := resp.Body.Read(buf)
		n += int64(m)
		if err != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	took := time.Since(start)
	if n != size {
		t.Fatalf("the guest read %d bytes in %s, want %d", n, took, size)
	}
	if took <= stall {
		t.Fatalf("the guest read all data in %s, want more than %s", took, stall)
	}
}

// TestSpliceHalfClosedStall checks that a spliced connection that the guest
// half-closed ends when the guest takes no data for guestWriteStall, and
// that it goes on while the guest reads (review finding: the yamux close
// timer ended each half-closed stream after 5 minutes, also while data
// still flowed).
func TestSpliceHalfClosedStall(t *testing.T) {
	shortSniff(t)
	shortStall(t, 500*time.Millisecond)
	h := newHarness(t, testPolicy)
	h.res.set("ssh.example", ipSSH)
	if _, ok := h.guestLookup("ssh.example"); !ok {
		t.Fatal("lookup")
	}
	const size = 4 << 20
	upEnd := make(chan error, 2)
	rawServer(t, h, ipSSH+":22", func(c *net.TCPConn) {
		// Read the request to its end, then send data.
		req, err := io.ReadAll(c)
		if err != nil {
			upEnd <- err
			return
		}
		if strings.HasPrefix(string(req), "SSH-2.0-a") {
			_, err = c.Write(bytes.Repeat([]byte("d"), size))
			_ = c.CloseWrite()
			upEnd <- err
			return
		}
		// Up to 1 GiB, far more than the windows and the socket
		// buffers, until a write fails.
		chunk := bytes.Repeat([]byte("e"), 1<<20)
		for i := 0; i < 1024 && err == nil; i++ {
			_, err = c.Write(chunk)
		}
		upEnd <- err
	})

	// A guest that half-closes and reads: it gets all data, also after
	// the stall time.
	conn := h.open(ipSSH + ":22")
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, _ = io.WriteString(conn, "SSH-2.0-a\r\n")
	conn.Close() // The write side only.
	var n int64
	buf := make([]byte, 32<<10)
	for {
		m, err := conn.Read(buf)
		n += int64(m)
		if err != nil {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if n != size {
		t.Fatalf("the half-closed guest read %d bytes, want %d", n, size)
	}
	if err := <-upEnd; err != nil {
		t.Fatalf("upstream: %v", err)
	}

	// A guest that half-closes and takes no data: the gateway ends the
	// connection, and the upstream write fails.
	conn = h.open(ipSSH + ":22")
	_, _ = io.WriteString(conn, "SSH-2.0-b\r\n")
	conn.Close()
	select {
	case err := <-upEnd:
		if err == nil {
			t.Fatal("the upstream wrote all data to a guest that takes none")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the gateway did not end the stalled connection")
	}
}

// TestClosedStreamsHoldPlaces checks that a stream that the gateway closed
// keeps a place until the helper ends it, and that the gateway reads, and
// drops, its data until then: a yamux stream has no close timer, and an
// unread stream would keep a window of data.
func TestClosedStreamsHoldPlaces(t *testing.T) {
	oldLimit, oldClosing := streamLimit, closingLimit
	streamLimit, closingLimit = 1, 1
	t.Cleanup(func() { streamLimit, closingLimit = oldLimit, oldClosing })
	h := newHarness(t, testPolicy)
	// Two denied streams that the guest keeps open: the gateway closes
	// them at once.
	var held []net.Conn
	for i := 0; i < 2; i++ {
		c := h.open("192.168.127.1:25")
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("denied stream %d: %v, want EOF", i, err)
		}
		held = append(held, c)
	}
	// The gateway reads the data of a closed stream: 8 MiB, more than
	// the windows, goes through.
	if _, err := held[0].Write(bytes.Repeat([]byte("q"), 8<<20)); err != nil {
		t.Fatalf("write to a closed stream: %v", err)
	}
	// No place is free, so the gateway does not take a new stream.
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		ip, ok := h.guestLookup("allowed.example")
		_, _ = ip, ok
	}()
	h.res.set("allowed.example", ipAllowed)
	select {
	case <-answered:
		t.Fatal("the gateway took a stream with no free place")
	case <-time.After(500 * time.Millisecond):
	}
	// The helper ends one stream: the place is free.
	held[0].Close()
	select {
	case <-answered:
	case <-time.After(10 * time.Second):
		t.Fatal("the gateway did not take the stream when a place was free")
	}
}

// TestH2cConnect checks that a CONNECT in HTTP/2 on the forward proxy gets
// 501, with a record and no dial (review finding: the gateway dialled the
// upstream, could not take over the HTTP/2 stream, and wrote no record).
func TestH2cConnect(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	conn := h.open("192.168.127.1:3128")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	fr := http2.NewFramer(conn, conn)
	if err := fr.WriteSettings(); err != nil {
		t.Fatal(err)
	}
	var hb bytes.Buffer
	enc := hpack.NewEncoder(&hb)
	_ = enc.WriteField(hpack.HeaderField{Name: ":method", Value: "CONNECT"})
	_ = enc.WriteField(hpack.HeaderField{Name: ":authority", Value: "allowed.example:443"})
	if err := fr.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: hb.Bytes(), EndHeaders: true}); err != nil {
		t.Fatal(err)
	}
	dec := hpack.NewDecoder(4096, nil)
	status := ""
	for status == "" {
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}
		switch f := f.(type) {
		case *http2.SettingsFrame:
			if !f.IsAck() {
				_ = fr.WriteSettingsAck()
			}
		case *http2.HeadersFrame:
			fields, err := dec.DecodeFull(f.HeaderBlockFragment())
			if err != nil {
				t.Fatal(err)
			}
			for _, hf := range fields {
				if hf.Name == ":status" {
					status = hf.Value
				}
			}
		case *http2.GoAwayFrame:
			t.Fatalf("goaway %v", f.ErrCode)
		case *http2.RSTStreamFrame:
			t.Fatalf("rst %v", f.ErrCode)
		}
	}
	if status != "501" {
		t.Fatalf("status %s, want 501", status)
	}
	r := h.waitRecord("h2c CONNECT", func(r audit.Record) bool {
		return r.Host == "allowed.example" && r.Method == http.MethodConnect
	})
	if r.Decision != "deny" || r.RuleID != policy.RuleInvalidRequest || r.Status != http.StatusNotImplemented || r.Port != 443 {
		t.Fatalf("record %+v", r)
	}
	if h.dialed(ipAllowed + ":443") {
		t.Fatal("the gateway dialled the upstream for an HTTP/2 CONNECT")
	}
}

// TestConnectSNIMismatchRecord checks that the connection that the gateway
// dialled for the CONNECT host, and closed because the SNI names another
// host, has a record (review finding).
func TestConnectSNIMismatchRecord(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.upstreamTLS(ipPlain, http.HandlerFunc(echo), "plain.example")
	conn, br := connectTunnel(t, h, "allowed.example:443")
	tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: "plain.example", RootCAs: h.upRoots})
	if err := tc.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	tc.Close()
	if !h.dialed(ipAllowed+":443") || !h.dialed(ipPlain+":443") {
		t.Fatalf("dials %v", h.dials)
	}
	r := h.waitRecord("dropped dial", func(r audit.Record) bool {
		return r.Host == "allowed.example" && r.PathType == audit.PathForward
	})
	if r.Decision != "allow" || r.IP != "127.0.0.1" || !strings.Contains(r.Reason, "TLS server name of the guest is plain.example") || r.BytesSent != 0 || r.BytesReceived != 0 {
		t.Fatalf("record %+v", r)
	}
	h.waitRecord("SNI host", func(r audit.Record) bool {
		return r.Host == "plain.example" && r.PathType == audit.PathForward && r.Decision == "allow"
	})
}
