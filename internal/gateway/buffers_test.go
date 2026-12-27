package gateway

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

const (
	// readStall is the stall time for a guest that reads.
	readStall = 2 * time.Second
	// slowRead is the pause of a slow guest after each read of 32 KiB. A
	// guest that reads 4 MiB needs longer than readStall.
	slowRead = 20 * time.Millisecond
)

// shortStall sets guestWriteStall for a test. Call it before newHarness.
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

// TestGuestWriteStallHTTP2 checks the same for a guest that speaks HTTP/2,
// gives a large window and then reads nothing from the connection. The
// server of the gateway then waits in the write of a frame, and the end of
// one stream does not end this write.
func TestGuestWriteStallHTTP2(t *testing.T) {
	for _, scheme := range []string{"https", "http"} {
		t.Run(scheme, func(t *testing.T) {
			shortStall(t, 500*time.Millisecond)
			h := newHarness(t, testPolicy)
			ended := new(atomic.Int64)
			chunk := make([]byte, 32<<10)
			upstream := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer ended.Add(1)
				for r.Context().Err() == nil {
					if _, err := w.Write(chunk); err != nil {
						return
					}
					w.(http.Flusher).Flush()
				}
			})
			const host, upIP = "rules.example", "34.100.0.77"
			h.upstreamTLS(upIP, upstream, host)
			srv := httptest.NewUnstartedServer(upstream)
			srv.Config.Protocols = new(http.Protocols)
			srv.Config.Protocols.SetUnencryptedHTTP2(true)
			srv.Start()
			t.Cleanup(srv.Close)
			h.route(upIP+":80", srv.Listener.Addr().String())

			ip, ok := h.guestLookup(host)
			if !ok {
				t.Fatal("the guest got no address")
			}
			var conn net.Conn
			if scheme == "https" {
				tc := tls.Client(h.open(ip+":443"), &tls.Config{ServerName: host, RootCAs: h.gwRoots, NextProtos: []string{"h2"}})
				if err := tc.Handshake(); err != nil {
					t.Fatal(err)
				}
				conn = tc
			} else {
				conn = h.open(ip + ":80")
			}
			g := newH2Guest(t, conn, scheme, 1<<30)
			g.get(1, host, "/items/stall")
			// The guest never reads.
			r := h.waitRecord("stall", func(r audit.Record) bool {
				return r.Host == host && r.Path == "/items/stall" && strings.Contains(r.Reason, "took no data")
			})
			if r.Decision != "allow" || r.Status != http.StatusOK {
				t.Fatalf("record %+v", r)
			}
			waittest.Until(t, "the upstream request ends", func() bool { return ended.Load() == 1 })
			h.waitStreams(0)
		})
	}
}

// h2Guest is a guest that sends its HTTP/2 frames itself.
type h2Guest struct {
	t      *testing.T
	fr     *http2.Framer
	scheme string
	hb     bytes.Buffer
	enc    *hpack.Encoder
}

// newH2Guest starts HTTP/2 on conn, with a window for each stream.
func newH2Guest(t *testing.T, conn net.Conn, scheme string, window uint32) *h2Guest {
	t.Helper()
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	g := &h2Guest{t: t, fr: http2.NewFramer(conn, conn), scheme: scheme}
	g.enc = hpack.NewEncoder(&g.hb)
	if err := g.fr.WriteSettings(http2.Setting{ID: http2.SettingInitialWindowSize, Val: window}); err != nil {
		t.Fatal(err)
	}
	if err := g.fr.WriteWindowUpdate(0, 1<<30); err != nil {
		t.Fatal(err)
	}
	return g
}

// get sends a GET request on the stream id.
func (g *h2Guest) get(id uint32, host, path string) {
	g.t.Helper()
	g.hb.Reset()
	for _, f := range [][2]string{{":method", "GET"}, {":scheme", g.scheme}, {":authority", host}, {":path", path}} {
		if err := g.enc.WriteField(hpack.HeaderField{Name: f[0], Value: f[1]}); err != nil {
			g.t.Fatal(err)
		}
	}
	if err := g.fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: g.hb.Bytes(), EndHeaders: true, EndStream: true}); err != nil {
		g.t.Fatal(err)
	}
}

// TestGuestWriteStallHTTP2Streams checks two streams of one connection when
// the guest stops to read. The second one starts later, so the gateway closes
// the connection before the response of that stream waited for
// guestWriteStall. Each record tells why the response ended.
func TestGuestWriteStallHTTP2Streams(t *testing.T) { synctest.Test(t, testGuestWriteStallHTTP2Streams) }

func testGuestWriteStallHTTP2Streams(t *testing.T) {
	shortStall(t, readStall)
	h, conn := h2cInMemory(t, func(w http.ResponseWriter, r *http.Request) {
		// With a length, the reverse proxy writes with no lock. Synctest
		// does not move its clock while a goroutine waits for a lock.
		w.Header().Set("Content-Length", strconv.Itoa(1<<30))
		for r.Context().Err() == nil {
			if _, err := w.Write(make([]byte, 32<<10)); err != nil {
				return
			}
		}
	})
	g := newH2Guest(t, conn, "http", 1<<30)
	g.get(1, "rules.example", "/items/first")
	for {
		f, err := g.fr.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := f.(*http2.DataFrame); ok {
			break
		}
	}
	// The guest reads no more, and asks for a second response later.
	time.Sleep(readStall * 3 / 4)
	g.get(3, "rules.example", "/items/second")
	for _, path := range []string{"/items/first", "/items/second"} {
		r := h.waitRecord(path, func(r audit.Record) bool { return r.Path == path && r.Status != 0 })
		if r.Decision != "allow" || !strings.Contains(r.Reason, "took no data") {
			t.Errorf("record %+v", r)
		}
	}
	h.waitStreams(0)
}

// TestGuestNoWindowHTTP2 checks that a response that is smaller than the
// buffer of the server ends when the guest gives no window for it. The
// server then writes the response after the handler ended.
func TestGuestNoWindowHTTP2(t *testing.T) { synctest.Test(t, testGuestNoWindowHTTP2) }

func testGuestNoWindowHTTP2(t *testing.T) {
	shortStall(t, readStall)
	_, conn := h2cInMemory(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "short") })
	g := newH2Guest(t, conn, "http", 0)
	g.get(1, "rules.example", "/items/short")
	g.get(3, "blocked.example", "/")
	start := time.Now()
	_ = conn.SetReadDeadline(start.Add(10 * readStall))
	for ended := 0; ended < 2; {
		f, err := g.fr.ReadFrame()
		if err != nil {
			t.Fatalf("%d streams ended after %s: %v", ended, time.Since(start), err)
		}
		if _, ok := f.(*http2.RSTStreamFrame); ok {
			ended++
		}
	}
	if d := time.Since(start); d < readStall || d > 2*readStall {
		t.Errorf("the streams ended after %s, want %s", d, readStall)
	}
}

// h2cInMemory starts a gateway and an h2c upstream for rules.example with no
// real network, and opens a guest connection to its port 80.
func h2cInMemory(t *testing.T, upstream http.HandlerFunc) (*harness, net.Conn) {
	t.Helper()
	ln := newPipeListener()
	h := newHarness(t, testPolicy, inMemory(ln))
	h.res.set("rules.example", "34.100.0.77")
	srv := &http.Server{ErrorLog: log.New(io.Discard, "", 0), Handler: upstream, Protocols: new(http.Protocols)}
	srv.Protocols.SetUnencryptedHTTP2(true)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	ip, ok := h.guestLookup("rules.example")
	if !ok {
		t.Fatal("the guest got no address")
	}
	return h, h.open(ip + ":80")
}

// TestGuestReadsSlowly checks that a guest that reads, slowly, is not
// stopped by guestWriteStall. It has its own clock: a pause of a busy host
// looks like a guest that takes no data.
func TestGuestReadsSlowly(t *testing.T) { synctest.Test(t, testGuestReadsSlowly) }

func testGuestReadsSlowly(t *testing.T) {
	shortStall(t, readStall)
	const size = 4 << 20
	ln := newPipeListener()
	h := newHarness(t, testPolicy, inMemory(ln))
	cfg, err := h.upCA.ServerConfig("", true)
	if err != nil {
		t.Fatal(err)
	}
	h.res.set("allowed.example", ipAllowed)
	srv := &http.Server{TLSConfig: cfg, ErrorLog: log.New(io.Discard, "", 0), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("z"), size))
	})}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { srv.Close() })
	c := h.open("192.168.127.1:3128")
	_ = c.SetDeadline(time.Now().Add(waittest.Limit))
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
		time.Sleep(slowRead)
	}
	took := time.Since(start)
	if n != size {
		t.Fatalf("the guest read %d bytes in %s, want %d", n, took, size)
	}
	if took <= readStall {
		t.Fatalf("the guest read all data in %s, which is less than the stall time %s", took, readStall)
	}
}

// TestSpliceHalfClosedStall checks that a spliced connection that the guest
// half-closed ends when the guest takes no data for guestWriteStall, and
// that it goes on while the guest reads (review finding: the yamux close
// timer ended each half-closed stream after 5 minutes, also while data
// still flowed).
func TestSpliceHalfClosedStall(t *testing.T) {
	const size = 4 << 20
	// start starts a gateway with an upstream that reads the request to its
	// end, then sends data. end gets the result of the upstream. With ln,
	// there is no real network.
	start := func(t *testing.T, stall time.Duration, ln *pipeListener, send func(c net.Conn) error) (conn net.Conn, end chan error) {
		t.Helper()
		var opts []harnessOpt
		if ln != nil {
			opts = append(opts, inMemory(ln))
		}
		shortStall(t, stall)
		h := newHarness(t, testPolicy, opts...)
		h.res.set("ssh.example", ipSSH)
		if _, ok := h.guestLookup("ssh.example"); !ok {
			t.Fatal("lookup")
		}
		end = make(chan error, 1)
		serve := func(c net.Conn) {
			_, err := io.ReadAll(c)
			if err == nil {
				err = send(c)
			}
			end <- err
		}
		if ln == nil {
			rawServer(t, h, ipSSH+":22", func(c *net.TCPConn) { serve(c) })
		} else {
			t.Cleanup(func() { ln.Close() })
			go func() {
				if c, err := ln.Accept(); err == nil {
					defer c.Close()
					serve(c)
				}
			}()
		}
		conn = h.open(ipSSH + ":22")
		_ = conn.SetDeadline(time.Now().Add(waittest.Limit))
		_, _ = io.WriteString(conn, "SSH-2.0-a\r\n")
		_ = closeWrite(conn)
		return conn, end
	}

	// The guest gets all data, also after the stall time. The test has its
	// own clock, as TestGuestReadsSlowly.
	reads := func(t *testing.T) {
		began := time.Now()
		conn, end := start(t, readStall, newPipeListener(), func(c net.Conn) error {
			_, err := c.Write(bytes.Repeat([]byte("d"), size))
			_ = closeWrite(c)
			return err
		})
		var n int64
		buf := make([]byte, 32<<10)
		for {
			m, err := conn.Read(buf)
			n += int64(m)
			if err != nil {
				break
			}
			time.Sleep(slowRead)
		}
		if n != size {
			t.Fatalf("the half-closed guest read %d bytes, want %d", n, size)
		}
		if err := <-end; err != nil {
			t.Fatalf("upstream: %v", err)
		}
		if d := time.Since(began); d <= readStall {
			t.Fatalf("the guest read all data in %s, which is less than the stall time %s", d, readStall)
		}
	}
	t.Run("reads", func(t *testing.T) { synctest.Test(t, reads) })

	// The gateway ends the connection, and the upstream write fails.
	t.Run("takes no data", func(t *testing.T) {
		_, end := start(t, 500*time.Millisecond, nil, func(c net.Conn) error {
			// Up to 1 GiB, far more than the windows and the socket
			// buffers, until a write fails.
			chunk := bytes.Repeat([]byte("e"), 1<<20)
			for range 1024 {
				if _, err := c.Write(chunk); err != nil {
					return err
				}
			}
			return nil
		})
		select {
		case err := <-end:
			if err == nil {
				t.Fatal("the upstream wrote all data to a guest that takes none")
			}
		case <-time.After(waittest.Limit):
			t.Fatal("the gateway did not end the stalled connection")
		}
	})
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
