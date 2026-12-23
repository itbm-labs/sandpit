package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

const (
	ipMCP      = "34.100.0.70"
	ipMCP2     = "34.100.0.71"
	ipMCPPlain = "34.100.0.72"
	mcpHost    = "mcp.example"
	mcpRuleID  = "mcp:global/fake"
	// secretPath stands for a key in the path of a server URL. No record
	// or error may have it.
	secretPath = "/k-0123456789abcdef/mcp"
)

// implicitFor allows one host and port, with the rule ID id.
func implicitFor(host string, port uint16, id string) ImplicitAllow {
	return func(h string, p uint16) (string, bool) {
		if h == host && p == port {
			return id, true
		}
		return "", false
	}
}

// upstreamClient returns a client that sends its requests through tr and
// does not follow redirects.
func upstreamClient(t *testing.T, tr *UpstreamTransport) *http.Client {
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{
		Transport:     tr,
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// upstreamDo sends one request. It returns the body, or the error.
func upstreamDo(t *testing.T, c *http.Client, method, rawURL string, hdr map[string]string) (*http.Response, string, error) {
	t.Helper()
	req, err := http.NewRequest(method, rawURL, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b), nil
}

// wantDenied checks that err is an *UpstreamDenied with the rule, and that
// its text has no path.
func wantDenied(t *testing.T, err error, ruleID string) *UpstreamDenied {
	t.Helper()
	var ud *UpstreamDenied
	if !errors.As(err, &ud) {
		t.Fatalf("error %v, want *UpstreamDenied", err)
	}
	if ruleID != "" && ud.Decision.RuleID != ruleID {
		t.Fatalf("rule %q, want %q: %v", ud.Decision.RuleID, ruleID, ud)
	}
	if strings.Contains(ud.Error(), secretPath) || strings.Contains(ud.Error(), "k-0123456789abcdef") {
		t.Fatalf("the error has the path: %v", ud)
	}
	return ud
}

// noPathInRecords checks that no record has the secret path.
func noPathInRecords(t *testing.T, h *harness) {
	t.Helper()
	for _, r := range h.records(func(audit.Record) bool { return true }) {
		if strings.Contains(r.Path+r.Reason, "k-0123456789abcdef") {
			t.Errorf("record with the path: %+v", r)
		}
	}
}

// The implicit allow lets the transport reach the host of a server
// definition that no rule matches. The transport adds no credentials and
// writes one record for the connection, with no path.
func TestUpstreamTransportImplicitAllow(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withDialRemote())
	h.upstreamTLS(ipMCP, http.HandlerFunc(echo), mcpHost)
	h.res.set("other.example", ipMCP2)
	tr := h.gw.UpstreamTransport(h.sb, "", implicitFor(mcpHost, 443, mcpRuleID))
	c := upstreamClient(t, tr)
	ph := placeholder(h.sb, "anthropic")

	for i := range 2 {
		resp, body, err := upstreamDo(t, c, http.MethodPost, "https://"+mcpHost+secretPath+"?q=1", map[string]string{
			"Authorization": "Bearer from-the-broker",
			"X-Api-Key":     ph,
		})
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		want := "method=POST path=" + secretPath + " host=" + mcpHost + " key=" + ph + " auth=Bearer from-the-broker proto=2"
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(body, want) {
			t.Fatalf("request %d: %d %q, want %q", i, resp.StatusCode, body, want)
		}
	}
	if n := h.dialCount(ipMCP + ":443"); n != 1 {
		t.Errorf("%d dials, want 1 (the second request uses the same connection)", n)
	}
	tr.CloseIdleConnections()
	r := h.waitRecord("connection record", func(r audit.Record) bool {
		return r.PathType == audit.PathMCP && r.Host == mcpHost && r.Decision == "allow"
	})
	if r.RuleID != mcpRuleID || r.IP != ipMCP || r.Port != 443 || r.Path != "" || r.Method != "" ||
		r.BytesSent == 0 || r.BytesReceived == 0 || r.Sandbox != sandboxName ||
		!strings.Contains(r.Reason, "approved MCP server definition") || !strings.Contains(r.Reason, "not the guest") {
		t.Errorf("record %+v", r)
	}

	// Another host, and another port of the host, get the default deny.
	for _, u := range []string{"https://other.example" + secretPath, "https://" + mcpHost + ":8443" + secretPath} {
		_, _, err := upstreamDo(t, c, http.MethodGet, u, nil)
		wantDenied(t, err, policy.RulePresetDefault)
	}
	if h.dialed(ipMCP2 + ":443") {
		t.Error("the transport dialled a denied host")
	}
	r = h.waitRecord("deny record", func(r audit.Record) bool {
		return r.PathType == audit.PathMCP && r.Host == "other.example" && r.Decision == "deny"
	})
	if r.RuleID != policy.RulePresetDefault || r.Method != http.MethodGet || r.Port != 443 || r.Path != "" {
		t.Errorf("deny record %+v", r)
	}
	noPathInRecords(t, h)
}

// A decision that is explicit, the organisation policy and the built-in
// blocks win over the implicit allow.
func TestUpstreamTransportExplicitWins(t *testing.T) {
	cases := []struct {
		name   string
		policy string
		setup  func(t *testing.T, h *harness)
		url    string
		// implicitHost is the host that the implicit allow names.
		implicitHost string
		implicitPort uint16
		want         string
	}{
		{
			name:   "deny rule",
			policy: "default: deny-all\nrules:\n  - deny: network\n    id: no-mcp\n    hosts: [\"mcp.example\"]\n",
			url:    "https://" + mcpHost + secretPath, implicitHost: mcpHost, implicitPort: 443,
			want: "no-mcp",
		},
		{
			name:   "deny rule for the address",
			policy: "default: deny-all\nrules:\n  - deny: network\n    id: no-addr\n    hosts: [\"" + ipMCP + "\"]\n",
			url:    "https://" + mcpHost + secretPath, implicitHost: mcpHost, implicitPort: 443,
			want: "no-addr",
		},
		{
			name:   "HTTP deny rule",
			policy: "default: deny-all\nrules:\n  - deny: http\n    id: no-key\n    hosts: [\"mcp.example\"]\n    paths: [\"/k-*/**\"]\n",
			url:    "https://" + mcpHost + secretPath, implicitHost: mcpHost, implicitPort: 443,
			want: "no-key",
		},
		{
			name:   "private address of a name",
			policy: "default: deny-all\n",
			setup:  func(_ *testing.T, h *harness) { h.res.set("private.example", "10.1.2.3") },
			url:    "https://private.example" + secretPath, implicitHost: "private.example", implicitPort: 443,
			want: policy.RulePrivateAddress,
		},
		{
			name:   "private address",
			policy: "default: deny-all\n",
			url:    "https://10.1.2.3" + secretPath, implicitHost: "10.1.2.3", implicitPort: 443,
			want: policy.RulePrivateAddress,
		},
		{
			name:   "loopback",
			policy: "default: deny-all\n",
			url:    "http://127.0.0.1:8080" + secretPath, implicitHost: "127.0.0.1", implicitPort: 8080,
			want: policy.RulePrivateAddress,
		},
		{
			name:   "sandbox network",
			policy: "default: deny-all\n",
			url:    "http://192.168.127.1:8811" + secretPath, implicitHost: "192.168.127.1", implicitPort: 8811,
			want: policy.RuleGateway,
		},
		{
			name:   "organisation closed mode",
			policy: "default: deny-all\n",
			setup: func(t *testing.T, h *harness) {
				setOrg(t, h, &policy.Org{State: policy.OrgActive, Mode: policy.OrgModeClosed, Rules: []policy.Rule{
					{ID: "other", Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"other.example"}},
				}})
			},
			url: "https://" + mcpHost + secretPath, implicitHost: mcpHost, implicitPort: 443,
			want: policy.RuleOrgNotAllowed,
		},
		{
			name:   "organisation deny rule",
			policy: "default: deny-all\n",
			setup: func(t *testing.T, h *harness) {
				setOrg(t, h, &policy.Org{State: policy.OrgActive, Mode: policy.OrgModeOpen, Rules: []policy.Rule{
					{ID: "no-mcp", Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{mcpHost}},
				}})
			},
			url: "https://" + mcpHost + secretPath, implicitHost: mcpHost, implicitPort: 443,
			want: "org-no-mcp",
		},
		{
			name:   "organisation policy not valid",
			policy: "default: allow-all\n",
			setup: func(t *testing.T, h *harness) {
				setOrg(t, h, &policy.Org{State: policy.OrgInvalid})
			},
			url: "https://" + mcpHost + secretPath, implicitHost: mcpHost, implicitPort: 443,
			want: policy.RuleOrgInvalid,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.policy, withDialRemote())
			h.upstreamTLS(ipMCP, http.HandlerFunc(echo), mcpHost)
			if tc.setup != nil {
				tc.setup(t, h)
			}
			tr := h.gw.UpstreamTransport(h.sb, audit.PathMCP, implicitFor(tc.implicitHost, tc.implicitPort, mcpRuleID))
			_, _, err := upstreamDo(t, upstreamClient(t, tr), http.MethodGet, tc.url, nil)
			ud := wantDenied(t, err, tc.want)
			if ud.Decision.RuleID == mcpRuleID || ud.Decision.Action != policy.Deny {
				t.Fatalf("decision %+v", ud.Decision)
			}
			h.mu.Lock()
			dials := append([]string(nil), h.dials...)
			h.mu.Unlock()
			if len(dials) != 0 {
				t.Errorf("the transport dialled %v", dials)
			}
			r := h.waitRecord("deny record", func(r audit.Record) bool {
				return r.PathType == audit.PathMCP && r.Decision == "deny"
			})
			if r.RuleID != ud.Decision.RuleID || r.Method != http.MethodGet {
				t.Errorf("record %+v", r)
			}
			noPathInRecords(t, h)
		})
	}
}

// setOrg installs an organisation policy.
func setOrg(t *testing.T, h *harness, o *policy.Org) {
	t.Helper()
	err := h.engine.SetOrg(o)
	if err != nil && o.State == policy.OrgActive {
		t.Fatal(err)
	}
}

// The open mode of the organisation policy lets the implicit allow apply,
// and an allow rule of the organisation allows as a rule does.
func TestUpstreamTransportOrgOpen(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withDialRemote())
	h.upstreamTLS(ipMCP, http.HandlerFunc(echo), mcpHost)
	h.upstreamTLS(ipMCP2, http.HandlerFunc(echo), "org.example")
	setOrg(t, h, &policy.Org{State: policy.OrgActive, Mode: policy.OrgModeOpen, Rules: []policy.Rule{
		{ID: "org-host", Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"org.example"}},
	}})
	tr := h.gw.UpstreamTransport(h.sb, "", implicitFor(mcpHost, 443, mcpRuleID))
	c := upstreamClient(t, tr)
	for _, u := range []string{"https://" + mcpHost + "/mcp", "https://org.example/mcp"} {
		resp, body, err := upstreamDo(t, c, http.MethodGet, u, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: %v %q", u, err, body)
		}
	}
	tr.CloseIdleConnections()
	r := h.waitRecord("org record", func(r audit.Record) bool {
		return r.PathType == audit.PathMCP && r.Host == "org.example" && r.Decision == "allow"
	})
	if r.RuleID != "org-org-host" {
		t.Errorf("record %+v", r)
	}
}

// The HTTP allow rules of the host narrow the implicit allow, as they
// narrow an allow rule. The reasons have no path.
func TestUpstreamTransportHTTPRules(t *testing.T) {
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: http\n    id: post-only\n    hosts: [\"mcp.example\"]\n    methods: [POST]\n    paths: [\"/k-*/mcp\"]\n"+
		"  - allow: network\n    id: net\n    hosts: [\"rules.example\"]\n  - allow: http\n    id: rules-post\n    hosts: [\"rules.example\"]\n    methods: [POST]\n",
		withDialRemote())
	h.upstreamTLS(ipMCP, http.HandlerFunc(echo), mcpHost)
	h.upstreamTLS(ipMCP2, http.HandlerFunc(echo), "rules.example")
	tr := h.gw.UpstreamTransport(h.sb, "", implicitFor(mcpHost, 443, mcpRuleID))
	c := upstreamClient(t, tr)

	resp, body, err := upstreamDo(t, c, http.MethodPost, "https://"+mcpHost+secretPath, nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST: %v %q", err, body)
	}
	_, _, err = upstreamDo(t, c, http.MethodGet, "https://"+mcpHost+secretPath, nil)
	ud := wantDenied(t, err, policy.RuleHTTPNarrowed)
	if !strings.Contains(ud.Error(), "GET") {
		t.Errorf("error %v", ud)
	}
	_, _, err = upstreamDo(t, c, http.MethodPost, "https://"+mcpHost+"/other", nil)
	wantDenied(t, err, policy.RuleHTTPNarrowed)

	// The engine narrows an allow rule. Its reason has the path, and the
	// transport hides it.
	_, _, err = upstreamDo(t, c, http.MethodGet, "https://rules.example"+secretPath, nil)
	ud = wantDenied(t, err, policy.RuleHTTPNarrowed)
	if !strings.Contains(ud.Decision.Reason, "[path]") {
		t.Errorf("reason %q", ud.Decision.Reason)
	}
	tr.CloseIdleConnections()
	h.waitRecord("allow record", func(r audit.Record) bool {
		return r.PathType == audit.PathMCP && r.Host == mcpHost && r.Decision == "allow" && r.RuleID == mcpRuleID &&
			strings.Contains(r.Reason, "HTTP rule post-only allows the request")
	})
	noPathInRecords(t, h)
}

// An "ask" goes to the approvals manager with the path type of the
// transport. An approval for one connection lasts for the life of the
// transport.
func TestUpstreamTransportApproval(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withDialRemote())
	h.approvalOn.Store(true)
	h.upstreamTLS(ipMCP, http.HandlerFunc(echo), mcpHost)
	h.res.set("denied.example", ipMCP2)
	pending := make(chan approvals.Pending, 8)
	prompts := answerer(t, h, func(p approvals.Pending) approvals.Answer {
		pending <- p
		if p.Host == "denied.example" {
			return approvals.Answer{Decision: policy.Deny, Scope: approvals.ScopeOnce}
		}
		return approvals.Answer{Decision: policy.Allow, Scope: approvals.ScopeOnce}
	})
	tr := h.gw.UpstreamTransport(h.sb, "", nil)
	c := upstreamClient(t, tr)
	for i := range 2 {
		resp, body, err := upstreamDo(t, c, http.MethodGet, "https://"+mcpHost+secretPath, nil)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: %v %q", i, err, body)
		}
	}
	if n := prompts.Load(); n != 1 {
		t.Fatalf("%d prompts, want 1", n)
	}
	p := <-pending
	if p.PathType != string(audit.PathMCP) || p.Host != mcpHost || p.Port != 443 || p.Sandbox != sandboxName {
		t.Errorf("pending %+v", p)
	}
	tr.CloseIdleConnections()
	r := h.waitRecord("once record", func(r audit.Record) bool {
		return r.PathType == audit.PathMCP && r.Host == mcpHost && r.Decision == "allow"
	})
	if r.RuleID != policy.RuleApprovalOnce {
		t.Errorf("record %+v", r)
	}

	// A new transport asks again.
	tr2 := h.gw.UpstreamTransport(h.sb, "", nil)
	if _, _, err := upstreamDo(t, upstreamClient(t, tr2), http.MethodGet, "https://"+mcpHost+"/", nil); err != nil {
		t.Fatal(err)
	}
	if n := prompts.Load(); n != 2 {
		t.Fatalf("%d prompts, want 2", n)
	}

	// A deny of the user.
	_, _, err := upstreamDo(t, c, http.MethodGet, "https://denied.example/", nil)
	ud := wantDenied(t, err, "")
	if ud.Decision.Action != policy.Deny || h.dialed(ipMCP2+":443") {
		t.Fatalf("deny: %+v", ud)
	}
}

// With no approvals manager, an "ask" is a deny.
func TestUpstreamTransportNoApprovals(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withDialRemote(), func(_ *harness, o *Options) { o.Approvals = nil })
	h.approvalOn.Store(true)
	h.upstreamTLS(ipMCP, http.HandlerFunc(echo), mcpHost)
	tr := h.gw.UpstreamTransport(h.sb, "", nil)
	_, _, err := upstreamDo(t, upstreamClient(t, tr), http.MethodGet, "https://"+mcpHost+"/", nil)
	wantDenied(t, err, policy.RuleApprovalDenied)
}

// After a new IP deny rule, the transport closes its idle connections to
// the address, and dials another address of the name.
func TestUpstreamTransportDropDenied(t *testing.T) {
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: network\n    id: mcp\n    hosts: [\"mcp.example\"]\n", withDialRemote())
	srv := h.upstreamTLS(ipMCP, http.HandlerFunc(echo), mcpHost)
	h.route(ipMCP2+":443", srv.Listener.Addr().String())
	h.res.set(mcpHost, ipMCP, ipMCP2)
	tr := h.gw.UpstreamTransport(h.sb, "", nil)
	c := upstreamClient(t, tr)
	if _, body, err := upstreamDo(t, c, http.MethodGet, "https://"+mcpHost+"/", nil); err != nil {
		t.Fatalf("%v %q", err, body)
	}
	first, second := ipMCP, ipMCP2
	if h.dialCount(ipMCP+":443") == 0 {
		first, second = ipMCP2, ipMCP
	}
	if _, err := h.engine.AddRule(policy.Rule{ID: "no-first", Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{first}}); err != nil {
		t.Fatal(err)
	}
	resp, body, err := upstreamDo(t, c, http.MethodGet, "https://"+mcpHost+"/", nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("after the deny rule: %v %q", err, body)
	}
	if n := h.dialCount(second + ":443"); n != 1 {
		t.Errorf("%d dials to %s, want 1", n, second)
	}
	if n := h.dialCount(first + ":443"); n != 1 {
		t.Errorf("%d dials to %s, want 1", n, first)
	}

	// With both addresses denied, the request fails before a dial.
	if _, err := h.engine.AddRule(policy.Rule{ID: "no-second", Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{second}}); err != nil {
		t.Fatal(err)
	}
	_, _, err = upstreamDo(t, c, http.MethodGet, "https://"+mcpHost+"/", nil)
	wantDenied(t, err, "")
	if n := h.dialCount(second+":443") + h.dialCount(first+":443"); n != 2 {
		t.Errorf("%d dials in all, want 2", n)
	}
}

// A plain HTTP server with an IP address, and a plain HTTP request for a
// name through the upstream proxy. Each proxied request gets its own
// connection and its own record.
func TestUpstreamTransportPlainHTTP(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withDialRemote(), func(h *harness, o *Options) {
		o.UpstreamProxy = func(u *url.URL) (*url.URL, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			if u.Hostname() != "plain-mcp.example" {
				return nil, nil
			}
			return h.proxy, nil
		}
	})
	srv := httptest.NewServer(http.HandlerFunc(echo))
	t.Cleanup(srv.Close)
	h.route(ipMCPPlain+":8080", srv.Listener.Addr().String())
	tr := h.gw.UpstreamTransport(h.sb, audit.PathMCP, func(host string, port uint16) (string, bool) {
		switch {
		case host == ipMCPPlain && port == 8080:
			return "mcp:global/byip", true
		case host == "plain-mcp.example" && port == 80:
			return "mcp:global/plain", true
		}
		return "", false
	})
	c := upstreamClient(t, tr)
	resp, body, err := upstreamDo(t, c, http.MethodPost, "http://"+ipMCPPlain+":8080"+secretPath, nil)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(body, "path="+secretPath) {
		t.Fatalf("by address: %v %q", err, body)
	}
	tr.CloseIdleConnections()
	r := h.waitRecord("address record", func(r audit.Record) bool {
		return r.PathType == audit.PathMCP && r.Host == ipMCPPlain && r.Decision == "allow"
	})
	if r.IP != ipMCPPlain || r.Port != 8080 || r.RuleID != "mcp:global/byip" {
		t.Errorf("record %+v", r)
	}

	h.upstreamHTTP("34.100.0.73", http.HandlerFunc(echo), "plain-mcp.example")
	p := startTestProxy(t, h)
	for i := range 2 {
		resp, body, err := upstreamDo(t, c, http.MethodGet, "http://plain-mcp.example/x", nil)
		if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(body, "path=/x") {
			t.Fatalf("proxied %d: %v %q", i, err, body)
		}
	}
	if saw := p.saw(); len(saw) != 2 || saw[0] != "GET http://plain-mcp.example/x" {
		t.Fatalf("proxy saw %v", saw)
	}
	if h.dialed("34.100.0.73:80") {
		t.Fatal("the transport dialled the upstream directly")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		rs := h.records(func(r audit.Record) bool {
			return r.PathType == audit.PathMCP && r.Host == "plain-mcp.example" && r.Decision == "allow"
		})
		if len(rs) == 2 {
			for _, r := range rs {
				if r.IP != "" || r.RuleID != "mcp:global/plain" || r.Port != 80 {
					t.Errorf("record %+v", r)
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d proxied records, want 2: %+v", len(rs), rs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The transport returns a redirect as it is, and refuses requests that it
// cannot send.
func TestUpstreamTransportRequests(t *testing.T) {
	h := newHarness(t, "default: deny-all\n", withDialRemote())
	h.upstreamTLS(ipMCP, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
	}), mcpHost)
	tr := h.gw.UpstreamTransport(h.sb, "", implicitFor(mcpHost, 443, mcpRuleID))
	t.Cleanup(tr.CloseIdleConnections)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://"+mcpHost+"/", nil)
	req.RequestURI = ""
	resp, err := tr.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound || h.res.looked("elsewhere.example") {
		t.Fatalf("redirect: %d", resp.StatusCode)
	}

	for _, u := range []string{"ftp://" + mcpHost + "/", "https:///x"} {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://"+mcpHost+"/", nil)
		req.RequestURI = ""
		req.URL, _ = url.Parse(u)
		if _, err := tr.RoundTrip(req); err == nil {
			t.Errorf("%s: no error", u)
		}
	}
	none := h.gw.UpstreamTransport(nil, "", nil)
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://"+mcpHost+"/", nil)
	req.RequestURI = ""
	if _, err := none.RoundTrip(req); err == nil {
		t.Error("no sandbox: no error")
	}

	// Another path type names the daemon in the record.
	other := h.gw.UpstreamTransport(h.sb, audit.PathType("hook"), implicitFor(mcpHost, 443, "hook:test"))
	req = httptest.NewRequestWithContext(context.Background(), http.MethodGet, "https://"+mcpHost+"/", nil)
	req.RequestURI = ""
	resp, err = other.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	other.CloseIdleConnections()
	r := h.waitRecord("hook record", func(r audit.Record) bool { return r.PathType == "hook" })
	if r.RuleID != "hook:test" || !strings.Contains(r.Reason, "The daemon opened this connection") {
		t.Errorf("record %+v", r)
	}
}

func TestUpstreamDeniedText(t *testing.T) {
	e := &UpstreamDenied{Host: "mcp.example", Port: 443, Decision: policy.Decision{RuleID: "r1", Reason: "No rule allows it."}}
	if got := e.Error(); got != "Blocked by Sandpit policy: mcp.example:443 (rule r1). No rule allows it." {
		t.Fatalf("%q", got)
	}
	e.Host = "2001:db8::1"
	if got := e.Error(); !strings.Contains(got, "[2001:db8::1]:443") {
		t.Fatalf("%q", got)
	}
}

func TestHidePath(t *testing.T) {
	long := "/" + strings.Repeat("a", 300)
	cases := []struct{ reason, path, want string }{
		{"HTTP rule h allows GET /a/b on x:443.", "/a/b", "HTTP rule h allows GET [path] on x:443."},
		{"No path here.", "/a/b", "No path here."},
		{"GET / is fine.", "/", "GET / is fine."},
		{"", "/a", ""},
		{"GET " + long[:200] + "... on x.", long, "GET [path] on x."},
	}
	for _, tc := range cases {
		if got := hidePath(tc.reason, tc.path); got != tc.want {
			t.Errorf("hidePath(%q, %q) = %q, want %q", tc.reason, tc.path, got, tc.want)
		}
	}
}

func TestImplicitDefault(t *testing.T) {
	cases := []struct {
		d    policy.Decision
		want bool
	}{
		{policy.Decision{Action: policy.Deny, RuleID: policy.RulePresetDefault}, true},
		{policy.Decision{Action: policy.Ask, RuleID: policy.RulePresetDefault}, true},
		{policy.Decision{Action: policy.Deny, RuleID: policy.RuleKitDefaultDeny}, true},
		{policy.Decision{Action: policy.Deny, RuleID: policy.RulePresetDefault, Explicit: true}, false},
		{policy.Decision{Action: policy.Deny, RuleID: policy.RuleOrgNotAllowed, Explicit: true}, false},
		{policy.Decision{Action: policy.Deny, RuleID: policy.RulePrivateAddress}, false},
		{policy.Decision{Action: policy.Deny, RuleID: policy.RuleGateway}, false},
		{policy.Decision{Action: policy.Deny, RuleID: policy.RuleHostServices}, false},
		{policy.Decision{Action: policy.Deny, RuleID: policy.RuleOrgHookPrefix + "h"}, false},
		{policy.Decision{Action: policy.Deny, RuleID: "user-rule", Explicit: true}, false},
		{policy.Decision{Action: policy.Allow, RuleID: policy.RulePresetDefault}, false},
	}
	for _, tc := range cases {
		if got := implicitDefault(tc.d); got != tc.want {
			t.Errorf("implicitDefault(%+v) = %v", tc.d, got)
		}
	}
}

// The local HTTP allow rules of a host replace the HTTP allow rules of the
// organisation, as in the engine. With only organisation rules, the deny
// names the organisation.
func TestNarrowOnceOrgRules(t *testing.T) {
	org := policy.Rule{ID: "org-get", Action: policy.Allow, Kind: policy.KindHTTP, Hosts: []string{"h.example"}, Methods: []string{"GET"}, Source: policy.SourceOrg}
	local := policy.Rule{ID: "post", Action: policy.Allow, Kind: policy.KindHTTP, Hosts: []string{"h.example"}, Methods: []string{"POST"}, Source: policy.SourceUser}
	base := policy.Decision{Action: policy.Allow, RuleID: policy.RuleApprovalOnce}
	req := func(method string) policy.Request {
		return policy.Request{Sandbox: "s", Host: "h.example", Port: 443, Method: method, Path: "/", Phase: policy.PhaseHTTP}
	}
	cases := []struct {
		rules  []policy.Rule
		method string
		want   string
	}{
		{[]policy.Rule{org}, "GET", policy.RuleApprovalOnce},
		{[]policy.Rule{org}, "POST", policy.RuleOrgHTTPNotAllowed},
		{[]policy.Rule{org, local}, "POST", policy.RuleApprovalOnce},
		{[]policy.Rule{org, local}, "GET", policy.RuleHTTPNarrowed},
		{[]policy.Rule{local}, "GET", policy.RuleHTTPNarrowed},
	}
	for _, tc := range cases {
		if got := narrowOnce(tc.rules, req(tc.method), base); got.RuleID != tc.want {
			t.Errorf("%d rules, %s: %+v, want %s", len(tc.rules), tc.method, got, tc.want)
		}
		if got := narrowImplicit(tc.rules, req(tc.method), policy.Decision{Action: policy.Allow, RuleID: mcpRuleID}); (got.Action == policy.Allow) != (tc.want == policy.RuleApprovalOnce) {
			t.Errorf("narrowImplicit: %d rules, %s: %+v", len(tc.rules), tc.method, got)
		}
	}
}
