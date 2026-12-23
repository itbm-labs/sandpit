package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// netKitCap returns a network-policy@2 request: dl.example.com in the
// install phase, and in the runtime phase api.example.com, a deny of
// bad.example.com and a bounded entry for api.bounded.example.
func netKitCap(t *testing.T) spec.Capability {
	t.Helper()
	c := kitCap(t, "network-policy@2", false)
	c.Config = map[string]any{
		"install": map[string]any{"allow": []any{"dl.example.com"}},
		"runtime": map[string]any{
			"allow": []any{
				"api.example.com",
				map[string]any{"hosts": []any{"api.bounded.example"}, "methods": []any{"GET"}, "paths": []any{"/v1/**"}},
			},
			"deny": []any{"bad.example.com"},
		},
	}
	return c
}

// kitDecide returns the decision of the engine of te for host:443 in the
// sandbox name.
func kitDecide(te *testEnv, name, host string) policy.Decision {
	return te.pol.Decide(context.Background(), policy.Request{Sandbox: name, Host: host, Port: 443})
}

// TestKitNetworkPolicy checks that the network policy handler gives the
// kit rules of each phase to the policy engine.
func TestKitNetworkPolicy(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ctx := context.Background()
	ref := writeKitLayout(t, testKitDescriptor(t, "Network kit", netKitCap(t)))
	refs := []kits.RefArgs{{Ref: ref}}

	// With approvals off, a kit with network rules needs a grant.
	te.wantFailed(opOf(te.m.Create(ctx, CreateRequest{Agent: "shell", Name: "netbox", Kits: refs})),
		CodeForbidden, ReasonKitApprovalRequired)
	if te.pol.KitPhaseOf("netbox") != policy.KitPhaseNone {
		t.Error("a create that failed left kit rules")
	}
	if _, err := te.m.PutKitGrant(ctx, KitGrantRequest{Kits: refs}); err != nil {
		t.Fatal(err)
	}
	sb := te.create(CreateRequest{Agent: "shell", Name: "netbox", Kits: refs})

	// After the create, the install phase applies.
	if got := te.pol.KitPhaseOf("netbox"); got != policy.KitPhaseInstall {
		t.Fatalf("kit phase after the create: %s", got)
	}
	if d := kitDecide(te, "netbox", "dl.example.com"); d.Action != policy.Allow || d.Rule == nil || d.Rule.Source != policy.SourceKit {
		t.Errorf("install host in the install phase: %+v", d)
	}
	if d := kitDecide(te, "netbox", "api.example.com"); d.Action != policy.Deny || d.RuleID != policy.RuleKitDefaultDeny {
		t.Errorf("runtime host in the install phase: %+v", d)
	}
	// The preset does not apply: the balanced preset allows this host.
	if d := kitDecide(te, "netbox", "api.anthropic.com"); d.Action != policy.Deny || d.RuleID != policy.RuleKitDefaultDeny {
		t.Errorf("preset host: %+v", d)
	}

	// The first start runs the install phase, then the runtime phase.
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(ctx, "netbox"))
	checkRuntime := func(when string) {
		t.Helper()
		if got := te.pol.KitPhaseOf("netbox"); got != policy.KitPhaseRuntime {
			t.Fatalf("%s: kit phase %s", when, got)
		}
		if d := kitDecide(te, "netbox", "api.example.com"); d.Action != policy.Allow || d.Rule == nil || d.Rule.KitPhase != policy.KitPhaseRuntime {
			t.Errorf("%s: runtime host: %+v", when, d)
		}
		if d := kitDecide(te, "netbox", "dl.example.com"); d.Action != policy.Deny || d.RuleID != policy.RuleKitDefaultDeny {
			t.Errorf("%s: install host: %+v", when, d)
		}
		if d := kitDecide(te, "netbox", "bad.example.com"); d.Action != policy.Deny || d.Rule == nil || d.Rule.Source != policy.SourceKit {
			t.Errorf("%s: denied host: %+v", when, d)
		}
		if !te.pol.KitHTTPOnly("netbox", "api.bounded.example", 443) {
			t.Errorf("%s: the bounded host is not HTTP only", when)
		}
	}
	checkRuntime("after the first start")
	for _, r := range te.pol.Rules("netbox", true) {
		if r.Source == policy.SourceKit && (r.KitPhase != policy.KitPhaseRuntime || !strings.HasPrefix(r.ID, "k-")) {
			t.Errorf("kit rule %+v", r)
		}
		if r.Source == policy.SourcePreset {
			t.Errorf("preset rule %s for a kit sandbox", r.ID)
		}
	}

	// A new daemon with a new policy engine restores the rules of a
	// running sandbox.
	pol, err := policy.NewEngine(policy.Options{Path: te.paths.PolicyFile()})
	if err != nil {
		t.Fatal(err)
	}
	te.pol = pol
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	o := te.options()
	withKitGrants(te, &o)
	te.open(o)
	eventually(t, "the recovered sandbox runs", func() bool { return te.get("netbox").State == StateRunning })
	checkRuntime("after a daemon restart")

	// A restart applies the runtime phase before the guest boots.
	te.mustOp(te.m.Stop(ctx, "netbox", time.Second))
	if err := te.pol.SetKitPhase("netbox", policy.KitPhaseNone); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Start(ctx, "netbox"))
	checkRuntime("after a restart")

	// The recreate of a sandbox that runs: the kit rules change when the
	// recreate stops the sandbox, and the start applies the new ones.
	plain := writeGrantKitLayout(t)
	if _, err := te.m.PutKitGrant(ctx, KitGrantRequest{Kits: []kits.RefArgs{{Ref: plain}}}); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Recreate(ctx, "netbox", RecreateRequest{Kits: []kits.RefArgs{{Ref: plain}}}))
	if sb := te.get("netbox"); sb.State != StateRunning {
		t.Fatalf("state after the recreate of a running sandbox: %s", sb.State)
	}
	if got := te.pol.KitPhaseOf("netbox"); got != policy.KitPhaseNone {
		t.Errorf("kit phase after a recreate of a running sandbox without a network policy: %s", got)
	}
	te.mustOp(te.m.Recreate(ctx, "netbox", RecreateRequest{Kits: refs}))
	checkRuntime("after a recreate of a running sandbox")
	te.mustOp(te.m.Stop(ctx, "netbox", time.Second))

	// A recreate with a kit with no network policy removes the kit rules.
	te.mustOp(te.m.Recreate(ctx, "netbox", RecreateRequest{Kits: []kits.RefArgs{{Ref: plain}}}))
	if got := te.pol.KitPhaseOf("netbox"); got != policy.KitPhaseNone {
		t.Errorf("kit phase after a recreate without a network policy: %s", got)
	}
	if d := kitDecide(te, "netbox", "api.anthropic.com"); d.Action != policy.Allow {
		t.Errorf("the preset does not apply after the recreate: %+v", d)
	}

	// A recreate back to the network kit sets the install phase again.
	te.mustOp(te.m.Recreate(ctx, "netbox", RecreateRequest{Kits: refs}))
	if got := te.pol.KitPhaseOf("netbox"); got != policy.KitPhaseInstall {
		t.Errorf("kit phase after a recreate with a network policy: %s", got)
	}

	// The removal removes the kit rules.
	te.mustOp(te.m.Remove(ctx, "netbox", false))
	if got := te.pol.KitPhaseOf("netbox"); got != policy.KitPhaseNone {
		t.Errorf("kit phase after the removal: %s", got)
	}
}

// TestKitNetworkErrors checks that an error of the engine stops the step
// with an error that gives no host.
func TestKitNetworkErrors(t *testing.T) {
	te := newTestEnv(t)
	tr := &kits.Translation{Network: &kits.NetworkPlan{Install: kits.NetworkPhase{Rules: []policy.Rule{
		{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"secret-tenant.example.com"}, Source: policy.SourceUser},
	}}}}
	err := te.mi.applyKitNetwork("netbox", tr, policy.KitPhaseInstall)
	xerr := asError(err, "")
	if err == nil || xerr.Reason != ReasonKitInvalid || strings.Contains(xerr.Message, "secret-tenant") {
		t.Fatalf("error %+v", xerr)
	}
	if te.pol.KitPhaseOf("netbox") != policy.KitPhaseNone {
		t.Error("a refused network policy was applied")
	}
	// No network policy: nothing to remove, no error.
	if err := te.mi.applyKitNetwork("netbox", &kits.Translation{}, policy.KitPhaseRuntime); err != nil {
		t.Errorf("no network policy: %v", err)
	}
	if got := kitPolicyPhase(kits.PhaseRuntime); got != policy.KitPhaseRuntime {
		t.Errorf("kitPolicyPhase(runtime) = %s", got)
	}
	if got := kitPolicyPhase(kits.PhaseInstall); got != policy.KitPhaseInstall {
		t.Errorf("kitPolicyPhase(install) = %s", got)
	}
}

// TestKitNetworkRecreateRunning checks that the recreate of a sandbox that
// runs does not change its kit rules before the recreate stops it: the
// recreate can fail before the stop, and the old workload then runs on.
func TestKitNetworkRecreateRunning(t *testing.T) {
	te := newTestEnv(t)
	ctx := context.Background()
	h := kitNetworkHandler{}
	rules := func(host string) *kits.Translation {
		return &kits.Translation{Network: &kits.NetworkPlan{Runtime: kits.NetworkPhase{Rules: []policy.Rule{
			{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{host}},
		}}}}
	}
	if err := te.mi.applyKitNetwork("netbox", rules("old.example.com"), policy.KitPhaseRuntime); err != nil {
		t.Fatal(err)
	}
	e := &entry{sb: &Sandbox{Name: "netbox", State: StateRunning}}
	kc := &kitCreate{m: te.mi, e: e, sb: &Sandbox{Name: "netbox", State: StateRunning}, recreate: true}
	wantOld := func(when string) {
		t.Helper()
		if got := te.pol.KitPhaseOf("netbox"); got != policy.KitPhaseRuntime {
			t.Fatalf("%s: kit phase %s", when, got)
		}
		if d := kitDecide(te, "netbox", "old.example.com"); d.Action != policy.Allow || d.Rule == nil || d.Rule.Source != policy.SourceKit {
			t.Errorf("%s: old host: %+v", when, d)
		}
		if d := kitDecide(te, "netbox", "new.example.com"); d.Action != policy.Deny {
			t.Errorf("%s: new host: %+v", when, d)
		}
	}

	// New network rules: checked, not applied.
	kc.tr = rules("new.example.com")
	if err := h.Recreate(ctx, kc, nil); err != nil {
		t.Fatalf("Recreate: %v", err)
	}
	wantOld("recreate with new rules")
	h.Stopped(e)
	wantOld("stop after a recreate with new rules")

	// New rules that the engine refuses: the recreate fails, and the old
	// rules stay.
	kc.tr = &kits.Translation{Network: &kits.NetworkPlan{Runtime: kits.NetworkPhase{Rules: []policy.Rule{
		{Action: policy.Allow, Kind: policy.KindNetwork, Hosts: []string{"secret-tenant.example.com"}, Source: policy.SourceUser},
	}}}}
	err := h.Recreate(ctx, kc, nil)
	if xerr := asError(err, ""); err == nil || xerr.Reason != ReasonKitInvalid || strings.Contains(xerr.Message, "secret-tenant") {
		t.Fatalf("Recreate with rules that the engine refuses: %+v", err)
	}
	wantOld("recreate with refused rules")

	// No network policy: the rules go at the stop, not before.
	kc.tr = &kits.Translation{}
	if err := h.Recreate(ctx, kc, nil); err != nil {
		t.Fatalf("Recreate: %v", err)
	}
	wantOld("recreate without a network policy")
	h.Stopped(e)
	if got := te.pol.KitPhaseOf("netbox"); got != policy.KitPhaseNone {
		t.Errorf("kit phase after the stop: %s", got)
	}
	// The stop used the mark: a new set of rules stays at the next stop.
	if err := te.mi.applyKitNetwork("netbox", rules("old.example.com"), policy.KitPhaseRuntime); err != nil {
		t.Fatal(err)
	}
	h.Stopped(e)
	wantOld("second stop")

	// A recreate of a stopped sandbox applies the new rules at once.
	kc.sb.State = StateStopped
	kc.tr = rules("new.example.com")
	if err := h.Recreate(ctx, kc, nil); err != nil {
		t.Fatalf("Recreate of a stopped sandbox: %v", err)
	}
	if got := te.pol.KitPhaseOf("netbox"); got != policy.KitPhaseInstall {
		t.Errorf("kit phase after the recreate of a stopped sandbox: %s", got)
	}
	// A mark that a removal forgets.
	kc.sb.State = StateRunning
	kc.tr = &kits.Translation{}
	if err := h.Recreate(ctx, kc, nil); err != nil {
		t.Fatal(err)
	}
	h.Removed(e)
	if kitNetworkDrop.take(e) != nil {
		t.Error("the removal did not forget the sandbox")
	}
}
