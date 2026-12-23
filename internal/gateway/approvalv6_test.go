package gateway

import (
	"bufio"
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// TestApprovalIPv6Literal checks that an "always" answer for CONNECT to an
// IPv6 literal adds a rule for that address and port, so that the next
// connection is not prompted (review finding: the rule allowed another
// address on all ports).
func TestApprovalIPv6Literal(t *testing.T) {
	h := newHarness(t, "default: deny-all\n")
	h.approvalOn.Store(true)
	prompts := answerer(t, h, func(p approvals.Pending) approvals.Answer {
		return approvals.Answer{Decision: policy.Allow, Scope: approvals.ScopeAlways}
	})
	for range 2 {
		conn := h.open("192.168.127.1:3128")
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
		// The upstream does not exist, so the dial fails after the
		// decision.
		rawRequest(t, conn, bufio.NewReader(conn), "CONNECT [2606:4700::1111]:443 HTTP/1.1\r\nHost: [2606:4700::1111]:443\r\n\r\n")
		conn.Close()
	}
	if n := prompts.Load(); n != 1 {
		t.Errorf("%d prompts, want 1", n)
	}
	rules := h.engine.Rules("", false)
	if len(rules) != 1 || len(rules[0].Hosts) != 1 || rules[0].Hosts[0] != "[2606:4700::1111]:443" {
		t.Fatalf("rules %+v", rules)
	}
	other := netip.MustParseAddr("2606:4700::1111:443")
	if d := h.engine.Decide(context.Background(), policy.Request{Sandbox: h.sb.Name, IP: other, Port: 22}); d.Action == policy.Allow {
		t.Errorf("the rule allows %s on port 22: %s", other, d.RuleID)
	}
}
