package cli

import "github.com/spf13/cobra"

// This file has the environment file commands until they ship. Each
// command gives exit code 125 and the message of phase. The package that
// ships "env up" and "env down" deletes this file.

func (a *app) envCmd() *cobra.Command {
	cmd := groupCmd("env", "Start and stop the sandboxes of a sandpit.yaml file (phase 3)")
	cmd.AddCommand(
		laterCmd("up", "Start the sandboxes of sandpit.yaml (phase 3)", "Environment files (sandpit.yaml) support", 3),
		laterCmd("down", "Stop the sandboxes of sandpit.yaml (phase 3)", "Environment files (sandpit.yaml) support", 3),
	)
	return cmd
}
