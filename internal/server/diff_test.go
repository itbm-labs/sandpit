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

// Review mode is not available yet. Each endpoint of review mode answers
// 501 not_implemented.
func TestReviewModeNotImplemented(t *testing.T) {
	const want = "Review mode comes in phase 3 of the Sandpit roadmap."
	h := newHarness(t)
	h.withFakeManager()
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/v1/sandboxes/box/diff?path=a.go&path=docs&stat=true", nil},
		{"GET", "/v1/sandboxes/box/diff/patch?path=a.go&context=5", nil},
		{"POST", "/v1/sandboxes/box/apply", map[string]any{"paths": []string{"a.go"}, "dry_run": true}},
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
		_, err := c.SandboxDiff(ctx, "box", &client.DiffOptions{Paths: []string{"a.go"}, Stat: true})
		check("SandboxDiff", err)
		rc, err := c.SandboxPatch(ctx, "box", nil)
		if rc != nil {
			rc.Close()
			t.Errorf("client %d: SandboxPatch gave a stream with an error", i)
		}
		check("SandboxPatch", err)
		_, err = c.ApplySandboxChanges(ctx, "box", api.ReviewApply{Paths: &[]string{"a.go"}})
		check("ApplySandboxChanges", err)
	}
}
