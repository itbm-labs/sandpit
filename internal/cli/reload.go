package cli

import (
	"context"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func (a *app) daemonReloadCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reload",
		Short: "Make the daemon read its settings and policy again",
		Long: `Reload makes the daemon read these files again, and shows the result of
each part:

  - settings.yaml, with the event sinks
  - policy.yaml
  - the organisation policy
  - the definitions of the MCP servers

A part with an error keeps its old state, and the other parts reload. An
event sink with an error is disabled, and the other sinks run. When a part
has an error, the exit code is 1.

Some settings apply only when the daemon starts. When one of them has a new
value, reload tells its name and how to restart the daemon.

Reload also works for the daemon of another host (--host). On Linux and
macOS, the signal SIGHUP does the same, and then only the daemon log has
the result.`,
		Example: `  sandpit daemon reload`,
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			res, err := a.reloadDaemon(cmd.Context(), c)
			if err != nil {
				return err
			}
			if a.jsonOut() {
				if err := a.printJSON(res); err != nil {
					return err
				}
			} else {
				if !a.quiet {
					t := newTable(a.out, "PART", "RESULT", "DETAIL")
					for _, p := range res.Parts {
						state := "ok"
						if !p.Ok {
							state = "error"
						}
						t.row(reloadPart(p.Name), state, oneLine(str(p.Detail)))
					}
					if err := t.flush(); err != nil {
						return err
					}
				}
				a.reloadNotes(res)
			}
			if !res.Ok {
				var bad []string
				for _, p := range res.Parts {
					if !p.Ok {
						bad = append(bad, reloadPart(p.Name))
					}
				}
				return &cmdError{msg: "the reload has an error: " + strings.Join(bad, ", "),
					hint: "Correct the file, then run the command again: " + a.sandpitCmd("daemon reload")}
			}
			return nil
		},
	}
}

// reloadPart is the name of a part of a reload for the user.
func reloadPart(name string) string {
	switch name {
	case "org_policy":
		return "organisation policy"
	case "event_sinks":
		return "event sinks"
	case "mcp":
		return "MCP servers"
	}
	return clean(name)
}

// reloadDaemon makes the daemon read its files again. The error for a
// daemon without the call tells how to restart it.
func (a *app) reloadDaemon(ctx context.Context, c *client.Client) (*api.ReloadResult, error) {
	res, err := c.ReloadDaemon(ctx)
	if noEndpoint(err) {
		return nil, &sandpitError{msg: "the daemon has no reload call, because it is older than this CLI",
			hint: "Restart the daemon: " + a.restartText(c)}
	}
	return res, err
}

// restartCommands are the commands that restart the daemon.
const restartCommands = "sandpit daemon stop, then sandpit daemon start"

// restartText tells how to restart the daemon of c. A restart keeps the
// sandboxes.
func (a *app) restartText(c *client.Client) string {
	where := ""
	if c.Remote() {
		where = " on the host of the daemon"
	}
	return restartCommands + where + ". The sandboxes keep running."
}

// reloadNotes prints the errors, the keys that need a restart and the
// warnings of a reload.
func (a *app) reloadNotes(res *api.ReloadResult) {
	for _, p := range res.Parts {
		if p.Ok {
			continue
		}
		msg := "no error text"
		if p.Error != nil {
			msg = oneLine(*p.Error)
		}
		if p.Name == "event_sinks" {
			// The other sinks run: there is no old state.
			a.warnf("event sinks: %s", msg)
			continue
		}
		a.warnf("%s: %s. The old state stays in use.", reloadPart(p.Name), strings.TrimSuffix(msg, "."))
	}
	if n := len(res.RestartKeys); n > 0 {
		changes := "The change of " + clean(res.RestartKeys[0]) + " applies"
		if n > 1 {
			changes = "The changes of " + clean(strings.Join(res.RestartKeys[:n-1], ", ")+" and "+res.RestartKeys[n-1]) + " apply"
		}
		a.warnf("%s only after a restart of the daemon. Run: %s", changes, a.restartText(a.c))
	}
	for _, w := range res.Warnings {
		a.warnf("%s", oneLine(w))
	}
}
