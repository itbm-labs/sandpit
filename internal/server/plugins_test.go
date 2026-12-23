package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakePlugins is a PluginLister with a fixed list.
type fakePlugins []api.DriverPlugin

func (f fakePlugins) DriverPlugins() []api.DriverPlugin { return f }

func TestListDriverPluginsEmpty(t *testing.T) {
	h := newHarness(t)
	var out api.DriverPluginList
	h.expect(http.StatusOK, "GET", "/v1/system/plugins", nil, &out)
	if out.Items == nil || len(out.Items) != 0 {
		t.Errorf("items = %#v, want an empty list", out.Items)
	}
}

func TestListDriverPlugins(t *testing.T) {
	caps := []string{"change_export", "bad\x1bword", ""}
	for range 40 {
		caps = append(caps, "x")
	}
	h := newHarness(t, func(o *Options) {
		o.Plugins = fakePlugins{
			{Name: "gvplug", Path: "/opt/gvplug", Sha256: strings.Repeat("a", 64), State: api.DriverPluginStateRunning, Kind: ptr("container"), Capabilities: &caps},
			{Name: "broken", Path: "/opt/broken", Sha256: strings.Repeat("b", 64), State: api.DriverPluginStateFailed, Error: ptr("the plug-in\nstopped \u202e" + strings.Repeat("e", 2000))},
			{Name: "odd", Path: "/opt/odd", Sha256: strings.Repeat("c", 64), State: "restarting"},
			{Name: "off", Path: "/opt/off", Sha256: strings.Repeat("d", 64), State: api.DriverPluginStateDisabled},
		}
	})
	var out api.DriverPluginList
	h.expect(http.StatusOK, "GET", "/v1/system/plugins", nil, &out)
	if len(out.Items) != 4 {
		t.Fatalf("items = %+v", out.Items)
	}
	gv := out.Items[0]
	if gv.Name != "gvplug" || gv.State != api.DriverPluginStateRunning || gv.Kind == nil || *gv.Kind != "container" || gv.Capabilities == nil {
		t.Errorf("gvplug = %+v", gv)
	}
	if got := *gv.Capabilities; len(got) != maxPluginCaps || got[0] != "change_export" || got[1] != "bad word" {
		t.Errorf("capabilities = %q", got)
	}
	bad := out.Items[1]
	if bad.Error == nil || strings.ContainsAny(*bad.Error, "\n\u202e") || len(*bad.Error) > maxPluginText {
		t.Errorf("error = %v", bad.Error)
	}
	if out.Items[2].State != api.DriverPluginStateFailed {
		t.Errorf("unknown state = %q, want failed", out.Items[2].State)
	}
	if out.Items[3].State != api.DriverPluginStateDisabled {
		t.Errorf("disabled state = %q", out.Items[3].State)
	}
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
	RegisterPluginBackends("plg-test-kind", "", "gvisor")
	rec.expect(t, "pluginBackendKind", func() {
		if k := apiBackendKind("plg-test-kind"); k == nil || *k != api.BackendInfoKindPlugin {
			t.Errorf("kind of a plug-in %v, want plugin", k)
		}
	})
	// A built-in name keeps its kind.
	if k := apiBackendKind("gvisor"); k == nil || *k != api.BackendInfoKindGvisor {
		t.Errorf("kind of gvisor %v", k)
	}
}

// TestPluginBackendInfo checks BackendInfo.kind of a plug-in backend in
// the system information.
func TestPluginBackendInfo(t *testing.T) {
	RegisterPluginBackends("plg-test-info")
	h := newHarness(t, func(o *Options) {
		o.Drivers = map[string]backend.Driver{
			"gvisor":        fakeDriver{check: backend.Check{Name: "gvisor", Available: true}},
			"plg-test-info": fakeDriver{check: backend.Check{Name: "plg-test-info", Available: true}},
		}
		o.DefaultBackend = func() string { return "gvisor" }
	})
	var info api.SystemInfo
	h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
	found := false
	for _, b := range info.Backends {
		if b.Name == "plg-test-info" {
			found = true
			if b.Kind == nil || *b.Kind != api.BackendInfoKindPlugin {
				t.Errorf("kind = %v, want plugin", b.Kind)
			}
		}
	}
	if !found {
		t.Errorf("backends = %+v", info.Backends)
	}
}
