package server

import "testing"

func TestPluginsStub(t *testing.T) {
	expectStubs(t, "Driver plug-ins", []stubRoute{
		{"GET", "/v1/system/plugins", nil},
	})
}

func TestPluginsHooks(t *testing.T) {
	rec := recordHooks(t)
	rec.expect(t, "pluginBackendKind", func() {
		if k := apiBackendKind("firecracker"); k != nil {
			t.Errorf("kind of an unknown backend %q, want none", *k)
		}
	})
	rec.expectNot(t, "pluginBackendKind", func() {
		if k := apiBackendKind("gvisor"); k == nil || *k != "gvisor" {
			t.Errorf("kind of gvisor %v", k)
		}
	})
}
