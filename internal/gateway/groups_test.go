package gateway

import (
	"bufio"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// TestGroupDownloads checks a group with downloads from a shared storage
// host, on the path of the guest: the gateway decrypts the connection, allows
// the downloads of the group, and refuses each other request and each other
// protocol.
func TestGroupDownloads(t *testing.T) {
	h := newHarness(t, "default: deny-all\nrules:\n  - {allow: group, groups: [puppeteer], id: browsers}\n")
	const host = "storage.googleapis.com"
	h.upstreamTLS("34.100.0.78", http.HandlerFunc(echo), host)
	c := h.proxyClient()

	resp, body := get(t, c, "GET", "https://"+host+"/chrome-for-testing-public/chrome.zip", nil, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/chrome-for-testing-public/chrome.zip") {
		t.Fatalf("download: %d %q", resp.StatusCode, body)
	}
	h.waitRecord("download", func(r audit.Record) bool {
		return r.Host == host && r.Method == "GET" && r.Decision == "allow" && r.RuleID == "browsers" && strings.Contains(r.Reason, "group puppeteer")
	})
	for _, tc := range []struct{ method, path string }{
		{"PUT", "/chrome-for-testing-public/chrome.zip"},
		{"GET", "/my-bucket/data"},
		{"POST", "/upload/storage/v1/b/my-bucket/o"},
	} {
		resp, body = get(t, c, tc.method, "https://"+host+tc.path, strings.NewReader("x"), nil)
		if resp.StatusCode != http.StatusForbidden || resp.Header.Get(blockedHeader) != policy.RuleHTTPNarrowed ||
			!strings.Contains(body, "sandpit policy allow http "+host+":443 --method "+tc.method+" --path "+tc.path+" --sandbox "+sandboxName+"\n") {
			t.Errorf("%s %s: %d %q", tc.method, tc.path, resp.StatusCode, body)
		}
	}
	// A tunnel with another protocol.
	conn := h.open("192.168.127.1:3128")
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, _ = io.WriteString(conn, "CONNECT "+host+":443 HTTP/1.1\r\nHost: "+host+":443\r\n\r\n")
	br := bufio.NewReader(conn)
	cr, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || cr.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: %v %v", cr, err)
	}
	_, _ = io.WriteString(conn, "SSH-2.0-test\r\n")
	if b, _ := io.ReadAll(br); len(b) != 0 {
		t.Errorf("the tunnel gave %q", b)
	}
	h.waitRecord("other protocol", func(r audit.Record) bool {
		return r.Host == host && r.Decision == "deny" && r.RuleID == ruleNoInterception
	})

	// The rule of the user for the host opens all of it.
	if _, err := h.engine.AddRule(policy.Rule{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{host + ":443"}}); err != nil {
		t.Fatal(err)
	}
	resp, body = get(t, h.proxyClient(), "PUT", "https://"+host+"/my-bucket/data", strings.NewReader("x"), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/my-bucket/data") {
		t.Errorf("PUT with a rule of the user: %d %q", resp.StatusCode, body)
	}
}

// TestApprovalOfDownloadHost checks that an approval for one connection opens
// a host that the preset opens only for downloads: the bounded rules of the
// preset must not narrow the answer of the user.
func TestApprovalOfDownloadHost(t *testing.T) {
	e, err := policy.NewEngine(policy.Options{Approvals: func() bool { return true }})
	if err != nil {
		t.Fatal(err)
	}
	req := policy.Request{Sandbox: "s", Host: "storage.googleapis.com", Port: 443, Method: "PUT", Path: "/my-bucket/data", Phase: policy.PhaseHTTP}
	ask := e.Decide(t.Context(), req)
	if ask.Action != policy.Ask {
		t.Fatalf("decision %s %s", ask.Action, ask.Reason)
	}
	d := narrowOnce(e.HostRules("s"), req, policy.Decision{Action: policy.Allow, RuleID: policy.RuleApprovalOnce})
	if d.Action != policy.Allow {
		t.Errorf("the approval was narrowed: %s", d.Reason)
	}
}
