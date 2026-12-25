package gateway

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Public test addresses. policy.IsPrivate is false for them; the test
// dialer sends them to local test servers.
const (
	ipAnthropic = "34.100.0.1"
	ipGitHubAPI = "34.100.0.2"
	ipAllowed   = "34.100.0.10"
	ipPlain     = "34.100.0.12"
	ipRules     = "34.100.0.14"
	ipWS        = "34.100.0.15"
	ipByAddress = "34.100.0.20"
	ipSSH       = "34.100.0.21"
	ipAsk       = "34.100.0.50"
)

const testPolicy = `default: deny-all
rules:
  - allow: network
    id: main
    hosts: ["api.anthropic.com", "api.github.com", "github.com", "allowed.example", "plain.example",
            "rules.example", "ws.example", "rebind.example", "rebind2.example", "ssh.example:22", "mixed.example"]
  - allow: network
    id: by-ip
    hosts: ["34.100.0.20:443"]
  - allow: network
    id: intranet
    hosts: ["intranet.example", "10.9.0.0/16"]
  - allow: http
    id: rules-get
    hosts: ["rules.example", "ws.example"]
    methods: [GET]
  - deny: network
    id: deny-denied
    hosts: ["denied.example"]
  - allow: network
    id: host-8080
    hosts: ["host.sandpit.internal:8080"]
`

func echo(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("X-Echo-Key", r.Header.Get("X-Api-Key"))
	fmt.Fprintf(w, "method=%s path=%s host=%s key=%s auth=%s proto=%d body=%s",
		r.Method, r.URL.Path, r.Host, r.Header.Get("X-Api-Key"), r.Header.Get("Authorization"), r.ProtoMajor, body)
}

func TestBlockedPage(t *testing.T) {
	status, h, body := BlockedPage("api.example.com\r\nX-Evil: 1", "preset:default-deny", "No rule allows it.")
	if status != http.StatusForbidden {
		t.Fatalf("status %d", status)
	}
	if h.Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("content type %q", h.Get("Content-Type"))
	}
	s := string(body)
	if !strings.HasPrefix(s, "Blocked by Sandpit policy") {
		t.Fatalf("body %q", s)
	}
	for _, want := range []string{"api.example.com", "preset:default-deny", "No rule allows it."} {
		if !strings.Contains(s, want) {
			t.Errorf("body has no %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "\r") || strings.Contains(s, "\nX-Evil") {
		t.Fatalf("control characters in the page:\n%q", s)
	}
	// The host is not a host name, so it is not in the command.
	if _, cmd, ok := strings.Cut(s, "sandpit policy allow network "); !ok || strings.Contains(cmd, "Evil") {
		t.Fatalf("the command has the bad host:\n%s", s)
	}
	_, _, body = BlockedPage("api.example.com", "preset:default-deny", "No rule allows it.")
	if !strings.Contains(string(body), "sandpit policy allow network api.example.com\n") {
		t.Fatalf("no command in the page:\n%s", body)
	}
	_, _, body = BlockedPage("x.example", "deny-x", "Rule deny-x denies x.example.")
	if !strings.Contains(string(body), "sandpit policy rm deny-x") {
		t.Fatalf("deny rule page:\n%s", body)
	}
}

func TestForwardConnect(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	var seenKey atomic.Value
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenKey.Store(r.Header.Get("X-Api-Key"))
		echo(w, r)
	}), "api.anthropic.com")
	c := h.proxyClient()

	t.Run("allow", func(t *testing.T) {
		resp, body := get(t, c, "GET", "https://allowed.example/x", nil, nil)
		if resp.StatusCode != 200 || !strings.Contains(body, "path=/x") {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		if !signedBy(resp, h.upRoots) || signedBy(resp, h.gwRoots) {
			t.Fatal("the tunnel was not end to end")
		}
		c.Transport.(*http.Transport).CloseIdleConnections()
		r := h.waitRecord("forward allow", func(r audit.Record) bool {
			return r.PathType == audit.PathForward && r.Host == "allowed.example" && r.Decision == "allow"
		})
		if r.RuleID != "main" || r.Port != 443 || r.BytesSent == 0 || r.BytesReceived == 0 || r.IP != "127.0.0.1" {
			t.Fatalf("record %+v", r)
		}
	})

	t.Run("deny", func(t *testing.T) {
		for host, rule := range map[string]string{"denied.example": "deny-denied", "nothere.example": policy.RulePresetDefault} {
			conn := h.open("192.168.127.1:3128")
			resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT "+host+":443 HTTP/1.1\r\nHost: "+host+":443\r\n\r\n")
			if resp.StatusCode != 403 || !strings.HasPrefix(body, "Blocked by Sandpit policy") || !strings.Contains(body, rule) {
				t.Fatalf("%s: %d %q", host, resp.StatusCode, body)
			}
			h.waitRecord("forward deny", func(r audit.Record) bool {
				return r.PathType == audit.PathForward && r.Host == host && r.Decision == "deny" && r.RuleID == rule
			})
		}
	})

	t.Run("intercept", func(t *testing.T) {
		ph := placeholder(h.sb, "anthropic")
		resp, body := get(t, c, "POST", "https://api.anthropic.com/v1/messages?beta=true", strings.NewReader("hello"), map[string]string{"X-Api-Key": ph})
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		if !signedBy(resp, h.gwRoots) {
			t.Fatal("the gateway did not decrypt TLS for a bound host")
		}
		if got, _ := seenKey.Load().(string); got != realAnthropic {
			t.Fatalf("the upstream saw key %q", got)
		}
		if strings.Contains(body, realAnthropic) || !strings.Contains(body, "key="+ph) || resp.Header.Get("X-Echo-Key") != ph {
			t.Fatalf("the guest saw the real value: %s %v", body, resp.Header)
		}
		r := h.waitRecord("intercepted", func(r audit.Record) bool {
			return r.PathType == audit.PathIntercepted && r.Host == "api.anthropic.com"
		})
		if r.Method != "POST" || r.Path != "/v1/messages" || r.Status != 200 || r.Decision != "allow" || r.BytesSent != 5 || r.BytesReceived == 0 {
			t.Fatalf("record %+v", r)
		}
	})
}

// TestTraffic checks the byte counters of a sandbox: the direction of the
// bytes is that of the sandbox.
func TestTraffic(t *testing.T) {
	h := newHarness(t, testPolicy)
	const size = 100_000
	h.upstreamTLS(ipAllowed, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		if n == 0 {
			_, _ = w.Write(bytes.Repeat([]byte("x"), size))
		}
	}), "allowed.example")
	c := h.proxyClient()
	get(t, c, "GET", "https://allowed.example/", nil, nil)
	if in, out := h.sb.Traffic.Received(), h.sb.Traffic.Sent(); in < size || in > 2*size || out == 0 || out > size/2 {
		t.Errorf("a download: received %d, sent %d", in, out)
	}
	before := h.sb.Traffic.Received()
	get(t, c, "POST", "https://allowed.example/", strings.NewReader(strings.Repeat("y", size)), nil)
	if in, out := h.sb.Traffic.Received()-before, h.sb.Traffic.Sent(); in > size/2 || out < size {
		t.Errorf("an upload: received %d, sent %d", in, out)
	}
}

func TestForwardHTTP(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	c := h.proxyClient()

	resp, body := get(t, c, "GET", "http://plain.example/hello?q=secret", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/hello") || !strings.Contains(body, "host=plain.example") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	r := h.waitRecord("forward http", func(r audit.Record) bool {
		return r.PathType == audit.PathForward && r.Host == "plain.example" && r.Method == "GET"
	})
	if r.Path != "/hello" || r.Status != 200 || r.RuleID != "main" {
		t.Fatalf("record %+v", r)
	}

	resp, body = get(t, c, "GET", "http://denied.example/", nil, nil)
	if resp.StatusCode != 403 || !strings.HasPrefix(body, "Blocked by Sandpit policy") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}

	// The proxy refuses origin-form requests and other schemes.
	conn := h.open("192.168.127.1:3128")
	br := bufio.NewReader(conn)
	resp, _ = rawRequest(t, conn, br, "GET / HTTP/1.1\r\nHost: gateway.sandpit.internal:3128\r\n\r\n")
	if resp.StatusCode != 400 {
		t.Fatalf("origin-form: %d", resp.StatusCode)
	}
	conn = h.open("192.168.127.1:3128")
	br = bufio.NewReader(conn)
	resp, _ = rawRequest(t, conn, br, "GET ftp://plain.example/ HTTP/1.1\r\nHost: plain.example\r\n\r\n")
	if resp.StatusCode != 400 {
		t.Fatalf("ftp URL: %d", resp.StatusCode)
	}

	// A placeholder over plain HTTP is misuse, also for its own host.
	alerts, stop := h.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer stop()
	ph := placeholder(h.sb, "github")
	resp, body = get(t, c, "GET", "http://plain.example/", nil, map[string]string{"Authorization": "Bearer " + ph})
	if resp.StatusCode != 403 || !strings.Contains(body, "credential misuse") {
		t.Fatalf("misuse: %d %s", resp.StatusCode, body)
	}
	select {
	case e := <-alerts:
		a := e.Data.(events.Alert)
		if a.Kind != events.AlertCredentialMisuse || a.Details["service"] != "github" || e.Sandbox != sandboxName {
			t.Fatalf("alert %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no misuse alert")
	}
}

// TestForwardHTTPS checks an absolute https URL on the proxy port, as
// BusyBox wget sends it. The gateway makes the TLS connection itself,
// injects the credential and scrubs the answer.
func TestForwardHTTPS(t *testing.T) {
	h := newHarness(t, testPolicy)
	var key atomic.Value
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key.Store(r.Header.Get("X-Api-Key"))
		fmt.Fprintf(w, "path=%s key=%s", r.URL.Path, r.Header.Get("X-Api-Key"))
	}), "api.anthropic.com")
	ph := placeholder(h.sb, "anthropic")

	conn := h.open("192.168.127.1:3128")
	br := bufio.NewReader(conn)
	resp, body := rawRequest(t, conn, br, "GET https://api.anthropic.com/v1/models HTTP/1.1\r\nHost: api.anthropic.com\r\nX-Api-Key: "+ph+"\r\n\r\n")
	if resp.StatusCode != 200 || body != "path=/v1/models key="+ph {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
	if v, _ := key.Load().(string); v != realAnthropic {
		t.Fatalf("upstream key %q", v)
	}
	r := h.waitRecord("forward https", func(r audit.Record) bool {
		return r.PathType == audit.PathForward && r.Host == "api.anthropic.com" && r.Method == "GET"
	})
	if r.Path != "/v1/models" || r.Status != 200 || r.Port != 443 {
		t.Fatalf("record %+v", r)
	}

	// A denied host gets the blocked page, with no TLS connection.
	conn = h.open("192.168.127.1:3128")
	br = bufio.NewReader(conn)
	resp, body = rawRequest(t, conn, br, "GET https://denied.example/ HTTP/1.1\r\nHost: denied.example\r\n\r\n")
	if resp.StatusCode != 403 || !strings.HasPrefix(body, "Blocked by Sandpit policy") {
		t.Fatalf("denied: %d %q", resp.StatusCode, body)
	}
}

// TestForwardHalfClose checks a guest that closes its write side after the
// request, as BusyBox wget does for https URLs. The gateway still sends the
// request and writes the response.
func TestForwardHalfClose(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		fmt.Fprintf(w, "path=%s", r.URL.Path)
	}), "api.anthropic.com")

	conn := h.open("192.168.127.1:3128")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "GET https://api.anthropic.com/v1/x HTTP/1.1\r\nHost: api.anthropic.com\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	if err := closeWrite(conn); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "path=/v1/x" {
		t.Fatalf("%d %q", resp.StatusCode, b)
	}
}

func TestTransparentTLS(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	c := h.client(false)
	resp, body := get(t, c, "GET", "https://allowed.example/t", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/t") || !signedBy(resp, h.upRoots) {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	c.Transport.(*http.Transport).CloseIdleConnections()
	h.waitRecord("transparent allow", func(r audit.Record) bool {
		return r.PathType == audit.PathTransparent && r.Host == "allowed.example" && r.Decision == "allow" && r.BytesReceived > 0
	})

	// An SNI with no rule closes the connection, whatever the address.
	conn := h.open(ipAllowed + ":443")
	tc := tls.Client(conn, &tls.Config{ServerName: "other.example", RootCAs: h.roots})
	_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tc.Handshake(); err == nil {
		t.Fatal("handshake with a denied SNI succeeded")
	}
	h.waitRecord("transparent deny", func(r audit.Record) bool {
		return r.PathType == audit.PathTransparent && r.Host == "other.example" && r.Decision == "deny" && r.IP == ipAllowed
	})
}

func TestTransparentHTTPHostChange(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamHTTP(ipPlain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "plain "+r.URL.Path) }), "plain.example")
	h.upstreamHTTP(ipAllowed, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "allowed "+r.URL.Path) }), "allowed.example")
	conn := h.open(ipPlain + ":80")
	br := bufio.NewReader(conn)
	steps := []struct {
		host, path string
		status     int
		body       string
	}{
		{"plain.example", "/a", 200, "plain /a"},
		{"allowed.example", "/b", 200, "allowed /b"},
		{"denied.example", "/c", 403, "Blocked by Sandpit policy"},
		{"plain.example:80", "/d", 200, "plain /d"},
	}
	for _, s := range steps {
		resp, body := rawRequest(t, conn, br, "GET "+s.path+" HTTP/1.1\r\nHost: "+s.host+"\r\n\r\n")
		if resp.StatusCode != s.status || !strings.HasPrefix(body, s.body) {
			t.Fatalf("%s%s: %d %q", s.host, s.path, resp.StatusCode, body)
		}
	}
	for _, s := range steps {
		host := strings.TrimSuffix(s.host, ":80")
		h.waitRecord("transparent http "+s.path, func(r audit.Record) bool {
			return r.PathType == audit.PathTransparent && r.Host == host && r.Path == s.path && r.Status == s.status
		})
	}
}

func TestUnknownProtocolDNSMap(t *testing.T) {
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
	if ip, ok := h.guestLookup("ssh.example"); !ok || ip != ipSSH {
		t.Fatalf("lookup: %q %v", ip, ok)
	}
	conn := h.open(ipSSH + ":22")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "SSH-2.0-test\r\n"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 14)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "SSH-2.0-test\r\n" {
		t.Fatalf("echo: %q %v", buf, err)
	}
	conn.Close() // A yamux close is a half-close; the echo server then closes.
	r := h.waitRecord("tcp allow", func(r audit.Record) bool {
		return r.PathType == audit.PathTCP && r.Host == "ssh.example"
	})
	if r.Decision != "allow" || r.RuleID != "main" || r.BytesSent != 14 || r.BytesReceived != 14 {
		t.Fatalf("record %+v", r)
	}

	// With no DNS map entry, only the address is known.
	conn = h.open("34.100.0.99:22")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "SSH-2.0-test\r\n")
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("a connection to an address with no rule was open")
	}
	h.waitRecord("tcp deny", func(r audit.Record) bool {
		return r.PathType == audit.PathTCP && r.Host == "" && r.IP == "34.100.0.99" && r.Decision == "deny"
	})
}

func TestConnectSNIMismatch(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	conn := h.open("192.168.127.1:3128")
	br := bufio.NewReader(conn)
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "CONNECT allowed.example:443 HTTP/1.1\r\nHost: allowed.example:443\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	tc := tls.Client(&bufConn{Conn: conn, r: br}, &tls.Config{ServerName: "other.example", RootCAs: h.roots})
	if err := tc.Handshake(); err == nil {
		t.Fatal("a denied SNI in an allowed tunnel got through")
	}
	h.waitRecord("sni deny", func(r audit.Record) bool {
		return r.PathType == audit.PathForward && r.Host == "other.example" && r.Decision == "deny"
	})
}

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func TestByAddress(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipByAddress, http.HandlerFunc(echo))
	h.res.set("noname.example", "34.100.0.98")
	conn := h.open(ipByAddress + ":443")
	tc := tls.Client(conn, &tls.Config{ServerName: "noname.example", RootCAs: h.roots})
	_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tc.Handshake(); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if !h.dialed(ipByAddress+":443") || h.dialed("34.100.0.98:443") || h.res.looked("noname.example") {
		t.Fatalf("dials %v, lookups %v", h.dials, h.res.calls)
	}
	tc.Close()
	h.waitRecord("by address", func(r audit.Record) bool {
		return r.Host == "noname.example" && r.RuleID == "by-ip" && r.Decision == "allow"
	})
}

func TestDNSRebinding(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.res.set("rebind.example", "127.0.0.1")
	h.res.set("rebind2.example", "10.0.0.5", "169.254.169.254")
	for _, name := range []string{"rebind.example", "rebind2.example"} {
		// Transparent TLS: the guest uses a public address and the SNI.
		conn := h.open("34.100.0.40:443")
		tc := tls.Client(conn, &tls.Config{ServerName: name, RootCAs: h.roots})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err == nil {
			t.Fatalf("%s: handshake succeeded", name)
		}
		h.waitRecord("rebind deny", func(r audit.Record) bool {
			return r.Host == name && r.PathType == audit.PathTransparent && r.Decision == "deny" && r.RuleID == policy.RulePrivateAddress
		})
		// Forward proxy.
		conn = h.open("192.168.127.1:3128")
		resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT "+name+":443 HTTP/1.1\r\nHost: "+name+":443\r\n\r\n")
		if resp.StatusCode != 403 || !strings.Contains(body, policy.RulePrivateAddress) {
			t.Fatalf("%s CONNECT: %d %s", name, resp.StatusCode, body)
		}
		// Plain HTTP.
		conn = h.open("34.100.0.40:80")
		resp, body = rawRequest(t, conn, bufio.NewReader(conn), "GET / HTTP/1.1\r\nHost: "+name+"\r\n\r\n")
		if resp.StatusCode != 403 || !strings.Contains(body, policy.RulePrivateAddress) {
			t.Fatalf("%s HTTP: %d %s", name, resp.StatusCode, body)
		}
	}
	for _, d := range h.dials {
		if strings.HasPrefix(d, "127.") || strings.HasPrefix(d, "10.") || strings.HasPrefix(d, "169.254.") {
			t.Fatalf("the gateway dialled %s", d)
		}
	}
}

func TestHostServices(t *testing.T) {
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
	h.hostAddr = ln.Addr().String()
	conn := h.open("192.168.127.254:8080")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "ping")
	buf := make([]byte, 4)
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo: %q %v", buf, err)
	}
	conn.Close()
	h.waitRecord("host service", func(r audit.Record) bool {
		return r.Host == netconf.HostName && r.Port == 8080 && r.Decision == "allow" && r.RuleID == "host-8080"
	})

	conn = h.open("192.168.127.254:9090")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(conn, "ping")
	if _, err := conn.Read(buf); err == nil {
		t.Fatal("a host service port with no rule was open")
	}
	h.waitRecord("host service deny", func(r audit.Record) bool {
		return r.Host == netconf.HostName && r.Port == 9090 && r.Decision == "deny" && r.RuleID == policy.RuleHostServices
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.hostDials) != 1 || h.hostDials[0] != 8080 {
		t.Fatalf("host dials %v", h.hostDials)
	}
}

func TestGatewayPortsDenied(t *testing.T) {
	h := newHarness(t, testPolicy)
	for _, dst := range []string{"192.168.127.1:22", "192.168.127.1:80", "192.168.127.3:80", "192.168.127.2:22"} {
		conn := h.open(dst)
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
		if n, err := conn.Read(make([]byte, 10)); err == nil {
			t.Fatalf("%s: read %d bytes", dst, n)
		}
		ip, port, _ := net.SplitHostPort(dst)
		h.waitRecord("gateway deny "+dst, func(r audit.Record) bool {
			return r.IP == ip && fmt.Sprint(r.Port) == port && r.RuleID == policy.RuleGateway && r.Decision == "deny"
		})
	}
}

// answerer answers each approval with the answer that fn returns, and
// counts the prompts.
func answerer(t *testing.T, h *harness, fn func(approvals.Pending) approvals.Answer) *atomic.Int32 {
	var n atomic.Int32
	ch, stop := h.bus.Subscribe(events.Filter{Types: []string{events.TypeApprovalRequested}})
	t.Cleanup(stop)
	go func() {
		for e := range ch {
			p := e.Data.(approvals.Pending)
			n.Add(1)
			_, _ = h.appr.Answer(p.ID, fn(p))
		}
	}()
	return &n
}

func TestApprovalsOnce(t *testing.T) {
	h := newHarness(t, "default: deny-all\n")
	h.approvalOn.Store(true)
	h.upstreamHTTP(ipAsk, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok "+r.URL.Path) }), "ask.example")
	var deny atomic.Bool
	var lastProcess atomic.Value
	h.sb.ProcessLookup = func(ctx context.Context, port uint16) *approvals.ProcessInfo {
		return &approvals.ProcessInfo{PID: 42, Command: "curl"}
	}
	prompts := answerer(t, h, func(p approvals.Pending) approvals.Answer {
		lastProcess.Store(p.Process)
		if deny.Load() {
			return approvals.Answer{Decision: policy.Deny, Scope: approvals.ScopeOnce}
		}
		return approvals.Answer{Decision: policy.Allow, Scope: approvals.ScopeOnce}
	})
	conn := h.open(ipAsk + ":80")
	br := bufio.NewReader(conn)
	for i := 0; i < 3; i++ {
		resp, body := rawRequest(t, conn, br, fmt.Sprintf("GET /%d HTTP/1.1\r\nHost: ask.example\r\n\r\n", i))
		if resp.StatusCode != 200 || body != fmt.Sprintf("ok /%d", i) {
			t.Fatalf("request %d: %d %q", i, resp.StatusCode, body)
		}
	}
	if n := prompts.Load(); n != 1 {
		t.Fatalf("%d prompts for one connection", n)
	}
	if p, _ := lastProcess.Load().(*approvals.ProcessInfo); p == nil || p.PID != 42 {
		t.Fatalf("process %+v", p)
	}
	r := h.waitRecord("once", func(r audit.Record) bool { return r.Host == "ask.example" && r.Path == "/2" })
	if r.RuleID != policy.RuleApprovalOnce || r.Decision != "allow" {
		t.Fatalf("record %+v", r)
	}
	// A new connection asks again.
	deny.Store(true)
	conn = h.open(ipAsk + ":80")
	resp, body := rawRequest(t, conn, bufio.NewReader(conn), "GET /x HTTP/1.1\r\nHost: ask.example\r\n\r\n")
	if resp.StatusCode != 403 || !strings.Contains(body, policy.RuleApprovalDenied) {
		t.Fatalf("denied: %d %q", resp.StatusCode, body)
	}
	if n := prompts.Load(); n != 2 {
		t.Fatalf("%d prompts", n)
	}
}

// TestApprovalsIntercepted checks that an approved intercepted connection
// asks once, also with requests at the HTTP phase.
func TestApprovalsIntercepted(t *testing.T) {
	var buf safeBuffer
	defer func() {
		if t.Failed() {
			t.Log(buf.String())
		}
	}()
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: http\n    id: h\n    hosts: [\"ask.example\"]\n    methods: [GET]\n",
		func(h *harness, o *Options) { o.Logger = newTestLogger(&buf) })
	h.approvalOn.Store(true)
	h.upstreamTLS(ipAsk, http.HandlerFunc(echo), "ask.example")
	prompts := answerer(t, h, func(approvals.Pending) approvals.Answer {
		return approvals.Answer{Decision: policy.Allow, Scope: approvals.ScopeOnce}
	})
	c := h.client(false)
	for i := 0; i < 3; i++ {
		resp, body := get(t, c, "GET", "https://ask.example/", nil, nil)
		if resp.StatusCode != 200 || !signedBy(resp, h.gwRoots) {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
	}
	if n := prompts.Load(); n != 1 {
		t.Fatalf("%d prompts", n)
	}
}

func TestCredentials(t *testing.T) {
	h := newHarness(t, testPolicy)
	var seen sync.Map
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Store("anthropic", r.Header.Get("X-Api-Key"))
		seen.Store("ae", r.Header.Get("Accept-Encoding"))
		w.Header().Set("X-Echo", r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "text/plain")
		msg := "your key is " + r.Header.Get("X-Api-Key")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(w)
			_, _ = io.WriteString(zw, msg)
			_ = zw.Close()
			return
		}
		_, _ = io.WriteString(w, msg)
	}), "api.anthropic.com")
	var githubBody atomic.Value
	h.upstreamTLS(ipGitHubAPI, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		githubBody.Store(string(b))
		seen.Store("github", r.Header.Get("Authorization"))
		echo(w, r)
	}), "api.github.com")
	c := h.client(true)
	ph := placeholder(h.sb, "anthropic")

	t.Run("inject and scrub", func(t *testing.T) {
		// The guest asks for gzip itself, so its transport does not
		// decompress: the body must still have no real value.
		resp, body := get(t, c, "GET", "https://api.anthropic.com/v1/models", nil, map[string]string{"X-Api-Key": ph, "Accept-Encoding": "gzip"})
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		if v, _ := seen.Load("anthropic"); v != realAnthropic {
			t.Fatalf("upstream key %q", v)
		}
		if body != "your key is "+ph || resp.Header.Get("X-Echo") != ph {
			t.Fatalf("guest saw %q %q", body, resp.Header.Get("X-Echo"))
		}
	})

	t.Run("github bearer", func(t *testing.T) {
		resp, body := get(t, c, "GET", "https://api.github.com/user", nil, map[string]string{"Authorization": "Bearer " + placeholder(h.sb, "github")})
		if resp.StatusCode != 200 || strings.Contains(body, realGitHub) {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		if v, _ := seen.Load("github"); v != "Bearer "+realGitHub {
			t.Fatalf("upstream auth %q", v)
		}
	})

	alerts, stop := h.bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer stop()

	t.Run("misuse header", func(t *testing.T) {
		resp, body := get(t, c, "GET", "https://api.github.com/repos", nil, map[string]string{"X-Api-Key": ph})
		if resp.StatusCode != 403 || !strings.Contains(body, "credential misuse") {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
		select {
		case e := <-alerts:
			a := e.Data.(events.Alert)
			if a.Kind != events.AlertCredentialMisuse || a.Details["service"] != "anthropic" ||
				!strings.Contains(a.Details["host"], "api.github.com") || a.Details["sandbox"] != sandboxName {
				t.Fatalf("alert %+v", a)
			}
			if strings.Contains(fmt.Sprint(a), realAnthropic) || strings.Contains(fmt.Sprint(a), ph) {
				t.Fatalf("the alert has a credential: %+v", a)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no alert")
		}
		r := h.waitRecord("misuse record", func(r audit.Record) bool {
			return r.Kind == audit.KindCredentialMisuse && r.Path == "/repos"
		})
		if r.Decision != "deny" || r.PathType != audit.PathIntercepted || r.Method != "GET" {
			t.Fatalf("record %+v", r)
		}
	})

	t.Run("misuse body", func(t *testing.T) {
		body := strings.Repeat("x", 100) + ph + strings.Repeat("y", 100)
		resp, out := get(t, c, "POST", "https://api.github.com/gists", strings.NewReader(body), nil)
		if resp.StatusCode != 403 {
			t.Fatalf("%d %s", resp.StatusCode, out)
		}
		if b, _ := githubBody.Load().(string); strings.Contains(b, ph) {
			t.Fatal("the upstream got the placeholder")
		}
		h.waitRecord("body misuse", func(r audit.Record) bool {
			return r.Kind == audit.KindCredentialMisuse && r.Path == "/gists"
		})
	})

	// No record or log has a real value.
	for _, r := range h.records(func(audit.Record) bool { return true }) {
		if s := fmt.Sprintf("%+v", r); strings.Contains(s, realAnthropic) || strings.Contains(s, realGitHub) {
			t.Fatalf("an audit record has a secret: %s", s)
		}
	}
}

func TestHTTPRules(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipRules, http.HandlerFunc(echo), "rules.example")
	c := h.client(false)
	resp, body := get(t, c, "GET", "https://rules.example/read", nil, nil)
	if resp.StatusCode != 200 || !signedBy(resp, h.gwRoots) {
		t.Fatalf("GET: %d %s", resp.StatusCode, body)
	}
	resp, body = get(t, c, "POST", "https://rules.example/write", strings.NewReader("data"), nil)
	if resp.StatusCode != 403 || !strings.Contains(body, policy.RuleHTTPNarrowed) {
		t.Fatalf("POST: %d %s", resp.StatusCode, body)
	}
	h.waitRecord("http allow", func(r audit.Record) bool {
		return r.PathType == audit.PathIntercepted && r.Path == "/read" && r.Decision == "allow" && r.RuleID == "rules-get"
	})
	h.waitRecord("http deny", func(r audit.Record) bool {
		return r.PathType == audit.PathIntercepted && r.Path == "/write" && r.Decision == "deny" && r.RuleID == policy.RuleHTTPNarrowed && r.Status == 403
	})
}

func TestHTTP2ToGuest(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipRules, http.HandlerFunc(echo), "rules.example")
	c := h.client(true)
	resp, body := get(t, c, "GET", "https://rules.example/h2", nil, nil)
	if resp.StatusCode != 200 || resp.ProtoMajor != 2 || !signedBy(resp, h.gwRoots) {
		t.Fatalf("%d proto %d %s", resp.StatusCode, resp.ProtoMajor, body)
	}
	// The upstream also speaks HTTP/2.
	if !strings.Contains(body, "proto=2") {
		t.Fatalf("body %s", body)
	}
	// Many requests at the same time on one connection.
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.Get(fmt.Sprintf("https://rules.example/p%d", i))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Errorf("status %d", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
}

func TestServerSentEvents(t *testing.T) {
	h := newHarness(t, testPolicy)
	release := make(chan struct{})
	h.upstreamTLS(ipRules, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: one\n\n")
		w.(http.Flusher).Flush()
		<-release
		fmt.Fprint(w, "data: two\n\n")
	}), "rules.example")
	defer close(release)
	resp, err := h.client(false).Get("https://rules.example/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || line != "data: one\n" {
		t.Fatalf("first event %q %v", line, err)
	}
}

func TestWebSocket(t *testing.T) {
	var buf safeBuffer
	defer func() {
		if t.Failed() {
			t.Log(buf.String())
		}
	}()
	h := newHarness(t, testPolicy, func(h *harness, o *Options) { o.Logger = newTestLogger(&buf) })
	h.upstreamTLS(ipWS, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, b); err != nil {
				return
			}
		}
	}), "ws.example")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, resp, err := websocket.Dial(ctx, "wss://ws.example/socket", &websocket.DialOptions{HTTPClient: h.client(false)})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if !signedBy(resp, h.gwRoots) {
		t.Fatal("the WebSocket was not intercepted")
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	_, b, err := ws.Read(ctx)
	if err != nil || string(b) != "hello" {
		t.Fatalf("read %q %v", b, err)
	}
	ws.Close(websocket.StatusNormalClosure, "")
	r := h.waitRecord("websocket", func(r audit.Record) bool {
		return r.PathType == audit.PathIntercepted && r.Path == "/socket"
	})
	if r.Status != http.StatusSwitchingProtocols || r.BytesSent == 0 || r.BytesReceived == 0 {
		t.Fatalf("record %+v", r)
	}
}

func TestUpstreamProxy(t *testing.T) {
	var mu sync.Mutex
	var targets []string
	var auths []string
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.UpstreamProxy = func(u *url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	up := h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	proxySrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		targets = append(targets, r.Host)
		auths = append(auths, r.Header.Get("Proxy-Authorization"))
		mu.Unlock()
		// The gateway checks the name on the host, then sends CONNECT
		// for the name, so that the rules of the proxy for names apply.
		if r.Method != http.MethodConnect || r.Host != "allowed.example:443" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		upc, err := net.Dial("tcp", up.Listener.Addr().String())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		w.WriteHeader(200)
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		go func() { _, _ = io.Copy(upc, brw); upc.(*net.TCPConn).CloseWrite() }()
		_, _ = io.Copy(conn, upc)
		conn.Close()
	})}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = proxySrv.Serve(ln) }()
	defer proxySrv.Close()
	h.mu.Lock()
	h.proxy = &url.URL{Scheme: "http", User: url.UserPassword("user", "pass"), Host: ln.Addr().String()}
	h.mu.Unlock()

	resp, body := get(t, h.client(false), "GET", "https://allowed.example/via-proxy", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, "path=/via-proxy") {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	mu.Lock()
	defer mu.Unlock()
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:pass"))
	if len(targets) != 1 || targets[0] != "allowed.example:443" || auths[0] != want {
		t.Fatalf("proxy saw %v %v", targets, auths)
	}
	if h.dialed(ipAllowed + ":443") {
		t.Fatal("the gateway dialled the upstream directly")
	}
}

func TestStreamLimit(t *testing.T) {
	old := streamLimit
	streamLimit = 1
	defer func() { streamLimit = old }()
	h := newHarness(t, testPolicy)
	first := h.open(ipSSH + ":22") // waits in the sniffer
	_ = first
	time.Sleep(100 * time.Millisecond)
	second := h.open(ipSSH + ":22")
	_ = second.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := second.Read(make([]byte, 1)); err == nil {
		t.Fatal("a stream over the limit was open")
	}
	h.waitRecord("limit", func(r audit.Record) bool { return r.RuleID == ruleStreamLimit })
}

func TestServeEnds(t *testing.T) {
	h := newHarness(t, testPolicy)
	// HandleStream works with any connection.
	c1, c2 := net.Pipe()
	done := make(chan struct{})
	go func() {
		h.gw.HandleStream(context.Background(), h.sb, streamHeader("192.168.127.1:25"), c1)
		close(done)
	}()
	_ = c2.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c2.Read(make([]byte, 1)); err == nil {
		t.Fatal("the gateway port was open")
	}
	<-done
	// Forget drops the DNS map.
	h.res.set("allowed.example", ipAllowed)
	if _, ok := h.guestLookup("allowed.example"); !ok {
		t.Fatal("lookup failed")
	}
	st := h.gw.impl.state(h.sb.ID)
	if st.dns.lookup(netipMust(ipAllowed), time.Now()) != "allowed.example" {
		t.Fatal("no DNS map entry")
	}
	h.gw.Forget(h.sb.ID)
	if h.gw.impl.state(h.sb.ID).dns.lookup(netipMust(ipAllowed), time.Now()) != "" {
		t.Fatal("Forget kept the DNS map")
	}
}

func TestDNSMapBounded(t *testing.T) {
	var d dnsMap
	now := time.Now()
	for i := 0; i < dnsMapMax+100; i++ {
		d.put(netipFrom(i), "n.example", now.Add(time.Duration(i)*time.Millisecond))
	}
	if len(d.m) > dnsMapMax {
		t.Fatalf("%d entries", len(d.m))
	}
	if d.lookup(netipFrom(dnsMapMax+99), now) == "" {
		t.Fatal("the newest entry is missing")
	}
	if d.lookup(netipFrom(0), now) != "" {
		t.Fatal("the oldest entry is still there")
	}
	if d.lookup(netipFrom(dnsMapMax+99), now.Add(2*dnsMapTTL)) != "" {
		t.Fatal("an expired entry was found")
	}
}

func TestNew(t *testing.T) {
	if _, err := New(Options{}); err == nil {
		t.Fatal("New with no policy succeeded")
	}
}

// TestNoSecretInLogs runs a credential request with a debug logger and
// checks the log.
func TestNoSecretInLogs(t *testing.T) {
	var buf safeBuffer
	h := newHarness(t, testPolicy, func(h *harness, o *Options) {
		o.Logger = newTestLogger(&buf)
	})
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(echo), "api.anthropic.com")
	h.upstreamTLS(ipGitHubAPI, http.HandlerFunc(echo), "api.github.com")
	ph := placeholder(h.sb, "anthropic")
	resp, _ := get(t, h.client(false), "GET", "https://api.anthropic.com/x", nil, map[string]string{"X-Api-Key": ph})
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	resp, _ = get(t, h.client(false), "GET", "https://api.github.com/x", nil, map[string]string{"X-Api-Key": ph})
	if resp.StatusCode != 403 {
		t.Fatalf("misuse status %d", resp.StatusCode)
	}
	s := buf.String()
	if !strings.Contains(s, "credentials written") || !strings.Contains(s, "X-Api-Key") {
		t.Fatalf("log has no header names:\n%s", s)
	}
	if strings.Contains(s, realAnthropic) || strings.Contains(s, ph) {
		t.Fatalf("log has a credential:\n%s", s)
	}
}

type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
