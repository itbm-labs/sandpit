package cli

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func (a *app) policyCmd() *cobra.Command {
	cmd := groupCmd("policy", "Manage the network policy")
	cmd.Long = `Policy manages the network policy of the sandboxes. The preset gives the
default. Rules allow or deny hosts, ports, IP ranges, HTTP methods and paths.
A deny rule always wins. Rules are global unless --sandbox sets a scope.

Host patterns: example.com, example.com:443, *.example.com (one level),
**.example.com (any depth), 10.1.2.3:22, 192.168.50.0/24:5432,
host.sandpit.internal:8080.`
	cmd.AddCommand(a.policyInitCmd(), a.policyLsCmd(), a.policyRuleCmd(api.RuleDecisionAllow), a.policyRuleCmd(api.RuleDecisionDeny),
		a.policyRmCmd(), a.policyCheckCmd(), a.policyLogCmd(), a.policyResetCmd(), a.policyOrgCmd())
	return cmd
}

var presets = []api.Preset{api.Balanced, api.DenyAll, api.AllowAll}

func presetHelp(p api.Preset) string {
	switch p {
	case api.Balanced:
		return "allow model APIs, package registries, code hosts and OS mirrors"
	case api.DenyAll:
		return "allow only the hosts that a rule allows"
	case api.AllowAll:
		return "allow all public hosts (private addresses stay blocked)"
	}
	return ""
}

func (a *app) policyInitCmd() *cobra.Command {
	var preset string
	cmd := &cobra.Command{
		Use:   "init [--preset allow-all|balanced|deny-all]",
		Short: "Set the policy preset",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			p := api.Preset(preset)
			if preset == "" {
				var err error
				if p, err = a.askPreset(); err != nil {
					return err
				}
			}
			if !p.Valid() {
				return usagef(cmd, "unknown preset %q: use allow-all, balanced or deny-all", preset)
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			pol, err := c.UpdatePolicy(cmd.Context(), api.PolicyUpdate{Default: &p})
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(pol)
			}
			fmt.Fprintf(a.out, "Policy preset: %s (%s)\n", pol.Default, presetHelp(pol.Default))
			return nil
		},
	}
	cmd.Flags().StringVar(&preset, "preset", "", "preset: allow-all, balanced or deny-all")
	return cmd
}

func (a *app) askPreset() (api.Preset, error) {
	if !a.canAsk() {
		return "", &cmdError{msg: "policy init needs a preset", hint: "Run: sandpit policy init --preset balanced (or allow-all, deny-all)"}
	}
	fmt.Fprintln(a.errOut, "Choose the network policy preset:")
	for i, p := range presets {
		fmt.Fprintf(a.errOut, "  %d) %-9s  %s\n", i+1, p, presetHelp(p))
	}
	fmt.Fprint(a.errOut, "Preset [1]: ")
	ans, err := a.readLine()
	if err != nil {
		return "", &cmdError{msg: "no answer: " + err.Error()}
	}
	if ans == "" {
		return presets[0], nil
	}
	if n, err := strconv.Atoi(ans); err == nil && n >= 1 && n <= len(presets) {
		return presets[n-1], nil
	}
	if p := api.Preset(ans); p.Valid() {
		return p, nil
	}
	return "", &cmdError{msg: fmt.Sprintf("unknown preset %q", ans)}
}

func ruleScope(r api.PolicyRule) string {
	if s := str(r.Sandbox); s != "" {
		return s
	}
	return "global"
}

func (a *app) policyLsCmd() *cobra.Command {
	var sandbox string
	var withPreset bool
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List the policy rules",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			params := &api.ListPolicyRulesParams{}
			if sandbox != "" {
				params.Sandbox = &sandbox
			}
			if withPreset {
				params.IncludePreset = ptr(true)
			}
			rules, err := c.ListPolicyRules(cmd.Context(), params)
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(rules)
			case a.quiet:
				for _, r := range rules {
					fmt.Fprintln(a.out, clean(r.Id))
				}
				return nil
			}
			if pol, err := c.GetPolicy(cmd.Context()); err == nil {
				appr := "off"
				if pol.Approvals.Enabled {
					appr = fmt.Sprintf("on (%ds timeout)", pol.Approvals.TimeoutSeconds)
				}
				fmt.Fprintf(a.out, "Preset: %s (version %s). Approvals: %s.\n", pol.Default, clean(pol.PresetVersion), appr)
				if b := orgBanner(cmd.Context(), c); b != "" {
					fmt.Fprintln(a.out, b)
				}
				fmt.Fprintln(a.out)
			}
			t := newTable(a.out, "ID", "DECISION", "KIND", "HOSTS", "METHODS", "PATHS", "SCOPE", "SOURCE")
			for _, r := range rules {
				src := string(r.Source)
				if r.Locked != nil && *r.Locked {
					src += " (locked)"
				}
				t.row(r.Id, string(r.Decision), string(r.Kind), strings.Join(r.Hosts, ","), join(r.Methods), join(r.Paths), ruleScope(r), src)
			}
			return t.flush()
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "show the rules that apply to this sandbox")
	cmd.Flags().BoolVar(&withPreset, "preset-rules", false, "also show the rules of the preset")
	return cmd
}

// splitList splits arguments at commas and drops empty parts.
func splitList(args []string) []string {
	var out []string
	for _, a := range args {
		for _, p := range strings.Split(a, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func (a *app) policyRuleCmd(decision api.RuleDecision) *cobra.Command {
	var (
		sandbox        string
		methods, paths []string
	)
	verb := string(decision)
	cmd := &cobra.Command{
		Use:   verb + " network|http HOST...",
		Short: strings.ToUpper(verb[:1]) + verb[1:] + " hosts with a policy rule",
		Long: `Adds a rule. A network rule matches hosts and ports. An http rule matches
HTTP methods and paths of the hosts; an http allow rule narrows a network
allow rule, and the proxy decrypts TLS for these hosts. Separate the hosts
with spaces or commas.`,
		Example: fmt.Sprintf(`  sandpit policy %[1]s network api.stripe.com --sandbox claude-my-app
  sandpit policy %[1]s network 10.1.2.3:22,192.168.50.0/24:5432
  sandpit policy %[1]s http api.github.com --method GET --path '/repos/**'`, verb),
		Args: minArgs(2, "a rule kind (network or http) and one or more hosts"),
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := api.RuleKind(args[0])
			if !kind.Valid() {
				return usagef(cmd, "unknown rule kind %q: use network or http", args[0])
			}
			hosts := splitList(args[1:])
			if len(hosts) == 0 {
				return usagef(cmd, "give one or more hosts")
			}
			req := api.PolicyRuleCreate{Decision: decision, Kind: kind, Hosts: hosts}
			m, p := splitList(methods), splitList(paths)
			if kind == api.Network && (len(m) > 0 || len(p) > 0) {
				return usagef(cmd, "--method and --path need the rule kind http")
			}
			for i := range m {
				m[i] = strings.ToUpper(m[i])
			}
			for _, pp := range p {
				if !strings.HasPrefix(pp, "/") {
					return usagef(cmd, "bad --path %q: a path starts with /", pp)
				}
			}
			if len(m) > 0 {
				req.Methods = &m
			}
			if len(p) > 0 {
				req.Paths = &p
			}
			if sandbox != "" {
				req.Sandbox = &sandbox
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			r, err := c.CreatePolicyRule(cmd.Context(), req)
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(r)
			case a.quiet:
				_, err := fmt.Fprintln(a.out, clean(r.Id))
				return err
			}
			desc := fmt.Sprintf("%s %s %s", r.Decision, r.Kind, strings.Join(r.Hosts, ", "))
			if len(strs(r.Methods)) > 0 {
				desc += " methods " + join(r.Methods)
			}
			if len(strs(r.Paths)) > 0 {
				desc += " paths " + join(r.Paths)
			}
			_, err = fmt.Fprintf(a.out, "Added rule %s: %s (%s).\n", clean(r.Id), clean(desc), clean(ruleScope(*r)))
			return err
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope of the rule: one sandbox (default: global)")
	cmd.Flags().StringArrayVar(&methods, "method", nil, "HTTP method, for http rules (repeatable)")
	cmd.Flags().StringArrayVar(&paths, "path", nil, "HTTP path pattern, for http rules; * is one segment, ** is any depth (repeatable)")
	return cmd
}

func (a *app) policyRmCmd() *cobra.Command {
	var (
		sandbox string
		force   bool
	)
	cmd := &cobra.Command{
		Use:   "rm ID... | rm --sandbox NAME",
		Short: "Remove policy rules",
		Long: `Rm removes your rules and approval rules by ID. With --sandbox and no ID, it
removes all user rules of that sandbox. Rm cannot remove a preset rule or an
agent rule: add a deny rule to block its hosts.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 && sandbox == "" {
				return usagef(cmd, "give a rule ID, or --sandbox NAME")
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			if len(args) == 0 {
				if !force {
					if err := a.confirm(fmt.Sprintf("Remove all user rules of the sandbox %s?", clean(sandbox)), "sandpit policy rm --sandbox "+sandbox+" -f"); err != nil {
						return err
					}
				}
				if err := c.DeletePolicyRules(cmd.Context(), api.DeletePolicyRulesParams{Sandbox: &sandbox}); err != nil {
					return err
				}
				a.infof("Removed the rules of %s.", clean(sandbox))
				return nil
			}
			return a.each(args, func(id string) error {
				p := api.DeletePolicyRulesParams{Id: &id}
				if sandbox != "" {
					p.Sandbox = &sandbox
				}
				if err := c.DeletePolicyRules(cmd.Context(), p); err != nil {
					return err
				}
				_, err := fmt.Fprintln(a.out, clean(id))
				return err
			})
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope: one sandbox")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	return cmd
}

// parseDestination reads URL or HOST[:PORT] for policy check.
func parseDestination(s string) (api.PolicyCheckRequest, error) {
	var req api.PolicyCheckRequest
	if strings.Contains(s, "://") {
		req.Url = &s
		return req, nil
	}
	host, port := s, 0
	if h, p, err := net.SplitHostPort(s); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return req, fmt.Errorf("bad port in %q", s)
		}
		host, port = h, n
	} else if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		host = s[1 : len(s)-1]
	}
	if host == "" {
		return req, fmt.Errorf("bad destination %q", s)
	}
	req.Host = &host
	if port > 0 {
		req.Port = &port
	}
	return req, nil
}

func (a *app) policyCheckCmd() *cobra.Command {
	var sandbox, method, urlPath string
	cmd := &cobra.Command{
		Use:   "check URL|HOST[:PORT]",
		Short: "Show the decision for a destination and the rule that makes it",
		Example: `  sandpit policy check https://api.github.com/user --method POST
  sandpit policy check registry.npmjs.org:443 --sandbox claude-my-app`,
		Args: exactArgs(1, "one URL or HOST[:PORT]"),
		RunE: func(cmd *cobra.Command, args []string) error {
			req, err := parseDestination(args[0])
			if err != nil {
				return usagef(cmd, "%v", err)
			}
			if sandbox != "" {
				req.Sandbox = &sandbox
			}
			if method != "" {
				m := strings.ToUpper(method)
				req.Method = &m
			}
			if urlPath != "" {
				req.Path = &urlPath
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			res, err := c.CheckPolicy(cmd.Context(), req)
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(res)
			}
			fmt.Fprintf(a.out, "%s %s:%d\n", strings.ToUpper(string(res.Decision)), clean(res.Host), res.Port)
			rule := clean(res.RuleId)
			if r := res.Rule; r != nil {
				rule = fmt.Sprintf("%s (%s %s %s, %s, %s)", clean(r.Id), r.Decision, r.Kind, clean(strings.Join(r.Hosts, ",")), clean(ruleScope(*r)), r.Source)
			}
			fmt.Fprintf(a.out, "Rule:      %s\n", rule)
			fmt.Fprintf(a.out, "Reason:    %s\n", oneLine(res.Reason))
			icpt := "no (TLS stays end to end)"
			if res.Intercept {
				icpt = "yes (the proxy decrypts TLS for this host)"
			}
			fmt.Fprintf(a.out, "Intercept: %s\n", icpt)
			if res.Org != nil && *res.Org {
				fmt.Fprintln(a.out, "Source:    the organisation policy (only an administrator can change it)")
				if res.Decision == api.PolicyCheckResultDecisionDeny {
					a.infof("Hint: %s", orgAdminHint)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "check for this sandbox (default: global rules only)")
	cmd.Flags().StringVar(&method, "method", "", "HTTP method")
	cmd.Flags().StringVar(&urlPath, "path", "", "HTTP path")
	return cmd
}

// parseSince reads an RFC 3339 time or a duration before now.
func parseSince(s string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			d = -d
		}
		return now.Add(-d), nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", time.DateOnly} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("bad --since %q: use a duration such as 10m, or a time such as 2026-11-28T10:00:00Z", s)
}

func recordKey(r api.NetworkRecord) string {
	return fmt.Sprintf("%d|%s|%s|%d|%s|%s|%s", r.Time.UnixNano(), r.Sandbox, r.Host, r.Port, r.PathType, r.Decision, r.RuleId)
}

func (a *app) policyLogCmd() *cobra.Command {
	var (
		follow         bool
		sandbox, since string
		decision       string
		limit          int
		format         string
	)
	cmd := &cobra.Command{
		Use:   "log",
		Short: "Show network decisions",
		Long: `Log shows the network decision records, newest last. With --follow, it
waits for new records. With --format json, each record is one JSON object;
--follow writes one object on each line.

A record of a request to the MCP gateway has the MCP server and the tool in
TOOL, as SCOPE/NAME:TOOL. DETAILS has the MCP method, for example
tools/call. The tool names come from the MCP servers, so log shows them as
escaped text.

With --format ocsf, each record is one OCSF 1.10.0 record on one line, for a
SIEM. The records are the same as GET /v1/policy/log/ocsf gives. See
docs/network-policy.md for the mapping.`,
		Example: `  sandpit policy log --sandbox claude-my-app --decision deny
  sandpit policy log --follow --format json
  sandpit policy log --format ocsf --limit 100000 > decisions.ocsf.jsonl`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// This --format flag hides the global one, because it has
			// the value ocsf too.
			ocsfOut := false
			switch format {
			case "", "table", "text":
				a.format = "table"
			case "json":
				a.format = "json"
			case "ocsf":
				ocsfOut = true
			default:
				return usagef(cmd, "unknown format %q: use table, json or ocsf", format)
			}
			params := &api.GetPolicyLogParams{}
			if sandbox != "" {
				params.Sandbox = &sandbox
			}
			switch decision {
			case "":
			case "allow", "deny":
				d := api.GetPolicyLogParamsDecision(decision)
				params.Decision = &d
			default:
				return usagef(cmd, "bad --decision %q: use allow or deny", decision)
			}
			if since != "" {
				t, err := parseSince(since, time.Now())
				if err != nil {
					return usagef(cmd, "%v", err)
				}
				params.Since = &t
			}
			if flagChanged(cmd.Flags(), "limit") {
				if limit < 0 {
					return usagef(cmd, "--limit must not be negative")
				}
				params.Limit = &limit
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if ocsfOut {
				return a.policyLogOCSF(ctx, c, params, limit, follow)
			}
			var stream *client.EventStream
			if follow {
				var cancel context.CancelFunc
				ctx, cancel = a.signalContext(ctx)
				defer cancel()
				// Open the stream first, so that no record is lost between the
				// history and the stream.
				stream, err = c.Events(ctx, client.EventFilter{
					Types:       []string{"network.decision"},
					Sandbox:     sandbox,
					OnReconnect: func(err error) { a.infof("The event stream broke (%v). Connecting again...", err) },
				})
				if err != nil {
					return followErr(ctx, true, err)
				}
				defer stream.Close()
			}
			records, err := c.PolicyLog(ctx, params)
			if err != nil {
				return followErr(ctx, follow, err)
			}
			p := a.recordPrinter(follow)
			seen := map[string]bool{}
			var last time.Time
			for _, r := range records {
				p.print(r)
				if r.Time.After(last) {
					last, seen = r.Time, map[string]bool{}
				}
				if r.Time.Equal(last) {
					seen[recordKey(r)] = true
				}
			}
			if err := p.done(); err != nil || !follow {
				return err
			}
			for {
				ev, err := stream.Next()
				if err != nil {
					return followErr(ctx, true, err)
				}
				r, ok := recordFromEvent(ev)
				if !ok {
					continue
				}
				if r.Time.Before(last) || (r.Time.Equal(last) && seen[recordKey(r)]) {
					continue
				}
				if params.Decision != nil && string(r.Decision) != string(*params.Decision) {
					continue
				}
				p.print(r)
				_ = p.done()
			}
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "wait for new records")
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "show only the records of this sandbox")
	cmd.Flags().StringVar(&since, "since", "", "show records after this time (2026-11-28T10:00:00Z) or duration (10m)")
	cmd.Flags().StringVar(&decision, "decision", "", "show only allow or deny records")
	cmd.Flags().IntVar(&limit, "limit", 100, "the most records of the history to show")
	cmd.Flags().StringVar(&format, "format", "table", "output format: table, json or ocsf")
	return cmd
}

// policyLogOCSF shows the records of the policy log as OCSF records, one on
// each line. With follow, it then shows the new records of the event
// stream. The stream opens first, so that no record is lost between the
// history and the stream, and a record of the history that comes again
// from the stream is not shown two times.
func (a *app) policyLogOCSF(ctx context.Context, c *client.Client, p *api.GetPolicyLogParams, limit int, follow bool) error {
	op := &api.GetPolicyLogOCSFParams{Sandbox: p.Sandbox, Since: p.Since, Limit: &limit}
	var wantAction int
	if p.Decision != nil {
		d := api.GetPolicyLogOCSFParamsDecision(*p.Decision)
		op.Decision = &d
		wantAction = ocsfActionAllowed
		if d == api.GetPolicyLogOCSFParamsDecisionDeny {
			wantAction = ocsfActionDenied
		}
	}
	var stream *client.RawEventStream
	if follow {
		var cancel context.CancelFunc
		ctx, cancel = a.signalContext(ctx)
		defer cancel()
		var err error
		stream, err = c.OCSFEvents(ctx, client.EventFilter{
			Types:       []string{"network.decision"},
			Sandbox:     str(p.Sandbox),
			OnReconnect: func(err error) { a.infof("The event stream broke (%v). Connecting again...", err) },
		})
		if err != nil {
			return followErr(ctx, true, err)
		}
		defer stream.Close()
	}
	rc, err := c.PolicyLogOCSF(ctx, op)
	if err != nil {
		return followErr(ctx, follow, err)
	}
	w := &ocsfLines{a: a}
	err = readOCSFLines(rc, w.history)
	rc.Close()
	if err != nil || !follow {
		return followErr(ctx, follow, err)
	}
	for {
		raw, err := stream.Next()
		if err != nil {
			return followErr(ctx, true, err)
		}
		if wantAction != 0 && ocsfAction(raw) != wantAction {
			continue
		}
		if err := w.write(raw); err != nil {
			return err
		}
	}
}

func recordFromEvent(ev api.Event) (api.NetworkRecord, bool) {
	if ev.Type != "network.decision" || ev.Data == nil {
		return api.NetworkRecord{}, false
	}
	var r api.NetworkRecord
	if err := remarshal(ev.Data, &r); err != nil || r.Host == "" && r.Ip == nil {
		return api.NetworkRecord{}, false
	}
	return r, true
}

type recordPrinter struct {
	a      *app
	stream bool
	list   []api.NetworkRecord
	t      *table
}

func (a *app) recordPrinter(stream bool) *recordPrinter {
	p := &recordPrinter{a: a, stream: stream, list: []api.NetworkRecord{}}
	if !a.jsonOut() {
		p.t = newTable(a.out, "TIME", "SANDBOX", "DECISION", "HOST", "PORT", "PATH", "RULE", "TOOL", "DETAILS")
	}
	return p
}

func (p *recordPrinter) print(r api.NetworkRecord) {
	if p.a.jsonOut() {
		if p.stream {
			_ = p.a.printJSONLine(r)
		} else {
			p.list = append(p.list, r)
		}
		return
	}
	host := r.Host
	if host == "" {
		host = str(r.Ip)
	}
	var details []string
	if m := str(r.Method); m != "" {
		d := m + " " + str(r.Path)
		if r.Status != nil {
			d += " " + strconv.Itoa(*r.Status)
		}
		details = append(details, d)
	}
	if m := str(r.McpMethod); m != "" {
		d := m
		if r.Status != nil && str(r.Method) == "" {
			d += " " + strconv.Itoa(*r.Status)
		}
		details = append(details, d)
	}
	if k := str(r.Kind); k != "" && k != "network" {
		details = append(details, k)
	}
	if reason := str(r.Reason); reason != "" && r.Decision == api.NetworkRecordDecisionDeny {
		details = append(details, reason)
	}
	p.t.row(r.Time.Local().Format("15:04:05"), r.Sandbox, string(r.Decision), host, strconv.Itoa(r.Port), string(r.PathType), r.RuleId,
		mcpRecordTool(r), oneLine(strings.Join(details, "; ")))
}

func (p *recordPrinter) done() error {
	if p.a.jsonOut() {
		if !p.stream {
			return p.a.printJSON(p.list)
		}
		return nil
	}
	return p.t.flush()
}

func (a *app) policyResetCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "reset",
		Short: "Remove all user rules and set the balanced preset",
		Long: `Reset removes all user, approval and env rules, global and for each sandbox,
and sets the balanced preset. When the organisation policy sets a preset, or
allows only presets narrower than balanced, reset sets that preset.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !force {
				if err := a.confirm("Remove all user, approval and env rules, global and for each sandbox, and set the balanced preset?", "sandpit policy reset -f"); err != nil {
					return err
				}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			p, err := resetPolicyPreset(cmd.Context(), c)
			if err != nil {
				return err
			}
			a.infof("The policy is reset: preset %s, no user rules.", p)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	return cmd
}

// resetPolicy removes the user, approval and env rules of all scopes and
// sets the balanced preset. The template rules stay. See
// resetPolicyPreset.
func resetPolicy(ctx context.Context, c *client.Client) error {
	_, err := resetPolicyPreset(ctx, c)
	return err
}

// resetPreset returns the preset of a reset: balanced, or the preset that
// the organisation policy sets, or its maximum preset when that is
// narrower than balanced. A daemon that cannot tell its organisation
// policy gets balanced.
func resetPreset(ctx context.Context, c *client.Client) api.Preset {
	p := api.Balanced
	org, err := c.OrgPolicy(ctx)
	if err != nil || org.State != api.OrgPolicyStateActive {
		return p
	}
	switch {
	case org.Preset != nil:
		return *org.Preset
	case org.MaxPreset != nil && presetRank(*org.MaxPreset) < presetRank(p):
		return *org.MaxPreset
	}
	return p
}

// presetRank orders the presets from the narrowest to the widest.
func presetRank(p api.Preset) int {
	switch p {
	case api.DenyAll:
		return 0
	case api.Balanced:
		return 1
	case api.AllowAll:
		return 2
	}
	return -1
}

// resetPolicyPreset is resetPolicy, and it returns the preset that it
// set. It sets the preset first, so that a preset that the organisation
// policy refuses leaves the rules in place.
func resetPolicyPreset(ctx context.Context, c *client.Client) (api.Preset, error) {
	p := resetPreset(ctx, c)
	if _, err := c.UpdatePolicy(ctx, api.PolicyUpdate{Default: &p}); err != nil {
		return "", err
	}
	rules, err := c.ListPolicyRules(ctx, nil)
	if err != nil {
		return "", err
	}
	scopes := map[string]bool{}
	for _, r := range rules {
		if s := str(r.Sandbox); s != "" && (r.Source == api.PolicyRuleSourceUser || r.Source == api.PolicyRuleSourceApproval || r.Source == api.PolicyRuleSourceEnv) {
			scopes[s] = true
		}
	}
	names := make([]string, 0, len(scopes))
	for s := range scopes {
		names = append(names, s)
	}
	sort.Strings(names)
	for _, s := range names {
		if err := c.DeletePolicyRules(ctx, api.DeletePolicyRulesParams{Sandbox: &s}); err != nil && !client.IsNotFound(err) {
			return "", err
		}
	}
	if err := c.DeletePolicyRules(ctx, api.DeletePolicyRulesParams{}); err != nil && !client.IsNotFound(err) {
		return "", err
	}
	return p, nil
}
