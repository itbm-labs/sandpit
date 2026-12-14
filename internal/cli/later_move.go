package cli

import "github.com/spf13/cobra"

// moveCmd is the gate of sandpit move. The change that ships the move of a
// sandbox between hosts deletes this file and gate_move_test.go.
func (a *app) moveCmd() *cobra.Command {
	return laterCmd("move NAME HOST", "Move a sandbox to another host (phase 4)", "Moving a sandbox between hosts", 4)
}
