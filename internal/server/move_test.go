package server

import "testing"

func TestMoveStub(t *testing.T) {
	expectStubs(t, "Moving a sandbox", []stubRoute{
		{"GET", "/v1/sandboxes/box/export/manifest", nil},
		{"GET", "/v1/sandboxes/box/export", nil},
		{"POST", "/v1/sandboxes/import/check", map[string]any{}},
		{"POST", "/v1/sandboxes/import", []byte("not a tar stream")},
	})
}
