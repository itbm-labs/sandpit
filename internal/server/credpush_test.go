package server

import (
	"net/http"
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestSecretSandboxes checks that each change of a secret goes to the
// running sandboxes that use it, and that the answer names them.
func TestSecretSandboxes(t *testing.T) {
	const value = "sk-VERYSECRETVALUE-0123456789"
	h, _, _ := newCustomHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "claude-app"})
	list := []sandbox.CredentialSandbox{
		{Name: "claude-app", Restart: sandbox.CredentialRestartAgent},
		{Name: "claude-lib", Restart: sandbox.CredentialRestartSandbox},
		{Name: "claude-new", Restart: sandbox.CredentialRestartNone},
	}
	want := []api.CredentialSandbox{
		{Name: "claude-app", Restart: api.CredentialRestartAgent},
		{Name: "claude-lib", Restart: api.CredentialRestartSandbox},
		{Name: "claude-new", Restart: api.CredentialRestartNone},
	}
	put := func(path string, body any, push string) {
		t.Helper()
		mgr.setPushed(list...)
		var s api.Secret
		h.expect(http.StatusOK, "PUT", path, body, &s)
		if got := mgr.pushes(); !slices.Equal(got, []string{push}) {
			t.Errorf("PUT %s: pushes %q, want %q", path, got, push)
		}
		if s.Sandboxes == nil || !slices.Equal(*s.Sandboxes, want) {
			t.Errorf("PUT %s: sandboxes %+v", path, s.Sandboxes)
		}
	}
	custom := func(env ...string) map[string]any {
		return map[string]any{"value": value, "custom": map[string]any{"host": "api.stripe.com", "env": env}}
	}
	put("/v1/secrets/global/anthropic", map[string]any{"value": value}, "global/anthropic")
	put("/v1/secrets/0123456789ab/github", map[string]any{"value": value}, "claude-app/github")
	put("/v1/secrets/global/stripe", custom("STRIPE_KEY", "STRIPE_API_KEY"), "custom:global/stripe")
	// The old variables, so that the sandboxes lose the one that goes away.
	put("/v1/secrets/global/stripe", custom("STRIPE_API_KEY"), "custom:global/stripe STRIPE_KEY STRIPE_API_KEY")
	put("/v1/secrets/global/stripe", map[string]any{"value": value + "-new"}, "custom:global/stripe")

	remove := func(path string, pushes ...string) {
		t.Helper()
		mgr.setPushed(list...)
		h.expect(http.StatusNoContent, "DELETE", path, nil, nil)
		if got := mgr.pushes(); !slices.Equal(got, pushes) {
			t.Errorf("DELETE %s: pushes %q, want %q", path, got, pushes)
		}
	}
	remove("/v1/secrets/global/stripe", "custom:global/stripe STRIPE_API_KEY")
	remove("/v1/secrets/global/anthropic", "global/anthropic")

	// A change that fails goes to no sandbox. No sandbox gives an empty list.
	mgr.setPushed()
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/nosuch", map[string]any{"value": value})
	h.expectError(http.StatusNotFound, "not_found", "DELETE", "/v1/secrets/global/anthropic", nil)
	if got := mgr.pushes(); len(got) != 0 {
		t.Errorf("pushes %q after errors", got)
	}
	var s api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/openai", map[string]any{"value": value}, &s)
	if s.Sandboxes == nil || len(*s.Sandboxes) != 0 {
		t.Errorf("sandboxes %+v, want an empty list", s.Sandboxes)
	}
	var secrets []api.Secret
	mgr.setPushed(list...)
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &secrets)
	if len(secrets) == 0 || secrets[0].Sandboxes != nil || len(mgr.pushes()) != 0 {
		t.Errorf("the list %+v pushed %q", secrets, mgr.pushes())
	}
}

// A kit secret has no guest variable, so no sandbox gets it.
func TestKitSecretSandboxes(t *testing.T) {
	h, _, _ := newCustomHarness(t)
	fm := h.withFakeManager()
	fm.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "claude-app"})
	h.srv.mgr = &kitSecretManager{fakeManager: fm, uses: map[string]bool{"global/acme": true}}
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/acme", map[string]any{"value": "kit-only-VERYSECRETVALUE"}, nil)
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/global/acme", nil, nil)
	if got := fm.pushes(); len(got) != 0 {
		t.Errorf("pushes %q", got)
	}
}

// A helper secret also goes to the running sandboxes.
func TestHelperSecretSandboxes(t *testing.T) {
	h := newHelperHarness(t)
	mgr := h.withFakeManager()
	mgr.setPushed(sandbox.CredentialSandbox{Name: "claude-app", Restart: sandbox.CredentialRestartAgent})
	var s api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/github/helper", map[string]any{"helper": "vault", "key": testHelperKey}, &s)
	if got := mgr.pushes(); !slices.Equal(got, []string{"global/github"}) {
		t.Errorf("pushes %q", got)
	}
	if s.Sandboxes == nil || !slices.Equal(*s.Sandboxes, []api.CredentialSandbox{{Name: "claude-app", Restart: api.CredentialRestartAgent}}) {
		t.Errorf("sandboxes %+v", s.Sandboxes)
	}
	h.checkNoKey(t)
}
