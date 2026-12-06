package cli

import "github.com/spf13/cobra"

// This file has the commands of later phases. Each one gives exit code 125
// and the message of phase. Some features keep their commands in a file of
// their own (later_<feature>.go). The change that ships such a feature
// deletes its file, and does not change this file.

func laterCmd(use, short, feature string, n int) *cobra.Command {
	return &cobra.Command{
		Use:                use,
		Short:              short,
		DisableFlagParsing: true,
		RunE:               func(*cobra.Command, []string) error { return phase(feature, n) },
	}
}

func (a *app) mcpCmd() *cobra.Command {
	cmd := groupCmd("mcp", "MCP server for orchestrator agents (phase 4)")
	cmd.AddCommand(laterCmd("serve", "Serve sandbox tools over MCP (phase 4)", "The MCP server", 4))
	return cmd
}

func (a *app) tuiCmd() *cobra.Command {
	return laterCmd("tui", "Open the terminal dashboard (phase 4)", "The TUI dashboard", 4)
}

func (a *app) moveCmd() *cobra.Command {
	return laterCmd("move NAME HOST", "Move a sandbox to another host (phase 4)", "Moving a sandbox between hosts", 4)
}
