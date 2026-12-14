package cli

import "github.com/spf13/cobra"

// dialStdioCmd is the gate of sandpit system dial-stdio. The change that
// ships remote host access deletes this file and gate_remote_test.go, and
// also the gate of the ssh:// and tcp:// hosts in app.client.
func (a *app) dialStdioCmd() *cobra.Command {
	return laterCmd("dial-stdio", "Connect stdin and stdout to the daemon, for remote hosts (phase 4)", "Remote host access (ssh:// and tcp://)", 4)
}
