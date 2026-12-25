package gateway

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
)

// TestFailedConnectionRecords checks that a program that tries an allowed host
// that is down again and again does not flood the audit log. The guest gets
// each of these answers at once, with no connection to a server.
func TestFailedConnectionRecords(t *testing.T) {
	const tries, repeats = 30, 5
	for _, c := range []struct {
		name string
		// try makes one connection or request to the host that is down.
		try  func(t *testing.T, h *harness) func(i int)
		host string
		// records is the number of records of one try.
		records int
	}{
		{"HTTP through the proxy, name with no address", func(t *testing.T, h *harness) func(int) {
			c := h.proxyClient()
			return func(i int) {
				if resp, _ := get(t, c, "GET", fmt.Sprintf("http://plain.example/%d", i), nil, nil); resp.StatusCode != http.StatusBadGateway {
					t.Fatalf("status %d", resp.StatusCode)
				}
			}
		}, "plain.example", 1},
		{"HTTP through the proxy, refused", func(t *testing.T, h *harness) func(int) {
			h.res.set("plain.example", ipPlain)
			c := h.proxyClient()
			return func(i int) {
				if resp, _ := get(t, c, "GET", fmt.Sprintf("http://plain.example/%d", i), nil, nil); resp.StatusCode != http.StatusBadGateway {
					t.Fatalf("status %d", resp.StatusCode)
				}
			}
		}, "plain.example", 1},
		{"CONNECT", func(t *testing.T, h *harness) func(int) {
			return func(int) {
				conn := h.open("192.168.127.1:3128")
				defer conn.Close()
				resp, _ := rawRequest(t, conn, bufio.NewReader(conn), "CONNECT allowed.example:443 HTTP/1.1\r\nHost: allowed.example:443\r\n\r\n")
				if resp.StatusCode != http.StatusBadGateway {
					t.Fatalf("status %d", resp.StatusCode)
				}
			}
		}, "allowed.example", 1},
		{"transparent TLS", func(t *testing.T, h *harness) func(int) {
			h.res.set("allowed.example", ipAllowed)
			if _, ok := h.guestLookup("allowed.example"); !ok {
				t.Fatal("lookup")
			}
			return func(int) {
				tc := tls.Client(h.open(ipAllowed+":443"), &tls.Config{ServerName: "allowed.example", RootCAs: h.upRoots})
				defer tc.Close()
				_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
				if tc.Handshake() == nil {
					t.Fatal("a handshake with no server")
				}
			}
		}, "allowed.example", 1},
		// These connections have a record, and their request has one too.
		{"TLS that the gateway decrypts", func(t *testing.T, h *harness) func(int) {
			h.res.set("api.anthropic.com", ipAnthropic)
			return func(i int) {
				c := h.client(false)
				defer c.CloseIdleConnections()
				if resp, _ := get(t, c, "GET", fmt.Sprintf("https://api.anthropic.com/v1/%d", i), nil, nil); resp.StatusCode != http.StatusBadGateway {
					t.Fatalf("status %d", resp.StatusCode)
				}
			}
		}, "api.anthropic.com", 2},
		{"a guest that does not trust the CA", func(t *testing.T, h *harness) func(int) {
			h.res.set("api.anthropic.com", ipAnthropic)
			if _, ok := h.guestLookup("api.anthropic.com"); !ok {
				t.Fatal("lookup")
			}
			return func(int) {
				tc := tls.Client(h.open(ipAnthropic+":443"), &tls.Config{ServerName: "api.anthropic.com", RootCAs: h.upRoots})
				defer tc.Close()
				_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
				if tc.Handshake() == nil {
					t.Fatal("a handshake with the CA of the gateway")
				}
			}
		}, "api.anthropic.com", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			setAuditLimits(t, repeats, 1, 1000)
			auditLimits.Window = time.Minute
			h := newHarness(t, testPolicy)
			try := c.try(t, h)
			for i := range tries {
				try(i)
			}
			failed := func(r audit.Record) bool { return r.Host == c.host && r.PathType != audit.PathDNS }
			if n := waitCounted(t, h, tries*c.records, failed); n > repeats*c.records {
				t.Errorf("%d full records for %d connections", n, tries)
			}
			for _, r := range h.records(failed) {
				if r.Decision != "allow" || r.Count > 0 && (r.Path != "" || r.Method != "") && c.records == 1 {
					t.Errorf("record %+v", r)
				}
			}
		})
	}
}

// TestConnectedRecords checks that a connection to a server always has its own
// record, also when the server gives no answer: the guest can send data on it.
func TestConnectedRecords(t *testing.T) {
	setAuditLimits(t, 2, 1, 2)
	h := newHarness(t, testPolicy)
	h.upstreamHTTP(ipPlain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		panic(http.ErrAbortHandler) // Close the connection with no answer.
	}), "plain.example")
	c := h.proxyClient()
	for i := range 20 {
		if resp, _ := get(t, c, "POST", fmt.Sprintf("http://plain.example/%d", i), strings.NewReader("data"), nil); resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status %d", resp.StatusCode)
		}
	}
	sent := func(r audit.Record) bool { return r.Host == "plain.example" && r.BytesSent == 4 && r.Count == 0 }
	for deadline := time.Now().Add(10 * time.Second); len(h.records(sent)) != 20; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d records, want 20", len(h.records(sent)))
		}
	}
}
