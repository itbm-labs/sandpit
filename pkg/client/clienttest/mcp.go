package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the MCP gateway. As in the daemon, each one answers 501
// not_implemented with the text of the daemon.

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
