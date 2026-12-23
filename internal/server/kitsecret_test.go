package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// kitSecretManager is a fake sandbox manager whose kit credentials use
// the names in uses, as "scope/name".
type kitSecretManager struct {
	*fakeManager
	uses map[string]bool
}

func (m *kitSecretManager) KitCredentialUses(_ context.Context, scope, name string) bool {
	return m.uses[scope+"/"+name]
}

// TestPutKitSecret checks "secret set" for a name that is not a built-in
// service and has no custom definition: a kit credential must use it.
func TestPutKitSecret(t *testing.T) {
	const value = "kit-only-VERYSECRETVALUE-0123"
	h, custom, _ := newCustomHarness(t)
	fm := h.withFakeManager()
	fm.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "claude-app"})

	// A manager with no kit credentials refuses the name, as before.
	e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/claude-app/acme", map[string]any{"value": value})
	if !strings.Contains(e.Message, "no kit credential that uses it") || e.Hint == nil || !strings.Contains(*e.Hint, "sandpit secret set-custom acme --host HOST --sandbox claude-app") {
		t.Errorf("refusal %+v", e)
	}

	km := &kitSecretManager{fakeManager: fm, uses: map[string]bool{"claude-app/acme": true, "global/acme-global": true}}
	h.srv.mgr = km

	// The kit credential of the sandbox uses the name. A sandbox ID is
	// stored under the sandbox name.
	var s api.Secret
	h.expect(http.StatusOK, "PUT", "/v1/secrets/0123456789ab/acme", map[string]any{"value": value}, &s)
	if s.Scope != "claude-app" || s.Name != "acme" || s.Kind != secretKindCustom || s.Hosts != nil || s.Env != nil {
		t.Errorf("kit secret %+v", s)
	}
	if v, err := h.sec.Get("claude-app", "acme"); err != nil || string(v) != value {
		t.Errorf("stored value: %v", err)
	}
	if _, ok := custom.Get("claude-app", "acme"); ok {
		t.Error("a kit secret got a custom definition")
	}
	// A new value replaces the old one.
	h.expect(http.StatusOK, "PUT", "/v1/secrets/claude-app/acme", map[string]any{"value": value + "-new"}, nil)
	if v, _ := h.sec.Get("claude-app", "acme"); string(v) != value+"-new" {
		t.Error("the new value is not stored")
	}

	// The name of the kit credential of one scope does not work in
	// another scope.
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/global/acme", map[string]any{"value": value})
	h.expect(http.StatusOK, "PUT", "/v1/secrets/global/acme-global", map[string]any{"value": value}, nil)

	// The value must pass the checks of a custom value.
	h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/secrets/claude-app/acme", map[string]any{"value": "short"})

	// The list shows the kit secret with no host, and a delete removes it.
	var list []api.Secret
	h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
	found := false
	for _, x := range list {
		if x.Scope == "claude-app" && x.Name == "acme" {
			found = true
			if x.Hosts != nil || x.Env != nil {
				t.Errorf("listed kit secret %+v", x)
			}
		}
	}
	if !found {
		t.Errorf("no kit secret in the list %+v", list)
	}
	h.expect(http.StatusNoContent, "DELETE", "/v1/secrets/claude-app/acme", nil, nil)
	if _, err := h.sec.Get("claude-app", "acme"); err == nil {
		t.Error("the delete kept the kit secret")
	}

	if logs := h.logs.String(); strings.Contains(logs, value) || !strings.Contains(logs, "kit secret value set") {
		t.Errorf("logs: %s", logs)
	}
}
