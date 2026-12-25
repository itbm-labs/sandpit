package gateway

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/policy"
)

func TestBlockedPageMisuseHint(t *testing.T) {
	custom := &credentials.Misuse{Service: "stripe", Custom: true, Where: "header", Host: "evil.example"}
	customReal := &credentials.Misuse{Service: "stripe", Custom: true, Real: true, Where: "body", Host: "evil.example"}
	builtin := &credentials.Misuse{Service: "anthropic", Where: "header", Host: "evil.example"}
	// A built-in service with a name that looks like the custom text must
	// not get the custom hint.
	spoof := &credentials.Misuse{Service: "custom secret x", Where: "header", Host: "evil.example"}

	cases := []struct {
		name    string
		reason  string
		want    string
		notWant string
	}{
		{"custom placeholder", custom.Error(), "\"sandpit secret ls\" shows the host", "default API host"},
		{"custom real value", customReal.Error(), "only into HTTPS requests", "default API host"},
		{"built-in service", builtin.Error(), "Use the default API host of the service", "sandpit secret ls"},
		{"built-in spoof", spoof.Error(), "Use the default API host of the service", "sandpit secret ls"},
		{"no reason", "", "Use the default API host of the service", "sandpit secret ls"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, h, body := blockedPage(block{host: "evil.example", ruleID: ruleCredentialMisuse, reason: tc.reason})
			if status != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", status)
			}
			if got := h.Get("Content-Type"); got != "text/plain; charset=utf-8" {
				t.Fatalf("Content-Type = %q", got)
			}
			page := string(body)
			if !strings.Contains(page, tc.want) {
				t.Errorf("page does not contain %q:\n%s", tc.want, page)
			}
			if strings.Contains(page, tc.notWant) {
				t.Errorf("page contains %q:\n%s", tc.notWant, page)
			}
			if !strings.Contains(page, "sandpit policy log") {
				t.Errorf("page does not point to the policy log:\n%s", page)
			}
			if strings.Contains(page, "sandpit policy rm") {
				t.Errorf("page tells the user to remove a built-in rule:\n%s", page)
			}
		})
	}
}

func TestAllowHintOtherRules(t *testing.T) {
	cases := []struct {
		ruleID string
		want   string
	}{
		{policy.RuleGateway, "No rule can allow an address of the sandbox network."},
		{policy.RulePresetDefault, "sandpit policy allow network example.com"},
		{policy.RuleHTTPNarrowed, "sandpit policy allow http example.com"},
		{"r-12345678", "sandpit policy rm r-12345678"},
		{policy.RulePublishedPort, "No rule can allow the host address of a published port."},
	}
	for _, tc := range cases {
		// A reason with the custom misuse text must not change the hint of
		// another rule.
		got := block{host: "example.com", ruleID: tc.ruleID, reason: "credential misuse: a placeholder of custom secret x"}.hint()
		if !strings.Contains(got, tc.want) {
			t.Errorf("hint(%q) = %q, want it to contain %q", tc.ruleID, got, tc.want)
		}
		if strings.Contains(got, "sandpit secret ls") {
			t.Errorf("hint(%q) = %q has the custom secret hint", tc.ruleID, got)
		}
	}
}

// TestBlockedPagePublishedPort checks that the blocked page of a published
// port does not tell the user to remove the built-in rule, which no command
// can remove.
func TestBlockedPagePublishedPort(t *testing.T) {
	reason := "host.sandpit.internal:8080 is a published port of a sandbox."
	_, _, body := blockedPage(block{host: "host.sandpit.internal", ruleID: policy.RulePublishedPort, reason: reason})
	page := string(body)
	if !strings.Contains(page, "connect to the guest port on 127.0.0.1") {
		t.Errorf("page does not tell the user what to do:\n%s", page)
	}
	if strings.Contains(page, "sandpit policy rm") || strings.Contains(page, "sandpit policy allow") {
		t.Errorf("page tells the user to change a rule:\n%s", page)
	}
}

// TestBlockedPageCommand checks that the page has the complete command for
// the request, and that a guest cannot put shell syntax into it.
func TestBlockedPageCommand(t *testing.T) {
	orgRule := &policy.Rule{ID: "o-01234567", Source: policy.SourceOrg}
	for _, tc := range []struct {
		name    string
		b       block
		want    string
		notWant string
	}{
		{"preset", block{host: "api.stripe.com", port: 443, ruleID: policy.RulePresetDefault},
			"  sandpit policy allow network api.stripe.com:443 --sandbox alp\n", ""},
		{"address", block{host: "2001:db8::1", port: 443, ruleID: policy.RulePresetDefault},
			"  sandpit policy allow network [2001:db8::1]:443 --sandbox alp\n", ""},
		{"host service", block{host: "host.sandpit.internal", port: 18471, ruleID: policy.RuleHostServices},
			"  sandpit policy allow network host.sandpit.internal:18471 --sandbox alp\n", "PORT"},
		{"private address", block{host: "10.0.0.5", port: 8080, ruleID: policy.RulePrivateAddress},
			"  sandpit policy allow network 10.0.0.5:8080 --sandbox alp\n", "10.1.2.3"},
		{"name with a private address", block{host: "db.example", port: 5432, ruleID: policy.RulePrivateAddress},
			"  sandpit policy allow network 10.1.2.3:22 --sandbox alp\n", "allow network db.example"},
		{"metadata address", block{host: "169.254.169.254", port: 80, ruleID: policy.RulePrivateAddress},
			"Only an IP or CIDR rule can allow it", "allow network 169.254"},
		{"loopback", block{host: "localhost", port: 3000, ruleID: policy.RulePrivateAddress},
			"  sandpit policy allow network host.sandpit.internal:3000 --sandbox alp\n", "allow network localhost"},
		{"http rule", block{host: "api.github.com", port: 443, method: "POST", path: "/repos/a/b/issues", ruleID: policy.RuleHTTPNarrowed},
			"  sandpit policy allow http api.github.com:443 --method POST --path /repos/a/b/issues --sandbox alp\n", ""},
		{"http rule, escapes", block{host: "api.github.com", port: 443, method: "PROPFIND", path: "/repos/a%20b/c'd;id/x", ruleID: policy.RuleHTTPNarrowed},
			"  sandpit policy allow http api.github.com:443 --method ANY --path '/repos/*/*/x' --sandbox alp\n", ";id"},
		{"http rule, no path", block{host: "api.github.com", port: 443, method: "OPTIONS", path: "*", ruleID: policy.RuleHTTPNarrowed},
			"  sandpit policy allow http api.github.com:443 --method OPTIONS --sandbox alp\n", "--path"},
		{"kit http rule", block{host: "api.github.com", port: 443, ruleID: policy.RuleHTTPNarrowed, reason: "The HTTP rules of the kits of the sandbox do not allow it."},
			"  sandpit policy allow network api.github.com:443 --sandbox alp\n", "allow http"},
		{"group", block{host: "cdn.playwright.dev", port: 443, ruleID: policy.RulePresetDefault},
			"  sandpit policy allow group playwright --sandbox alp\n", ""},
		{"group, own host", block{host: "cdn.playwright.dev", port: 443, ruleID: policy.RulePresetDefault},
			"  sandpit policy allow network cdn.playwright.dev:443 --sandbox alp\n", ""},
		{"group, download path", block{host: "storage.googleapis.com", port: 443, method: "GET", path: "/chrome-for-testing-public/x.zip", ruleID: policy.RulePresetDefault},
			"  sandpit policy allow group puppeteer --sandbox alp\n", ""},
		{"group, other path", block{host: "storage.googleapis.com", port: 443, method: "GET", path: "/evil/x.zip", ruleID: policy.RulePresetDefault},
			"  sandpit policy allow network storage.googleapis.com:443 --sandbox alp\n", "allow group"},
		{"group, deny rule", block{host: "cdn.playwright.dev", port: 443, ruleID: "no-playwright"},
			"  sandpit policy rm no-playwright\n", "allow group"},
		{"shell syntax in the host", block{host: "x$(id).example", port: 443, ruleID: policy.RulePresetDefault},
			"  sandpit policy allow network HOST:443 --sandbox alp\n", "network x"},
		{"option as the host", block{host: "--all", port: 443, ruleID: policy.RulePresetDefault},
			"  sandpit policy allow network HOST:443 --sandbox alp\n", "network --"},
		{"deny rule", block{host: "x.example", port: 443, ruleID: "deny-x"},
			"  sandpit policy rm deny-x\n", "allow network"},
		{"organisation", block{host: "x.example", port: 443, ruleID: policy.RuleOrgNotAllowed},
			"  sandpit policy org show\n", "policy rm"},
		{"organisation rule", block{host: "x.example", port: 443, ruleID: orgRule.ID, rule: orgRule},
			"  sandpit policy org show\n", "policy rm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.b.sandbox = "alp"
			_, h, body := blockedPage(tc.b)
			page := string(body)
			if !strings.Contains(page, tc.want) {
				t.Errorf("the page has no %q:\n%s", tc.want, page)
			}
			_, hint, _ := strings.Cut(page, "\n\n")
			_, hint, _ = strings.Cut(hint, "\n\n")
			if tc.notWant != "" && strings.Contains(hint, tc.notWant) {
				t.Errorf("the hint has %q:\n%s", tc.notWant, page)
			}
			if h.Get("X-Sandpit-Blocked") != tc.b.ruleID {
				t.Errorf("X-Sandpit-Blocked: %q", h.Get("X-Sandpit-Blocked"))
			}
		})
	}
}

// TestConnectBlocked checks the answer to a CONNECT that the policy blocks.
// Programs show only the status line, so it must name Sandpit and the rule.
func TestConnectBlocked(t *testing.T) {
	h := newHarness(t, testPolicy)
	h.upstreamTLS("10.7.7.7", http.HandlerFunc(echo), "allowed.example")
	t.Run("answer", func(t *testing.T) {
		conn := h.open("192.168.127.1:3128")
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.WriteString(conn, "CONNECT nothing.example:8443 HTTP/1.1\r\nHost: nothing.example:8443\r\n\r\n")
		b, err := io.ReadAll(conn)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(string(b))), &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("%v in %q", err, b)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.Status != "403 Blocked by Sandpit policy (preset:default-deny)" || !resp.Close ||
			resp.Header.Get("X-Sandpit-Blocked") != policy.RulePresetDefault ||
			!strings.Contains(string(body), "sandpit policy allow network nothing.example:8443 --sandbox "+sandboxName+"\n") {
			t.Fatalf("%q %v %v\n%s", resp.Status, resp.Header, err, body)
		}
		h.waitRecord("deny", func(r audit.Record) bool {
			return r.Host == "nothing.example" && r.Decision == "deny" && r.Port == 8443
		})
	})
	t.Run("Go client", func(t *testing.T) {
		_, err := h.proxyClient().Get("https://nothing.example/")
		if err == nil || !strings.Contains(err.Error(), "Blocked by Sandpit policy (preset:default-deny)") {
			t.Fatalf("error %v", err)
		}
	})
	t.Run("private address", func(t *testing.T) {
		_, err := h.proxyClient().Get("https://allowed.example/")
		if err == nil || !strings.Contains(err.Error(), "Blocked by Sandpit policy (builtin:private-address)") {
			t.Fatalf("error %v", err)
		}
	})
	t.Run("dial failure", func(t *testing.T) {
		h.res.set("plain.example", "34.100.0.99")
		_, err := h.proxyClient().Get("https://plain.example/")
		if err == nil || !strings.Contains(err.Error(), "Sandpit cannot connect to plain.example:443") {
			t.Fatalf("error %v", err)
		}
	})
}

// TestRefuseConnectText checks that the text of the status line cannot add a
// header.
func TestRefuseConnectText(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	go func() {
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			refuseBlocked(w, block{host: "a\r\nb", ruleID: "x\r\nX-Evil: 1\u00e9"})
		})}
		tc := newTrackedConn(c2)
		_ = srv.Serve(newOneConnListener(tc, tc.done))
	}()
	_ = c1.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = io.WriteString(c1, "CONNECT a:1 HTTP/1.1\r\nHost: a:1\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c1), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != "403 Blocked by Sandpit policy (x??X-Evil: 1?)" || resp.Header.Get("X-Evil") != "" {
		t.Fatalf("%q %v", resp.Status, resp.Header)
	}
}

// TestBlockedTLSAlert checks that a guest whose TLS connection the policy
// blocks gets the alert access_denied, on the transparent path and in a
// CONNECT tunnel.
func TestBlockedTLSAlert(t *testing.T) {
	shortSniff(t)
	h := newHarness(t, testPolicy)
	h.upstreamTLS(ipAllowed, http.HandlerFunc(echo), "allowed.example")
	h.res.set("rebind.example", "10.7.7.7")
	const want = "tls: access denied"
	handshake := func(conn net.Conn, name string) error {
		tc := tls.Client(conn, &tls.Config{ServerName: name, RootCAs: h.upRoots})
		_ = tc.SetDeadline(time.Now().Add(10 * time.Second))
		defer tc.Close()
		return tc.Handshake()
	}
	for _, name := range []string{"denied.example", "nothing.example", "rebind.example"} {
		if err := handshake(h.open(ipAllowed+":443"), name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v", name, err)
		}
	}
	conn, br := connectTunnel(t, h, "allowed.example:443")
	if err := handshake(&bufConn{Conn: conn, r: br}, "denied.example"); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("tunnel: error %v", err)
	}
	h.waitRecord("deny", func(r audit.Record) bool {
		return r.Host == "denied.example" && r.PathType == audit.PathForward && r.Decision == "deny"
	})
	// A ClientHello that is not complete.
	conn = h.open(ipAllowed + ":443")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	_, _ = conn.Write([]byte{0x16, 0x03, 0x01, 0x02, 0x00, 0x01})
	if b, _ := io.ReadAll(conn); string(b) != string(alertAccessDenied) {
		t.Errorf("incomplete hello: %x", b)
	}
	// An allowed connection still works.
	if err := handshake(h.open(ipAllowed+":443"), "allowed.example"); err != nil {
		t.Errorf("allowed: %v", err)
	}
}

// TestApprovalReasons checks that the audit log tells apart the three causes
// of a deny with approvals on: the answer of the user, no answer in time, and
// too many approvals that wait.
func TestApprovalReasons(t *testing.T) {
	h := newHarness(t, "default: deny-all\n")
	h.approvalOn.Store(true)
	send := func(host string) (int, string) {
		resp, body := get(t, h.proxyClient(), "GET", "http://"+host+"/", nil, nil)
		return resp.StatusCode, body
	}
	check := func(host, ruleID, reason string) {
		t.Helper()
		r := h.waitRecord(host, func(r audit.Record) bool { return r.Host == host && r.PathType == audit.PathForward })
		if r.Decision != "deny" || r.RuleID != ruleID || !strings.Contains(r.Reason, reason) {
			t.Errorf("record %+v", r)
		}
	}
	waiting := func(n int) []approvals.Pending {
		t.Helper()
		for range 500 {
			if p := h.appr.List(); len(p) == n {
				return p
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%d approvals wait, want %d", len(h.appr.List()), n)
		return nil
	}
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() { send(fmt.Sprintf("wait%d.example", i)) })
	}
	pending := waiting(5)
	if code, body := send("sixth.example"); code != 403 || !strings.Contains(body, "sandpit approvals") {
		t.Errorf("over the limit: %d %s", code, body)
	}
	check("sixth.example", policy.RuleApprovalLimit, "5 approvals already wait")
	for _, p := range pending {
		if _, err := h.appr.Answer(p.ID, approvals.Answer{Decision: policy.Deny}); err != nil {
			t.Error(err)
		}
	}
	wg.Wait()
	check("wait0.example", policy.RuleApprovalDenied, "The user denied the connection.")

	h.approvalTimeout.Store(int64(50 * time.Millisecond))
	send("late.example")
	check("late.example", policy.RuleApprovalTimeout, "did not answer the approval in 50ms")
}
