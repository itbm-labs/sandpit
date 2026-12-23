package gateway

import (
	"bufio"
	"crypto/tls"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
)

// denyRangePolicy allows all hosts, but denies the public range of the
// upstream at 34.100.7.7.
const denyRangePolicy = "default: allow-all\nrules:\n  - deny: network\n    id: deny-range\n    hosts: [\"34.100.7.0/24\"]\n"

const ipDenied = "34.100.7.7"

// TestCIDRDenyByName checks that an IP or CIDR deny rule also blocks a
// host name that resolves into the range (review finding: the forward
// proxy and the transparent path with another address reached the denied
// range by name).
func TestCIDRDenyByName(t *testing.T) {
	h := newHarness(t, denyRangePolicy)
	h.upstreamHTTP(ipDenied, http.HandlerFunc(echo), "blocked.example")
	h.upstreamTLS(ipDenied, http.HandlerFunc(echo), "blocked.example")
	h.upstreamHTTP(ipPlain, http.HandlerFunc(echo), "plain.example")
	// A name with one denied address and one other address goes to the
	// other address.
	h.res.set("mixed.example", ipDenied, ipPlain)
	c := h.proxyClient()

	deniedRecord := func(desc string, pt audit.PathType, path string) {
		t.Helper()
		h.waitRecord(desc, func(r audit.Record) bool {
			return r.Host == "blocked.example" && r.PathType == pt && r.Path == path &&
				r.Decision == "deny" && r.RuleID == "deny-range" && strings.Contains(r.Reason, ipDenied)
		})
	}

	// Forward proxy, plain HTTP in absolute form.
	resp, body := get(t, c, "GET", "http://blocked.example/fwd", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "deny-range") {
		t.Fatalf("forward plain: %d %q", resp.StatusCode, body)
	}
	deniedRecord("forward plain", audit.PathForward, "/fwd")

	// Forward proxy, CONNECT.
	conn := h.open("192.168.127.1:3128")
	resp, body = rawRequest(t, conn, bufio.NewReader(conn), "CONNECT blocked.example:443 HTTP/1.1\r\nHost: blocked.example:443\r\n\r\n")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "deny-range") {
		t.Fatalf("CONNECT: %d %q", resp.StatusCode, body)
	}
	deniedRecord("CONNECT", audit.PathForward, "")

	// Transparent plain HTTP: the guest dials an address outside the
	// range, and the gateway resolves the Host header on the host.
	conn = h.open("34.100.0.99:80")
	resp, body = rawRequest(t, conn, bufio.NewReader(conn), "GET /tp HTTP/1.1\r\nHost: blocked.example\r\nConnection: close\r\n\r\n")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "deny-range") {
		t.Fatalf("transparent plain: %d %q", resp.StatusCode, body)
	}
	deniedRecord("transparent plain", audit.PathTransparent, "/tp")

	// Transparent TLS with an allowed SNI and another address.
	conn = h.open("34.100.0.99:443")
	tc := tls.Client(conn, &tls.Config{ServerName: "blocked.example", RootCAs: h.roots})
	_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tc.Handshake(); err == nil {
		t.Fatal("transparent TLS: the handshake succeeded")
	}
	deniedRecord("transparent TLS", audit.PathTransparent, "")

	// An IP literal is denied by Decide, as before.
	resp, _ = get(t, c, "GET", "http://"+ipDenied+"/lit", nil, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("literal: %d", resp.StatusCode)
	}
	// The other address of a name is dialled.
	resp, body = get(t, c, "GET", "http://mixed.example/m", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/m") {
		t.Fatalf("mixed: %d %q", resp.StatusCode, body)
	}
	if h.dialed(ipDenied+":80") || h.dialed(ipDenied+":443") {
		t.Fatal("the gateway dialled the denied address")
	}
}

// TestCIDRDenyByAllowedName checks that a deny rule wins over an allow
// rule for the name when the name resolves into the denied range.
func TestCIDRDenyByAllowedName(t *testing.T) {
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: network\n    id: wide\n    hosts: [\"**.example.com\"]\n  - deny: network\n    id: deny-range\n    hosts: [\"34.100.7.0/24\"]\n")
	h.upstreamTLS(ipDenied, http.HandlerFunc(echo), "a.example.com")
	conn := h.open("192.168.127.1:3128")
	resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT a.example.com:443 HTTP/1.1\r\nHost: a.example.com:443\r\n\r\n")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "deny-range") {
		t.Fatalf("CONNECT: %d %q", resp.StatusCode, body)
	}
	h.waitRecord("deny", func(r audit.Record) bool {
		return r.Host == "a.example.com" && r.Decision == "deny" && r.RuleID == "deny-range"
	})
	if h.dialed(ipDenied + ":443") {
		t.Fatal("the gateway dialled the denied address")
	}
}

// TestCIDRDenyByNameUpstreamProxy checks that the gateway sends no name
// to the upstream proxy when an address of the name is in a denied range:
// the proxy chooses the address itself.
func TestCIDRDenyByNameUpstreamProxy(t *testing.T) {
	h := newHarness(t, denyRangePolicy, func(h *harness, o *Options) {
		o.UpstreamProxy = func(u *url.URL) (*url.URL, error) { return h.proxy, nil }
	})
	h.upstreamHTTP(ipDenied, http.HandlerFunc(echo), "blocked.example")
	h.upstreamTLS(ipDenied, http.HandlerFunc(echo), "blocked.example")
	h.res.set("mixed.example", ipDenied, ipPlain)
	p := startTestProxy(t, h)
	c := h.proxyClient()
	for _, name := range []string{"blocked.example", "mixed.example"} {
		conn := h.open("192.168.127.1:3128")
		resp, body := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT "+name+":443 HTTP/1.1\r\nHost: "+name+":443\r\n\r\n")
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "deny-range") {
			t.Fatalf("%s CONNECT: %d %q", name, resp.StatusCode, body)
		}
		resp, body = get(t, c, "GET", "http://"+name+"/p", nil, nil)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "deny-range") {
			t.Fatalf("%s plain: %d %q", name, resp.StatusCode, body)
		}
		h.waitRecord(name+" plain", func(r audit.Record) bool {
			return r.Host == name && r.Path == "/p" && r.Decision == "deny" && r.RuleID == "deny-range"
		})
		h.waitRecord(name+" CONNECT", func(r audit.Record) bool {
			return r.Host == name && r.Path == "" && r.Decision == "deny" && r.RuleID == "deny-range"
		})
	}
	if saw := p.saw(); len(saw) != 0 {
		t.Fatalf("proxy saw %v", saw)
	}
}

// TestCIDRDenyDNS checks that the gateway DNS leaves out the addresses
// that an IP or CIDR deny rule for all ports denies: the guest then
// connects to another address of the name.
func TestCIDRDenyDNS(t *testing.T) {
	h := newHarness(t, denyRangePolicy+"  - deny: network\n    id: deny-port\n    hosts: [\"34.100.8.8:25\"]\n")
	h.res.set("mixed.example", ipDenied, ipPlain)
	h.res.set("blocked.example", ipDenied)
	h.res.set("port.example", "34.100.8.8")
	if ip, ok := h.guestLookup("mixed.example"); !ok || ip != ipPlain {
		t.Fatalf("mixed.example: %q %v", ip, ok)
	}
	if ip, ok := h.guestLookup("blocked.example"); ok {
		t.Fatalf("blocked.example: %q", ip)
	}
	h.waitRecord("denied answer", func(r audit.Record) bool {
		return r.Host == "blocked.example" && r.Decision == "deny" && r.RuleID == "deny-range" && r.IP == ipDenied
	})
	// A deny rule for one port does not deny the address.
	if ip, ok := h.guestLookup("port.example"); !ok || ip != "34.100.8.8" {
		t.Fatalf("port.example: %q %v", ip, ok)
	}
}
