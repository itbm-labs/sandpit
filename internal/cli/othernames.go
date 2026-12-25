package cli

import "github.com/spf13/cobra"

// The commands of this file have the names of Docker Sandboxes, so that a
// user of that tool gets the correct command at once. They are hidden
// commands and not aliases of cobra: the help and docs/cli.md show one name
// for each command. See also otherWords in suggest.go.

// hiddenName returns cmd as a hidden command with another name.
func hiddenName(cmd *cobra.Command, use string) *cobra.Command {
	cmd.Use = use
	cmd.Aliases = nil
	cmd.Hidden = true
	return cmd
}

// addOtherNames adds the hidden commands to the tree of root.
func (a *app) addOtherNames(root *cobra.Command) {
	root.AddCommand(hiddenName(a.doctorCmd(), "diagnose"))
	for _, c := range root.Commands() {
		if c.Name() == "port" {
			c.AddCommand(hiddenName(a.portRmCmd(), "unpublish NAME "+hostSpecForm+"..."))
		}
	}
}
