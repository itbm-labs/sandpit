package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// maxApprovalWait is the longest approval timeout that the daemon accepts.
const maxApprovalWait = config.MaxApprovalTimeout

func (a *app) policyApprovalsCmd() *cobra.Command {
	var timeout string
	cmd := &cobra.Command{
		Use:   "approvals [on|off] [--timeout TIME]",
		Short: "Turn the approvals of connections on or off",
		Long: `Approvals tells if the daemon asks you about a connection that no rule
matches. With "on" or "off", it turns this on or off, at once and for all
sandboxes.

When approvals are on, such a connection waits for your answer. When the
time of --timeout ends, the daemon denies the connection. Answer the
requests with "sandpit approvals --follow", in "sandpit tui" or in the
desktop app.

The command changes the settings approvals.enabled and approvals.timeout.
It also works for the daemon of another host (--host). It does not change
the approvals of SSH signatures, URLs and kits: these are always on.`,
		Example: `  sandpit policy approvals
  sandpit policy approvals on --timeout 2m
  sandpit policy approvals off`,
		ValidArgs: []string{"on", "off"},
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 1 || len(args) == 1 && args[0] != "on" && args[0] != "off" {
				return usagef(cmd, "give on or off, or no argument to see the state")
			}
			var wait time.Duration
			if timeout != "" {
				var err error
				if wait, err = parseDays(timeout); err != nil || wait < time.Second || wait > maxApprovalWait {
					return usagef(cmd, "bad --timeout %q: use a time from 1s to 24h, for example 30s or 2m", timeout)
				}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			pol, err := c.GetPolicy(ctx)
			if err != nil {
				return err
			}
			if len(args) == 1 || timeout != "" {
				s := pol.Approvals
				if len(args) == 1 {
					s.Enabled = args[0] == "on"
				}
				// An older daemon gives a value of the file that it does not
				// accept in a request.
				s.TimeoutSeconds = min(max(s.TimeoutSeconds, 1), int(maxApprovalWait/time.Second))
				if timeout != "" {
					s.TimeoutSeconds = int((wait + time.Second - 1) / time.Second)
				}
				if pol, err = c.UpdatePolicy(ctx, api.PolicyUpdate{Approvals: &s}); err != nil {
					return err
				}
			}
			if a.jsonOut() {
				return a.printJSON(pol.Approvals)
			}
			if a.quiet {
				fmt.Fprintln(a.out, map[bool]string{true: "on", false: "off"}[pol.Approvals.Enabled])
				return nil
			}
			a.printApprovals(ctx, c, pol)
			return nil
		},
	}
	cmd.Flags().StringVar(&timeout, "timeout", "", "how long a connection waits for your answer, from 1s to 24h, for example 2m (default: no change)")
	return cmd
}

// printApprovals tells the state of the approvals of connections.
func (a *app) printApprovals(ctx context.Context, c *client.Client, pol *api.Policy) {
	wait := config.FormatDuration(time.Duration(pol.Approvals.TimeoutSeconds) * time.Second)
	switch {
	case !pol.Approvals.Enabled:
		fmt.Fprintln(a.out, "Approvals of connections are off. The daemon denies a connection that no rule allows, and does not ask.")
		a.infof("To turn them on, run: %s", a.sandpitCmd("policy approvals on"))
		return
	case orgApprovalsOff(ctx, c):
		fmt.Fprintln(a.out, "Approvals of connections are on in the settings, but the organisation policy turns them off.")
		return
	}
	fmt.Fprintf(a.out, "Approvals of connections are on. A connection that no rule matches waits %s for your answer.\n", wait)
	if pol.Default == api.AllowAll {
		a.infof("The preset is allow-all, so rules allow most connections with no question.")
	}
	a.infof("To answer the requests, run: %s", a.sandpitCmd("approvals --follow"))
}

// orgApprovalsOff tells if the organisation policy turns approvals off. It
// is false when the CLI cannot read the organisation policy.
func orgApprovalsOff(ctx context.Context, c *client.Client) bool {
	org, err := c.OrgPolicy(ctx)
	return err == nil && org.State == api.OrgPolicyStateActive && org.Approvals != nil && *org.Approvals == api.OrgSwitchOff
}
