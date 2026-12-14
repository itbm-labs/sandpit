package server

import (
	"net/http"
	"testing"

	"github.com/itbm/sandpit/internal/approvals"
)

func TestKitGrantsStub(t *testing.T) {
	expectStubs(t, "Kit support", []stubRoute{
		{"GET", "/v1/kits/grants", nil},
		{"PUT", "/v1/kits/grants", map[string]any{"kit": "ghcr.io/example/kit"}},
		{"DELETE", "/v1/kits/grants/g1", nil},
	})
}

func TestKitGrantsHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	// The answer of an unknown approval is as before.
	rec.expect(t, "answerKitApproval", func() {
		h.expectError(http.StatusNotFound, "not_found", "POST", "/v1/approvals/nope",
			map[string]any{"decision": "allow", "scope": "sandbox"})
	})
	rec.expect(t, "fillApprovalKit", func() {
		a := apiApproval(approvals.Pending{ID: "a1", Host: "example.com", Port: 443})
		if a.Kit != nil || a.Id != "a1" {
			t.Errorf("approval %+v", a)
		}
	})
}
