package server

import "testing"

func TestKitsStub(t *testing.T) {
	expectStubs(t, "Kit support", []stubRoute{
		{"GET", "/v1/kits", nil},
		{"POST", "/v1/kits/pull", map[string]any{"ref": "ghcr.io/example/kit:1"}},
		{"POST", "/v1/kits/inspect", map[string]any{"ref": "ghcr.io/example/kit:1"}},
		{"DELETE", "/v1/kits/sha256:0123", nil},
	})
}
