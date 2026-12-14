package server

import "testing"

func TestSSHStub(t *testing.T) {
	expectStubs(t, "The SSH endpoint", []stubRoute{
		{"GET", "/v1/sandboxes/box/ssh", nil},
		{"GET", "/v1/sandboxes/box/ssh/connect", nil},
	})
}
