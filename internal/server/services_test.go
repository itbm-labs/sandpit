package server

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/itbm/sandpit/internal/credentials"
	"github.com/itbm/sandpit/internal/secrets"
)

// TestServicesAvailable checks the available field of GET /v1/services.
// Change the list only in the change that adds support for a service.
func TestServicesAvailable(t *testing.T) {
	h := newHarness(t)
	resp, body := h.do("GET", "/v1/services", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d; body %s", resp.StatusCode, body)
	}
	var list []map[string]any
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var avail []string
	for _, s := range list {
		name, _ := s["name"].(string)
		a, ok := s["available"].(bool)
		if !ok {
			t.Errorf("%s: available is %v, want a boolean", name, s["available"])
			continue
		}
		svc, found := credentials.LookupService(name)
		if !found || svc.Available() != a {
			t.Errorf("%s: available %v, want %v", name, a, svc.Available())
		}
		if a {
			avail = append(avail, name)
		}
	}
	want := []string{"anthropic", "github", "google", "groq", "mistral", "openai", "openrouter", "xai"}
	if !slices.Equal(avail, want) {
		t.Errorf("available services %v, want %v", avail, want)
	}

	// A service that is not available keeps the error of its phase.
	e := h.expectError(http.StatusNotImplemented, "not_implemented", "PUT", "/v1/secrets/global/aws", map[string]any{"value": "REALAWSSECRETVALUE"})
	if e.Message != "The aws credential service comes in phase 2 of the Sandpit roadmap." {
		t.Errorf("aws error %+v", e)
	}
}

// TestBoundAvailable checks the policy check with no sandbox: only an
// available service binds its hosts.
func TestBoundAvailable(t *testing.T) {
	h := newHarness(t)
	for name, v := range map[string]string{"anthropic": "sk-ant-api03-REALREALREAL", "aws": "REALAWSSECRETVALUE"} {
		if err := h.sec.Set(secrets.ScopeGlobal, name, []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if !h.srv.bound(ctx, "", "api.anthropic.com") {
		t.Error("api.anthropic.com is not bound")
	}
	if h.srv.bound(ctx, "", "bedrock-runtime.us-east-1.amazonaws.com") {
		t.Error("the host of a service that is not available is bound")
	}
}
