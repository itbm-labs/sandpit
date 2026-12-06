package cli

import "github.com/spf13/cobra"

// This file has the review mode commands until review mode ships in the
// CLI. Each command gives exit code 125 and the message of phase. The
// package that ships the review commands deletes this file.

func (a *app) diffCmd() *cobra.Command {
	return laterCmd("diff NAME", "Show the changes of a review-mode sandbox (phase 3)", "Review mode", 3)
}

func (a *app) applyCmd() *cobra.Command {
	return laterCmd("apply NAME [PATH...]", "Copy the changes of a review-mode sandbox to the host (phase 3)", "Review mode", 3)
}
