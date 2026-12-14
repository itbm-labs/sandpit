package server

import "testing"

func TestVolumesStub(t *testing.T) {
	expectStubs(t, "Kit support", []stubRoute{
		{"GET", "/v1/kits/host-mounts", nil},
		{"DELETE", "/v1/kits/host-mounts/m1", nil},
		{"GET", "/v1/volumes", nil},
		{"DELETE", "/v1/volumes/cache?sandbox=box", nil},
	})
}
