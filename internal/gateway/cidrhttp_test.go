package gateway

import (
	"bufio"
	"crypto/tls"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// cidrHTTPPolicy allows the names and the range, and allows only GET for
// the addresses of the range. It also allows POST for 34.100.0.0/16, the
// range of the guest's spoofed destination address.
const cidrHTTPPolicy = `default: deny-all
rules:
  - allow: network
    id: net
    hosts: ["intranet.example", "flip.example", "10.9.0.0/16"]
  - allow: http
    id: lan-get
    hosts: ["10.9.0.0/16"]
    methods: [GET]
  - allow: http
    id: wide-post
    hosts: ["34.100.0.0/16"]
    methods: [POST]
`

const ipLAN = "10.9.0.5"

// TestCIDRHTTPRulesByName checks that the IP and CIDR HTTP rules of the
// addresses that the gateway dials apply when the guest names the host,
// on each path (review finding: the PhaseHTTP decision and needsIntercept
// saw only the name, so a POST reached a range that allows only GET, and
// a CONNECT to the name was not decrypted).
func TestCIDRHTTPRulesByName(t *testing.T) {
	h := newHarness(t, cidrHTTPPolicy)
	h.upstreamHTTP(ipLAN, http.HandlerFunc(echo), "intranet.example")
	h.upstreamTLS(ipLAN, http.HandlerFunc(echo), "intranet.example")
	c := h.proxyClient()

	narrowed := func(desc string, pt audit.PathType, path string) {
		t.Helper()
		h.waitRecord(desc, func(r audit.Record) bool {
			return r.Host == "intranet.example" && r.PathType == pt && r.Path == path && r.Method == "POST" &&
				r.Decision == "deny" && r.RuleID == policy.RuleHTTPNarrowed &&
				strings.Contains(r.Reason, "intranet.example resolves to "+ipLAN)
		})
	}
	allowed := func(desc string, pt audit.PathType, path string) {
		t.Helper()
		h.waitRecord(desc, func(r audit.Record) bool {
			return r.Host == "intranet.example" && r.PathType == pt && r.Path == path && r.Method == "GET" &&
				r.Decision == "allow" && r.RuleID == "lan-get"
		})
	}

	// Forward proxy, plain HTTP.
	resp, body := get(t, c, "POST", "http://intranet.example/fwd", strings.NewReader("x"), nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleHTTPNarrowed) {
		t.Fatalf("forward POST: %d %q", resp.StatusCode, body)
	}
	narrowed("forward POST", audit.PathForward, "/fwd")
	resp, body = get(t, c, "GET", "http://intranet.example/fwd", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/fwd") {
		t.Fatalf("forward GET: %d %q", resp.StatusCode, body)
	}
	allowed("forward GET", audit.PathForward, "/fwd")

	// Forward proxy, CONNECT: the HTTP rules of the address make the
	// gateway decrypt the connection.
	resp, body = get(t, c, "POST", "https://intranet.example/tls", strings.NewReader("x"), nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleHTTPNarrowed) {
		t.Fatalf("CONNECT POST: %d %q", resp.StatusCode, body)
	}
	narrowed("CONNECT POST", audit.PathIntercepted, "/tls")
	resp, body = get(t, c, "GET", "https://intranet.example/tls", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/tls") {
		t.Fatalf("CONNECT GET: %d %q", resp.StatusCode, body)
	}
	if !signedBy(resp, h.gwRoots) {
		t.Fatal("CONNECT GET: the gateway did not decrypt the connection")
	}
	allowed("CONNECT GET", audit.PathIntercepted, "/tls")

	// Transparent plain HTTP to a spoofed address: the gateway dials the
	// addresses of the name, and the rules of the spoofed address (POST
	// is allowed for 34.100.0.0/16) do not count.
	for _, dst := range []string{"93.184.216.34:80", "34.100.0.99:80"} {
		conn := h.open(dst)
		br := bufio.NewReader(conn)
		resp, body = rawRequest(t, conn, br, "POST /tp HTTP/1.1\r\nHost: intranet.example\r\nContent-Length: 1\r\n\r\nx")
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleHTTPNarrowed) {
			t.Fatalf("transparent POST to %s: %d %q", dst, resp.StatusCode, body)
		}
		resp, body = rawRequest(t, conn, br, "GET /tp HTTP/1.1\r\nHost: intranet.example\r\nConnection: close\r\n\r\n")
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/tp") {
			t.Fatalf("transparent GET to %s: %d %q", dst, resp.StatusCode, body)
		}
	}
	narrowed("transparent POST", audit.PathTransparent, "/tp")
	allowed("transparent GET", audit.PathTransparent, "/tp")

	// Transparent TLS to a spoofed address.
	conn := h.open("93.184.216.34:443")
	tc := tls.Client(conn, &tls.Config{ServerName: "intranet.example", RootCAs: h.gwRoots})
	_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
	// Only the gateway CA is trusted: the handshake fails when the gateway
	// does not decrypt the connection.
	if err := tc.Handshake(); err != nil {
		t.Fatalf("transparent TLS: the gateway did not decrypt the connection: %v", err)
	}
	br := bufio.NewReader(tc)
	resp, body = rawRequest(t, tc, br, "POST /tt HTTP/1.1\r\nHost: intranet.example\r\nContent-Length: 1\r\n\r\nx")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleHTTPNarrowed) {
		t.Fatalf("transparent TLS POST: %d %q", resp.StatusCode, body)
	}
	resp, body = rawRequest(t, tc, br, "GET /tt HTTP/1.1\r\nHost: intranet.example\r\nConnection: close\r\n\r\n")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/tt") {
		t.Fatalf("transparent TLS GET: %d %q", resp.StatusCode, body)
	}
	narrowed("transparent TLS POST", audit.PathIntercepted, "/tt")
	allowed("transparent TLS GET", audit.PathIntercepted, "/tt")

	for _, a := range []string{"93.184.216.34:80", "93.184.216.34:443", "34.100.0.99:80"} {
		if h.dialed(a) {
			t.Errorf("the gateway dialled the guest's address %s", a)
		}
	}
}

// TestCIDRHTTPDenyByName checks that an IP or CIDR HTTP deny rule applies
// to a name that resolves into the range.
func TestCIDRHTTPDenyByName(t *testing.T) {
	h := newHarness(t, `default: deny-all
rules:
  - allow: network
    id: net
    hosts: ["intranet.example", "10.9.0.0/16"]
  - deny: http
    id: no-post
    hosts: ["10.9.0.0/16"]
    methods: [POST]
`)
	h.upstreamHTTP(ipLAN, http.HandlerFunc(echo), "intranet.example")
	h.upstreamTLS(ipLAN, http.HandlerFunc(echo), "intranet.example")
	c := h.proxyClient()
	for _, u := range []string{"http://intranet.example/d", "https://intranet.example/d"} {
		resp, body := get(t, c, "POST", u, strings.NewReader("x"), nil)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "no-post") {
			t.Fatalf("POST %s: %d %q", u, resp.StatusCode, body)
		}
		resp, body = get(t, c, "GET", u, nil, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/d") {
			t.Fatalf("GET %s: %d %q", u, resp.StatusCode, body)
		}
		if strings.HasPrefix(u, "https:") && !signedBy(resp, h.gwRoots) {
			t.Fatal("CONNECT: the gateway did not decrypt the connection for the HTTP deny rule")
		}
	}
	h.waitRecord("deny", func(r audit.Record) bool {
		return r.Host == "intranet.example" && r.Method == "POST" && r.Decision == "deny" && r.RuleID == "no-post" &&
			strings.Contains(r.Reason, "intranet.example resolves to "+ipLAN)
	})
}

// TestCIDRHTTPPinnedAddrs checks that the requests of one guest connection
// that the policy checked with the addresses of a name use upstream
// connections to these addresses: when the name later resolves to another
// address, a request that reuses the upstream connection is still checked
// with the address that the connection goes to.
func TestCIDRHTTPPinnedAddrs(t *testing.T) {
	h := newHarness(t, cidrHTTPPolicy)
	h.upstreamHTTP(ipLAN, http.HandlerFunc(echo), "flip.example")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo))
	conn := h.open("192.168.127.1:3128")
	br := bufio.NewReader(conn)
	resp, body := rawRequest(t, conn, br, "GET http://flip.example/a HTTP/1.1\r\nHost: flip.example\r\n\r\n")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/a") {
		t.Fatalf("GET: %d %q", resp.StatusCode, body)
	}
	// The name now resolves to a public address with no HTTP rules. The
	// upstream connection to 10.9.0.5 is still in the pool.
	h.res.set("flip.example", ipPlain)
	resp, body = rawRequest(t, conn, br, "POST http://flip.example/b HTTP/1.1\r\nHost: flip.example\r\nContent-Length: 1\r\n\r\nx")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleHTTPNarrowed) {
		t.Fatalf("POST: %d %q", resp.StatusCode, body)
	}
	if h.dialed(ipPlain + ":80") {
		t.Fatal("the gateway dialled the new address while the old set was in use")
	}
	_ = conn.Close()
	// A new guest connection, with no upstream connection, resolves the
	// name again.
	conn = h.open("192.168.127.1:3128")
	br = bufio.NewReader(conn)
	resp, body = rawRequest(t, conn, br, "POST http://flip.example/c HTTP/1.1\r\nHost: flip.example\r\nContent-Length: 1\r\nConnection: close\r\n\r\nx")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/c") {
		t.Fatalf("POST on a new connection: %d %q", resp.StatusCode, body)
	}
	if !h.dialed(ipPlain + ":80") {
		t.Fatal("the gateway did not dial the new address")
	}
}
