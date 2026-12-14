package clienttest

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The endpoints of the OAuth logins of MCP servers. As in the daemon, each
// one answers 501 not_implemented with the text of the daemon.

// StartMcpLogin implements api.ServerInterface.
func (s *Server) StartMcpLogin(w http.ResponseWriter, _ *http.Request, _ api.McpScope, _ api.McpName, _ api.StartMcpLoginParams) {
	phaseError(w, "The MCP gateway", 4)
}

// DeleteMcpLogin implements api.ServerInterface.
func (s *Server) DeleteMcpLogin(w http.ResponseWriter, _ *http.Request, _ api.McpScope, _ api.McpName) {
	phaseError(w, "The MCP gateway", 4)
}
