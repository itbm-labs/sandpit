package gateway

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/miekg/dns"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// recordingHook is a decision hook that records its requests. It allows
// hooked.example and denies hook-denied.example.
type recordingHook struct {
	mu   sync.Mutex
	reqs []policy.Request
}

func (h *recordingHook) Name() string { return "company" }

func (h *recordingHook) Decide(_ context.Context, req policy.Request) (policy.Action, error) {
	h.mu.Lock()
	h.reqs = append(h.reqs, req)
	h.mu.Unlock()
	switch req.Host {
	case "hooked.example":
		return policy.Allow, nil
	case "hook-denied.example":
		return policy.Deny, nil
	}
	return "", nil
}

func (h *recordingHook) requests() []policy.Request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]policy.Request(nil), h.reqs...)
}

// withHooks makes the policy engine of the harness with decision hooks.
func withHooks(hooks ...policy.DecisionHook) harnessOpt {
	return func(h *harness, o *Options) {
		e, err := policy.NewEngine(policy.Options{
			Path:      filepath.Join(h.dir, "policy.yaml"),
			Approvals: h.approvalOn.Load,
			Hooks:     hooks,
		})
		if err != nil {
			h.t.Fatal(err)
		}
		h.engine = e
		o.Policy = e
	}
}

// TestDNSDecisionHooks checks that a decision hook can let a name resolve
// at the DNS phase when no rule allows it, and that the audit record names
// the hook.
func TestDNSDecisionHooks(t *testing.T) {
	hook := &recordingHook{}
	h := newHarness(t, "default: deny-all\nrules:\n  - allow: network\n    hosts: [\"allowed.example:443\"]\n    id: main\n", withHooks(hook))
	h.res.set("hooked.example", ipAllowed)
	h.res.set("hook-denied.example", ipAllowed)
	h.res.set("other.example", ipAllowed)
	h.res.set("allowed.example", ipAllowed)

	// The hook allows the name: the gateway resolves it on the host, and
	// gives the real address, not a placeholder.
	ans := h.query(question("hooked.example", dns.TypeA), "udp")
	if got := answers(ans); ans.Rcode != dns.RcodeSuccess || len(got) != 1 || got[0] != ipAllowed {
		t.Fatalf("hooked.example: %v", ans)
	}
	r := h.waitRecord("dns hook allow", func(r audit.Record) bool {
		return r.PathType == audit.PathDNS && r.Host == "hooked.example"
	})
	if r.Decision != "allow" || r.RuleID != "hook:company" || r.IP != ipAllowed {
		t.Errorf("record %+v", r)
	}

	// The hook denies the name.
	ans = h.query(question("hook-denied.example", dns.TypeA), "udp")
	if ans.Rcode != dns.RcodeNameError {
		t.Fatalf("hook-denied.example: %v", ans)
	}
	r = h.waitRecord("dns hook deny", func(r audit.Record) bool {
		return r.PathType == audit.PathDNS && r.Host == "hook-denied.example"
	})
	if r.Decision != "deny" || r.RuleID != "hook:company" || !strings.Contains(r.Reason, "The decision hook company denied the name hook-denied.example.") {
		t.Errorf("record %+v", r)
	}

	// The hook abstains: the default of the preset refuses the name.
	ans = h.query(question("other.example", dns.TypeA), "udp")
	if ans.Rcode != dns.RcodeNameError {
		t.Fatalf("other.example: %v", ans)
	}
	h.waitRecord("dns default", func(r audit.Record) bool {
		return r.PathType == audit.PathDNS && r.Host == "other.example" && r.Decision == "deny" && r.RuleID == policy.RulePresetDefault
	})
	if h.res.looked("hook-denied.example") || h.res.looked("other.example") {
		t.Error("the gateway resolved a name that no rule and no hook allows")
	}

	// A rule allows the name: the hook is not asked.
	before := len(hook.requests())
	if got := answers(h.query(question("allowed.example", dns.TypeA), "udp")); len(got) != 1 {
		t.Fatalf("allowed.example: %v", got)
	}
	reqs := hook.requests()
	if len(reqs) != before {
		t.Errorf("the hook was asked about a name that a rule allows: %+v", reqs[before:])
	}
	for _, req := range reqs {
		if req.Phase != policy.PhaseDNS || req.Port != 0 || req.IP.IsValid() || req.Sandbox != sandboxName {
			t.Errorf("hook request %+v", req)
		}
	}

	// With approvals on, a name gets a placeholder address, and the hook
	// is not asked.
	h.approvalOn.Store(true)
	before = len(hook.requests())
	ans = h.query(question("other.example", dns.TypeA), "udp")
	if got := answers(ans); len(got) != 1 || !placeholderPrefix.Contains(netipMust(got[0])) {
		t.Fatalf("approvals on: %v", ans)
	}
	if n := len(hook.requests()); n != before {
		t.Errorf("the hook was asked with approvals on")
	}
}
