package cli

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func (a *app) approvalsCmd() *cobra.Command {
	var follow bool
	cmd := &cobra.Command{
		Use:   "approvals",
		Short: "List the connections, SSH signatures, URLs and kits that wait for approval",
		Long: `Approvals lists the requests that wait for an answer. Answer them with
"sandpit approve ID" or "sandpit deny ID". When no request waits, approvals
also tells if the daemon asks about connections at all ("sandpit policy
approvals").

With --follow, approvals shows new requests as they come. In a terminal, it
shows one request at a time, and one key answers it: o allows it once, s
allows it for the sandbox, A allows it always, d denies it, and q stops the
command. With --no-input, or when the output is not a terminal, it reads no
keys and writes one line for each request.

The KIND column tells the type of each request:

  - network: the proxy holds a connection, because no rule matches and
    approvals are on. TARGET is the host and the port.
  - ssh-sign: a sandbox with SSH agent forwarding asks for a signature.
    TARGET is the key and what the signature is for. The guest supplies
    the purpose, so do not trust it fully.
  - browser: a program in the sandbox wants to open a URL in the browser of
    the host, and the URL is not a login URL that the daemon opens with no
    question. TARGET is the URL. The table cuts a long URL, and shows the
    full URL under the table. The URL comes from the sandbox: allow it only
    when you expect it.
  - kit: the kits of a new or recreated sandbox ask for more permissions
    than their grant. TARGET is the name of the kits. Under the table, the
    command shows the kits and each new permission. It also shows the
    optional capabilities that "sandpit approve ID --reject TYPE" can turn
    off. The kits supply the name and the details, so do not trust them
    fully.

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
					return followErr(ctx, true, err)
				}
				defer stream.Close()
			}
			list, err := c.ListApprovals(ctx)
			if err != nil {
				return followErr(ctx, follow, err)
			}
			if follow && a.answersKeys() {
				if restore, err := a.term.MakeRaw(); err == nil {
					defer func() { _ = restore() }()
					return a.answerApprovals(ctx, c, stream, list)
				}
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
			case len(list) == 0:
				fmt.Fprintln(a.out, "No request waits for an answer.")
				a.approvalsState(ctx, c)
			default:
				t := newTable(a.out, "ID", "KIND", "SANDBOX", "TARGET", "PROCESS", "EXPIRES", "WARNING")
				for _, ap := range list {
					t.row(approvalRow(ap)...)
				}
				if err := t.flush(); err != nil {
					return err
				}
				// The user must see the full URL that an allow opens, and
				// each permission that an allow of kits gives.
				for _, ap := range list {
					if u := approvalTarget(ap); isBrowser(ap) && cutText(u, maxTableURL) != u {
						fmt.Fprintf(a.out, "Full URL of %s: %s\n", clean(ap.Id), oneLine(u))
					}
					if isKit(ap) {
						a.printKitApproval(ap)
					}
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
					return followErr(ctx, true, err)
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
					fmt.Fprintf(a.out, "Request %s: %s wants %s (expires %s). Answer: sandpit approve %s\n",
						clean(ap.Id), clean(ap.Sandbox), oneLine(approvalWants(ap)), ap.ExpiresAt.Local().Format("15:04:05"), clean(ap.Id))
					if isKit(ap) {
						a.printKitApproval(ap)
					}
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

// approvalsState tells that the approvals of connections are off, so that
// the user does not wait for requests that do not come. It says nothing when
// they are on, or when it cannot read the state.
func (a *app) approvalsState(ctx context.Context, c *client.Client) {
	pol, err := c.GetPolicy(ctx)
	if err != nil || pol.Approvals.Enabled && !orgApprovalsOff(ctx, c) {
		return
	}
	a.printApprovals(ctx, c, pol)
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
	target := approvalTarget(ap)
	if isBrowser(ap) || isKit(ap) {
		target = cutText(target, maxTableURL)
	}
	return []string{ap.Id, approvalKind(ap), ap.Sandbox, oneLine(target), oneLine(proc), exp, oneLine(str(ap.Warning))}
}

// maxTableURL is the longest URL in runes that the approvals table shows.
// The command shows a longer URL in full under the table.
const maxTableURL = 80

// cutText returns s with at most n runes. A text that it cuts ends with
// "...".
func cutText(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-3]) + "..."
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

func isBrowser(ap api.Approval) bool {
	return approvalKind(ap) == string(api.ApprovalKindBrowser)
}

func isKit(ap api.Approval) bool {
	return approvalKind(ap) == string(api.ApprovalKindKit)
}

// approvalTarget returns what an approval is for, in short. For a network
// approval, it is "host:port", or the IP address when the host is not
// known. For a signature, it is the key and the purpose, for example
// "SSH key me@laptop for login as git". For a browser approval, it is the
// full URL. For kits, it is the display name, or the identity when the
// kits have no name. The URL and the name come from the guest or from the
// kits, so print them through oneLine.
func approvalTarget(ap api.Approval) string {
	if isSSHSign(ap) {
		return sshSignTarget(ap.Ssh, false)
	}
	if isBrowser(ap) {
		return browserTarget(ap)
	}
	if isKit(ap) {
		return kitTarget(ap)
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

// browserTarget returns the URL of a browser approval. When the daemon
// sends no URL, it is the host and the path.
func browserTarget(ap api.Approval) string {
	if b := ap.Browser; b != nil {
		if b.Url != "" {
			return b.Url
		}
		if b.Host != "" {
			return "https://" + b.Host + b.Path
		}
	}
	if ap.Host != "" {
		return "https://" + ap.Host
	}
	return "an unknown URL"
}

// kitTarget returns the name of the kits of a kit approval: the display
// name, or the identity when the kits have no name.
func kitTarget(ap api.Approval) string {
	k := ap.Kit
	if k == nil {
		return "unknown kits"
	}
	if n := str(k.DisplayName); n != "" {
		return n
	}
	if k.Identity != "" {
		return k.Identity
	}
	return "unknown kits"
}

// kitTypePrefix is the namespace of the capability types of the Kit
// Specification. The CLI shows the types without it.
const kitTypePrefix = "com.docker.sandbox/"

// printKitApproval writes the kits of a kit approval and each permission
// that an allow gives. The text comes from the kits, so each line goes
// through oneLine.
func (a *app) printKitApproval(ap api.Approval) {
	k := ap.Kit
	if k == nil {
		return
	}
	fmt.Fprintf(a.out, "Kits of %s: %s\n", clean(ap.Id), oneLine(k.Identity))
	for _, w := range k.Widenings {
		line := w.Kind
		if w.Type != "" {
			line += " (" + strings.TrimPrefix(w.Type, kitTypePrefix) + ")"
		}
		if d := str(w.Detail); d != "" {
			line += ": " + d
		}
		fmt.Fprintf(a.out, "  New: %s\n", oneLine(line))
		if warn := str(w.Warning); warn != "" {
			fmt.Fprintf(a.out, "    Warning: %s\n", oneLine(warn))
		}
	}
	for _, l := range retainedLines(deref(k.RetainedVolumes)) {
		fmt.Fprintf(a.out, "  %s\n", l)
	}
	if k.Optional == nil || len(*k.Optional) == 0 {
		return
	}
	var types []string
	for _, c := range *k.Optional {
		t := strings.TrimPrefix(c.Type, kitTypePrefix)
		if n := str(c.Name); n != "" {
			t += " (" + n + ")"
		}
		types = append(types, t)
	}
	fmt.Fprintf(a.out, "  Optional: %s\n", oneLine(strings.Join(types, ", ")))
	fmt.Fprintf(a.out, "  To turn one off, answer with: sandpit approve %s --reject TYPE\n", clean(ap.Id))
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
	var reject []string
	var all, yes bool
	deny := decision == api.ApprovalAnswerDecisionDeny
	cmd := &cobra.Command{
		Use:   "approve ID...|--all [--scope once|sandbox|always] [--reject TYPE]...",
		Short: "Allow a connection, an SSH signature, a URL or kits that wait for approval",
		Long: `Approve answers one or more requests of "sandpit approvals". With --all, it
answers each request that waits now. It shows the requests and asks you
first, because the sandboxes select what they ask for. Use --yes to answer
with no question.

For a connection (kind network), the scope "once" allows this connection
only. "sandbox" also adds an allow rule for the sandbox, and "always" adds a
global allow rule.

For an SSH signature (kind ssh-sign), "once" allows this signature only.
"sandbox" allows all signatures with this key until the sandbox stops. It
adds no rule. The scope "always" is not valid for a signature.

For a URL (kind browser), the daemon opens the URL in the browser of the
host. "once" opens this URL only. "sandbox" also opens the later URLs of
the sandbox to the same host with no question, until the sandbox stops. It
adds no rule. The scope "always" is not valid for a URL.

For kits (kind kit), the scope "once" allows this create only. "always"
also stores a grant for the kits. Then a later create with the same kits
asks again only for new permissions. A new tag of a kit does not change
this. The scope "sandbox" is not valid for kits.

Use --reject to turn off an optional capability of the kits, for example
--reject volume@1. "sandpit approvals" shows the optional capabilities.
Give --reject one time for each capability. --reject is valid for kits
only, with one ID.`,
		Example: `  sandpit approve a87a1433c4c0
  sandpit approve a87a1433c4c0 51be0c2f7d10 --scope sandbox
  sandpit approve --all`,
	}
	if deny {
		cmd.Use, cmd.Short = "deny ID...|--all", "Deny a connection, an SSH signature, a URL or kits that wait for approval"
		cmd.Example = `  sandpit deny a87a1433c4c0
  sandpit deny --all`
		cmd.Long = `Deny answers one or more requests of "sandpit approvals". With --all, it
denies each request that waits now.

For a connection, deny blocks this connection only, and adds no rule. A
later connection to the same host asks again. To block a host for longer,
add a deny rule with sandpit policy deny.

For an SSH signature, deny refuses this signature only. The next signature
with the key asks again.

For a URL, deny refuses to open this URL only. The next URL asks again.

For kits, deny stops this create only. The next create with the same kits
asks again.`
	}
	cmd.Args = func(cmd *cobra.Command, args []string) error {
		switch {
		case all && len(args) > 0:
			return usagef(cmd, "give approval IDs or --all, not both")
		case !all && len(args) == 0:
			return usagef(cmd, "give one or more approval IDs, or --all; to see the IDs, run: sandpit approvals")
		case len(reject) > 0 && len(args) != 1:
			return usagef(cmd, "--reject needs one approval ID")
		}
		return nil
	}
	cmd.ValidArgsFunction = a.completeApprovals
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		sc := api.ApprovalAnswerScope(scope)
		if !sc.Valid() {
			return usagef(cmd, "unknown --scope %q: use once, sandbox or always", scope)
		}
		c, err := a.client()
		if err != nil {
			return err
		}
		if all {
			if args, err = a.allApprovals(cmd, c, !deny && !yes); err != nil || len(args) == 0 {
				return err
			}
		}
		answer := api.ApprovalAnswer{Decision: decision, Scope: &sc}
		if len(reject) > 0 {
			answer.Reject = &reject
		}
		done := []*api.Approval{}
		err = a.each(args, func(id string) error {
			ap, err := c.AnswerApproval(cmd.Context(), id, answer)
			if err != nil {
				return err
			}
			if a.jsonOut() {
				done = append(done, ap)
				return nil
			}
			// The warnings are about the effect of an allow.
			if w := str(ap.Warning); w != "" && !deny {
				a.warnf("%s", oneLine(w))
			}
			a.printAnswer(ap, decision, sc)
			if len(reject) > 0 {
				fmt.Fprintf(a.out, "Turned off: %s.\n", oneLine(strings.Join(reject, ", ")))
			}
			return nil
		})
		if a.jsonOut() && (len(done) > 0 || err == nil) {
			// One ID gives one object, as before; more IDs give a list.
			var v any = done
			if len(args) == 1 && !all {
				v = done[0]
			}
			if perr := a.printJSON(v); perr != nil {
				return perr
			}
		}
		return err
	}
	cmd.Flags().BoolVar(&all, "all", false, "answer each request that waits now")
	if !deny {
		cmd.Flags().StringVar(&scope, "scope", scope, "once, sandbox or always")
		cmd.Flags().BoolVarP(&yes, "yes", "y", false, "with --all: allow the requests with no question")
		cmd.Flags().StringArrayVar(&reject, "reject", nil, "optional capability type of kits to turn off, for example volume@1 (repeatable)")
	}
	return cmd
}

// allApprovals returns the IDs of the requests that wait. With ask, it
// shows them and asks the user first.
func (a *app) allApprovals(cmd *cobra.Command, c *client.Client, ask bool) ([]string, error) {
	list, err := c.ListApprovals(cmd.Context())
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		if a.jsonOut() {
			return nil, a.printJSON([]api.Approval{})
		}
		a.infof("No request waits for an answer.")
		return nil, nil
	}
	ids := make([]string, len(list))
	for i, ap := range list {
		ids[i] = ap.Id
	}
	if !ask {
		return ids, nil
	}
	for _, ap := range list {
		fmt.Fprintf(a.errOut, "  %s wants %s\n", clean(ap.Sandbox), oneLine(approvalWants(ap)))
	}
	return ids, a.confirm(fmt.Sprintf("Allow %s?", plural(len(list), "request")), a.sandpitCmd("approve --all --yes"))
}

// completeApprovals completes the IDs of the requests that wait.
func (a *app) completeApprovals(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	c, err := a.client()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	list, err := c.ListApprovals(cmd.Context())
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, ap := range list {
		if !slices.Contains(args, ap.Id) {
			out = append(out, clean(ap.Id)+"\t"+oneLine(clean(ap.Sandbox)+": "+approvalTarget(ap)))
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// approvalSubject names what an answer is about, for example "the URL
// https://example.com".
func approvalSubject(ap api.Approval) string {
	switch {
	case isSSHSign(ap):
		return "the signature with " + sshSignText(ap.Ssh, true)
	case isBrowser(ap):
		return "the URL " + approvalTarget(ap)
	case isKit(ap):
		return "the kits " + approvalTarget(ap)
	}
	return approvalTarget(ap)
}

// printAnswer tells the result of an answer.
func (a *app) printAnswer(ap *api.Approval, decision api.ApprovalAnswerDecision, scope api.ApprovalAnswerScope) {
	what := oneLine(approvalSubject(*ap))
	if decision == api.ApprovalAnswerDecisionDeny {
		fmt.Fprintf(a.out, "Denied %s for %s.\n", what, clean(ap.Sandbox))
		return
	}
	fmt.Fprintf(a.out, "Allowed %s for %s (%s).\n", what, clean(ap.Sandbox), scope)
}

func (a *app) approveCmd() *cobra.Command { return a.answerCmd(api.ApprovalAnswerDecisionAllow) }

func (a *app) denyCmd() *cobra.Command { return a.answerCmd(api.ApprovalAnswerDecisionDeny) }
