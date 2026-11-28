package policy

import (
	"context"
	"net/netip"
	"strings"
	"testing"
)

// TestDecideAddrs checks the rules of the addresses that the gateway dials
// for a host name (review finding: IP and CIDR HTTP rules, and deny rules,
// did not apply when the guest named the host, because Decide saw only the
// name).
func TestDecideAddrs(t *testing.T) {
	e := newTestEngine(t, `default: deny-all
rules:
  - allow: network
    hosts: ["intranet.example", "10.9.0.0/16", "**.example.com"]
    id: net
  - allow: http
    hosts: ["10.9.0.0/16"]
    methods: [GET]
    id: lan-get
  - deny: http
    hosts: ["10.9.8.0/24"]
    methods: [POST]
    id: no-post
  - allow: http
    hosts: ["api.example.com"]
    methods: [GET, POST]
    id: api
  - allow: http
    hosts: ["34.100.0.0/16"]
    methods: [PUT]
    id: wide-put
`, Options{})
	ctx := context.Background()
	addrs := func(list ...string) []netip.Addr {
		var out []netip.Addr
		for _, a := range list {
			out = append(out, ip(a))
		}
		return out
	}
	tests := []struct {
		name      string
		req       Request
		addrs     []netip.Addr
		action    Action
		ruleID    string
		httpRules bool
	}{
		{"CIDR HTTP rule narrows the name", httpReq("s1", "intranet.example", 80, "POST", "/b"), addrs("10.9.0.5"), Deny, RuleHTTPNarrowed, true},
		{"CIDR HTTP rule allows", httpReq("s1", "intranet.example", 80, "GET", "/b"), addrs("10.9.0.5"), Allow, "lan-get", true},
		{"connection: interception", conn("s1", "intranet.example", 443), addrs("10.9.0.5"), Allow, "net", true},
		{"connection: no HTTP rules", conn("s1", "intranet.example", 443), addrs("34.1.1.1"), Allow, "net", false},
		{"CIDR HTTP deny wins", httpReq("s1", "intranet.example", 80, "POST", "/b"), addrs("10.9.8.1"), Deny, "no-post", false},
		{"deny in another case", httpReq("s1", "intranet.example", 80, "post", "/b"), addrs("10.9.8.1"), Deny, "no-post", false},
		{"each address must allow", httpReq("s1", "intranet.example", 80, "POST", "/b"), addrs("34.1.1.1", "10.9.0.5"), Deny, RuleHTTPNarrowed, true},
		{"each address allows", httpReq("s1", "intranet.example", 80, "GET", "/b"), addrs("34.1.1.1", "10.9.0.5"), Allow, "lan-get", true},
		{"no rule for the address", httpReq("s1", "intranet.example", 80, "POST", "/b"), addrs("34.1.1.1"), Allow, "net", false},
		// The HTTP allow rules of the name and of the address apply
		// together, as for the address that the guest chose: one of them
		// must allow the request.
		{"name and address rules", httpReq("s1", "api.example.com", 443, "POST", "/v1"), addrs("10.9.0.5"), Allow, "api", true},
		{"name and address rules, address rule", httpReq("s1", "api.example.com", 443, "GET", "/v1"), addrs("34.100.0.1"), Allow, "api", true},
		{"IPv4-mapped address", httpReq("s1", "intranet.example", 80, "POST", "/b"), addrs("::ffff:10.9.0.5"), Deny, RuleHTTPNarrowed, true},
	}
	for _, tt := range tests {
		base := e.Decide(ctx, tt.req)
		if base.Action != Allow {
			t.Fatalf("%s: the name decision is %s %s", tt.name, base.Action, base.RuleID)
		}
		d := e.DecideAddrs(tt.req, tt.addrs, base)
		if d.Action != tt.action || d.RuleID != tt.ruleID || d.HTTPRules != tt.httpRules {
			t.Errorf("%s: got %s %s HTTPRules=%v (%s), want %s %s HTTPRules=%v", tt.name, d.Action, d.RuleID, d.HTTPRules, d.Reason, tt.action, tt.ruleID, tt.httpRules)
		}
		if d.ByAddress {
			t.Errorf("%s: ByAddress", tt.name)
		}
		if d.Action == Deny && !strings.Contains(d.Reason, "resolves to") {
			t.Errorf("%s: the reason does not name the address: %s", tt.name, d.Reason)
		}
	}

	// The address that the guest chose (the transparent path) does not
	// count for the HTTP rules of an allow by name, in Decide or in
	// DecideAddrs: the gateway dials the addresses of the name. Here
	// wide-put would widen the HTTP rules for PUT, and narrow them for GET.
	req := httpReq("s1", "intranet.example", 80, "PUT", "/x")
	req.IP = ip("34.100.0.9")
	base := e.Decide(ctx, req)
	if base.Action != Allow || base.RuleID != "net" || base.ByAddress || base.HTTPRules {
		t.Fatalf("guest address: base %s %s ByAddress=%v HTTPRules=%v", base.Action, base.RuleID, base.ByAddress, base.HTTPRules)
	}
	if d := e.DecideAddrs(req, addrs("10.9.0.5"), base); d.Action != Deny || d.RuleID != RuleHTTPNarrowed {
		t.Errorf("guest address: %s %s", d.Action, d.RuleID)
	}
	req.Method = "GET"
	if d := e.Decide(ctx, req); d.Action != Allow || d.RuleID != "net" {
		t.Errorf("guest address, GET: %s %s (%s)", d.Action, d.RuleID, d.Reason)
	}
	creq := conn("s1", "intranet.example", 443)
	creq.IP = ip("34.100.0.9")
	if d := e.Decide(ctx, creq); d.Action != Allow || d.HTTPRules {
		t.Errorf("guest address, connection: %s %s HTTPRules=%v", d.Action, d.RuleID, d.HTTPRules)
	}

	// Decisions that DecideAddrs keeps as they are.
	get := httpReq("s1", "intranet.example", 80, "POST", "/b")
	keep := []struct {
		name string
		req  Request
		base Decision
	}{
		{"deny", get, Decision{Action: Deny, RuleID: "x"}},
		{"ask", get, Decision{Action: Ask, RuleID: RulePresetDefault}},
		{"by address", get, Decision{Action: Allow, RuleID: "net", ByAddress: true}},
		{"IP literal", httpReq("s1", "10.9.0.5", 80, "POST", "/b"), Decision{Action: Allow, RuleID: "net"}},
		{"host services", httpReq("s1", "host.sandpit.internal", 8080, "POST", "/b"), Decision{Action: Allow, RuleID: "h"}},
	}
	for _, k := range keep {
		d := e.DecideAddrs(k.req, addrs("10.9.0.5"), k.base)
		if d.Action != k.base.Action || d.RuleID != k.base.RuleID || d.HTTPRules != k.base.HTTPRules {
			t.Errorf("%s: %s %s HTTPRules=%v", k.name, d.Action, d.RuleID, d.HTTPRules)
		}
	}
	if d := e.DecideAddrs(get, nil, Decision{Action: Allow, RuleID: "net"}); d.Action != Allow || d.RuleID != "net" {
		t.Errorf("no addresses: %s %s", d.Action, d.RuleID)
	}

	// Sandbox rules count only in their sandbox.
	e2 := newTestEngine(t, `default: allow-all
rules:
  - deny: http
    hosts: ["34.100.7.0/24"]
    sandbox: box
    id: box-deny
`, Options{})
	r := httpReq("box", "evil.example", 80, "GET", "/")
	if d := e2.DecideAddrs(r, addrs("34.100.7.7"), e2.Decide(ctx, r)); d.Action != Deny || d.RuleID != "box-deny" {
		t.Errorf("sandbox rule: %s %s", d.Action, d.RuleID)
	}
	r.Sandbox = "other"
	if d := e2.DecideAddrs(r, addrs("34.100.7.7"), e2.Decide(ctx, r)); d.Action != Allow {
		t.Errorf("sandbox rule in another sandbox: %s %s", d.Action, d.RuleID)
	}
}
