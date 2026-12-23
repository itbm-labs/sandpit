//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The rule IDs of the kit network policy (see docs/network-policy.md).
const (
	ruleKitDefaultDeny = "kit:default-deny"
	ruleKitHTTPOnly    = "kit:http-only"
	ruleHTTPNarrowed   = "builtin:http-not-allowed"
)

// kitNetConfig is the network-policy@2 request of the kit network tests.
// The install phase allows example.net. The runtime phase allows
// example.com and its subdomains, except www.example.com, and only GET
// requests under /kit/ for example.org.
func kitNetConfig() map[string]any {
	return map[string]any{
		"install": map[string]any{"allow": []any{"example.net"}},
		"runtime": map[string]any{
			"allow": []any{
				"example.com", "*.example.com",
				map[string]any{"hosts": []any{"example.org"}, "methods": []any{"GET"}, "paths": []any{"/kit/**"}},
			},
			"deny": []any{"www.example.com"},
		},
	}
}

// kitNetCap returns a network policy request of the type typ with the
// configuration cfg.
func kitNetCap(t *testing.T, typ string, cfg map[string]any) spec.Capability {
	t.Helper()
	c := e2eCap(t, typ, false)
	c.Config = cfg
	return c
}

// kitRules returns the kit rules of the sandbox name from policy ls.
func (d *Daemon) kitRules(t testing.TB, name string) []api.PolicyRule {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "policy", "ls", "--sandbox", name)
	var rules []api.PolicyRule
	if err := json.Unmarshal([]byte(r.Stdout), &rules); err != nil {
		t.Fatalf("policy ls JSON: %v\n%s", err, r)
	}
	var out []api.PolicyRule
	for _, rule := range rules {
		if rule.Source == api.PolicyRuleSourceKit {
			out = append(out, rule)
		}
	}
	return out
}

// wantKitRules checks that the sandbox name has kit rules, and that all of
// them are for the phase.
func (d *Daemon) wantKitRules(t testing.TB, name string, phase api.PolicyRuleKitPhase) []api.PolicyRule {
	t.Helper()
	rules := d.kitRules(t, name)
	if len(rules) == 0 {
		t.Fatalf("policy ls shows no kit rules for %s", name)
	}
	for _, r := range rules {
		if r.KitPhase == nil || *r.KitPhase != phase || str(r.Sandbox) != name || !strings.HasPrefix(r.Id, "k-") {
			t.Errorf("kit rule of %s in the %s phase: %+v", name, phase, r)
		}
	}
	return rules
}

// wantKitCheck runs policy check and fails the test when the decision does
// not come from a kit rule of the phase.
func (d *Daemon) wantKitCheck(t testing.TB, decision string, phase api.PolicyRuleKitPhase, dest string, args ...string) api.PolicyCheckResult {
	t.Helper()
	res := d.checkPolicy(t, dest, args...)
	if string(res.Decision) != decision || res.Rule == nil || res.Rule.Source != api.PolicyRuleSourceKit ||
		res.Rule.KitPhase == nil || *res.Rule.KitPhase != phase {
		t.Errorf("policy check %s %v: want %s by a kit rule of the %s phase, got %s by %s (%s)", dest, args, decision, phase, res.Decision, res.RuleId, res.Reason)
	}
	return res
}

// TestKitNetworkPhases checks the network rules of a kit: the grant, the
// rules of each phase, the default deny, the order with the user rules,
// the records, a recreate and the rule list.
func TestKitNetworkPhases(t *testing.T) {
	d, f := netDaemon(t, nil)
	c := d.Client()
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	ref, _ := newE2EKit(t, d, e2eKit{caps: []spec.Capability{kitNetCap(t, "network-policy@2", kitNetConfig())}})
	refs := []api.KitRefArgs{{Ref: ref}}

	// Network rules widen the permissions of a sandbox, so the kit needs
	// a grant.
	ins, err := c.InspectKit(ctx, api.KitInspectRequest{Kits: refs})
	if err != nil {
		t.Fatalf("InspectKit: %v", err)
	}
	if !slices.ContainsFunc(ins.Widenings, func(w api.KitWidening) bool { return strings.Contains(w.Type, "network-policy@2") }) {
		t.Errorf("the inspection has no network widening: %+v", ins.Widenings)
	}
	err = createKitSandbox(ctx, t, d, UniqueName("kitnogrant"), "", false, refs...)
	wantClientErr(t, err, client.CodeForbidden, client.ReasonKitApprovalRequired)
	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}

	// After the create, the rules of the install phase apply. The preset
	// does not apply to a kit sandbox, and a deny rule of the runtime
	// phase does not apply during the install phase.
	name := UniqueName("kitnet")
	if err := createKitSandbox(ctx, t, d, name, "", false, refs...); err != nil {
		t.Fatalf("create a kit sandbox: %v", err)
	}
	install := d.wantKitRules(t, name, api.PolicyRuleKitPhaseInstall)
	d.wantKitCheck(t, "allow", api.PolicyRuleKitPhaseInstall, "https://example.net/", "--sandbox", name)
	d.wantCheck(t, "deny", ruleKitDefaultDeny, "https://example.com/", "--sandbox", name)
	d.wantCheck(t, "deny", ruleKitDefaultDeny, "https://www.example.com/", "--sandbox", name)
	d.wantCheck(t, "deny", ruleKitDefaultDeny, "https://api.anthropic.com/", "--sandbox", name)
	// A kit rule changes only with the kits.
	if r := d.Run(t, "policy", "rm", install[0].Id); r.Code == 0 || !strings.Contains(r.Stderr, "kits") {
		t.Errorf("policy rm of the kit rule %s: %s", install[0].Id, r)
	}

	// The first start ends the install phase: the rules of the runtime
	// phase apply.
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	checkRuntime := func(when string) {
		t.Helper()
		d.wantKitRules(t, name, api.PolicyRuleKitPhaseRuntime)
		d.wantKitCheck(t, "allow", api.PolicyRuleKitPhaseRuntime, "https://example.com/", "--sandbox", name)
		d.wantKitCheck(t, "deny", api.PolicyRuleKitPhaseRuntime, "https://www.example.com/", "--sandbox", name)
		d.wantCheck(t, "deny", ruleKitDefaultDeny, "https://example.net/", "--sandbox", name)
		if t.Failed() {
			t.Fatalf("the rules of the runtime phase %s", when)
		}
	}
	checkRuntime("after the first start")

	// The guest: the kit allows example.com, denies www.example.com, and
	// no kit rule allows example.net.
	g := d.wantStatus(t, name, fetch{URL: "https://example.com/kit-allow"}, http.StatusOK)
	if _, err := f.ParseEcho(g.Body); err != nil {
		t.Error(err)
	}
	d.wantStatus(t, name, fetch{URL: "https://example.net/kit-default"}, http.StatusForbidden)
	checkBlockedPage(t, "kit default deny", d.proxyGet(t, name, "https://example.net/kit-default"), ruleKitDefaultDeny)
	deny := d.checkPolicy(t, "https://www.example.com/", "--sandbox", name)
	checkBlockedPage(t, "kit deny", d.proxyGet(t, name, "https://www.example.com/kit-deny"), deny.RuleId)
	d.wantResolves(t, name, "example.com")
	d.wantNXDOMAIN(t, name, "example.net")
	d.waitRecord(t, name, recordMatch{Host: "example.net", Decision: "deny", RuleID: ruleKitDefaultDeny})
	d.waitRecord(t, name, recordMatch{Host: "www.example.com", Decision: "deny", RuleID: deny.RuleId})
	allow := d.checkPolicy(t, "https://example.com/", "--sandbox", name)
	d.waitRecord(t, name, recordMatch{Host: "example.com", Decision: "allow", RuleID: allow.RuleId, Status: 200})
	for _, host := range []string{"example.net", "www.example.com"} {
		if n := len(f.RequestsTo(host)); n != 0 {
			t.Errorf("the server got %d requests for %s", n, host)
		}
	}

	// The order with the user rules. A user allow wins over the default
	// deny of the kits. A kit deny wins over a user allow. A user deny
	// wins over a kit allow.
	userNet := d.addRule(t, "allow", "network", "example.net", "--sandbox", name)
	d.wantCheck(t, "allow", userNet.Id, "https://example.net/", "--sandbox", name)
	d.wantStatus(t, name, fetch{URL: "https://example.net/user-allow"}, http.StatusOK)
	userWWW := d.addRule(t, "allow", "network", "www.example.com", "--sandbox", name)
	d.wantKitCheck(t, "deny", api.PolicyRuleKitPhaseRuntime, "https://www.example.com/", "--sandbox", name)
	d.wantStatus(t, name, fetch{URL: "https://www.example.com/user-allow"}, http.StatusForbidden)
	userDeny := d.addRule(t, "deny", "network", "example.com")
	d.wantCheck(t, "deny", userDeny.Id, "https://example.com/", "--sandbox", name)
	d.wantStatus(t, name, fetch{URL: "https://example.com/user-deny"}, http.StatusForbidden)
	d.waitRecord(t, name, recordMatch{Host: "example.com", Decision: "deny", RuleID: userDeny.Id})
	d.MustRun(t, "policy", "rm", userDeny.Id, userNet.Id, userWWW.Id)

	// A restart keeps the runtime phase.
	d.MustRun(t, "stop", name)
	d.MustRun(t, "start", name)
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	checkRuntime("after a restart")
	d.wantStatus(t, name, fetch{URL: "https://example.com/restart"}, http.StatusOK)

	// A recreate of the running sandbox runs the install phase again, then
	// the runtime phase.
	recreate(ctx, t, d, name, api.SandboxRecreate{})
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	checkRuntime("after a recreate")
	d.wantStatus(t, name, fetch{URL: "https://example.com/recreate"}, http.StatusOK)

	// The removal of the sandbox removes its kit rules.
	d.MustRun(t, "rm", "-f", name)
	var rules []api.PolicyRule
	r := d.MustRun(t, "--format", "json", "policy", "ls")
	if err := json.Unmarshal([]byte(r.Stdout), &rules); err != nil {
		t.Fatalf("policy ls JSON: %v\n%s", err, r)
	}
	for _, rule := range rules {
		if rule.Source == api.PolicyRuleSourceKit {
			t.Errorf("a kit rule after the removal of the sandbox: %+v", rule)
		}
	}
}

// TestKitNetworkV2 checks the bounded entries of a network-policy@2
// request. The kit allows only GET requests under /kit/ for example.org,
// and all traffic to port 7777 of example.org.
func TestKitNetworkV2(t *testing.T) {
	d, f := netDaemon(t, nil)
	c := d.Client()
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	cfg := map[string]any{
		"runtime": map[string]any{
			"allow": []any{
				map[string]any{"hosts": []any{"example.org"}, "methods": []any{"GET"}, "paths": []any{"/kit/**"}},
				"example.org:7777",
			},
		},
	}
	ref, _ := newE2EKit(t, d, e2eKit{caps: []spec.Capability{kitNetCap(t, "network-policy@2", cfg)}})
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	name := UniqueName("kitv2")
	if err := createKitSandbox(ctx, t, d, name, "", true, refs...); err != nil {
		t.Fatalf("create a kit sandbox: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	d.wantKitRules(t, name, api.PolicyRuleKitPhaseRuntime)

	// A bounded host carries only the HTTP requests of the kit, and the
	// gateway decrypts TLS to check them.
	g := d.wantStatus(t, name, fetch{URL: "https://example.org/kit/ok"}, http.StatusOK)
	if e, err := f.ParseEcho(g.Body); err != nil {
		t.Error(err)
	} else if e.Path != "/kit/ok" || e.Method != "GET" {
		t.Errorf("the server got %s %s", e.Method, e.Path)
	}
	d.wantStatus(t, name, fetch{URL: "https://example.org/other"}, http.StatusForbidden)
	checkBlockedPage(t, "bounded host, other path", d.proxyGet(t, name, "https://example.org/other"), ruleHTTPNarrowed)
	checkBlockedPage(t, "bounded host, POST", d.Raw(t, name, "gateway.sandpit.internal", proxyPort,
		httpRequest("POST", "http://example.org/kit/post", "example.org", "Content-Length: 3")+"a=1"), ruleHTTPNarrowed)
	res := d.wantKitCheck(t, "allow", api.PolicyRuleKitPhaseRuntime, "https://example.org/kit/x", "--method", "GET", "--sandbox", name)
	if !res.Intercept {
		t.Errorf("policy check: the gateway does not decrypt TLS for a bounded host: %+v", res)
	}
	d.wantCheck(t, "deny", ruleHTTPNarrowed, "https://example.org/other", "--method", "GET", "--sandbox", name)
	d.wantCheck(t, "deny", ruleKitDefaultDeny, "https://example.com/", "--sandbox", name)

	// Traffic that is not HTTP: the unbounded entry opens port 7777 for
	// all traffic, and the other ports carry only HTTP.
	if out := d.Raw(t, name, "example.org", "7777", "hello\n"); out != "echo "+f.Token+" hello\n" {
		t.Errorf("raw TCP to example.org:7777: %q", out)
	}
	if out := d.Raw(t, name, "example.org", "7778", "hello\n"); out != "" {
		t.Errorf("raw TCP to the bounded host example.org:7778: %q", out)
	}
	d.waitRecord(t, name, recordMatch{Host: "example.org", Decision: "deny", RuleID: ruleKitHTTPOnly, PathType: "tcp", Port: 7778})
	for _, r := range f.RequestsTo("example.org") {
		if r.Method != "GET" || !strings.HasPrefix(r.Path, "/kit/") {
			t.Errorf("the server got a request that the kit does not allow: %s %s", r.Method, r.Path)
		}
	}

	// A user allow rule opens the bounded host for all traffic.
	user := d.addRule(t, "allow", "network", "example.org", "--sandbox", name)
	d.wantCheck(t, "allow", user.Id, "https://example.org/other", "--method", "POST", "--sandbox", name)
	d.wantStatus(t, name, fetch{URL: "https://example.org/user-open"}, http.StatusOK)
	if out := d.Raw(t, name, "example.org", "7778", "hello\n"); out != "echo "+f.Token+" hello\n" {
		t.Errorf("raw TCP to example.org:7778 with a user allow rule: %q", out)
	}
	d.MustRun(t, "policy", "rm", user.Id)
	d.wantStatus(t, name, fetch{URL: "https://example.org/other"}, http.StatusForbidden)
}

// TestKitNetworkV1 checks a network-policy@1 request: lists of hosts for
// each phase.
func TestKitNetworkV1(t *testing.T) {
	d, f := netDaemon(t, nil)
	c := d.Client()
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	cfg := map[string]any{
		"install": map[string]any{"allow": []any{"example.net"}},
		"runtime": map[string]any{"allow": []any{"example.com", "example.org"}, "deny": []any{"example.org"}},
	}
	ref, _ := newE2EKit(t, d, e2eKit{caps: []spec.Capability{kitNetCap(t, "network-policy@1", cfg)}})
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	name := UniqueName("kitv1")
	if err := createKitSandbox(ctx, t, d, name, "", true, refs...); err != nil {
		t.Fatalf("create a kit sandbox: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	d.wantKitRules(t, name, api.PolicyRuleKitPhaseRuntime)
	d.wantStatus(t, name, fetch{URL: "https://example.com/v1"}, http.StatusOK)
	// A deny wins over an allow in the same phase.
	d.wantKitCheck(t, "deny", api.PolicyRuleKitPhaseRuntime, "https://example.org/", "--sandbox", name)
	d.wantStatus(t, name, fetch{URL: "https://example.org/v1"}, http.StatusForbidden)
	d.wantCheck(t, "deny", ruleKitDefaultDeny, "https://example.net/", "--sandbox", name)
	if n := len(f.RequestsTo("example.org")); n != 0 {
		t.Errorf("the server got %d requests for the denied host", n)
	}
}

// TestKitNetworkApproval checks the kit network policy with approvals on:
// the create asks for the network rules of the kit, a request that no rule
// allows waits for an answer in the runtime phase, and the install phase
// never asks.
func TestKitNetworkApproval(t *testing.T) {
	d, f := netDaemon(t, map[string]any{"approvals": map[string]any{"enabled": true, "timeout": "90s"}})
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	ref, _ := newE2EKit(t, d, e2eKit{caps: []spec.Capability{kitNetCap(t, "network-policy@2", kitNetConfig())}})
	refs := []api.KitRefArgs{{Ref: ref}}

	// The create waits for an answer to the kit approval.
	name := UniqueName("kitask")
	if err := createAnswered(ctx, t, d, name, api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerScopeAlways, true, refs...); err != nil {
		t.Fatalf("create after the approval: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

	// In the runtime phase, a request that no rule allows waits for an
	// answer.
	d.wantCheck(t, "ask", ruleKitDefaultDeny, "https://example.net/", "--sandbox", name)
	ch := d.GetAsync(t, name, fetch{URL: "https://example.net/asked"})
	ap := d.waitApproval(t, name, "example.net")
	d.MustRun(t, "approve", ap.Id)
	if g := result(t, ch); g.Status != http.StatusOK {
		t.Fatalf("the approved request: %s", g)
	}
	d.waitRecord(t, name, recordMatch{Host: "example.net", Decision: "allow", RuleID: "approval:once"})
	ch = d.GetAsync(t, name, fetch{URL: "https://example.net/denied"})
	ap = d.waitApproval(t, name, "example.net")
	d.MustRun(t, "deny", ap.Id)
	if g := result(t, ch); g.Status != http.StatusForbidden {
		t.Errorf("the denied request: want HTTP status 403: %s", g)
	}
	// A kit deny never asks.
	start := time.Now()
	d.wantStatus(t, name, fetch{URL: "https://www.example.com/no-ask"}, http.StatusForbidden)
	if time.Since(start) > approvalTimeout/2 {
		t.Errorf("the request to a host that the kit denies waited for %v", time.Since(start))
	}
	if n := len(f.RequestsTo("www.example.com")); n != 0 {
		t.Errorf("the server got %d requests for the denied host", n)
	}

	// The grant of the answer covers the next create, and the install
	// phase never asks.
	stopped := UniqueName("kitinst")
	if err := createKitSandbox(ctx, t, d, stopped, "", false, refs...); err != nil {
		t.Fatalf("create with the grant of the answer: %v", err)
	}
	d.wantKitRules(t, stopped, api.PolicyRuleKitPhaseInstall)
	d.wantCheck(t, "deny", ruleKitDefaultDeny, "https://example.com/", "--sandbox", stopped)
	d.wantKitCheck(t, "allow", api.PolicyRuleKitPhaseInstall, "https://example.net/", "--sandbox", stopped)
}

// createAnswered makes a kit sandbox with the kits refs in the background,
// waits for its kit approval, answers it with the decision and the scope,
// and returns the result of the create. The approval must show the
// network widening.
func createAnswered(ctx context.Context, t *testing.T, d *Daemon, name string, decision api.ApprovalAnswerDecision, scope api.ApprovalAnswerScope, start bool, refs ...api.KitRefArgs) error {
	t.Helper()
	c := d.Client()
	done := make(chan error, 1)
	go func() { done <- createKitSandbox(ctx, t, d, name, "", start, refs...) }()
	var kitAp api.Approval
	Poll(t, 5*time.Minute, "a kit approval for "+name, func() error {
		list, err := c.ListApprovals(ctx)
		if err != nil {
			return err
		}
		for _, a := range list {
			if a.Kind != nil && *a.Kind == api.ApprovalKindKit && a.Sandbox == name && a.State == api.ApprovalStatePending {
				kitAp = a
				return nil
			}
		}
		return errors.New("no kit approval waits")
	})
	if kitAp.Kit == nil || !slices.ContainsFunc(kitAp.Kit.Widenings, func(w api.KitWidening) bool { return strings.Contains(w.Type, "network-policy@") }) {
		t.Errorf("the kit approval has no network widening: %+v", kitAp.Kit)
	}
	if _, err := c.AnswerApproval(ctx, kitAp.Id, api.ApprovalAnswer{Decision: decision, Scope: &scope}); err != nil {
		t.Fatalf("answer the kit approval: %v", err)
	}
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal("the create did not end after the answer")
		return nil
	}
}

// kitNetworkWidening moves the tag of the kit in dir to a version that
// selects network-policy@2, and recreates the running sandbox name, which
// has the kit ref. The new network rules widen the permissions, so the
// recreate needs a grant (approvals are off). Until then, the sandbox keeps
// its old kits and runs.
func kitNetworkWidening(ctx context.Context, t *testing.T, d *Daemon, name, ref, dir string) {
	t.Helper()
	c := d.Client()
	refs := []api.KitRefArgs{{Ref: ref}}
	lock := sandboxKit(ctx, t, d, name).Lock
	// An inspection can show the version that the template store has from
	// the last recreate, so the recreate checks the widening.
	writeE2EKit(t, d, dir, "1.0", e2eKit{version: "1.2.0", caps: []spec.Capability{kitNetCap(t, "network-policy@2", kitNetConfig())}})

	op, err := c.RecreateSandbox(ctx, name, api.SandboxRecreate{})
	if err == nil {
		_, err = c.Wait(ctx, op.Id)
	}
	wantClientErr(t, err, client.CodeForbidden, client.ReasonKitApprovalRequired)
	if sb := d.Inspect(t, name); sb.State != api.SandboxStateRunning {
		t.Errorf("the refused recreate left the sandbox %s", sb.State)
	}
	if k := sandboxKit(ctx, t, d, name); k.Lock != lock {
		t.Error("the refused recreate changed the lock")
	}
	if rules := d.kitRules(t, name); len(rules) != 0 {
		t.Errorf("kit rules after the refused recreate: %+v", rules)
	}

	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	recreate(ctx, t, d, name, api.SandboxRecreate{})
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if k := sandboxKit(ctx, t, d, name); k.Lock == lock {
		t.Error("the lock did not change after the recreate with the grant")
	}
	d.wantKitRules(t, name, api.PolicyRuleKitPhaseRuntime)
	d.wantKitCheck(t, "allow", api.PolicyRuleKitPhaseRuntime, "https://example.com/", "--sandbox", name)
	d.wantCheck(t, "deny", ruleKitDefaultDeny, "https://api.anthropic.com/", "--sandbox", name)
}

// kitNetworkAsked checks the kit approval of a kit that selects
// network-policy@2 on a daemon with approvals on. A deny answer stops the
// create. An allow answer for once lets the create go on but keeps no
// grant, so the next create asks again.
func kitNetworkAsked(ctx context.Context, t *testing.T, d *Daemon) {
	t.Helper()
	ref, _ := newE2EKit(t, d, e2eKit{caps: []spec.Capability{kitNetCap(t, "network-policy@2", kitNetConfig())}})
	refs := []api.KitRefArgs{{Ref: ref}}
	once := api.ApprovalAnswerScopeOnce

	denied := UniqueName("kitdeny")
	err := createAnswered(ctx, t, d, denied, api.ApprovalAnswerDecisionDeny, once, false, refs...)
	wantClientErr(t, err, client.CodeForbidden, client.ReasonKitApprovalRequired)
	if rules := d.kitRules(t, denied); len(rules) != 0 {
		t.Errorf("kit rules after the denied create: %+v", rules)
	}

	name := UniqueName("kitonce")
	if err := createAnswered(ctx, t, d, name, api.ApprovalAnswerDecisionAllow, once, false, refs...); err != nil {
		t.Fatalf("create after an allow for once: %v", err)
	}
	d.wantKitRules(t, name, api.PolicyRuleKitPhaseInstall)
	d.wantKitCheck(t, "allow", api.PolicyRuleKitPhaseInstall, "https://example.net/", "--sandbox", name)

	err = createAnswered(ctx, t, d, UniqueName("kitagain"), api.ApprovalAnswerDecisionDeny, once, false, refs...)
	wantClientErr(t, err, client.CodeForbidden, client.ReasonKitApprovalRequired)
}
