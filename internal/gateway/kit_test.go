package gateway

import (
	"bufio"
	"crypto/tls"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Public test addresses of the kit hosts.
const (
	ipBounded = "34.100.0.60"
	ipKitOpen = "34.100.0.61"
)

// newKitHarness returns a harness whose sandbox has kit rules in the
// runtime phase: bounded.example allows only GET requests under /ok/, and
// kitopen.example allows all traffic.
func newKitHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, testPolicy)
	rules := []policy.Rule{
		{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"bounded.example"}},
		{Action: policy.Allow, Kind: policy.KindHTTP, Hosts: []string{"bounded.example"}, Methods: []string{"GET"}, Paths: []string{"/ok/**"}},
		{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"kitopen.example"}},
		// A kit rule cannot open a private address, also not with an IP
		// or CIDR rule.
		{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"kitprivate.example", "10.77.0.0/16"}},
	}
	if err := h.engine.SetKitRules(sandboxName, nil, rules); err != nil {
		t.Fatal(err)
	}
	if err := h.engine.SetKitPhase(sandboxName, policy.KitPhaseRuntime); err != nil {
		t.Fatal(err)
	}
	return h
}

// TestKitHTTPOnly checks a host that the kits allow only for some HTTP
// requests: the gateway checks each request, refuses traffic that is not
// HTTP, and refuses a connection that it cannot decrypt.
func TestKitHTTPOnly(t *testing.T) {
	h := newKitHarness(t)
	h.upstreamTLS(ipBounded, http.HandlerFunc(echo), "bounded.example")
	h.upstreamTLS(ipKitOpen, http.HandlerFunc(echo), "kitopen.example")
	c := h.client(false)

	t.Run("requests", func(t *testing.T) {
		resp, body := get(t, c, "GET", "https://bounded.example/ok/x", nil, nil)
		if resp.StatusCode != 200 || !signedBy(resp, h.gwRoots) || !strings.Contains(body, "path=/ok/x") {
			t.Fatalf("GET: %d %s", resp.StatusCode, body)
		}
		resp, body = get(t, c, "POST", "https://bounded.example/ok/x", strings.NewReader("data"), nil)
		if resp.StatusCode != 403 || !strings.Contains(body, policy.RuleHTTPNarrowed) || !strings.Contains(body, "The kits of the sandbox allow only some HTTP requests") {
			t.Fatalf("POST: %d %s", resp.StatusCode, body)
		}
		h.waitRecord("kit HTTP deny", func(r audit.Record) bool {
			return r.PathType == audit.PathIntercepted && r.Host == "bounded.example" && r.Method == "POST" &&
				r.Decision == "deny" && r.RuleID == policy.RuleHTTPNarrowed && r.Status == 403
		})
	})

	ip, ok := h.guestLookup("bounded.example")
	if !ok || ip != ipBounded {
		t.Fatalf("lookup of bounded.example: %q %v", ip, ok)
	}

	t.Run("raw TCP", func(t *testing.T) {
		conn := h.open(ip + ":443")
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, "SSH-2.0-test\r\n")
		if _, err := conn.Read(make([]byte, 1)); err == nil {
			t.Fatal("raw TCP to a bounded host got an answer")
		}
		h.waitRecord("kit http-only, raw TCP", func(r audit.Record) bool {
			return r.PathType == audit.PathTCP && r.Host == "bounded.example" && r.Decision == "deny" && r.RuleID == policy.RuleKitHTTPOnly
		})
	})

	t.Run("pinned client", func(t *testing.T) {
		// The client trusts only the CA of the upstream server, as a
		// client that pins its certificates does.
		conn := h.open(ip + ":443")
		tc := tls.Client(conn, &tls.Config{ServerName: "bounded.example", RootCAs: h.upRoots})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		if err := tc.Handshake(); err == nil {
			t.Fatal("a pinned client connected to a bounded host")
		}
		r := h.waitRecord("kit http-only, handshake", func(r audit.Record) bool {
			return r.PathType == audit.PathTransparent && r.Host == "bounded.example" && r.RuleID == policy.RuleKitHTTPOnly
		})
		if r.Decision != "deny" || !strings.Contains(r.Reason, "pin") {
			t.Fatalf("record %+v", r)
		}
	})

	t.Run("tunnel", func(t *testing.T) {
		conn := h.open("192.168.127.1:3128")
		br := bufio.NewReader(conn)
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		resp, _ := rawRequest(t, conn, br, "CONNECT bounded.example:443 HTTP/1.1\r\nHost: bounded.example:443\r\n\r\n")
		if resp.StatusCode != 200 {
			t.Fatalf("CONNECT: %d", resp.StatusCode)
		}
		_, _ = io.WriteString(conn, "SSH-2.0-test\r\n")
		if _, err := br.ReadByte(); err == nil {
			t.Fatal("raw data in a tunnel to a bounded host got an answer")
		}
		h.waitRecord("kit http-only, tunnel", func(r audit.Record) bool {
			return r.PathType == audit.PathForward && r.Host == "bounded.example" && r.Decision == "deny" && r.RuleID == policy.RuleKitHTTPOnly
		})
	})

	t.Run("open host", func(t *testing.T) {
		resp, body := get(t, c, "POST", "https://kitopen.example/any", strings.NewReader("data"), nil)
		if resp.StatusCode != 200 || !signedBy(resp, h.upRoots) {
			t.Fatalf("open host: %d %s", resp.StatusCode, body)
		}
	})

	t.Run("private address", func(t *testing.T) {
		h.res.set("kitprivate.example", "10.77.0.5")
		ans := h.query(question("kitprivate.example", dns.TypeA), "udp")
		if ans.Rcode != dns.RcodeSuccess || len(ans.Answer) != 0 {
			t.Fatalf("a kit CIDR rule opened a private address: %v", ans)
		}
	})

	t.Run("default deny", func(t *testing.T) {
		if _, ok := h.guestLookup("nothere.example"); ok {
			t.Fatal("a name that no rule allows resolves")
		}
		h.waitRecord("kit default deny, DNS", func(r audit.Record) bool {
			return r.PathType == audit.PathDNS && r.Host == "nothere.example" && r.Decision == "deny" && r.RuleID == policy.RuleKitDefaultDeny
		})
		resp, body := get(t, h.proxyClient(), "GET", "http://nothere.example/", nil, nil)
		if resp.StatusCode != 403 || !strings.Contains(body, policy.RuleKitDefaultDeny) || !strings.Contains(body, "sandpit policy allow network nothere.example") {
			t.Fatalf("default deny: %d %s", resp.StatusCode, body)
		}
	})
}

// TestKitBlockedHints checks the hints of the blocked page for the rules of
// the kits.
func TestKitBlockedHints(t *testing.T) {
	for _, c := range []struct {
		rule, reason, want string
	}{
		{policy.RuleKitDefaultDeny, "No rule allows x.example.", "sandpit policy allow network x.example"},
		{policy.RuleKitHTTPOnly, "The kits allow only some requests.", "allow only some HTTP requests"},
		{"k-0123abcd", "Rule k-0123abcd of the kits denies x.example.", "changes only when the kits"},
		// A user rule can have an ID that starts with "k-".
		{"k-mine", "Rule k-mine denies x.example.", "sandpit policy rm k-mine"},
		{policy.RuleHTTPNarrowed, "The HTTP rules of the kits for x.example do not allow it.", "sandpit policy allow network x.example"},
		{policy.RuleHTTPNarrowed, "The HTTP rules for x.example do not allow it.", "sandpit policy allow http x.example"},
	} {
		_, _, body := BlockedPage("x.example", c.rule, c.reason)
		if !strings.Contains(string(body), c.want) {
			t.Errorf("%s: the page has no %q:\n%s", c.rule, c.want, body)
		}
	}
}
