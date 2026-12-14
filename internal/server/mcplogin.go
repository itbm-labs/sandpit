package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The OAuth logins of MCP servers. The MCP gateway is not available yet,
// so each endpoint answers 501 not_implemented.

// MCPLoginService runs the OAuth logins of MCP servers
// (Options.MCPLogins).
type MCPLoginService interface{}

// StartMcpLogin implements api.ServerInterface.
func (s *server) StartMcpLogin(w http.ResponseWriter, r *http.Request, _ api.McpScope, _ api.McpName, _ api.StartMcpLoginParams) {
	s.writeError(w, r, phaseError("The MCP gateway", 4))
}

// DeleteMcpLogin implements api.ServerInterface.
func (s *server) DeleteMcpLogin(w http.ResponseWriter, r *http.Request, _ api.McpScope, _ api.McpName) {
	s.writeError(w, r, phaseError("The MCP gateway", 4))
}
