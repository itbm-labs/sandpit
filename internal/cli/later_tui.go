package cli

import "github.com/spf13/cobra"

// tuiCmd is the gate of sandpit tui. The change that ships the TUI
// dashboard deletes this file and gate_tui_test.go.
func (a *app) tuiCmd() *cobra.Command {
	return laterCmd("tui", "Open the terminal dashboard (phase 4)", "The TUI dashboard", 4)
}
