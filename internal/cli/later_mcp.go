package cli

import "github.com/spf13/cobra"

// mcpCmd is the gate of sandpit mcp. The change that ships the MCP server
// deletes this file and gate_mcp_test.go.
func (a *app) mcpCmd() *cobra.Command {
	cmd := groupCmd("mcp", "MCP server for orchestrator agents (phase 4)")
	cmd.AddCommand(laterCmd("serve", "Serve sandbox tools over MCP (phase 4)", "The MCP server", 4))
	return cmd
}
