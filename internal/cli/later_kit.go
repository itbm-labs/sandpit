package cli

import "github.com/spf13/cobra"

// kitCmd is the gate of sandpit kit. The change that ships kit support
// deletes this file and gate_kit_test.go.
func (a *app) kitCmd() *cobra.Command {
	return &cobra.Command{
		Use:                "kit",
		Short:              "Manage kits (phase 4)",
		DisableFlagParsing: true,
		RunE:               func(*cobra.Command, []string) error { return phase("Kit support", 4) },
	}
}
