package cli

import "github.com/spf13/cobra"

// This file has the commands of later phases. Each one gives exit code 125
// and the message of phase.

func laterCmd(use, short, feature string, n int) *cobra.Command {
	return &cobra.Command{
		Use:                use,
		Short:              short,
		DisableFlagParsing: true,
		RunE:               func(*cobra.Command, []string) error { return phase(feature, n) },
	}
}

func (a *app) portCmd() *cobra.Command {
	cmd := groupCmd("port", "Publish sandbox ports on the host (phase 2)")
	cmd.AddCommand(
		laterCmd("publish NAME HOST_PORT:GUEST_PORT", "Publish a guest port on the host (phase 2)", "Port publishing", 2),
		laterCmd("ls NAME", "List the published ports (phase 2)", "Port publishing", 2),
		laterCmd("rm NAME HOST_PORT", "Remove a published port (phase 2)", "Port publishing", 2),
	)
	return cmd
}

func (a *app) diffCmd() *cobra.Command {
	return laterCmd("diff NAME", "Show the changes of a review-mode sandbox (phase 3)", "Review mode", 3)
}

func (a *app) applyCmd() *cobra.Command {
	return laterCmd("apply NAME [PATH...]", "Copy the changes of a review-mode sandbox to the host (phase 3)", "Review mode", 3)
}

func (a *app) envCmd() *cobra.Command {
	cmd := groupCmd("env", "Start and stop the sandboxes of a sandpit.yaml file (phase 3)")
	cmd.AddCommand(
		laterCmd("up", "Start the sandboxes of sandpit.yaml (phase 3)", "Environment files (sandpit.yaml) support", 3),
		laterCmd("down", "Stop the sandboxes of sandpit.yaml (phase 3)", "Environment files (sandpit.yaml) support", 3),
	)
	return cmd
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
