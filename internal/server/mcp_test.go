package server

import (
	"net/http"
	"testing"

	"github.com/itbm/sandpit/internal/audit"
	"github.com/itbm/sandpit/internal/sandbox"
	"github.com/itbm/sandpit/pkg/api"
)

func TestMCPStub(t *testing.T) {
	expectStubs(t, "The MCP gateway", []stubRoute{
		{"GET", "/v1/mcp/servers", nil},
		{"GET", "/v1/mcp/servers/global/github", nil},
		{"PUT", "/v1/mcp/servers/global/github", map[string]any{"transport": "http", "url": "https://example.com/mcp"}},
		{"DELETE", "/v1/mcp/servers/global/github", nil},
		{"POST", "/v1/mcp/servers/global/github/approve", nil},
		{"GET", "/v1/sandboxes/box/mcp", nil},
	})
}

func TestMCPHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})

	rec.expect(t, "createMCPOptions", func() {
		h.expect(http.StatusAccepted, "POST", "/v1/sandboxes", map[string]any{"agent": "claude", "workspace": "/home/u/proj", "mcp": false}, nil)
	})
	rec.expect(t, "filterHelpers", func() {
		var list []api.Sandbox
		h.expect(http.StatusOK, "GET", "/v1/sandboxes?helpers=true", nil, &list)
		if len(list) != 2 {
			t.Errorf("list %d sandboxes, want 2", len(list))
		}
	})
	rec.expect(t, "fillSandboxHelper", func() {
		out := apiSandbox(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
		if out.Helper != nil {
			t.Errorf("helper %+v", out.Helper)
		}
	})
	rec.expect(t, "fillRecordMCP", func() {
		out := apiRecord(audit.Record{Sandbox: "box", Host: "example.com", Port: 443, Decision: "allow"})
		if out.McpServer != nil || out.McpTool != nil || out.McpMethod != nil || out.Host != "example.com" {
			t.Errorf("record %+v", out)
		}
	})
	rec.expect(t, "fillSystemInfoMCP", func() {
		var info api.SystemInfo
		h.expect(http.StatusOK, "GET", "/v1/system/info", nil, &info)
		if info.Mcp != nil {
			t.Errorf("system info mcp %+v", info.Mcp)
		}
	})
	rec.expect(t, "fillSettingsMCP", func() {
		var got api.DaemonSettings
		h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
		if got.McpGateway != nil {
			t.Errorf("settings mcp_gateway %v", *got.McpGateway)
		}
	})
	rec.expect(t, "updateSettingsMCP", func() {
		h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"backend": "gvisor"}, nil)
	})
	// A change of mcp_gateway answers 501, and the other fields of the
	// request do not change.
	e := h.expectError(http.StatusNotImplemented, "not_implemented", "PUT", "/v1/system/settings", map[string]any{"backend": "libkrun", "mcp_gateway": true})
	if e.Message != phaseError("The MCP gateway", 4).Message {
		t.Errorf("error %+v", e)
	}
	if b := h.live.Get().Backend; b != "gvisor" {
		t.Errorf("backend %q after a refused change, want gvisor", b)
	}
}
