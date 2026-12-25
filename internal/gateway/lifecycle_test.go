package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// Tests of the life of streams and sessions that the conformance review
// asked for.

// serveSession starts another helper session with its own context and
// makes it the session that h.open, h.client and h.guestLookup use. It
// returns the cancel function of the context and the result of Serve.
func (h *harness) serveSession() (context.CancelFunc, <-chan error) {
	t := h.t
	t.Helper()
	c1, c2 := net.Pipe()
	type res struct {
		s   *helperproto.Session
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := helperproto.Server(c2, helperproto.Hello{SandboxID: h.sb.ID})
		ch <- res{s, err}
	}()
	daemon, _, err := helperproto.Client(c1)
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.gw.Serve(ctx, h.sb, daemon) }()
	old := h.helper
	h.helper = r.s
	t.Cleanup(func() {
		cancel()
		r.s.Close()
		h.helper = old
	})
	return cancel, done
}

// gatewayFrame matches a stack frame in a non-test file of the package.
var gatewayFrame = regexp.MustCompile(`/internal/gateway/[a-z0-9]+\.go:[0-9]+`)

// gatewayGoroutines returns the stacks of the goroutines that run code of
// the gateway.
func gatewayGoroutines() []string {
	buf := make([]byte, 8<<20)
	n := runtime.Stack(buf, true)
	var out []string
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		if gatewayFrame.MatchString(g) {
			out = append(out, g)
		}
	}
	return out
}

// waitHarnessServe waits until the Serve goroutine of the session of
// newHarness runs gateway code. Until then, gatewayGoroutines does not
// count it, because its only frames are in the test files.
func waitHarnessServe(t *testing.T) {
	t.Helper()
	const creator = "created by github.com/itbm-labs/sandpit/internal/gateway.(*harness).startSession"
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, g := range gatewayGoroutines() {
			if strings.Contains(g, creator) {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the Serve goroutine of the harness does not run gateway code")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitGoroutines waits until no more than n goroutines run gateway code.
func waitGoroutines(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		g := gatewayGoroutines()
		if len(g) <= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d gateway goroutines, want %d or less:\n%s", len(g), n, strings.Join(g, "\n\n"))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// rawServer starts a TCP server at ip:port that runs fn for each
// connection.
func rawServer(t *testing.T, h *harness, ipPort string, fn func(*net.TCPConn)) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(20 * time.Second))
				fn(c.(*net.TCPConn))
			}()
		}
	}()
	h.route(ipPort, ln.Addr().String())
}

func echoRaw(c *net.TCPConn) { _, _ = io.Copy(c, c) }

// TestServeEndsWithOpenStreams checks that Serve returns when its context
// ends while streams of all kinds are open, and that no goroutine of the
// gateway and no upstream connection stays.
func TestServeEndsWithOpenStreams(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.approvalOn.Store(true)
	rawServer(t, h, ipSSH+":22", echoRaw)
	h.res.set("ssh.example", ipSSH)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(echo), "api.anthropic.com")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	// The session of newHarness stays until the end of the test, so base
	// must count its Serve goroutine. On a busy host, that goroutine can
	// start to run gateway code after the count. Then the count after the
	// end of the second Serve is one more than base.
	waitHarnessServe(t)
	base := len(gatewayGoroutines())
	cancel, done := h.serveSession()

	// A spliced raw stream.
	if _, ok := h.guestLookup("ssh.example"); !ok {
		t.Fatal("lookup")
	}
	raw := h.open(ipSSH + ":22")
	_ = raw.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(raw, "SSH-2.0-a\r\n")
	if _, err := io.ReadFull(raw, make([]byte, 11)); err != nil {
		t.Fatalf("raw echo: %v", err)
	}
	// A spliced CONNECT tunnel with TLS in it.
	conn, br := connectTunnel(t, h, "allowed.example:443")
	tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: "allowed.example", RootCAs: h.upRoots})
	if err := tc.Handshake(); err != nil {
		t.Fatalf("tunnel handshake: %v", err)
	}
	// Intercepted HTTP/2 and plain HTTP, both with idle keep-alive
	// connections.
	ph := placeholder(h.sb, "anthropic")
	resp, _ := get(t, h.client(true), "GET", "https://api.anthropic.com/x", nil, map[string]string{"X-Api-Key": ph})
	if resp.StatusCode != 200 || resp.ProtoMajor != 2 {
		t.Fatalf("h2: %d %d", resp.StatusCode, resp.ProtoMajor)
	}
	resp, _ = get(t, h.client(false), "GET", "http://plain.example/", nil, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("plain: %d", resp.StatusCode)
	}
	// A connection that waits for an approval.
	asked, stop := h.bus.Subscribe(events.Filter{Types: []string{events.TypeApprovalRequested}})
	defer stop()
	pend := h.open("192.168.127.1:3128")
	_, _ = io.WriteString(pend, "CONNECT ask.example:443 HTTP/1.1\r\nHost: ask.example:443\r\n\r\n")
	select {
	case <-asked:
	case <-time.After(5 * time.Second):
		t.Fatal("no approval request")
	}
	if n := h.gw.impl.state(h.sb.ID).upstreams.Load(); n == 0 {
		t.Fatal("no upstream connection counted")
	}

	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve returned nil after the end of its context")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Serve did not return:\n%s", strings.Join(gatewayGoroutines(), "\n\n"))
	}
	waitGoroutines(t, base)
	deadline := time.Now().Add(5 * time.Second)
	for h.gw.impl.state(h.sb.ID).upstreams.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d upstream connections after the end of Serve", h.gw.impl.state(h.sb.ID).upstreams.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestOneRecordPerDecision checks that each decision gives exactly one
// audit record and one network.decision event.
func TestOneRecordPerDecision(t *testing.T) {
	h := newHarness(t, testPolicy)
	evs, stop := h.bus.Subscribe(events.Filter{Types: []string{events.TypeNetworkDecision}})
	defer stop()
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(echo), "api.anthropic.com")
	h.upstreamTLS(ipRules, http.HandlerFunc(echo), "rules.example")
	h.upstreamTLS(ipGitHubAPI, http.HandlerFunc(echo), "api.github.com")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	ph := placeholder(h.sb, "anthropic")

	type key struct {
		pt     audit.PathType
		host   string
		method string
		path   string
	}
	var want []key
	// DNS: an answer and a refusal.
	h.query(question("allowed.example", dns.TypeA), "udp")
	h.query(question("denied.example", dns.TypeA), "udp")
	want = append(want, key{audit.PathDNS, "allowed.example", "", ""}, key{audit.PathDNS, "denied.example", "", ""})
	// Transparent plain HTTP: two requests on one connection.
	conn := h.open(ipPlain + ":80")
	br := bufio.NewReader(conn)
	for _, p := range []string{"/p1", "/p2"} {
		if resp, _ := rawRequest(t, conn, br, "GET "+p+" HTTP/1.1\r\nHost: plain.example\r\n\r\n"); resp.StatusCode != 200 {
			t.Fatalf("%s: %d", p, resp.StatusCode)
		}
		want = append(want, key{audit.PathTransparent, "plain.example", "GET", p})
	}
	conn.Close()
	// Intercepted HTTPS: an allowed request, a refused request and a
	// credential misuse, each on its own connection. Each connection
	// also has a DNS record and a record of the connection.
	for _, c := range []struct {
		host, method, path, key string
		status                  int
	}{
		{"api.anthropic.com", "GET", "/i1", ph, 200},
		{"rules.example", "POST", "/i2", "", 403},
		{"api.github.com", "GET", "/i3", ph, 403},
	} {
		cl := h.client(false)
		hdr := map[string]string{}
		if c.key != "" {
			hdr["X-Api-Key"] = c.key
		}
		if resp, _ := get(t, cl, c.method, "https://"+c.host+c.path, nil, hdr); resp.StatusCode != c.status {
			t.Fatalf("%s: %d", c.path, resp.StatusCode)
		}
		cl.Transport.(*http.Transport).CloseIdleConnections()
		want = append(want,
			key{audit.PathDNS, c.host, "", ""},
			key{audit.PathIntercepted, c.host, c.method, c.path},
			key{audit.PathTransparent, c.host, "", ""})
	}
	// A spliced CONNECT tunnel and a refused CONNECT.
	conn, br = connectTunnel(t, h, "allowed.example:443")
	tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: "allowed.example", RootCAs: h.upRoots})
	if err := tc.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	tc.Close()
	conn = h.open("192.168.127.1:3128")
	if resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT denied.example:443 HTTP/1.1\r\nHost: denied.example:443\r\n\r\n"); resp.StatusCode != 403 {
		t.Fatalf("denied CONNECT: %d", resp.StatusCode)
	}
	want = append(want, key{audit.PathForward, "allowed.example", "", ""}, key{audit.PathForward, "denied.example", "", ""})
	// A refused raw connection.
	conn = h.open("34.100.0.99:22")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "SSH-2.0-a\r\n")
	_, _ = conn.Read(make([]byte, 1))
	want = append(want, key{audit.PathTCP, "", "", ""})

	match := func(k key, r audit.Record) bool {
		return r.PathType == k.pt && r.Host == k.host && r.Path == k.path && (k.method == "" || r.Method == k.method)
	}
	for _, k := range want {
		h.waitRecord(fmt.Sprint(k), func(r audit.Record) bool { return match(k, r) })
	}
	// Late duplicates come within this time.
	time.Sleep(300 * time.Millisecond)
	all := h.records(func(audit.Record) bool { return true })
	for _, k := range want {
		var n int
		for _, r := range all {
			if match(k, r) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d records for %v; records: %+v", n, k, all)
		}
	}
	if len(all) != len(want) {
		t.Errorf("%d records for %d decisions: %+v", len(all), len(want), all)
	}
	var n int
	for {
		select {
		case e := <-evs:
			if _, ok := e.Data.(audit.Record); !ok {
				t.Fatalf("event data %T", e.Data)
			}
			n++
			continue
		default:
		}
		break
	}
	if n != len(all) {
		t.Errorf("%d network.decision events for %d records", n, len(all))
	}
}

// TestForgetWhileServing checks Forget while a session runs: open streams
// keep working, new streams work, and the upstream counts end at zero.
func TestForgetWhileServing(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	ip, ok := h.guestLookup("allowed.example")
	if !ok {
		t.Fatal("lookup")
	}
	conn := h.open(ip + ":443")
	tc := tls.Client(conn, &tls.Config{ServerName: "allowed.example", RootCAs: h.upRoots, NextProtos: []string{"http/1.1"}})
	tbr := bufio.NewReader(tc)
	if resp, _ := rawRequest(t, tc, tbr, "GET /before HTTP/1.1\r\nHost: allowed.example\r\n\r\n"); resp.StatusCode != 200 {
		t.Fatalf("before: %d", resp.StatusCode)
	}
	old := h.gw.impl.state(h.sb.ID)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 50; i++ {
			h.gw.Forget(h.sb.ID)
			time.Sleep(time.Millisecond)
		}
	}()
	// New streams while Forget runs.
	for i := 0; i < 5; i++ {
		ip, ok := h.guestLookup("plain.example")
		if !ok {
			t.Fatal("lookup after Forget")
		}
		c := h.open(ip + ":80")
		if resp, _ := rawRequest(t, c, bufio.NewReader(c), fmt.Sprintf("GET /new%d HTTP/1.1\r\nHost: plain.example\r\nConnection: close\r\n\r\n", i)); resp.StatusCode != 200 {
			t.Fatalf("new %d: %d", i, resp.StatusCode)
		}
		c.Close()
	}
	<-done
	// The open stream still works.
	if resp, _ := rawRequest(t, tc, tbr, "GET /after HTTP/1.1\r\nHost: allowed.example\r\n\r\n"); resp.StatusCode != 200 {
		t.Fatalf("after: %d", resp.StatusCode)
	}
	tc.Close()
	h.waitRecord("spliced", func(r audit.Record) bool { return r.Host == "allowed.example" && r.PathType == audit.PathTransparent })
	deadline := time.Now().Add(5 * time.Second)
	for {
		a, b := old.upstreams.Load(), h.gw.impl.state(h.sb.ID).upstreams.Load()
		if a == 0 && b == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("upstream counts %d and %d", a, b)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestGuestPathHalfClose checks half-close and the idle time through the
// real guest path: a yamux stream, guestConn, peekedConn and lateGuard.
func TestGuestPathHalfClose(t *testing.T) {
	shortSniff(t)
	old := spliceIdle
	spliceIdle = time.Second
	t.Cleanup(func() { spliceIdle = old })
	h := newHarness(t, testPolicy)
	h.res.set("ssh.example", ipSSH)
	if _, ok := h.guestLookup("ssh.example"); !ok {
		t.Fatal("lookup")
	}
	got := make(chan string, 1)
	var served atomic.Int32
	rawServer(t, h, ipSSH+":22", func(c *net.TCPConn) {
		switch served.Add(1) {
		case 1:
			// The guest ends its side first: read to EOF, then answer.
			b, _ := io.ReadAll(c)
			_, _ = io.WriteString(c, "got:"+string(b))
		case 2:
			// The server ends its side first, then reads.
			_, _ = io.WriteString(c, "SSH-2.0-server\r\n")
			_ = c.CloseWrite()
			b, _ := io.ReadAll(c)
			got <- string(b)
		default:
			// Idle.
			_, _ = io.Copy(c, c)
		}
	})

	conn := h.open(ipSSH + ":22")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "SSH-2.0-a\r\n")
	conn.Close() // The write side only.
	b, err := io.ReadAll(conn)
	if err != nil || string(b) != "got:SSH-2.0-a\r\n" {
		t.Fatalf("guest half-close: %q %v", b, err)
	}

	conn = h.open(ipSSH + ":22")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil || line != "SSH-2.0-server\r\n" {
		t.Fatalf("banner: %q %v", line, err)
	}
	if _, err := br.ReadByte(); err != io.EOF {
		t.Fatalf("no EOF after the server half-close: %v", err)
	}
	_, _ = io.WriteString(conn, "SSH-2.0-a\r\nbye")
	conn.Close()
	select {
	case s := <-got:
		if s != "SSH-2.0-a\r\nbye" {
			t.Fatalf("server got %q", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server got no EOF")
	}

	conn = h.open(ipSSH + ":22")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "SSH-2.0-a\r\n")
	if _, err := io.ReadFull(conn, make([]byte, 11)); err != nil {
		t.Fatalf("echo: %v", err)
	}
	start := time.Now()
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("data on an idle stream")
	}
	if d := time.Since(start); d < 800*time.Millisecond || d > 5*time.Second {
		t.Fatalf("the idle stream ended after %v", d)
	}
}
