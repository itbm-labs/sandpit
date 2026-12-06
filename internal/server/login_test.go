package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
	"github.com/itbm/sandpit/pkg/client/clienttest"
)

// OAuth logins on the host are not available yet. The login endpoints and
// the cancel of an operation answer 501 not_implemented.
func TestSecretLoginNotImplemented(t *testing.T) {
	const want = "OAuth login comes in phase 3 of the Sandpit roadmap."
	h := newHarness(t)
	h.withFakeManager()
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/v1/secrets/global/anthropic/login", map[string]any{"method": "browser"}},
		{"POST", "/v1/operations/op-1/code", map[string]any{"code": "the-code"}},
		{"DELETE", "/v1/operations/op-1", nil},
	} {
		e := h.expectError(http.StatusNotImplemented, "not_implemented", tc.method, tc.path, tc.body, "Idempotency-Key", "k1")
		if e.Message != want {
			t.Errorf("%s %s: message %q, want %q", tc.method, tc.path, e.Message, want)
		}
	}

	// The SDK gives a *client.Error, and the fake daemon answers the same.
	fake := clienttest.New(t)
	fc, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, c := range []*client.Client{serveUnix(t, h), fc} {
		check := func(call string, err error) {
			t.Helper()
			var e *client.Error
			if !errors.As(err, &e) || e.Status != http.StatusNotImplemented || e.Code != client.CodeNotImplemented || e.Message != want {
				t.Errorf("client %d, %s: error %#v, want a *client.Error with 501, not_implemented and %q", i, call, err, want)
			}
		}
		_, err := c.StartSecretLogin(ctx, "global", "anthropic", api.SecretLoginRequest{Method: api.SecretLoginMethodManual})
		check("StartSecretLogin", err)
		_, err = c.SubmitOperationCode(ctx, "op-1", "the-code")
		check("SubmitOperationCode", err)
		_, err = c.CancelOperation(ctx, "op-1")
		check("CancelOperation", err)
	}
	if strings.Contains(h.logs.String(), "the-code") {
		t.Error("the daemon log has the code of the login")
	}
}
