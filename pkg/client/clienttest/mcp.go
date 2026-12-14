package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The MCP gateway. As in the daemon, each endpoint answers 501
// not_implemented with the text of the daemon, and a change of the
// mcp_gateway setting answers 501 too. The other hooks change nothing.

// ListMcpServers implements api.ServerInterface.
func (s *Server) ListMcpServers(w http.ResponseWriter, _ *http.Request, _ api.ListMcpServersParams) {
	phaseError(w, "The MCP gateway", 4)
}

// GetMcpServer implements api.ServerInterface.
func (s *Server) GetMcpServer(w http.ResponseWriter, _ *http.Request, _ api.McpScope, _ api.McpName) {
	phaseError(w, "The MCP gateway", 4)
}

// PutMcpServer implements api.ServerInterface.
func (s *Server) PutMcpServer(w http.ResponseWriter, _ *http.Request, _ api.McpScope, _ api.McpName, _ api.PutMcpServerParams) {
	phaseError(w, "The MCP gateway", 4)
}

// DeleteMcpServer implements api.ServerInterface.
func (s *Server) DeleteMcpServer(w http.ResponseWriter, _ *http.Request, _ api.McpScope, _ api.McpName) {
	phaseError(w, "The MCP gateway", 4)
}

// ApproveMcpServer implements api.ServerInterface.
func (s *Server) ApproveMcpServer(w http.ResponseWriter, _ *http.Request, _ api.McpScope, _ api.McpName, _ api.ApproveMcpServerParams) {
	phaseError(w, "The MCP gateway", 4)
}

// GetSandboxMcp implements api.ServerInterface.
func (s *Server) GetSandboxMcp(w http.ResponseWriter, _ *http.Request, _ api.SandboxID, _ api.GetSandboxMcpParams) {
	phaseError(w, "The MCP gateway", 4)
}

// createMCPOptions applies the MCP gateway settings of a create request to
// sb, the new sandbox. CreateSandbox calls it with s.mu held, after
// createKitOptions. It changes nothing yet.
func (s *Server) createMCPOptions(_ *api.SandboxCreate, _ *api.Sandbox) {}

// filterHelpers applies the helpers parameter of a list request: the
// helper sandboxes that run local MCP servers. ListSandboxes calls it with
// s.mu held. No helper sandbox exists yet, so it returns list.
func (s *Server) filterHelpers(_ api.ListSandboxesParams, list []api.Sandbox) []api.Sandbox {
	return list
}

// fillSystemInfoMCP sets the MCP fields of the system information.
// GetSystemInfo calls it with s.mu held. It changes nothing yet.
func (s *Server) fillSystemInfoMCP(_ *api.SystemInfo) {}

// fillSettingsMCP sets the MCP fields of the daemon settings.
// GetDaemonSettings and UpdateDaemonSettings call it with s.mu held. It
// changes nothing yet.
func (s *Server) fillSettingsMCP(_ *api.DaemonSettings) {}

// updateSettingsMCP applies the MCP fields of a settings change.
// UpdateDaemonSettings calls it with s.mu held, before the other changes.
// A non-nil error stops the change. As in the daemon, a change of
// mcp_gateway gives 501.
func (s *Server) updateSettingsMCP(u api.DaemonSettingsUpdate) *api.Error {
	if u.McpGateway != nil {
		return phaseErr("The MCP gateway", 4)
	}
	return nil
}
