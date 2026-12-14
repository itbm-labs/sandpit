package server

import (
	"net/http"

	"github.com/itbm/sandpit/internal/audit"
	"github.com/itbm/sandpit/internal/sandbox"
	"github.com/itbm/sandpit/pkg/api"
)

// The MCP gateway: the MCP server definitions, the MCP state of a
// sandbox and the hooks of the MCP fields. The MCP gateway is not
// available yet, so each endpoint answers 501 not_implemented. A change
// of the mcp_gateway setting also answers 501. The other hooks change
// nothing.

// MCPService is the MCP gateway (Options.MCP).
type MCPService interface{}

// ListMcpServers implements api.ServerInterface.
func (s *server) ListMcpServers(w http.ResponseWriter, r *http.Request, _ api.ListMcpServersParams) {
	s.writeError(w, r, phaseError("The MCP gateway", 4))
}

// GetMcpServer implements api.ServerInterface.
func (s *server) GetMcpServer(w http.ResponseWriter, r *http.Request, _ api.McpScope, _ api.McpName) {
	s.writeError(w, r, phaseError("The MCP gateway", 4))
}

// PutMcpServer implements api.ServerInterface.
func (s *server) PutMcpServer(w http.ResponseWriter, r *http.Request, _ api.McpScope, _ api.McpName, _ api.PutMcpServerParams) {
	s.writeError(w, r, phaseError("The MCP gateway", 4))
}

// DeleteMcpServer implements api.ServerInterface.
func (s *server) DeleteMcpServer(w http.ResponseWriter, r *http.Request, _ api.McpScope, _ api.McpName) {
	s.writeError(w, r, phaseError("The MCP gateway", 4))
}

// ApproveMcpServer implements api.ServerInterface.
func (s *server) ApproveMcpServer(w http.ResponseWriter, r *http.Request, _ api.McpScope, _ api.McpName, _ api.ApproveMcpServerParams) {
	s.writeError(w, r, phaseError("The MCP gateway", 4))
}

// GetSandboxMcp implements api.ServerInterface.
func (s *server) GetSandboxMcp(w http.ResponseWriter, r *http.Request, _ api.SandboxID, _ api.GetSandboxMcpParams) {
	s.writeError(w, r, phaseError("The MCP gateway", 4))
}

// createMCPOptions adds the MCP gateway settings of a create request to
// req. CreateSandbox calls it after the kits. It changes nothing yet.
func (s *server) createMCPOptions(_ *api.SandboxCreate, _ *sandbox.CreateRequest) {
	traceHook("createMCPOptions")
}

// filterHelpers applies the helpers parameter of a list request: the
// helper sandboxes that run local MCP servers. ListSandboxes calls it.
// No helper sandbox exists yet, so it returns list.
func (s *server) filterHelpers(_ api.ListSandboxesParams, list []*sandbox.Sandbox) []*sandbox.Sandbox {
	traceHook("filterHelpers")
	return list
}

// fillSandboxHelper sets the helper fields of a sandbox. apiSandbox
// calls it. It changes nothing yet.
func fillSandboxHelper(_ *api.Sandbox, _ *sandbox.Sandbox) {
	traceHook("fillSandboxHelper")
}

// fillRecordMCP sets the MCP fields of a network record. apiRecord calls
// it. It changes nothing yet.
func fillRecordMCP(_ *api.NetworkRecord, _ audit.Record) {
	traceHook("fillRecordMCP")
}

// fillSystemInfoMCP sets the MCP fields of the system information.
// GetSystemInfo calls it. It changes nothing yet.
func (s *server) fillSystemInfoMCP(_ *api.SystemInfo) {
	traceHook("fillSystemInfoMCP")
}

// fillSettingsMCP sets the MCP fields of the daemon settings.
// GetDaemonSettings and UpdateDaemonSettings call it. It changes nothing
// yet.
func (s *server) fillSettingsMCP(_ *api.DaemonSettings) {
	traceHook("fillSettingsMCP")
}

// updateSettingsMCP applies the MCP fields of a settings change. It adds
// the changed values to attrs, for the log line of the change.
// UpdateDaemonSettings calls it before the other changes. A change of
// mcp_gateway gives 501, because the MCP gateway is not available yet.
func (s *server) updateSettingsMCP(body api.DaemonSettingsUpdate, _ *[]any) *apiError {
	traceHook("updateSettingsMCP")
	if body.McpGateway != nil {
		return phaseError("The MCP gateway", 4)
	}
	return nil
}
