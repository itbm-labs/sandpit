//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// approvalTimeout is the approval timeout of the test daemon. It is long,
// so that a slow host has the time to answer.
const approvalTimeout = 90 * time.Second

// waitApproval waits until a request of the sandbox for host waits for
// approval, and returns it.
func (d *Daemon) waitApproval(t testing.TB, sandbox, host string) api.Approval {
	t.Helper()
	var found api.Approval
	var last string
	Poll(t, 60*time.Second, "an approval request for "+host, func() error {
		r := d.Run(t, "--format", "json", "approvals")
		if r.Code != 0 {
			return errors.New(r.String())
		}
		last = r.Stdout
		var list []api.Approval
		if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
			return fmt.Errorf("read the approvals: %v\n%s", err, r.Stdout)
		}
		for _, ap := range list {
			if ap.Sandbox == sandbox && ap.Host == host && ap.State == api.ApprovalStatePending {
				found = ap
				return nil
			}
		}
		return fmt.Errorf("no request waits: %s", last)
	})
	return found
}

// result waits for the result of a request that GetAsync started.
func result(t testing.TB, ch <-chan guestHTTP) guestHTTP {
	t.Helper()
	select {
	case g := <-ch:
		return g
	case <-time.After(cliTimeout + 30*time.Second):
		t.Fatalf("the request in the sandbox did not end")
	}
	return guestHTTP{}
}

// TestApprovals checks that a connection that no rule matches waits for an
// answer when approvals are on, and the scopes of the answers.
func TestApprovals(t *testing.T) {
	d, f := netDaemon(t, map[string]any{"approvals": map[string]any{"enabled": true, "timeout": "90s"}})
	sb := d.CreateShell(t, NewWorkspace(t))

	// With approvals on, a name that no rule allows gets a placeholder
	// address, and the gateway does not resolve the name yet.
	addrs := d.wantResolves(t, sb.Name, "example.org")
	placeholders := netip.MustParsePrefix("198.18.0.0/15")
	for _, a := range addrs {
		if ip, err := netip.ParseAddr(a); err != nil || !placeholders.Contains(ip) {
			t.Errorf("example.org resolves to %s, want a placeholder address in %s", a, placeholders)
		}
	}

	// A sandbox has at most 5 approvals that wait. The gateway denies
	// more requests at once.
	var waiting []<-chan guestHTTP
	var ids []string
	for _, u := range []string{"https://example.com/l", "http://example.com/l", "https://example.net/l", "http://example.net/l", "https://example.org/l"} {
		waiting = append(waiting, d.GetAsync(t, sb.Name, fetch{URL: u}))
		host := strings.SplitN(strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://"), "/", 2)[0]
		port := 80
		if strings.HasPrefix(u, "https:") {
			port = 443
		}
		var ap api.Approval
		Poll(t, 60*time.Second, "an approval request for "+u, func() error {
			var list []api.Approval
			r := d.Run(t, "--format", "json", "approvals")
			if err := json.Unmarshal([]byte(r.Stdout), &list); err != nil {
				return fmt.Errorf("read the approvals: %v\n%s", err, r)
			}
			for _, a := range list {
				if a.Sandbox == sb.Name && a.Host == host && a.Port == port && a.State == api.ApprovalStatePending {
					ap = a
					return nil
				}
			}
			return fmt.Errorf("no request for %s:%d waits: %s", host, port, r.Stdout)
		})
		ids = append(ids, ap.Id)
	}
	start := time.Now()
	g := d.Get(t, sb.Name, fetch{URL: "http://example.org/sixth"})
	if g.Status != http.StatusForbidden || time.Since(start) > approvalTimeout/2 {
		t.Errorf("a sixth request: want HTTP status 403 at once (it took %v): %s", time.Since(start), g)
	}
	for _, id := range ids {
		d.MustRun(t, "deny", id)
	}
	for i, ch := range waiting {
		if g := result(t, ch); g.Status != http.StatusForbidden {
			t.Errorf("denied request %d: want HTTP status 403: %s", i+1, g)
		}
	}
	if n := len(f.Requests()); n != 0 {
		t.Errorf("the servers got %d requests that no rule and no answer allowed", n)
	}

	// Allow once.
	ch := d.GetAsync(t, sb.Name, fetch{URL: "https://example.com/once"})
	ap := d.waitApproval(t, sb.Name, "example.com")
	if ap.Port != 443 || time.Until(ap.ExpiresAt) <= 0 {
		t.Errorf("the approval request: %+v", ap)
	}
	if out := d.MustRun(t, "approvals").Stdout; !strings.Contains(out, ap.Id) || !strings.Contains(out, "example.com") {
		t.Errorf("the approvals table does not show %s:\n%s", ap.Id, out)
	}
	d.MustRun(t, "approve", ap.Id)
	g = result(t, ch)
	if g.Status != http.StatusOK {
		t.Fatalf("the approved request: %s", g)
	}
	if _, err := f.ParseEcho(g.Body); err != nil {
		t.Error(err)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.com", Decision: "allow", RuleID: "approval:once"})
	if r := d.Run(t, "approve", ap.Id); r.Code == 0 {
		t.Errorf("a second answer to %s: %s", ap.Id, r)
	}

	// "once" adds no rule: the next request waits again. Deny it.
	ch = d.GetAsync(t, sb.Name, fetch{URL: "https://example.com/deny"})
	ap = d.waitApproval(t, sb.Name, "example.com")
	d.MustRun(t, "deny", ap.Id)
	if g := result(t, ch); g.Status != http.StatusForbidden {
		t.Errorf("the denied request: want HTTP status 403: %s", g)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.com", Decision: "deny", RuleID: "approval:denied"})
	if n := len(f.RequestsTo("example.com")); n != 1 {
		t.Errorf("the server got %d requests for example.com, want only the approved one", n)
	}

	// "sandbox" adds a rule for the sandbox.
	ch = d.GetAsync(t, sb.Name, fetch{URL: "https://example.com/scope-sandbox"})
	ap = d.waitApproval(t, sb.Name, "example.com")
	d.MustRun(t, "approve", ap.Id, "--scope", "sandbox")
	if g := result(t, ch); g.Status != http.StatusOK {
		t.Fatalf("the request approved for the sandbox: %s", g)
	}
	var rules []api.PolicyRule
	r := d.MustRun(t, "--format", "json", "policy", "ls", "--sandbox", sb.Name)
	if err := json.Unmarshal([]byte(r.Stdout), &rules); err != nil {
		t.Fatalf("policy ls JSON: %v\n%s", err, r)
	}
	i := slices.IndexFunc(rules, func(rule api.PolicyRule) bool {
		return rule.Source == api.PolicyRuleSourceApproval && str(rule.Sandbox) == sb.Name && rule.Decision == api.RuleDecisionAllow &&
			slices.ContainsFunc(rule.Hosts, func(h string) bool { return strings.HasPrefix(h, "example.com") })
	})
	if i < 0 {
		t.Fatalf("no approval rule for example.com in the sandbox:\n%s", r.Stdout)
	}
	// The rule answers the next request at once.
	start = time.Now()
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.com/after-rule"}, http.StatusOK)
	if time.Since(start) > approvalTimeout/2 {
		t.Errorf("the request after the approval rule waited for %v", time.Since(start))
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.com", Decision: "allow", RuleID: rules[i].Id})

	// The transparent path: the connection to the placeholder address
	// waits too. The gateway resolves the name only after the approval.
	ch = d.GetAsync(t, sb.Name, fetch{URL: "http://example.org/transparent", Direct: true})
	ap = d.waitApproval(t, sb.Name, "example.org")
	if ap.Port != 80 {
		t.Errorf("the approval request of the transparent path: %+v", ap)
	}
	d.MustRun(t, "approve", ap.Id)
	g = result(t, ch)
	if g.Status != http.StatusOK {
		t.Fatalf("the approved transparent request: %s", g)
	}
	if e, err := f.ParseEcho(g.Body); err != nil {
		t.Error(err)
	} else if e.Path != "/transparent" {
		t.Errorf("the server got %s", e.Path)
	}

	// With no answer before the timeout, the decision is deny. The
	// approval settings have an effect at a reload.
	d.WriteSettings(t, mergeMaps(f.Settings(), map[string]any{"approvals": map[string]any{"enabled": true, "timeout": "2s"}}))
	d.Reload(t)
	start = time.Now()
	g = d.Get(t, sb.Name, fetch{URL: "https://example.net/timeout"})
	if g.Status != http.StatusForbidden {
		t.Errorf("a request with no answer: want HTTP status 403 after the timeout: %s", g)
	}
	if took := time.Since(start); took < 2*time.Second {
		t.Errorf("the request with no answer ended after %v, before the timeout of 2s", took)
	}
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.net", Decision: "deny", RuleID: "approval:timeout"})

	// With approvals off, the default of the preset applies again, with
	// no question.
	d.WriteSettings(t, f.Settings())
	d.Reload(t)
	d.wantStatus(t, sb.Name, fetch{URL: "https://example.net/off"}, http.StatusForbidden)
	d.waitRecord(t, sb.Name, recordMatch{Host: "example.net", Decision: "deny", RuleID: "preset:default-deny"})
	d.wantNXDOMAIN(t, sb.Name, "example.net")
}
