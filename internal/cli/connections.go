package cli

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// maxConnections is the largest number of connections that the daemon gives
// for one sandbox (gateway.MaxOpenListed).
const maxConnections = 1000

func (a *app) policyConnectionsCmd() *cobra.Command {
	var sandbox string
	cmd := &cobra.Command{
		Use:     "connections",
		Aliases: []string{"conns"},
		Short:   "List the open network connections",
		Long: `Connections lists the network connections that are open now, oldest first,
with the time since the start and the bytes until now. SENT is the data from
the sandbox, and RECEIVED is the data to the sandbox.

The policy log (sandpit policy log) shows an allowed connection only after its
end. Use this command to find a connection that runs for a long time, for
example a WebSocket, a download or the answer of a model.

For a TLS connection that the gateway decrypts, the list has the connection
and each request that runs in it. A request has its method and its path in
DETAILS.`,
		Example: `  sandpit policy connections
  sandpit policy connections --sandbox claude-my-app --format json`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.PolicyConnections(cmd.Context(), sandbox)
			var e *client.Error
			if errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented) {
				return &sandpitError{msg: "the daemon cannot list the open connections, because it is older than this CLI",
					hint: "Update the daemon, or look at the connections that ended: " + a.sandpitCmd("policy log")}
			}
			if err != nil {
				return err
			}
			if len(list) == 0 && noSandbox(cmd.Context(), c, sandbox) {
				// The user can have made a typing error.
				a.warnf("no sandbox has the name %s. List the sandboxes: %s", clean(sandbox), a.sandpitCmd("ls"))
			}
			if a.jsonOut() {
				return a.printJSON(list)
			}
			if len(list) == 0 {
				a.infof("No connections are open.")
				return nil
			}
			return a.printConnections(list)
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "show only the connections of this sandbox")
	return cmd
}

func (a *app) printConnections(list []api.NetworkConnection) error {
	t := newTable(a.out, "SANDBOX", "HOST", "PORT", "PATH", "RULE", "OPEN", "SENT", "RECEIVED", "DETAILS")
	n := map[string]int{}
	for _, c := range list {
		n[c.Sandbox]++
		details := ""
		if m := str(c.Method); m != "" {
			details = m + " " + str(c.Path)
		}
		t.row(c.Sandbox, c.Host, strconv.Itoa(c.Port), string(c.PathType), c.RuleId,
			openTime(c.DurationMs), humanSize(c.BytesSent), humanSize(c.BytesReceived), oneLine(details))
	}
	if err := t.flush(); err != nil {
		return err
	}
	for _, c := range list {
		if n[c.Sandbox] >= maxConnections {
			a.infof("Sandbox %s has more than %d connections. The list has only the oldest ones.", clean(c.Sandbox), maxConnections-1)
			n[c.Sandbox] = 0
		}
	}
	return nil
}

// openTime shows the time that a connection is open, for example 850ms, 12s
// or 2h3m0s.
func openTime(ms int64) string {
	d := time.Duration(max(ms, 0)) * time.Millisecond
	if d >= time.Second {
		d = d.Round(time.Second)
	}
	return d.String()
}
