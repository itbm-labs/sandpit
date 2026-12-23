package gateway

import (
	"net/http"
	"strings"
	"testing"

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
			status, h, body := blockedPage("evil.example", ruleCredentialMisuse, tc.reason)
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
		got := allowHint("example.com", tc.ruleID, "credential misuse: a placeholder of custom secret x")
		if !strings.Contains(got, tc.want) {
			t.Errorf("allowHint(%q) = %q, want it to contain %q", tc.ruleID, got, tc.want)
		}
		if strings.Contains(got, "sandpit secret ls") {
			t.Errorf("allowHint(%q) = %q has the custom secret hint", tc.ruleID, got)
		}
	}
}

// TestBlockedPagePublishedPort checks that the blocked page of a published
// port does not tell the user to remove the built-in rule, which no command
// can remove.
func TestBlockedPagePublishedPort(t *testing.T) {
	reason := "host.sandpit.internal:8080 is a published port of a sandbox."
	_, _, body := blockedPage("host.sandpit.internal", policy.RulePublishedPort, reason)
	page := string(body)
	if !strings.Contains(page, "connect to the guest port on 127.0.0.1") {
		t.Errorf("page does not tell the user what to do:\n%s", page)
	}
	if strings.Contains(page, "sandpit policy rm") || strings.Contains(page, "sandpit policy allow") {
		t.Errorf("page tells the user to change a rule:\n%s", page)
	}
}
