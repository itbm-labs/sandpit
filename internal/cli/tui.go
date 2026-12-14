package cli

import (
	"errors"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm/sandpit/internal/tui"
)

// tuiCmd opens the terminal dashboard (package tui).
func (a *app) tuiCmd() *cobra.Command {
	var (
		sandbox string
		refresh time.Duration
	)
	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Open the terminal dashboard",
		Long: `Tui opens a dashboard in the terminal. The dashboard shows the sandboxes
with their state and their use of CPU and memory. The events of the daemon
update the dashboard live. The CPU use is a percentage of the CPUs of the
sandbox.

Keys in the Sandboxes tab:
  - Up and Down, or k and j: select a sandbox.
  - s: start the selected sandbox.
  - S: stop the selected sandbox.
  - x: remove the selected sandbox. The dashboard asks first.

Keys in all tabs:
  - /: filter the rows. Enter keeps the filter, and Esc clears it.
  - r: read the data again.
  - ?: show all the keys.
  - q or Ctrl-C: quit.

The dashboard needs a terminal. It does not start with --no-input. Set
NO_COLOR to a value that is not empty, or set TERM=dumb, to show the
dashboard with no colours.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.noInput {
				return &sandpitError{
					msg:  "sandpit tui is interactive, so it does not run with --no-input",
					hint: "For scripts, use sandpit ls, sandpit approvals and sandpit policy log.",
				}
			}
			if !a.term.StdinIsTerminal() || !a.term.StdoutIsTerminal() {
				return &sandpitError{
					msg:  "sandpit tui needs a terminal",
					hint: "Run sandpit tui in a terminal, and do not redirect its input or its output.",
				}
			}
			if refresh < tui.MinRefresh {
				return usagef(cmd, "--refresh must be %s or more", tui.MinRefresh)
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			// Check the daemon (and the sandbox) before the dashboard
			// takes the screen, so that an error stays on the terminal.
			if sandbox != "" {
				sb, gerr := c.GetSandbox(cmd.Context(), sandbox)
				if gerr != nil {
					return gerr
				}
				// --sandbox can be an ID. The dashboard finds the
				// sandbox by its name.
				sandbox = sb.Name
			} else if _, err = c.Health(cmd.Context()); err != nil {
				return err
			}
			err = tui.Run(cmd.Context(), tui.Options{
				Client:  c,
				Stdin:   a.stdin,
				Stdout:  a.out,
				Getenv:  a.d.Getenv,
				Sandbox: sandbox,
				Refresh: refresh,
			})
			if errors.Is(err, tui.ErrInterrupted) {
				return &exitError{code: signalExit(os.Interrupt)}
			}
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&sandbox, "sandbox", "", "show this sandbox first")
	f.DurationVar(&refresh, "refresh", tui.DefaultRefresh, "time between two reads of the CPU and memory use (at least 500ms)")
	_ = cmd.RegisterFlagCompletionFunc("sandbox", a.completeSandboxes)
	return cmd
}
