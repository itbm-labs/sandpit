package cli

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func (a *app) approvalsCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "approvals",
		Short: "List the connections that wait for approval",
		Long: `Approvals lists the connections that the proxy holds because no rule
matches and approvals are on. Answer them with "sandpit approve ID" or
"sandpit deny ID". With --follow, approvals shows new requests as they come.

With --format json and --follow, each line is one approval object, for the
list and for the new requests and answers. Its state tells a request
(pending) from an answer (allowed, denied or expired).`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			var stream *client.EventStream
			if follow {
				var cancel context.CancelFunc
				ctx, cancel = a.signalContext(ctx)
				defer cancel()
				stream, err = c.Events(ctx, client.EventFilter{Types: []string{"approval.requested", "approval.resolved"}})
				if err != nil {
					return err
				}
				defer stream.Close()
			}
			list, err := c.ListApprovals(ctx)
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut() && follow:
				for _, ap := range list {
					_ = a.printJSONLine(ap)
				}
			case a.jsonOut():
				return a.printJSON(list)
			case a.quiet:
				for _, ap := range list {
					fmt.Fprintln(a.out, clean(ap.Id))
				}
			default:
				t := newTable(a.out, "ID", "SANDBOX", "HOST", "PORT", "PROCESS", "EXPIRES", "WARNING")
				for _, ap := range list {
					t.row(approvalRow(ap)...)
				}
				if err := t.flush(); err != nil {
					return err
				}
			}
			if !follow {
				return nil
			}
			seen := map[string]bool{}
			for _, ap := range list {
				seen[ap.Id] = true
			}
			for {
				ev, err := stream.Next()
				if err != nil {
					if ctx.Err() != nil {
						return nil
					}
					return err
				}
				var ap api.Approval
				if err := remarshal(ev.Data, &ap); err != nil || ap.Id == "" {
					continue
				}
				if ev.Type == "approval.requested" && seen[ap.Id] {
					continue
				}
				seen[ap.Id] = true
				switch {
				case a.jsonOut():
					// The same object as in the list: state tells a request
					// (pending) from an answer.
					_ = a.printJSONLine(ap)
				case ev.Type == "approval.requested":
					fmt.Fprintf(a.out, "Request %s: %s wants %s:%d (expires %s). Answer: sandpit approve %s\n",
						clean(ap.Id), clean(ap.Sandbox), clean(ap.Host), ap.Port, ap.ExpiresAt.Local().Format("15:04:05"), clean(ap.Id))
					if w := str(ap.Warning); w != "" {
						a.warnf("%s", oneLine(w))
					}
				default:
					fmt.Fprintf(a.out, "Resolved %s: %s:%d is %s.\n", clean(ap.Id), clean(ap.Host), ap.Port, ap.State)
				}
			}
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "show new approval requests as they come")
	return cmd
}

func approvalRow(ap api.Approval) []string {
	proc := ""
	if p := ap.Process; p != nil {
		proc = str(p.Command)
		if p.Pid != nil {
			proc += " (" + strconv.Itoa(*p.Pid) + ")"
		}
	}
	expires := time.Until(ap.ExpiresAt).Round(time.Second)
	exp := "expired"
	if expires > 0 {
		exp = "in " + expires.String()
	}
	host := ap.Host
	if host == "" {
		host = str(ap.Ip)
	}
	return []string{ap.Id, ap.Sandbox, host, strconv.Itoa(ap.Port), oneLine(proc), exp, oneLine(str(ap.Warning))}
}

func (a *app) answerCmd(decision api.ApprovalAnswerDecision) *cobra.Command {
	scope := string(api.ApprovalAnswerScopeOnce)
	deny := decision == api.ApprovalAnswerDecisionDeny
	cmd := &cobra.Command{
		Use:   "approve ID [--scope once|sandbox|always]",
		Short: "Allow a connection that waits for approval",
		Long: `The scope "once" allows this connection only. "sandbox" also adds an allow
rule for the sandbox, and "always" adds a global allow rule.`,
		Args: exactArgs(1, "one approval ID"),
	}
	if deny {
		cmd.Use, cmd.Short = "deny ID", "Deny a connection that waits for approval"
		cmd.Long = `Deny blocks this connection only, and adds no rule. A later connection to
the same host asks again. To block a host for longer, add a deny rule with
sandpit policy deny.`
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		sc := api.ApprovalAnswerScope(scope)
		if !sc.Valid() {
			return usagef(cmd, "unknown --scope %q: use once, sandbox or always", scope)
		}
		c, err := a.client()
		if err != nil {
			return err
		}
		ap, err := c.AnswerApproval(cmd.Context(), args[0], api.ApprovalAnswer{Decision: decision, Scope: &sc})
		if err != nil {
			return err
		}
		if a.jsonOut() {
			return a.printJSON(ap)
		}
		if w := str(ap.Warning); w != "" {
			a.warnf("%s", oneLine(w))
		}
		if deny {
			_, err = fmt.Fprintf(a.out, "Denied %s:%d for %s.\n", clean(ap.Host), ap.Port, clean(ap.Sandbox))
			return err
		}
		_, err = fmt.Fprintf(a.out, "Allowed %s:%d for %s (%s).\n", clean(ap.Host), ap.Port, clean(ap.Sandbox), sc)
		return err
	}
	if !deny {
		cmd.Flags().StringVar(&scope, "scope", scope, "once, sandbox or always")
	}
	return cmd
}

func (a *app) approveCmd() *cobra.Command { return a.answerCmd(api.ApprovalAnswerDecisionAllow) }

func (a *app) denyCmd() *cobra.Command { return a.answerCmd(api.ApprovalAnswerDecisionDeny) }
