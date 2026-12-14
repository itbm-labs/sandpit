package server

import (
	"net/http"
	"testing"

	"github.com/itbm/sandpit/internal/sandbox"
	"github.com/itbm/sandpit/pkg/api"
)

func TestSandboxKitStub(t *testing.T) {
	expectStubs(t, "Kit support", []stubRoute{
		{"GET", "/v1/sandboxes/box/kit", nil},
		{"POST", "/v1/sandboxes/box/recreate", map[string]any{}},
	})
}

func TestSandboxKitHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	mgr := h.withFakeManager()
	creates := func() int {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.creates
	}
	rec.expect(t, "createKitOptions", func() {
		h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "workspace": "/home/u/proj"}, nil)
	})
	// A create request with kits answers 501, and the manager does not
	// get it.
	before := creates()
	withKits := map[string]any{"agent": "claude", "workspace": "/home/u/proj", "kits": []map[string]any{{"ref": "ghcr.io/example/kit:1"}}}
	e := h.expectError(http.StatusNotImplemented, "not_implemented", "POST", "/v1/sandboxes", withKits)
	if e.Message != phaseError("Kit support", 4).Message {
		t.Errorf("error %+v", e)
	}
	if creates() != before {
		t.Errorf("the manager got a create request with kits")
	}
	// An empty kit list is the same as no kits.
	h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "workspace": "/home/u/proj", "kits": []any{}}, nil)
	if creates() != before+1 {
		t.Errorf("%d creates, want %d", creates(), before+1)
	}

	rec.expect(t, "fillSandboxKit", func() {
		out := apiSandbox(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
		if out.Kit != nil || out.Name != "box" {
			t.Errorf("sandbox %+v", out)
		}
	})
	rec.expect(t, "fillSystemInfoKits", func() {
		var info api.SystemInfo
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
		if info.KitCapabilities != nil || info.KitSpecVersion != nil {
			t.Errorf("system info kit fields %v %v", info.KitCapabilities, info.KitSpecVersion)
		}
	})
}
