package server

import (
	"net/http"
	"testing"

	"github.com/itbm/sandpit/internal/secrets"
	"github.com/itbm/sandpit/pkg/api"
)

func TestHelpersStub(t *testing.T) {
	expectStubs(t, "Credential helpers", []stubRoute{
		{"PUT", "/v1/secrets/global/anthropic/helper", map[string]any{"helper": "vault", "key": "kv/anthropic"}},
		{"GET", "/v1/secret-helpers", nil},
		{"GET", "/v1/secret-helpers/vault/keys", nil},
	})
}

func TestHelpersHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	rec.expect(t, "refuseHelperSecret", func() {
		var sec api.Secret
		h.expect(http.StatusOK, "PUT", "/v1/secrets/global/anthropic", map[string]any{"value": "sk-test-value"}, &sec)
		if sec.Helper != nil || sec.Name != "anthropic" {
			t.Errorf("secret %+v", sec)
		}
	})
	rec.expect(t, "fillSecretHelper", func() {
		var list []api.Secret
		h.expect(http.StatusOK, "GET", "/v1/secrets", nil, &list)
		if len(list) != 1 || list[0].Helper != nil {
			t.Errorf("secrets %+v", list)
		}
	})
	rec.expect(t, "fillSecretHelper", func() {
		out := h.srv.apiSecret(secrets.Entry{Scope: "global", Name: "anthropic"})
		if out.Helper != nil {
			t.Errorf("helper %+v", out.Helper)
		}
	})
}
