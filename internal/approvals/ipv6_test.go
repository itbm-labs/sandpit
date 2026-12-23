package approvals

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/policy"
)

// TestIPv6LiteralHost checks the rule of an answer for an IPv6 literal that
// the gateway sends as the host with no brackets, as it does for CONNECT
// and for an absolute URL (review finding: the rule allowed another
// address on all ports, and the answer did not stick).
func TestIPv6LiteralHost(t *testing.T) {
	approvalsOn := func() bool { return true }
	e, err := policy.NewEngine(policy.Options{Path: filepath.Join(t.TempDir(), "policy.yaml"), Approvals: approvalsOn})
	if err != nil {
		t.Fatal(err)
	}
	m := newTestManager(e, nil, time.Minute)
	decide := func(host string, port uint16) policy.Decision {
		return e.Decide(context.Background(), policy.Request{Sandbox: "box", Host: host, Port: port})
	}
	tests := []struct {
		host, scope, rule, other string
	}{
		{"2606:4700::1111", ScopeAlways, "[2606:4700::1111]:443", "2606:4700::1111:443"},
		// Eight groups: "host:port" is no valid pattern at all.
		{"2606:4700:1:2:3:4:5:6", ScopeSandbox, "[2606:4700:1:2:3:4:5:6]:443", ""},
		{"[2606:4700::2222]", ScopeAlways, "[2606:4700::2222]:443", "2606:4700::2222:443"},
	}
	for _, tt := range tests {
		if d := decide(tt.host, 443); d.Action != policy.Ask {
			t.Fatalf("%s before the answer: %s %s", tt.host, d.Action, d.RuleID)
		}
		ch := askAsync(m, context.Background(), Request{Sandbox: "box", Host: tt.host, Port: 443, PathType: "forward"})
		p := waitPending(t, m, 1)[0]
		got, err := m.Answer(p.ID, Answer{Decision: policy.Allow, Scope: tt.scope})
		if err != nil {
			t.Fatalf("%s: %v", tt.host, err)
		}
		r := recv(t, ch)
		if r.action != policy.Allow || got.State != StateAllowed {
			t.Fatalf("%s: Ask = %s %s, state %s", tt.host, r.action, r.ruleID, got.State)
		}
		var rule *policy.Rule
		for _, x := range e.Rules("box", false) {
			if x.ID == r.ruleID {
				rule = &x
			}
		}
		if rule == nil || len(rule.Hosts) != 1 || rule.Hosts[0] != tt.rule {
			t.Fatalf("%s: rule %+v, want hosts [%s]", tt.host, rule, tt.rule)
		}
		// The answer sticks for the host and the port, and only for them.
		if d := decide(tt.host, 443); d.Action != policy.Allow || d.RuleID != r.ruleID {
			t.Errorf("%s:443 after the answer: %s %s", tt.host, d.Action, d.RuleID)
		}
		if d := decide(tt.host, 22); d.Action != policy.Ask {
			t.Errorf("%s:22 after the answer: %s %s", tt.host, d.Action, d.RuleID)
		}
		if tt.other != "" {
			if d := decide(tt.other, 22); d.Action != policy.Ask {
				t.Errorf("the rule allows %s:22: %s %s", tt.other, d.Action, d.RuleID)
			}
		}
	}
}

func TestHostPattern(t *testing.T) {
	tests := []struct {
		p    Pending
		want string
	}{
		{Pending{Host: "example.com", Port: 443}, "example.com:443"},
		{Pending{Host: "1.2.3.4", Port: 22}, "1.2.3.4:22"},
		{Pending{Host: "2001:db8::1", Port: 22}, "[2001:db8::1]:22"},
		{Pending{Host: "[2001:db8::1]", Port: 22}, "[2001:db8::1]:22"},
		{Pending{IP: "2001:db8::1", Port: 22}, "[2001:db8::1]:22"},
		{Pending{IP: "8.8.8.8", Port: 53}, "8.8.8.8:53"},
		{Pending{Host: "2001:db8::1"}, "2001:db8::1"},
	}
	for _, tt := range tests {
		got := hostPattern(tt.p)
		if got != tt.want {
			t.Errorf("hostPattern(%+v) = %q, want %q", tt.p, got, tt.want)
		}
		if _, err := policy.ParsePattern(got); err != nil {
			t.Errorf("hostPattern(%+v) = %q: %v", tt.p, got, err)
		}
	}
}
