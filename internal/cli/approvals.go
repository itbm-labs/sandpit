package cli

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

func (a *app) approvalsCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "approvals",
		Short: "List the connections and SSH signatures that wait for approval",
		Long: `Approvals lists the requests that wait for an answer. Answer them with
"sandpit approve ID" or "sandpit deny ID". With --follow, approvals shows
new requests as they come.

The KIND column tells the type of each request:

  - network: the proxy holds a connection, because no rule matches and
    approvals are on. TARGET is the host and the port.
  - ssh-sign: a sandbox with SSH agent forwarding asks for a signature.
    TARGET is the key and what the signature is for. The guest supplies
    the purpose, so do not trust it fully.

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
				t := newTable(a.out, "ID", "KIND", "SANDBOX", "TARGET", "PROCESS", "EXPIRES", "WARNING")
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
					what := approvalTarget(ap)
					if isSSHSign(ap) {
						what = "a signature with " + sshSignTarget(ap.Ssh, true)
					}
					fmt.Fprintf(a.out, "Request %s: %s wants %s (expires %s). Answer: sandpit approve %s\n",
						clean(ap.Id), clean(ap.Sandbox), oneLine(what), ap.ExpiresAt.Local().Format("15:04:05"), clean(ap.Id))
					if w := str(ap.Warning); w != "" {
						a.warnf("%s", oneLine(w))
					}
				default:
					fmt.Fprintf(a.out, "Resolved %s: %s is %s.\n", clean(ap.Id), oneLine(approvalTarget(ap)), clean(string(ap.State)))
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
	return []string{ap.Id, approvalKind(ap), ap.Sandbox, oneLine(approvalTarget(ap)), oneLine(proc), exp, oneLine(str(ap.Warning))}
}

// Purposes of a signature, as the daemon reports them in ssh.purpose. They
// are the Purpose values of package sshagent.
const (
	purposeSSHAuth = "ssh-auth"
	purposeSSHSig  = "sshsig"
)

// approvalKind returns the kind of an approval. An approval with no kind
// is a network approval.
func approvalKind(ap api.Approval) string {
	if ap.Kind == nil || *ap.Kind == "" {
		return string(api.ApprovalKindNetwork)
	}
	return string(*ap.Kind)
}

func isSSHSign(ap api.Approval) bool {
	return approvalKind(ap) == string(api.ApprovalKindSSHSign)
}

// approvalTarget returns what an approval is for, in short. For a network
// approval, it is "host:port", or the IP address when the host is not
// known. For a signature, it is the key and the purpose, for example
// "SSH key me@laptop for login as git".
func approvalTarget(ap api.Approval) string {
	if isSSHSign(ap) {
		return sshSignTarget(ap.Ssh, false)
	}
	host := ap.Host
	if host == "" {
		host = str(ap.Ip)
	}
	if ap.Port == 0 {
		return host
	}
	// An IPv6 address gets brackets, so that the port does not read as a
	// part of the address.
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return net.JoinHostPort(host, strconv.Itoa(ap.Port))
}

// sshSignTarget returns the key and the purpose of a signature. With full,
// the text also has the fingerprint of the key and the server host key.
func sshSignTarget(s *api.SSHSignRequest, full bool) string {
	return sshSignText(s, full) + " for " + sshPurposeText(s, full)
}

// sshSignText names the key of a signature: "SSH key COMMENT", or the
// fingerprint when the key has no comment. With full, the text has both,
// for example "SSH key me@laptop (SHA256:...)".
func sshSignText(s *api.SSHSignRequest, full bool) string {
	if s == nil {
		return "an unknown SSH key"
	}
	comment, fp := str(s.KeyComment), str(s.KeyFingerprint)
	switch {
	case comment == "" && fp == "":
		return "an unknown SSH key"
	case comment == "":
		return "SSH key " + fp
	case full && fp != "":
		return "SSH key " + comment + " (" + fp + ")"
	default:
		return "SSH key " + comment
	}
}

// sshPurposeText tells what a signature is for, from the data that the
// guest sent. For example "login as git", or "signature in namespace git"
// for a Git commit. With full, a login also has the server host key.
func sshPurposeText(s *api.SSHSignRequest, full bool) string {
	if s == nil {
		return "an unknown purpose"
	}
	switch str(s.Purpose) {
	case purposeSSHAuth:
		t := "login"
		if u := str(s.User); u != "" {
			t += " as " + u
		}
		if k := str(s.ServerHostKey); full && k != "" {
			t += " to the server with host key " + k
		}
		return t
	case purposeSSHSig:
		if ns := str(s.Namespace); ns != "" {
			return "signature in namespace " + ns
		}
		return "signature"
	default:
		return "an unknown purpose"
	}
}

func (a *app) answerCmd(decision api.ApprovalAnswerDecision) *cobra.Command {
	scope := string(api.ApprovalAnswerScopeOnce)
	deny := decision == api.ApprovalAnswerDecisionDeny
	cmd := &cobra.Command{
		Use:   "approve ID [--scope once|sandbox|always]",
		Short: "Allow a connection or an SSH signature that waits for approval",
		Long: `For a connection (kind network), the scope "once" allows this connection
only. "sandbox" also adds an allow rule for the sandbox, and "always" adds a
global allow rule.

For an SSH signature (kind ssh-sign), "once" allows this signature only.
"sandbox" allows all signatures with this key until the sandbox stops. It
adds no rule. The scope "always" is not valid for a signature.`,
		Args: exactArgs(1, "one approval ID"),
	}
	if deny {
		cmd.Use, cmd.Short = "deny ID", "Deny a connection or an SSH signature that waits for approval"
		cmd.Long = `Deny blocks this connection only, and adds no rule. A later connection to
the same host asks again. To block a host for longer, add a deny rule with
sandpit policy deny.

For an SSH signature, deny refuses this signature only. The next signature
with the key asks again.`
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
		what := approvalTarget(*ap)
		if isSSHSign(*ap) {
			what = "the signature with " + sshSignText(ap.Ssh, true)
		}
		if deny {
			_, err = fmt.Fprintf(a.out, "Denied %s for %s.\n", oneLine(what), clean(ap.Sandbox))
			return err
		}
		_, err = fmt.Fprintf(a.out, "Allowed %s for %s (%s).\n", oneLine(what), clean(ap.Sandbox), sc)
		return err
	}
	if !deny {
		cmd.Flags().StringVar(&scope, "scope", scope, "once, sandbox or always")
	}
	return cmd
}

func (a *app) approveCmd() *cobra.Command { return a.answerCmd(api.ApprovalAnswerDecisionAllow) }

func (a *app) denyCmd() *cobra.Command { return a.answerCmd(api.ApprovalAnswerDecisionDeny) }
