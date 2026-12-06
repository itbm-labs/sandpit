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

// Saving a sandbox as a template is not available yet. The endpoint
// answers 501 not_implemented.
func TestSaveTemplateNotImplemented(t *testing.T) {
	const want = "Saving a sandbox as a template comes in phase 3 of the Sandpit roadmap."
	h := newHarness(t)
	h.withFakeManager()
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/v1/templates/save", map[string]any{"sandbox": "box", "ref": "my-template:1"}},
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
		_, err := c.SaveTemplate(ctx, api.TemplateSave{Sandbox: "box", Ref: "my-template:1"})
		check("SaveTemplate", err)
	}
}
