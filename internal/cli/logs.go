package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// logTimeLayout is the format of the time of sandpit logs --timestamps.
const logTimeLayout = "2006-01-02T15:04:05.000Z07:00"

func (a *app) logsCmd() *cobra.Command {
	var (
		follow, times bool
		tail          int
		source        string
	)
	cmd := &cobra.Command{
		Use:   "logs NAME",
		Short: "Show the output of the agent and the helper log",
		Long: `Logs shows the logs of a sandbox. The logs have two sources:

  agent   the output of the agent session, which is also what you see with
          sandpit attach
  helper  the log of the helper process, which runs the sandbox on the host.
          Its lines start with [helper].

The daemon records the logs while the sandbox runs, and keeps them after a
stop. sandpit rm removes them with the sandbox. For each source, the daemon
keeps the newest part: 12 MiB of the agent and 3 MiB of the helper.

The logs are text. Logs removes the colours and the control characters, and it
does not show each picture of a full-screen program: it shows the lines that
stay on the terminal. The output is untrusted data of the sandbox. It can hold
text that you typed in the session.

With --format json, each line is one JSON object.`,
		Example: `  sandpit logs claude-my-app
  sandpit logs claude-my-app --follow --tail 20
  sandpit logs claude-my-app --source helper --timestamps`,
		Args:              exactArgs(1, "one sandbox NAME"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			o := client.LogOptions{Source: api.SandboxLogSource(source), Follow: follow}
			switch o.Source {
			case "", api.LogSourceAgent, api.LogSourceHelper:
			default:
				return usagef(cmd, "unknown --source %q: use agent or helper", source)
			}
			if tail < 0 {
				return usagef(cmd, "--tail must not be negative")
			}
			if tail > 0 {
				o.Tail = &tail
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			name, lines := args[0], 0
			err = c.SandboxLogs(ctx, name, o, func(e api.SandboxLogEntry) error {
				lines++
				if a.jsonOut() {
					return a.printJSONLine(e)
				}
				prefix := ""
				if times && e.Time != nil {
					prefix = e.Time.Local().Format(logTimeLayout) + " "
				}
				if e.Source != api.LogSourceAgent && o.Source == "" {
					prefix += "[" + oneLine(string(e.Source)) + "] "
				}
				_, err := fmt.Fprintln(a.out, prefix+clean(e.Message))
				return err
			})
			switch {
			case ctx.Err() != nil && cmd.Context().Err() == nil:
				// Ctrl+C ends the command.
				return nil
			case client.IsUnknownCall(err):
				return a.oldDaemon("show the logs of a sandbox")
			case err != nil:
				return err
			}
			if !follow {
				if lines == 0 {
					a.infof("No log lines of sandbox %s. The daemon records the logs while the sandbox runs.", clean(name))
				}
				return nil
			}
			// The stream ends when the sandbox stops, or when the daemon
			// stops.
			sb, err := c.GetSandbox(ctx, name)
			var gone *client.UnreachableError
			switch {
			case client.IsNotFound(err):
				a.infof("Sandbox %s is removed.", clean(name))
			case errors.As(err, &gone):
				return &cmdError{msg: "the daemon stopped, so there are no new log lines", hint: "Start the daemon, then run the command again: sandpit daemon start"}
			case err != nil:
				return err
			case sb.State == api.SandboxStateRunning:
				return &cmdError{msg: "the log stream of sandbox " + clean(sb.Name) + " ended, but the sandbox runs", hint: "The sandbox or the daemon started again. Run the command again."}
			default:
				a.infof("Sandbox %s is %s. To start it, run: sandpit start %s", clean(sb.Name), clean(string(sb.State)), clean(sb.Name))
			}
			return nil
		},
	}
	fs := cmd.Flags()
	fs.BoolVarP(&follow, "follow", "f", false, "wait for new lines until the sandbox stops")
	fs.IntVarP(&tail, "tail", "n", 0, "show only the last N lines of each source (0 shows all)")
	fs.StringVar(&source, "source", "", "show only one source: agent or helper")
	fs.BoolVarP(&times, "timestamps", "t", false, "start each line with its time")
	return cmd
}
