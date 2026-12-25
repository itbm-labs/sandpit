package gateway

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

const (
	ipDB    = "34.100.0.60"
	ipOther = "34.100.0.61"
)

const serverFirstPolicy = `default: deny-all
rules:
  - allow: network
    id: db
    hosts: ["db.example:3306", "closed.example:25", "allowed.example", "plain.example", "rules.example", "rules.example:8080"]
  - allow: http
    id: rules-get
    hosts: ["rules.example", "rules.example:8080"]
    methods: [GET]
`

// longSniff makes the waits for the bytes of the guest longer than each test,
// so that a connection that waits for them fails the test.
func longSniff(t *testing.T) {
	oldSniff, oldFirst := sniffTimeout, firstByteTimeout
	sniffTimeout, firstByteTimeout = time.Minute, time.Minute
	t.Cleanup(func() { sniffTimeout, firstByteTimeout = oldSniff, oldFirst })
}

// banner sends a line as soon as a client connects, then an echo.
func banner(c *net.TCPConn) {
	_, _ = io.WriteString(c, "5.7.44 ready\r\n")
	_, _ = io.Copy(c, c)
}

// TestServerSpeaksFirst checks that a connection to a server that speaks
// first does not wait for the sniff time (MySQL, SMTP, FTP).
func TestServerSpeaksFirst(t *testing.T) {
	longSniff(t)
	h := newHarness(t, serverFirstPolicy)
	rawServer(t, h, ipDB+":3306", banner)
	h.res.set("db.example", ipDB)
	if _, ok := h.guestLookup("db.example"); !ok {
		t.Fatal("lookup")
	}
	check := func(t *testing.T, conn net.Conn, br *bufio.Reader) {
		t.Helper()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		if line, err := br.ReadString('\n'); err != nil || line != "5.7.44 ready\r\n" {
			t.Fatalf("banner %q %v", line, err)
		}
		_, _ = io.WriteString(conn, "login\n")
		if line, err := br.ReadString('\n'); err != nil || line != "login\n" {
			t.Fatalf("echo %q %v", line, err)
		}
		_ = conn.Close()
	}
	t.Run("transparent", func(t *testing.T) {
		conn := h.open(ipDB + ":3306")
		check(t, conn, bufio.NewReader(conn))
		h.waitRecord("db", func(r audit.Record) bool {
			return r.PathType == audit.PathTCP && r.Host == "db.example" && r.Port == 3306 && r.Decision == "allow" &&
				r.RuleID == "db" && r.BytesSent == 6 && r.BytesReceived == 20
		})
	})
	t.Run("connect", func(t *testing.T) {
		conn, br := connectTunnel(t, h, "db.example:3306")
		check(t, conn, br)
		h.waitRecord("db", func(r audit.Record) bool {
			return r.PathType == audit.PathForward && r.Host == "db.example" && r.Decision == "allow" && r.BytesReceived == 20
		})
	})
	t.Run("server closes", func(t *testing.T) {
		rawServer(t, h, ipOther+":25", func(*net.TCPConn) {})
		h.res.set("closed.example", ipOther)
		if _, ok := h.guestLookup("closed.example"); !ok {
			t.Fatal("lookup")
		}
		conn := h.open(ipOther + ":25")
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		if b, err := io.ReadAll(conn); err != nil || len(b) > 0 {
			t.Fatalf("%q %v", b, err)
		}
	})
}

// TestSilentGuestPolicy checks that the early dial for a silent guest does
// not make the policy check weaker: the gateway dials only a destination
// that the policy allows with no question, and the name that the guest
// sends later still decides.
func TestSilentGuestPolicy(t *testing.T) {
	h := newHarness(t, serverFirstPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	h.upstreamTLS(ipRules, http.HandlerFunc(echo), "rules.example")
	h.upstreamHTTP(ipAsk, http.HandlerFunc(echo), "ask.example")
	for _, name := range []string{"allowed.example", "plain.example", "rules.example"} {
		if _, ok := h.guestLookup(name); !ok {
			t.Fatalf("lookup %s", name)
		}
	}
	// The guest is silent for longer than speakWait, but not for the sniff
	// time.
	const pause = 600 * time.Millisecond
	// silent opens a connection, and waits for the early dial. On a busy
	// computer, the dial can come after the pause.
	silent := func(t *testing.T, addr string) net.Conn {
		n := h.dialCount(addr)
		conn := h.open(addr)
		time.Sleep(pause)
		waittest.Until(t, "the early dial", func() bool { return h.dialCount(addr) > n })
		if got := h.dialCount(addr); got != n+1 {
			t.Fatalf("%d upstream connections before the first bytes", got-n)
		}
		return conn
	}

	t.Run("denied and rules", func(t *testing.T) {
		h.open(ipDB + ":3306")
		h.open(ipRules + ":443")
		time.Sleep(pause)
		if h.dialed(ipDB+":3306") || h.dialed(ipRules+":443") {
			t.Fatal("the gateway dialled a destination before the check of the first bytes")
		}
	})
	t.Run("ask", func(t *testing.T) {
		h.approvalOn.Store(true)
		defer h.approvalOn.Store(false)
		prompts := answerer(t, h, func(approvals.Pending) approvals.Answer {
			return approvals.Answer{Decision: policy.Deny, Scope: approvals.ScopeOnce}
		})
		h.open(ipAsk + ":80")
		time.Sleep(pause)
		if h.dialed(ipAsk+":80") || prompts.Load() != 0 {
			t.Fatalf("dialled or asked for a silent guest: %d prompts", prompts.Load())
		}
	})
	t.Run("late TLS", func(t *testing.T) {
		conn := silent(t, ipAllowed+":443")
		tc := tls.Client(conn, &tls.Config{ServerName: "allowed.example", RootCAs: h.upRoots})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err != nil {
			t.Fatal(err)
		}
		_ = tc.Close()
		if n := h.dialCount(ipAllowed + ":443"); n != 1 {
			t.Errorf("the gateway dialled again: %d connections", n)
		}
		h.waitRecord("late TLS", func(r audit.Record) bool {
			return r.PathType == audit.PathTransparent && r.Host == "allowed.example" && r.Decision == "allow" && r.BytesReceived > 0
		})
	})
	t.Run("late TLS for a denied name", func(t *testing.T) {
		conn := silent(t, ipAllowed+":443")
		tc := tls.Client(conn, &tls.Config{ServerName: "denied.example", RootCAs: h.upRoots})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err == nil {
			t.Fatal("a late ClientHello for a denied name reached the server")
		}
		h.waitRecord("denied", func(r audit.Record) bool {
			return r.PathType == audit.PathTransparent && r.Host == "denied.example" && r.Decision == "deny"
		})
		h.waitRecord("unused", func(r audit.Record) bool {
			return r.Host == "allowed.example" && r.BytesSent == 0 && strings.Contains(r.Reason, "TLS server name of the guest is denied.example")
		})
	})
	t.Run("late HTTP for a denied name", func(t *testing.T) {
		conn := silent(t, ipPlain+":80")
		resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: denied.example\r\n\r\n")
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status %d", resp.StatusCode)
		}
		h.waitRecord("unused", func(r audit.Record) bool {
			return r.Host == "plain.example" && r.BytesSent == 0 && strings.Contains(r.Reason, "HTTP host of the guest is denied.example")
		})
	})
	t.Run("late HTTP", func(t *testing.T) {
		conn := silent(t, ipPlain+":80")
		resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: plain.example\r\n\r\n")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
	})
}

// TestSlowGuest checks a guest that needs longer than sniffTimeout for its
// first bytes, for example on a loaded computer. The gateway checks the name
// in these bytes, as for a guest that sends them at once.
func TestSlowGuest(t *testing.T) {
	old := sniffTimeout
	sniffTimeout = 200 * time.Millisecond
	t.Cleanup(func() { sniffTimeout = old })
	const pause = time.Second
	h := newHarness(t, serverFirstPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	h.upstreamTLS(ipRules, http.HandlerFunc(echo), "rules.example")
	for _, name := range []string{"allowed.example", "plain.example", "rules.example"} {
		if _, ok := h.guestLookup(name); !ok {
			t.Fatalf("lookup %s", name)
		}
	}
	handshake := func(conn net.Conn, name string) error {
		roots := h.upRoots
		if name == "rules.example" {
			roots = h.roots // The gateway decrypts TLS.
		}
		tc := tls.Client(conn, &tls.Config{ServerName: name, RootCAs: roots})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		defer tc.Close()
		return tc.Handshake()
	}
	for _, c := range []struct {
		name, addr, sni string
		ok              bool
	}{
		{"TLS", ipAllowed + ":443", "allowed.example", true},
		{"TLS that the gateway decrypts", ipRules + ":443", "rules.example", true},
		{"TLS for a denied name", ipAllowed + ":443", "denied.example", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := h.open(c.addr)
			time.Sleep(pause)
			if err := handshake(conn, c.sni); (err == nil) != c.ok {
				t.Fatalf("handshake: %v", err)
			}
		})
		t.Run("CONNECT, "+c.name, func(t *testing.T) {
			target := "allowed.example:443"
			if c.sni == "rules.example" {
				target = "rules.example:443"
			}
			conn, br := connectTunnel(t, h, target)
			time.Sleep(pause)
			if err := handshake(&bufConn{Conn: conn, r: br}, c.sni); (err == nil) != c.ok {
				t.Fatalf("handshake: %v", err)
			}
		})
	}
	t.Run("HTTP", func(t *testing.T) {
		for host, status := range map[string]int{"plain.example": http.StatusOK, "denied.example": http.StatusForbidden} {
			conn := h.open(ipPlain + ":80")
			time.Sleep(pause)
			resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
			if resp.StatusCode != status {
				t.Errorf("status %d for %s", resp.StatusCode, host)
			}
		}
	})
	// With an HTTP rule, the raw path refuses the connection. So the gateway
	// waits as long as on port 80.
	t.Run("HTTP with a rule on another port", func(t *testing.T) {
		h.route(ipRules+":8080", h.upstreamHTTP(ipRules, http.HandlerFunc(echo)).Listener.Addr().String())
		const req = "GET / HTTP/1.1\r\nHost: rules.example:8080\r\n\r\n"
		conn := h.open(ipRules + ":8080")
		time.Sleep(pause)
		if resp, body := rawRequest(t, conn, bufio.NewReader(conn), req); resp.StatusCode != http.StatusOK {
			t.Errorf("transparent: status %d: %s", resp.StatusCode, body)
		}
		conn, br := connectTunnel(t, h, "rules.example:8080")
		time.Sleep(pause)
		if resp, body := rawRequest(t, conn, br, req); resp.StatusCode != http.StatusOK {
			t.Errorf("CONNECT: status %d: %s", resp.StatusCode, body)
		}
	})
	t.Run("another protocol", func(t *testing.T) {
		rawServer(t, h, ipDB+":3306", func(c *net.TCPConn) { _, _ = io.Copy(c, c) })
		h.res.set("db.example", ipDB)
		if _, ok := h.guestLookup("db.example"); !ok {
			t.Fatal("lookup")
		}
		conn := h.open(ipDB + ":3306")
		time.Sleep(pause)
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, "login\n")
		if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || line != "login\n" {
			t.Fatalf("echo %q %v", line, err)
		}
	})
	// No record tells of a request that is not valid.
	for _, r := range h.records(func(r audit.Record) bool { return r.RuleID == policy.RuleInvalidRequest }) {
		t.Errorf("record %+v", r)
	}
}

// TestLateGuardReason checks that the record of a stream that the guard
// stopped tells why the stream was raw.
func TestLateGuardReason(t *testing.T) {
	h := newHarness(t, serverFirstPolicy)
	rawServer(t, h, ipOther+":25", func(c *net.TCPConn) { _ = c.CloseWrite(); _, _ = io.Copy(io.Discard, c) })
	h.res.set("closed.example", ipOther)
	if _, ok := h.guestLookup("closed.example"); !ok {
		t.Fatal("lookup")
	}
	conn := h.open(ipOther + ":25")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("read: %v, want the end of the data", err)
	}
	_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: denied.example\r\n\r\n")
	h.waitRecord("late", func(r audit.Record) bool {
		return r.Host == "closed.example" && r.Decision == "deny" && r.RuleID == policy.RuleInvalidRequest &&
			strings.Contains(r.Reason, "because the server closed its side first")
	})
}

// TestSilentGuestFailedDial checks that the gateway uses the error of a
// failed early dial, and does not dial the same destination again: with a
// server that drops the packets, the guest would wait for two timeouts.
func TestSilentGuestFailedDial(t *testing.T) {
	const failed = "upstream dial failed"
	h := newHarness(t, serverFirstPolicy)
	// No server listens on these addresses, so the dial fails.
	h.res.set("allowed.example", ipAllowed)
	h.res.set("plain.example", ipPlain)
	h.res.set("db.example", ipDB)
	for _, name := range []string{"allowed.example", "plain.example", "db.example"} {
		if _, ok := h.guestLookup(name); !ok {
			t.Fatalf("lookup %s", name)
		}
	}
	const pause = 300 * time.Millisecond
	t.Run("TLS", func(t *testing.T) {
		conn := h.open(ipAllowed + ":443")
		time.Sleep(pause)
		tc := tls.Client(conn, &tls.Config{ServerName: "allowed.example", RootCAs: h.upRoots})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err == nil {
			t.Fatal("a handshake with no server")
		}
		h.waitRecord("TLS", func(r audit.Record) bool {
			return r.PathType == audit.PathTransparent && r.Host == "allowed.example" && strings.Contains(r.Reason, failed)
		})
		if n := h.dialCount(ipAllowed + ":443"); n != 1 {
			t.Errorf("%d dials, want 1", n)
		}
	})
	t.Run("HTTP", func(t *testing.T) {
		conn := h.open(ipPlain + ":80")
		time.Sleep(pause)
		br := bufio.NewReader(conn)
		for i, want := range []int{1, 2} {
			resp, _ := rawRequest(t, conn, br, "GET / HTTP/1.1\r\nHost: plain.example\r\n\r\n")
			if resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("status %d", resp.StatusCode)
			}
			// Only the first request gets the error of the early dial.
			if n := h.dialCount(ipPlain + ":80"); n != want {
				t.Errorf("%d dials after request %d, want %d", n, i+1, want)
			}
		}
		// The record of each request tells why it failed.
		h.waitRecord("HTTP", func(r audit.Record) bool {
			return r.Host == "plain.example" && r.Status == http.StatusBadGateway && strings.Contains(r.Reason, ". The request to the upstream server failed: ")
		})
	})
	t.Run("raw", func(t *testing.T) {
		conn := h.open(ipDB + ":3306")
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		if b, err := io.ReadAll(conn); err != nil || len(b) > 0 {
			t.Fatalf("%q %v", b, err)
		}
		h.waitRecord("raw", func(r audit.Record) bool {
			return r.PathType == audit.PathTCP && r.Host == "db.example" && strings.Contains(r.Reason, failed)
		})
		if n := h.dialCount(ipDB + ":3306"); n != 1 {
			t.Errorf("%d dials, want 1", n)
		}
	})
	t.Run("another name", func(t *testing.T) {
		// The error is only for the destination of the early dial.
		h.upstreamHTTP(ipAllowed, http.HandlerFunc(echo), "allowed.example")
		conn := h.open(ipPlain + ":80")
		time.Sleep(pause)
		resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: allowed.example\r\n\r\n")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status %d", resp.StatusCode)
		}
	})
}
