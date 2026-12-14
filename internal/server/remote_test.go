package server

import "testing"

func TestRemoteStub(t *testing.T) {
	expectStubs(t, "Remote host access", []stubRoute{
		{"GET", "/v1/system/remote", nil},
		{"POST", "/v1/system/remote/tls-clients", map[string]any{"name": "laptop"}},
	})
}
