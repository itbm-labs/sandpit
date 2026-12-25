package server

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// A settings file that SetApprovals cannot change is a conflict, not an
// internal error, and the preset of the same request stays as it was.
func TestUpdatePolicyBadSettingsFile(t *testing.T) {
	h := newHarness(t)
	var before api.Policy
	h.expect(http.StatusOK, "GET", "/v1/policy", nil, &before)
	bad := "- not\n- a map\n"
	if err := os.WriteFile(h.paths.SettingsFile(), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	e := h.expectError(http.StatusConflict, "conflict", "PUT", "/v1/policy",
		`{"default":"deny-all","approvals":{"enabled":true,"timeout_seconds":60}}`)
	if e.Hint == nil || *e.Hint == "" {
		t.Error("no hint")
	}
	var after api.Policy
	h.expect(http.StatusOK, "GET", "/v1/policy", nil, &after)
	if after.Default != before.Default || after.Approvals.Enabled {
		t.Errorf("policy changed: %+v, before %+v", after, before)
	}
	if b, _ := os.ReadFile(h.paths.SettingsFile()); string(b) != bad {
		t.Errorf("the settings file changed: %q", b)
	}

	// An empty document is a valid settings file.
	if err := os.WriteFile(h.paths.SettingsFile(), []byte("# my settings\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var p api.Policy
	h.expect(http.StatusOK, "PUT", "/v1/policy", `{"approvals":{"enabled":true,"timeout_seconds":60}}`, &p)
	if !p.Approvals.Enabled || p.Approvals.TimeoutSeconds != 60 {
		t.Errorf("policy %+v", p)
	}
}

// TestUpdatePolicySavesDefaultPreset checks that the policy file gets the
// preset when the user selects the default preset, and that the same preset
// again does not write the file.
func TestUpdatePolicySavesDefaultPreset(t *testing.T) {
	h := newHarness(t)
	h.expect(http.StatusOK, "PUT", "/v1/policy", `{"default":"balanced"}`, nil)
	if b, err := os.ReadFile(h.paths.PolicyFile()); err != nil || !strings.Contains(string(b), "default: balanced\n") {
		t.Fatalf("policy file: %v, %q", err, b)
	}
	const own = "# my policy\ndefault: balanced\n"
	if err := os.WriteFile(h.paths.PolicyFile(), []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusOK, "PUT", "/v1/policy", `{"default":"balanced"}`, nil)
	if b, _ := os.ReadFile(h.paths.PolicyFile()); string(b) != own {
		t.Errorf("policy file: %q", b)
	}
}
