package server

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
	"github.com/itbm/sandpit/pkg/client/clienttest"
)

// The daemon settings are not available over the API yet. Both endpoints
// answer 501 not_implemented.
func TestDaemonSettingsNotImplemented(t *testing.T) {
	const want = "Daemon settings over the API comes in phase 3 of the Sandpit roadmap."
	h := newHarness(t)
	h.withFakeManager()
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/v1/system/settings", nil},
		{"PUT", "/v1/system/settings", map[string]any{"backend": "gvisor"}},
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
		_, err := c.DaemonSettings(ctx)
		check("DaemonSettings", err)
		backend := "gvisor"
		_, err = c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Backend: &backend})
		check("UpdateDaemonSettings", err)
	}
}
