package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/textproto"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// Regression tests for the findings of the security and conformance
// reviews of the gateway.

// slowFirst writes the first byte of the first write, calls wait, then
// writes the rest.
type slowFirst struct {
	net.Conn
	once sync.Once
	wait func()
}

func (c *slowFirst) Write(p []byte) (int, error) {
	first := false
	var n int
	var err error
	c.once.Do(func() {
		first = true
		if _, err = c.Conn.Write(p[:1]); err != nil {
			return
		}
		c.wait()
		n, err = c.Conn.Write(p[1:])
		n++
	})
	if first {
		return n, err
	}
	return c.Conn.Write(p)
}

// shortSniff is for the tests that wait for the end of the sniff time. It
// makes the waits for the bytes of the guest short, so that a silent stream
// goes raw soon. Call it before newHarness.
func shortSniff(t *testing.T) { setSniff(t, 300*time.Millisecond) }

func setSniff(t *testing.T, d time.Duration) {
	oldSniff, oldFirst := sniffTimeout, firstByteTimeout
	sniffTimeout, firstByteTimeout = d, d
	t.Cleanup(func() { sniffTimeout, firstByteTimeout = oldSniff, oldFirst })
}

// bigProtos returns ALPN values that make a ClientHello larger than one
// TLS record.
func bigProtos() []string {
	var protos []string
	for i := 0; i < 70; i++ {
		protos = append(protos, strings.Repeat("p", 240)+fmt.Sprint(i))
	}
	return append(protos, "http/1.1")
}

// TestSniffFailsClosed checks that a ClientHello or a request head that is
// slow or large is never handled as raw TCP (review finding: the sniffer
// failed open).
func TestSniffFailsClosed(t *testing.T) {
	const (
		short = 300 * time.Millisecond
		// long never ends in a test, also not on a busy host. It is for
		// the guests that must reach their upstream.
		long = time.Minute
	)
	start := func(t *testing.T, sniff time.Duration) *harness {
		t.Helper()
		setSniff(t, sniff)
		h := newHarness(t, testPolicy)
		h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
		h.upstreamHTTP(ipPlain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "host="+r.Host) }), "plain.example")
		for _, name := range []string{"allowed.example", "plain.example"} {
			if _, ok := h.guestLookup(name); !ok {
				t.Fatalf("lookup %s", name)
			}
		}
		return h
	}

	// The slow guests of these tests send the rest of the data only after
	// the record that tells that the gateway gave up, or when the gateway
	// uses the stream in the way that it has for a slow guest.
	t.Run("transparent slow ClientHello", func(t *testing.T) {
		h := start(t, short)
		conn := h.open(ipAllowed + ":443")
		denied := func() {
			h.waitRecord("slow hello deny", func(r audit.Record) bool {
				return r.PathType == audit.PathTransparent && r.IP == ipAllowed && r.Decision == "deny" && r.RuleID == policy.RuleInvalidRequest
			})
		}
		tc := tls.Client(&slowFirst{Conn: conn, wait: denied}, &tls.Config{ServerName: "denied.example", RootCAs: h.roots})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err == nil {
			t.Fatal("a slow ClientHello for a denied SNI reached the upstream")
		}
	})

	t.Run("transparent big ClientHello", func(t *testing.T) {
		h := start(t, long)
		// A large ClientHello still parses, so the SNI decides.
		conn := h.open(ipAllowed + ":443")
		tc := tls.Client(conn, &tls.Config{ServerName: "denied.example", RootCAs: h.roots, NextProtos: bigProtos()})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err == nil {
			t.Fatal("a large ClientHello for a denied SNI reached the upstream")
		}
		h.waitRecord("big hello deny", func(r audit.Record) bool {
			return r.PathType == audit.PathTransparent && r.Host == "denied.example" && r.Decision == "deny" && r.RuleID == "deny-denied"
		})
		// The same large ClientHello for an allowed name works.
		conn = h.open(ipAllowed + ":443")
		tc = tls.Client(conn, &tls.Config{ServerName: "allowed.example", RootCAs: h.roots, NextProtos: bigProtos()})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err != nil {
			t.Fatalf("a large ClientHello for an allowed SNI: %v", err)
		}
		tc.Close()
	})

	t.Run("transparent slow HTTP", func(t *testing.T) {
		h := start(t, short)
		conn := h.open(ipPlain + ":80")
		br := bufio.NewReader(conn)
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, "G")
		waittest.Blocked(t, 1, "gateway.(*flow).servePlain")
		resp, body := rawRequest(t, conn, br, "ET / HTTP/1.1\r\nHost: denied.example\r\n\r\n")
		if resp.StatusCode != 403 || strings.Contains(body, "host=") {
			t.Fatalf("slow request for a denied host: %d %q", resp.StatusCode, body)
		}
	})

	t.Run("transparent lenient HTTP", func(t *testing.T) {
		h := start(t, short)
		// Request heads that the strict parser refuses, but that a lenient
		// server can read, must not go to the raw path.
		for _, req := range []string{
			"GET / HTTP/1.1\nHost: denied.example\n\n",
			"\r\nGET / HTTP/1.1\r\nHost: denied.example\r\n\r\n",
			"BREW / HTTP/1.1\r\nHost: denied.example\r\n\r\n",
			"GET  / HTTP/1.1\r\nHost: denied.example\r\n\r\n",
		} {
			conn := h.open(ipPlain + ":80")
			// A refused request can keep the connection open, so the
			// read stops at a short deadline.
			_ = conn.SetDeadline(time.Now().Add(1500 * time.Millisecond))
			_, _ = io.WriteString(conn, req)
			b, _ := io.ReadAll(conn)
			if strings.Contains(string(b), "host=denied.example") {
				t.Fatalf("%q reached the upstream: %q", req, b)
			}
		}
	})

	t.Run("connect slow ClientHello", func(t *testing.T) {
		h := start(t, short)
		conn := h.open("192.168.127.1:3128")
		br := bufio.NewReader(conn)
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, "CONNECT allowed.example:443 HTTP/1.1\r\nHost: allowed.example:443\r\n\r\n")
		resp, err := http.ReadResponse(br, nil)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("CONNECT: %v %v", resp, err)
		}
		denied := func() {
			h.waitRecord("connect slow hello", func(r audit.Record) bool {
				return r.PathType == audit.PathForward && r.Host == "allowed.example" && r.Decision == "deny" && r.RuleID == policy.RuleInvalidRequest
			})
		}
		tc := tls.Client(&slowFirst{Conn: &bufConn{Conn: conn, r: br}, wait: denied}, &tls.Config{ServerName: "denied.example", RootCAs: h.roots})
		if err := tc.Handshake(); err == nil {
			t.Fatal("a slow ClientHello for a denied SNI went through an allowed tunnel")
		}
	})

	t.Run("raw TCP still works", func(t *testing.T) {
		h := start(t, long)
		// Data that cannot start TLS or HTTP keeps the raw path.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					_, _ = io.Copy(c, c)
				}()
			}
		}()
		h.route(ipSSH+":22", ln.Addr().String())
		h.res.set("ssh.example", ipSSH)
		if _, ok := h.guestLookup("ssh.example"); !ok {
			t.Fatal("lookup")
		}
		for _, banner := range []string{"SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13.5\r\n", "0033git-upload-pack /x.git\x00host=a\x00"} {
			conn := h.open(ipSSH + ":22")
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			_, _ = io.WriteString(conn, banner)
			buf := make([]byte, len(banner))
			if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != banner {
				t.Fatalf("echo of %q: %q %v", banner, buf, err)
			}
			conn.Close()
		}
	})
}

// connectTunnel opens a CONNECT tunnel through the forward proxy.
func connectTunnel(t *testing.T, h *harness, target string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn := h.open("192.168.127.1:3128")
	br := bufio.NewReader(conn)
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n")
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT %s: %v %v", target, resp, err)
	}
	return conn, br
}

// TestConnectPlainHostHeader checks that plain HTTP in a CONNECT tunnel
// must name the CONNECT host (review finding: the Host header was not
// checked).
func TestConnectPlainHostHeader(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamHTTP(ipPlain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "host="+r.Host) }), "plain.example")
	for _, c := range []struct {
		req    string
		status int
	}{
		{"GET / HTTP/1.1\r\nHost: plain.example\r\n\r\n", 200},
		{"GET / HTTP/1.1\r\nHost: plain.example:80\r\n\r\n", 200},
		{"GET / HTTP/1.1\r\nHost: denied.example\r\n\r\n", http.StatusMisdirectedRequest},
		{"GET / HTTP/1.1\r\nHost: plain.example:8080\r\n\r\n", http.StatusMisdirectedRequest},
		{"GET http://denied.example/ HTTP/1.1\r\nHost: plain.example\r\n\r\n", http.StatusMisdirectedRequest},
	} {
		conn, br := connectTunnel(t, h, "plain.example:80")
		resp, body := rawRequest(t, conn, br, c.req)
		if resp.StatusCode != c.status || strings.Contains(body, "host=denied") {
			t.Fatalf("%q: %d %q", c.req, resp.StatusCode, body)
		}
	}
	r := h.waitRecord("misdirected", func(r audit.Record) bool {
		return r.PathType == audit.PathForward && r.Status == http.StatusMisdirectedRequest && r.Decision == "deny"
	})
	if r.RuleID != policy.RuleInvalidRequest || r.Host != "plain.example" {
		t.Fatalf("record %+v", r)
	}
}

// TestSilentGuest checks that a guest that sends nothing until the stream
// goes raw cannot then send TLS or HTTP on the raw path, and that a protocol where
// the server speaks first still works.
func TestSilentGuest(t *testing.T) {
	shortSniff(t)
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "host="+r.Host) }), "plain.example")
	for _, name := range []string{"allowed.example", "plain.example"} {
		if _, ok := h.guestLookup(name); !ok {
			t.Fatalf("lookup %s", name)
		}
	}
	// silent waits until the sniff time is over: then the gateway copies
	// the stream.
	silent := func(conn net.Conn) {
		waittest.Blocked(t, 1, "gateway.(*flow).splice")
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}

	// waitDenied waits for the record of a late guest. Its stream then has
	// ended.
	waitDenied := func(desc string, pt audit.PathType, host string) {
		h.waitRecord(desc, func(r audit.Record) bool {
			return r.PathType == pt && r.Host == host && r.Decision == "deny" && r.RuleID == policy.RuleInvalidRequest
		})
	}

	t.Run("transparent HTTP", func(t *testing.T) {
		conn := h.open(ipPlain + ":80")
		silent(conn)
		_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: denied.example\r\n\r\n")
		if b, _ := io.ReadAll(conn); strings.Contains(string(b), "host=denied") {
			t.Fatalf("the request reached the upstream: %q", b)
		}
		h.waitRecord("late http", func(r audit.Record) bool {
			return r.PathType == audit.PathTCP && r.Host == "plain.example" && r.Decision == "deny" && r.RuleID == policy.RuleInvalidRequest &&
				strings.Contains(r.Reason, "because the guest sent nothing for 300ms")
		})
	})

	t.Run("transparent TLS", func(t *testing.T) {
		conn := h.open(ipAllowed + ":443")
		silent(conn)
		tc := tls.Client(conn, &tls.Config{ServerName: "denied.example", RootCAs: h.roots})
		if err := tc.Handshake(); err == nil {
			t.Fatal("a late ClientHello for a denied SNI reached the upstream")
		}
		waitDenied("late hello", audit.PathTCP, "allowed.example")
	})

	t.Run("connect TLS", func(t *testing.T) {
		conn, br := connectTunnel(t, h, "allowed.example:443")
		silent(conn)
		tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: "denied.example", RootCAs: h.roots})
		if err := tc.Handshake(); err == nil {
			t.Fatal("a late ClientHello for a denied SNI went through an allowed tunnel")
		}
		waitDenied("connect late hello", audit.PathForward, "allowed.example")
	})

	t.Run("connect HTTP", func(t *testing.T) {
		conn, br := connectTunnel(t, h, "plain.example:80")
		silent(conn)
		_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: denied.example\r\n\r\n")
		if b, _ := io.ReadAll(br); strings.Contains(string(b), "host=denied") {
			t.Fatalf("the request reached the upstream: %q", b)
		}
	})

	t.Run("server first", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					_, _ = io.WriteString(c, "220 ready\r\n")
					_, _ = io.Copy(c, c)
				}()
			}
		}()
		h.route(ipSSH+":22", ln.Addr().String())
		h.res.set("ssh.example", ipSSH)
		if _, ok := h.guestLookup("ssh.example"); !ok {
			t.Fatal("lookup")
		}
		conn := h.open(ipSSH + ":22")
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		br := bufio.NewReader(conn)
		if line, err := br.ReadString('\n'); err != nil || line != "220 ready\r\n" {
			t.Fatalf("banner %q %v", line, err)
		}
		// The client data looks like HTTP, but the server spoke first.
		const msg = "GET / HTTP/1.1\r\n"
		_, _ = io.WriteString(conn, msg)
		buf := make([]byte, len(msg))
		if _, err := io.ReadFull(br, buf); err != nil || string(buf) != msg {
			t.Fatalf("echo %q %v", buf, err)
		}
	})
}

// TestApprovalsDNSPlaceholder checks that, with approvals on, a name that
// no rule allows is not sent to the DNS servers of the host (review
// finding: DNS could carry data to any domain with no prompt). The guest
// gets a placeholder address, and the name is resolved only for a
// connection that the user allows.
func TestApprovalsDNSPlaceholder(t *testing.T) {
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: network\n    id: main\n    hosts: [\"allowed.example\"]\n")
	h.approvalOn.Store(true)
	h.upstreamHTTP(ipAsk, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok host="+r.Host) }), "ask.example")
	h.res.set("allowed.example", ipAllowed)
	var deny atomic.Bool
	prompts := answerer(t, h, func(approvals.Pending) approvals.Answer {
		if deny.Load() {
			return approvals.Answer{Decision: policy.Deny, Scope: approvals.ScopeOnce}
		}
		return approvals.Answer{Decision: policy.Allow, Scope: approvals.ScopeOnce}
	})

	const exfil = "c2vjcmv0lwrhdge.exfil.attacker.example"
	ip, ok := h.guestLookup(exfil)
	if !ok || !placeholderPrefix.Contains(netip.MustParseAddr(ip)) {
		t.Fatalf("answer %q %v", ip, ok)
	}
	if h.res.looked(exfil) {
		t.Fatal("the gateway sent a name that no rule allows to the DNS servers of the host")
	}
	if ip2, _ := h.guestLookup(exfil); ip2 != ip {
		t.Fatalf("a second query gave %s, not %s", ip2, ip)
	}
	// A name that a rule allows still gets its real address.
	if got, _ := h.guestLookup("allowed.example"); got != ipAllowed {
		t.Fatalf("allowed.example: %q", got)
	}
	if n := prompts.Load(); n != 0 {
		t.Fatalf("%d prompts for DNS queries", n)
	}
	r := h.waitRecord("placeholder", func(r audit.Record) bool { return r.PathType == audit.PathDNS && r.Host == exfil })
	if r.RuleID != ruleDNSApprovals || r.IP != ip {
		t.Fatalf("record %+v", r)
	}

	// A connection to the placeholder address asks, then goes to the
	// real address of the name.
	ph, _ := h.guestLookup("ask.example")
	if h.res.looked("ask.example") {
		t.Fatal("the gateway resolved ask.example before an approval")
	}
	conn := h.open(ph + ":80")
	resp, body := rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: ask.example\r\n\r\n")
	if resp.StatusCode != 200 || body != "ok host=ask.example" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if prompts.Load() != 1 || !h.dialed(ipAsk+":80") {
		t.Fatalf("prompts %d, dials %v", prompts.Load(), h.dials)
	}
	// The same with no Host header: the DNS map gives the name.
	conn = h.open(ph + ":80")
	resp, _ = rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.0\r\n\r\n")
	if resp.StatusCode != 200 {
		t.Fatalf("HTTP/1.0: %d", resp.StatusCode)
	}
	// A denied approval: no lookup of the name.
	deny.Store(true)
	ph3, _ := h.guestLookup("never.example")
	conn = h.open(ph3 + ":80")
	resp, _ = rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: never.example\r\n\r\n")
	if resp.StatusCode != 403 || h.res.looked("never.example") {
		t.Fatalf("denied: %d, looked %v", resp.StatusCode, h.res.looked("never.example"))
	}
	// A placeholder address that the gateway does not know is a private
	// address.
	conn = h.open("198.18.200.7:80")
	resp, body = rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: 198.18.200.7\r\n\r\n")
	if resp.StatusCode != 403 || !strings.Contains(body, policy.RulePrivateAddress) {
		t.Fatalf("unknown placeholder: %d %q", resp.StatusCode, body)
	}
}

func TestPlaceholderMap(t *testing.T) {
	var d dnsMap
	now := time.Now()
	a := d.placeholder("a.example", now)
	b := d.placeholder("b.example", now)
	if !placeholderPrefix.Contains(a) || !placeholderPrefix.Contains(b) || a == b {
		t.Fatalf("addresses %s %s", a, b)
	}
	if d.placeholder("a.example", now) != a {
		t.Fatal("a new address for the same name")
	}
	if name, ph := d.entry(a, now); name != "a.example" || !ph {
		t.Fatalf("entry %q %v", name, ph)
	}
	d.put(netip.MustParseAddr(ipAllowed), "allowed.example", now)
	if _, ph := d.entry(netip.MustParseAddr(ipAllowed), now); ph {
		t.Fatal("a real answer is a placeholder")
	}
	// The map stays in its limit, and the name index follows it.
	for i := 0; i < dnsMapMax+10; i++ {
		d.placeholder(fmt.Sprintf("n%d.example", i), now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(d.m) > dnsMapMax || len(d.names) > dnsMapMax {
		t.Fatalf("%d entries, %d names", len(d.m), len(d.names))
	}
	for name, ip := range d.names {
		if e := d.m[ip]; e.name != name || !e.placeholder {
			t.Fatalf("index %s -> %s, entry %+v", name, ip, e)
		}
	}
	// No .0 or .255 addresses.
	for ip := range d.m {
		if b := ip.As4()[3]; b == 0 || b == 255 {
			t.Fatalf("address %s", ip)
		}
	}
}

const onceRulesPolicy = `default: deny-all
rules:
  - allow: http
    id: h
    hosts: ["ask.example"]
    methods: [GET]
`

// TestApprovalOnceHTTPRules checks that an approval for one connection
// does not open methods and paths that the HTTP rules of the host do not
// allow (review finding: "allow once" skipped HTTP rule narrowing).
func TestApprovalOnceHTTPRules(t *testing.T) {
	h := newHarness(t, onceRulesPolicy)
	h.approvalOn.Store(true)
	h.upstreamTLS(ipAsk, http.HandlerFunc(echo), "ask.example")
	h.upstreamHTTP(ipAsk, http.HandlerFunc(echo))
	prompts := answerer(t, h, func(approvals.Pending) approvals.Answer {
		return approvals.Answer{Decision: policy.Allow, Scope: approvals.ScopeOnce}
	})

	t.Run("intercepted", func(t *testing.T) {
		c := h.client(false)
		resp, body := get(t, c, "GET", "https://ask.example/", nil, nil)
		if resp.StatusCode != 200 || !signedBy(resp, h.gwRoots) {
			t.Fatalf("GET: %d %s", resp.StatusCode, body)
		}
		for _, m := range []string{"POST", "DELETE"} {
			resp, body = get(t, c, m, "https://ask.example/repo", strings.NewReader("x"), nil)
			if resp.StatusCode != 403 || !strings.Contains(body, policy.RuleHTTPNarrowed) || strings.Contains(body, "method=") {
				t.Fatalf("%s: %d %s", m, resp.StatusCode, body)
			}
		}
		if n := prompts.Load(); n != 1 {
			t.Fatalf("%d prompts", n)
		}
		h.waitRecord("narrowed", func(r audit.Record) bool {
			return r.PathType == audit.PathIntercepted && r.Method == "DELETE" && r.Decision == "deny" && r.RuleID == policy.RuleHTTPNarrowed && r.Status == 403
		})
	})

	t.Run("plain", func(t *testing.T) {
		// The first request asks at the HTTP phase.
		conn := h.open(ipAsk + ":80")
		br := bufio.NewReader(conn)
		resp, body := rawRequest(t, conn, br, "DELETE /all HTTP/1.1\r\nHost: ask.example\r\n\r\n")
		if resp.StatusCode != 403 || !strings.Contains(body, policy.RuleHTTPNarrowed) {
			t.Fatalf("DELETE: %d %q", resp.StatusCode, body)
		}
		resp, body = rawRequest(t, conn, br, "GET /x HTTP/1.1\r\nHost: ask.example\r\n\r\n")
		if resp.StatusCode != 200 || !strings.Contains(body, "method=GET") {
			t.Fatalf("GET: %d %q", resp.StatusCode, body)
		}
		r := h.waitRecord("once get", func(r audit.Record) bool { return r.PathType == audit.PathTransparent && r.Path == "/x" })
		if r.RuleID != policy.RuleApprovalOnce || r.Decision != "allow" {
			t.Fatalf("record %+v", r)
		}
	})
}

// TestNarrowOnceMatchesEngine checks that narrowOnce gives the decision of
// the engine for a host that a network rule allows, so that the copy of
// the match does not drift from the engine.
func TestNarrowOnceMatchesEngine(t *testing.T) {
	e, rules := narrowEngine(t)
	for _, method := range []string{"GET", "HEAD", "POST", "PUT", "DELETE", "get", "OPTIONS"} {
		for _, p := range []string{"/", "/a", "/a/b", "/a/b/c", "/a/x.json", "/b", "/b/1/2/3", "/c", "/c/", "/C",
			"/up/x", "/up/1/2/x", "/up/x/y", "/a/../c", "/a/%2e%2e/c", "/b\\x", "/a/b?q=1", "", "*", "/%41", "//a/b", "/a/b/"} {
			checkNarrow(t, e, rules, method, p)
		}
	}
}

func FuzzNarrowOnce(f *testing.F) {
	e, rules := narrowEngine(f)
	f.Add("GET", "/a/b")
	f.Add("POST", "/up/1/x")
	f.Add("GET", "/a/%2e%2e/up")
	f.Add("GET", "/b\\..\\c")
	f.Fuzz(func(t *testing.T, method, p string) {
		checkNarrow(t, e, rules, method, p)
	})
}

func narrowEngine(t testing.TB) (*policy.Engine, []policy.Rule) {
	dir := t.TempDir()
	const pol = `default: deny-all
rules:
  - allow: network
    hosts: ["net.example"]
  - allow: http
    id: h1
    hosts: ["net.example", "ask.example"]
    methods: [GET, HEAD]
    paths: ["/a/*", "/b/**", "/c", "/*.json"]
  - allow: http
    id: h2
    hosts: ["*.example"]
    methods: [POST]
    paths: ["/up/**/x"]
  - allow: http
    id: h3
    hosts: ["net.example:443", "ask.example:443"]
    methods: [ANY]
    paths: ["/A/**"]
`
	path := dir + "/policy.yaml"
	if err := os.WriteFile(path, []byte(pol), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := policy.NewEngine(policy.Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	return e, e.Rules("s", true)
}

func checkNarrow(t testing.TB, e *policy.Engine, rules []policy.Rule, method, p string) {
	t.Helper()
	want := e.Decide(context.Background(), policy.Request{Sandbox: "s", Host: "net.example", Port: 443, Method: method, Path: p, Phase: policy.PhaseHTTP})
	got := narrowOnce(rules, policy.Request{Sandbox: "s", Host: "ask.example", Port: 443, Method: method, Path: p, Phase: policy.PhaseHTTP},
		policy.Decision{Action: policy.Allow, RuleID: policy.RuleApprovalOnce})
	if (want.Action == policy.Allow) != (got.Action == policy.Allow) || !got.HTTPRules {
		t.Fatalf("%s %q: engine %s (%s), narrowOnce %s (%s)", method, p, want.Action, want.RuleID, got.Action, got.RuleID)
	}
	if got.Action != policy.Allow && got.RuleID != policy.RuleHTTPNarrowed {
		t.Fatalf("%s %q: rule %s", method, p, got.RuleID)
	}
}

// testProxy is an upstream proxy for tests. Like the default Squid
// configuration, it refuses CONNECT to ports other than 443. It resolves
// names with the resolver of the harness, or with resolve when set.
type testProxy struct {
	h       *harness
	resolve func(name string) string
	mu      sync.Mutex
	seen    []string
	auths   []string
}

func startTestProxy(t *testing.T, h *harness) *testProxy {
	p := &testProxy{h: h}
	srv := &http.Server{Handler: p, ErrorLog: log.New(io.Discard, "", 0)}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { srv.Close() })
	h.mu.Lock()
	h.proxy = &url.URL{Scheme: "http", User: url.UserPassword("user", "pass"), Host: ln.Addr().String()}
	h.mu.Unlock()
	return p
}

// startTestProxyTLS starts the test proxy behind TLS, as an https://
// upstream proxy.
func startTestProxyTLS(t *testing.T, h *harness) *testProxy {
	p := &testProxy{h: h}
	cfg, err := h.upCA.ServerConfig("127.0.0.1", false)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: p, ErrorLog: log.New(io.Discard, "", 0), TLSConfig: cfg}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { srv.Close() })
	h.mu.Lock()
	h.proxy = &url.URL{Scheme: "https", User: url.UserPassword("user", "pass"), Host: ln.Addr().String()}
	h.mu.Unlock()
	return p
}

func (p *testProxy) saw() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.seen...)
}

// local finds the test server for "host:port".
func (p *testProxy) local(hostPort string) (string, bool) {
	host, port, err := net.SplitHostPort(hostPort)
	if err != nil {
		// An absolute-form URL with no port is for port 80.
		host, port = hostPort, "80"
	}
	if _, err := netip.ParseAddr(host); err != nil {
		ip := ""
		if p.resolve != nil {
			ip = p.resolve(host)
		} else if addrs, err := p.h.res.LookupNetIP(context.Background(), "ip4", host); err == nil && len(addrs) > 0 {
			ip = addrs[0].String()
		}
		if ip == "" {
			return "", false
		}
		host = ip
	}
	p.h.mu.Lock()
	defer p.h.mu.Unlock()
	l, ok := p.h.routes[net.JoinHostPort(host, port)]
	return l, ok
}

func (p *testProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target := r.URL.String()
	if r.Method == http.MethodConnect {
		target = r.Host
	}
	p.mu.Lock()
	p.seen = append(p.seen, r.Method+" "+target)
	p.auths = append(p.auths, r.Header.Get("Proxy-Authorization"))
	p.mu.Unlock()
	if r.Method != http.MethodConnect {
		local, ok := p.local(r.URL.Host)
		if !ok {
			http.Error(w, "no route", http.StatusBadGateway)
			return
		}
		out, _ := http.NewRequest(r.Method, "http://"+local+r.URL.RequestURI(), r.Body)
		out.Host = r.Host
		resp, err := http.DefaultTransport.RoundTrip(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	if _, port, _ := net.SplitHostPort(r.Host); port != "443" {
		http.Error(w, "CONNECT only to 443", http.StatusForbidden)
		return
	}
	local, ok := p.local(r.Host)
	if !ok {
		http.Error(w, "no route", http.StatusBadGateway)
		return
	}
	upc, err := net.Dial("tcp", local)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.WriteHeader(200)
	conn, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		upc.Close()
		return
	}
	go func() { _, _ = io.Copy(upc, brw); upc.(*net.TCPConn).CloseWrite() }()
	_, _ = io.Copy(conn, upc)
	conn.Close()
}

// TestUpstreamProxyChecks checks that the upstream proxy gets only names
// and addresses that the gateway checked (review finding: with a failed
// lookup, the proxy could reach private addresses).
func TestUpstreamProxyChecks(t *testing.T) {
	h := newHarness(t, "default: allow-all\n", func(h *harness, o *Options) {
		o.UpstreamProxy = func(u *url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.route("127.0.0.1:443", h.routes[ipAllowed+":443"])
	p := startTestProxy(t, h)

	// The host cannot resolve the name: nothing goes to the proxy.
	conn := h.open("192.168.127.1:3128")
	resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT rebind.attacker.example:443 HTTP/1.1\r\nHost: rebind.attacker.example:443\r\n\r\n")
	if resp.StatusCode == 200 || len(p.saw()) != 0 {
		t.Fatalf("unresolvable name: %d, proxy saw %v", resp.StatusCode, p.saw())
	}
	// The name resolves to a public address on the host: the proxy gets
	// the name, so that its own rules for names apply. The proxy resolves
	// the name again; a DNS answer that changes between the two lookups is
	// a residual risk (docs/security.md).
	conn, br := connectTunnel(t, h, "allowed.example:443")
	tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: "allowed.example", RootCAs: h.roots})
	if err := tc.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	tc.Close()
	if saw := p.saw(); len(saw) != 1 || saw[0] != "CONNECT allowed.example:443" {
		t.Fatalf("proxy saw %v", saw)
	}
	// A name that resolves to a private address on the host is refused.
	h.res.set("private.example", "10.0.0.7")
	conn = h.open("192.168.127.1:3128")
	resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT private.example:443 HTTP/1.1\r\nHost: private.example:443\r\n\r\n")
	if resp.StatusCode != 403 || !strings.Contains(body, policy.RulePrivateAddress) || len(p.saw()) != 1 {
		t.Fatalf("private: %d %q, proxy saw %v", resp.StatusCode, body, p.saw())
	}
}

// TestUpstreamProxyPlainHTTP checks that plain HTTP goes to the upstream
// proxy as an absolute-form request, not as CONNECT to port 80, which
// common proxies refuse (review finding).
func TestUpstreamProxyPlainHTTP(t *testing.T) {
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.UpstreamProxy = func(u *url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	p := startTestProxy(t, h)
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:pass"))

	// Transparent and forward plain HTTP.
	conn := h.open(ipPlain + ":80")
	resp, body := rawRequest(t, conn, bufio.NewReader(conn), "GET /x HTTP/1.1\r\nHost: plain.example\r\n\r\n")
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/x host=plain.example") {
		t.Fatalf("transparent: %d %q", resp.StatusCode, body)
	}
	resp, body = get(t, h.proxyClient(), "GET", "http://plain.example/y", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/y") {
		t.Fatalf("forward: %d %q", resp.StatusCode, body)
	}
	saw := p.saw()
	if len(saw) != 2 || saw[0] != "GET http://plain.example/x" || saw[1] != "GET http://plain.example/y" {
		t.Fatalf("proxy saw %v", saw)
	}
	p.mu.Lock()
	if p.auths[0] != want {
		t.Errorf("Proxy-Authorization %q", p.auths[0])
	}
	p.mu.Unlock()
	if h.dialed(ipPlain + ":80") {
		t.Fatal("the gateway dialled the upstream directly")
	}
	r := h.waitRecord("proxied plain", func(r audit.Record) bool { return r.Path == "/x" })
	if r.Decision != "allow" || r.Status != 200 || r.IP == "127.0.0.1" {
		t.Fatalf("record %+v", r)
	}

	// A name that the host cannot resolve, or that resolves to a private
	// address, never goes to the proxy.
	h.res.set("rebind.example", "127.0.0.1")
	for _, name := range []string{"allowed.example", "rebind.example"} {
		conn = h.open(ipPlain + ":80")
		resp, _ = rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: "+name+"\r\n\r\n")
		if resp.StatusCode == 200 || len(p.saw()) != 2 {
			t.Fatalf("%s: %d, proxy saw %v", name, resp.StatusCode, p.saw())
		}
	}
}

// TestUpstreamProxyHTTPS checks TLS, plain HTTP and the address checks
// through an https:// upstream proxy.
func TestUpstreamProxyHTTPS(t *testing.T) {
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.UpstreamProxy = func(u *url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	h.res.set("rebind.example", "127.0.0.1")
	p := startTestProxyTLS(t, h)
	resp, body := get(t, h.client(false), "GET", "https://allowed.example/t", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/t") || !signedBy(resp, h.upRoots) {
		t.Fatalf("TLS: %d %q", resp.StatusCode, body)
	}
	resp, body = get(t, h.client(false), "GET", "http://plain.example/p", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/p") {
		t.Fatalf("plain: %d %q", resp.StatusCode, body)
	}
	conn := h.open("192.168.127.1:3128")
	resp, _ = rawRequest(t, conn, bufio.NewReader(conn), "CONNECT rebind.example:443 HTTP/1.1\r\nHost: rebind.example:443\r\n\r\n")
	if resp.StatusCode != 403 {
		t.Fatalf("rebind: %d", resp.StatusCode)
	}
	saw := p.saw()
	if len(saw) != 2 || saw[0] != "CONNECT allowed.example:443" || saw[1] != "GET http://plain.example/p" {
		t.Fatalf("proxy saw %v", saw)
	}
	if h.dialed(ipAllowed+":443") || h.dialed(ipPlain+":80") {
		t.Fatal("the gateway dialled an upstream directly")
	}
}

// TestRecordIPWithProxyFunc checks the record IP when the daemon gives an
// UpstreamProxy function that returns no proxy (review finding: HTTP
// records had no IP address).
func TestRecordIPWithProxyFunc(t *testing.T) {
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.UpstreamProxy = func(u *url.URL) (*url.URL, error) { return nil, nil }
	})
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	h.upstreamTLS(ipRules, http.HandlerFunc(echo), "rules.example")
	c := h.proxyClient()
	if resp, body := get(t, c, "GET", "http://plain.example/f", nil, nil); resp.StatusCode != 200 {
		t.Fatalf("forward: %d %s", resp.StatusCode, body)
	}
	if resp, body := get(t, c, "GET", "https://rules.example/i", nil, nil); resp.StatusCode != 200 || !signedBy(resp, h.gwRoots) {
		t.Fatalf("intercepted: %d %s", resp.StatusCode, body)
	}
	for _, p := range []string{"/f", "/i"} {
		r := h.waitRecord("record "+p, func(r audit.Record) bool { return r.Path == p })
		if r.IP != "127.0.0.1" {
			t.Fatalf("record %+v", r)
		}
	}
}

// TestUpstreamLimit checks the upstream connection limit of a sandbox and
// the limits of the transport of one guest connection (review finding:
// one sandbox could use all file descriptors of the daemon).
func TestUpstreamLimit(t *testing.T) {
	old := upstreamLimit
	upstreamLimit = 2
	defer func() { upstreamLimit = old }()
	h := newHarness(t, testPolicy)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	h.route(ipSSH+":22", ln.Addr().String())
	h.res.set("ssh.example", ipSSH)
	if _, ok := h.guestLookup("ssh.example"); !ok {
		t.Fatal("lookup")
	}
	echoConn := func() (net.Conn, bool) {
		conn := h.open(ipSSH + ":22")
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = io.WriteString(conn, "SSH-2.0-x\r\n")
		buf := make([]byte, 11)
		_, err := io.ReadFull(conn, buf)
		return conn, err == nil
	}
	a, ok1 := echoConn()
	b, ok2 := echoConn()
	if !ok1 || !ok2 {
		t.Fatal("the first connections failed")
	}
	if _, ok := echoConn(); ok {
		t.Fatal("a connection over the upstream limit was open")
	}
	h.waitRecord("upstream limit", func(r audit.Record) bool {
		return r.RuleID == ruleStreamLimit && r.Decision == "deny" && strings.Contains(r.Reason, "upstream")
	})
	a.Close()
	b.Close()
	st := h.gw.impl.state(h.sb.ID)
	deadline := time.Now().Add(5 * time.Second)
	for st.upstreams.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := st.upstreams.Load(); n != 0 {
		t.Fatalf("%d upstream connections after close", n)
	}
	if c, ok := echoConn(); !ok {
		t.Fatal("no connection after the others closed")
	} else {
		c.Close()
	}
}

func TestTransportFanout(t *testing.T) {
	h := newHarness(t, "default: allow-all\n")
	var open atomic.Int32
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }),
		ConnState: func(c net.Conn, s http.ConnState) {
			switch s {
			case http.StateNew:
				open.Add(1)
			case http.StateClosed, http.StateHijacked:
				open.Add(-1)
			}
		}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()
	h.route("34.100.0.77:80", ln.Addr().String())
	for i := 0; i < 50; i++ {
		h.res.set(fmt.Sprintf("n%d.fan.example", i), "34.100.0.77")
	}
	conn := h.open("34.100.0.77:80")
	br := bufio.NewReader(conn)
	for i := 0; i < 50; i++ {
		resp, _ := rawRequest(t, conn, br, fmt.Sprintf("GET / HTTP/1.1\r\nHost: n%d.fan.example\r\n\r\n", i))
		if resp.StatusCode != 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for open.Load() > maxIdleConns+1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := open.Load(); n > maxIdleConns+1 {
		t.Fatalf("one guest connection holds %d upstream connections", n)
	}
}

// TestStreamLimitCount checks that each closed stream is counted in a
// record (review finding: the count of the last second was lost).
func TestStreamLimitCount(t *testing.T) {
	old, oldGap := streamLimit, dropGap
	streamLimit, dropGap = 1, time.Second
	defer func() { streamLimit, dropGap = old, oldGap }()
	h := newHarness(t, testPolicy)
	h.open(ipSSH + ":22") // waits in the sniffer
	h.waitStreams(1)
	for i := 0; i < 5; i++ {
		dst := ipSSH + ":22"
		if i == 4 {
			dst = ipAllowed + ":443"
		}
		c := h.open(dst)
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		_, _ = c.Read(make([]byte, 1))
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		total := 0
		for _, r := range h.records(func(r audit.Record) bool { return r.RuleID == ruleStreamLimit }) {
			var n int
			if _, err := fmt.Sscanf(r.Reason[strings.Index(r.Reason, "closed "):], "closed %d", &n); err != nil {
				t.Fatalf("reason %q", r.Reason)
			}
			total += n
			// The first record is for one stream, and the next one for the
			// others: they have more than one destination.
			switch {
			case n == 1 && (r.Count != 0 || r.IP != ipSSH):
				t.Fatalf("record %+v", r)
			case n > 1 && (r.Count != n || r.Since.IsZero()):
				t.Fatalf("summary %+v", r)
			case n == 4 && (r.Host != audit.ManyHosts || r.IP != "" || r.Port != 0):
				t.Fatalf("summary %+v", r)
			}
		}
		if total == 5 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the records count %d closed streams, not 5", total)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestConnectSNIInterceptByName checks that, when the SNI names another
// host than CONNECT, only the SNI host tells if TLS is decrypted, and the
// stream goes to the SNI host (review finding).
func TestConnectSNIInterceptByName(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(echo), "api.anthropic.com")
	h.upstreamTLS(ipRules, http.HandlerFunc(echo), "rules.example")
	// CONNECT to a bound host, TLS for a host with no binding and no HTTP
	// rule: end to end, to the SNI host.
	conn, br := connectTunnel(t, h, "api.anthropic.com:443")
	tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: "allowed.example", RootCAs: h.upRoots})
	if err := tc.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	tc.Close()
	if !h.dialed(ipAllowed + ":443") {
		t.Fatalf("the stream did not go to the SNI host: %v", h.dials)
	}
	// CONNECT to a host with no rules, TLS for a host with HTTP rules:
	// decrypted, and the rules of the SNI host apply.
	conn, br = connectTunnel(t, h, "allowed.example:443")
	tc = tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: "rules.example", RootCAs: h.gwRoots})
	if err := tc.Handshake(); err != nil {
		t.Fatalf("handshake with the gateway: %v", err)
	}
	resp, body := rawRequest(t, tc, bufio.NewReader(tc), "POST /w HTTP/1.1\r\nHost: rules.example\r\nContent-Length: 0\r\n\r\n")
	if resp.StatusCode != 403 || !strings.Contains(body, policy.RuleHTTPNarrowed) {
		t.Fatalf("POST: %d %q", resp.StatusCode, body)
	}
}

// TestUpgradeChecks checks that a protocol upgrade cannot turn a
// connection into a stream with no checks of each request (review
// finding).
func TestUpgradeChecks(t *testing.T) {
	h := newHarness(t, testPolicy)
	var seen sync.Map
	h.upstreamHTTP(ipRules, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store(r.URL.Path, r.Header.Get("Upgrade"))
		if r.Header.Get("Upgrade") != "" {
			w.Header().Set("Connection", "Upgrade")
			w.Header().Set("Upgrade", r.Header.Get("Upgrade"))
			w.WriteHeader(http.StatusSwitchingProtocols)
			conn, brw, err := http.NewResponseController(w).Hijack()
			if err == nil {
				defer conn.Close()
				_, _ = io.Copy(io.Discard, brw)
			}
			return
		}
		fmt.Fprint(w, "plain")
	}), "rules.example", "plain.example")
	for _, c := range []struct {
		host, path, upgrade string
		kept                bool
	}{
		{"rules.example", "/h2c", "h2c", false},
		{"rules.example", "/other", "foo/1", false},
		{"plain.example", "/h2c-plain", "h2c", false},
		{"plain.example", "/foo-plain", "foo/1", true},
	} {
		conn := h.open(ipRules + ":80")
		resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "GET "+c.path+" HTTP/1.1\r\nHost: "+c.host+"\r\nConnection: Upgrade\r\nUpgrade: "+c.upgrade+"\r\n\r\n")
		v, _ := seen.Load(c.path)
		if got := v != ""; got != c.kept {
			t.Fatalf("%s %s: the upstream saw Upgrade %q", c.host, c.upgrade, v)
		}
		if !c.kept && resp.StatusCode != 200 {
			t.Fatalf("%s %s: status %d", c.host, c.upgrade, resp.StatusCode)
		}
	}
}

// TestRecordsComplete checks records that missed fields (review finding).
func TestRecordsComplete(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipGitHubAPI, http.HandlerFunc(echo), "api.github.com")
	conn := h.open("192.168.127.1:3128")
	resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT example.com HTTP/1.1\r\nHost: example.com\r\n\r\n")
	if resp.StatusCode != 400 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	r := h.waitRecord("bad authority", func(r audit.Record) bool {
		return r.PathType == audit.PathForward && r.RuleID == policy.RuleInvalidRequest && r.Method == "CONNECT"
	})
	if r.Status != 400 || r.Decision != "deny" || r.Host != "example.com" {
		t.Fatalf("record %+v", r)
	}
	ph := placeholder(h.sb, "anthropic")
	body := strings.Repeat("x", 50) + ph
	resp, _ = get(t, h.client(false), "POST", "https://api.github.com/gists", strings.NewReader(body), nil)
	if resp.StatusCode != 403 {
		t.Fatalf("misuse: %d", resp.StatusCode)
	}
	r = h.waitRecord("misuse", func(r audit.Record) bool { return r.Kind == audit.KindCredentialMisuse })
	if r.Status != 403 || r.Method != "POST" || r.Path != "/gists" || r.BytesReceived == 0 {
		t.Fatalf("misuse record %+v", r)
	}
}

// TestDNSLoopbackRule checks a name that resolves to a loopback address of
// the host. With no IP rule for the address, the guest gets no address. With
// a rule, it gets a placeholder address, because the loopback address in the
// guest is the guest itself, and a connection goes to the address of the
// host.
func TestDNSLoopbackRule(t *testing.T) {
	const pol = `default: deny-all
rules:
  - allow: network
    hosts: ["local.example", "closed.example", "mixed.example", "10.0.0.5", "127.0.0.2:80"]
`
	h := newHarness(t, pol)
	h.upstreamHTTP("127.0.0.2", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok host="+r.Host) }), "local.example")
	h.res.set("closed.example", "127.0.0.3")
	h.res.set("mixed.example", "127.0.0.2", "10.0.0.5")

	if ip, ok := h.guestLookup("closed.example"); ok {
		t.Fatalf("closed.example: %q, want no address", ip)
	}
	if ip, _ := h.guestLookup("mixed.example"); ip != "10.0.0.5" {
		t.Fatalf("mixed.example: %q, want the address that the guest can use", ip)
	}
	ip, ok := h.guestLookup("local.example")
	if !ok || !placeholderPrefix.Contains(netip.MustParseAddr(ip)) {
		t.Fatalf("local.example: %q %v, want a placeholder address", ip, ok)
	}
	r := h.waitRecord("the placeholder", func(r audit.Record) bool { return r.PathType == audit.PathDNS && r.Host == "local.example" })
	if r.Decision != "allow" || r.IP != ip || !strings.Contains(r.Reason, "127.0.0.2") {
		t.Fatalf("record %+v", r)
	}
	conn := h.open(ip + ":80")
	resp, body := rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: local.example\r\n\r\n")
	if resp.StatusCode != 200 || body != "ok host=local.example" || !h.dialed("127.0.0.2:80") {
		t.Fatalf("%d %q, dials %v", resp.StatusCode, body, h.dials)
	}
	// The rule opens only port 80, and the gateway checks the address again
	// when the name leads to another one.
	conn = h.open(ip + ":8080")
	resp, body = rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: local.example:8080\r\n\r\n")
	if resp.StatusCode != 403 || !strings.Contains(body, policy.RulePrivateAddress) {
		t.Fatalf("port 8080: %d %q", resp.StatusCode, body)
	}
	h.res.set("local.example", "127.0.0.3")
	conn = h.open(ip + ":80")
	resp, body = rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: local.example\r\n\r\n")
	if resp.StatusCode != 403 || !strings.Contains(body, policy.RulePrivateAddress) {
		t.Fatalf("another loopback address: %d %q", resp.StatusCode, body)
	}
}

// TestDNSLocalhost checks the rule of a refused loopback name (review
// finding: the record named the default-deny preset).
func TestDNSLocalhost(t *testing.T) {
	for _, pol := range []string{testPolicy, "default: allow-all\n"} {
		h := newHarness(t, pol)
		for _, name := range []string{"localhost", "a.localhost"} {
			for _, qt := range []uint16{dns.TypeA, dns.TypeAAAA} {
				if ans := h.query(question(name, qt), "udp"); ans.Rcode != dns.RcodeNameError {
					t.Fatalf("%s %d: %v", name, qt, ans)
				}
			}
			r := h.waitRecord("localhost", func(r audit.Record) bool { return r.Host == name })
			if r.RuleID != policy.RulePrivateAddress || r.Decision != "deny" || !strings.Contains(r.Reason, "loopback") {
				t.Fatalf("record %+v", r)
			}
		}
		// AAAA for other refused names: NXDOMAIN too.
		if ans := h.query(question("denied.example", dns.TypeAAAA), "udp"); ans.Rcode != dns.RcodeNameError && pol == testPolicy {
			t.Fatalf("AAAA denied: %v", ans)
		}
	}
}

// setAuditLimits sets the limits of the audit records for one test. Call it
// before newHarness.
func setAuditLimits(t *testing.T, repeats int, rate, burst float64) {
	old := auditLimits
	auditLimits = audit.Limits{Repeats: repeats, Window: 500 * time.Millisecond, Rate: rate, Burst: burst}
	t.Cleanup(func() { auditLimits = old })
}

// countRecords returns the number of full records, and the number of records
// that the summaries stand for.
func countRecords(recs []audit.Record) (written, summarised int) {
	for _, r := range recs {
		if r.Count > 0 {
			summarised += r.Count
		} else {
			written++
		}
	}
	return written, summarised
}

// waitCounted waits until the records that match stand for n connections or
// queries, and returns the number of full records.
func waitCounted(t *testing.T, h *harness, n int, match func(audit.Record) bool) int {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		written, summarised := countRecords(h.records(match))
		if written+summarised == n {
			return written
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d records and %d in summaries, want %d", written, summarised, n)
		}
	}
}

// TestAuditRateLimit checks that a flood of DNS queries does not flood
// the audit log, and that a summary counts the records that the gateway
// did not write (review finding).
func TestAuditRateLimit(t *testing.T) {
	// The limiter gets no new tokens, and the window does not end: a busy
	// computer can need seconds for the queries. The read of the log writes
	// the summary.
	setAuditLimits(t, 10, 0, 5)
	auditLimits.Window = time.Hour
	h := newHarness(t, testPolicy)
	for i := 0; i < 40; i++ {
		h.query(question(fmt.Sprintf("n%d.flood.example", i), dns.TypeA), "udp")
	}
	r := h.waitRecord("summary", func(r audit.Record) bool { return r.Count > 0 })
	if r.PathType != audit.PathDNS || r.Decision != "deny" || r.RuleID != policy.RulePresetDefault || r.Host != audit.ManyHosts {
		t.Fatalf("summary %+v", r)
	}
	isDNS := func(r audit.Record) bool { return r.PathType == audit.PathDNS }
	if n := waitCounted(t, h, 40, isDNS); n > 5 {
		t.Fatalf("%d full records", n)
	}
	// Allowed connections are never limited.
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	conn := h.open(ipPlain + ":80")
	if resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "GET /after HTTP/1.1\r\nHost: plain.example\r\n\r\n"); resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	h.waitRecord("allowed after flood", func(r audit.Record) bool { return r.Path == "/after" && r.Decision == "allow" })
}

// TestAuditRepeats checks that the same query again and again gives some full
// records, and one summary for this name.
func TestAuditRepeats(t *testing.T) {
	// All queries are in one window, also on a busy computer.
	setAuditLimits(t, 3, 1, 100)
	auditLimits.Window = time.Hour
	h := newHarness(t, testPolicy)
	for range 20 {
		h.query(question("again.example", dns.TypeA), "udp")
	}
	again := func(r audit.Record) bool { return r.Host == "again.example" }
	r := h.waitRecord("repeats", func(r audit.Record) bool { return again(r) && r.Count > 0 })
	if r.Decision != "deny" || !strings.Contains(r.Reason, " like this in the last ") || !strings.Contains(r.Reason, "no allow rule can match") {
		t.Fatalf("summary %+v", r)
	}
	waitCounted(t, h, 20, again)
}

// TestUpstreamLimitRecords checks that the connections over the upstream
// connection limit do not flood the audit log.
func TestUpstreamLimitRecords(t *testing.T) {
	// All connections are in one window, also on a busy computer.
	setAuditLimits(t, 5, 1, 100)
	auditLimits.Window = time.Hour
	oldLimit := upstreamLimit
	upstreamLimit = 0
	defer func() { upstreamLimit = oldLimit }()
	h := newHarness(t, testPolicy)
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	c := h.proxyClient()
	for i := range 40 {
		if resp, _ := get(t, c, "GET", fmt.Sprintf("http://plain.example/%d", i), nil, nil); resp.StatusCode == 200 {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	h.waitRecord("summary", func(r audit.Record) bool {
		return r.RuleID == ruleStreamLimit && r.Host == "plain.example" && r.Count > 0
	})
	if n := len(h.records(func(r audit.Record) bool { return r.RuleID == ruleStreamLimit })); n > 15 {
		t.Fatalf("%d records", n)
	}
}

// TestScrubInformational checks that 1xx answers of a bound host do not
// give the real secret to the guest (review finding).
func TestScrubInformational(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", "</a>; key="+r.Header.Get("X-Api-Key"))
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		fmt.Fprint(w, "done")
	}), "api.anthropic.com")
	ph := placeholder(h.sb, "anthropic")
	var hints []string
	var mu sync.Mutex
	trace := &httptrace.ClientTrace{Got1xxResponse: func(code int, hdr textproto.MIMEHeader) error {
		mu.Lock()
		hints = append(hints, hdr.Get("Link"))
		mu.Unlock()
		return nil
	}}
	req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(context.Background(), trace), "GET", "https://api.anthropic.com/v1/x", nil)
	req.Header.Set("X-Api-Key", ph)
	resp, err := h.client(false).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(hints) != 1 || strings.Contains(hints[0], realAnthropic) || !strings.Contains(hints[0], ph) {
		t.Fatalf("1xx headers %q", hints)
	}
}
