package cli

import (
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func (a *app) policyRuleCmd(decision api.RuleDecision) *cobra.Command {
	var (
		sandbox        string
		methods, paths []string
		readOnly       bool
	)
	verb := string(decision)
	allow := decision == api.RuleDecisionAllow
	cmd := &cobra.Command{
		Use:   verb + " network|http HOST...",
		Short: strings.ToUpper(verb[:1]) + verb[1:] + " hosts with a policy rule",
		Long: `Adds a rule. A network rule matches hosts and ports. An http rule matches
HTTP methods and paths of the hosts; an http allow rule narrows a network
allow rule, and the proxy decrypts TLS for these hosts. Separate the hosts
with spaces or commas.

You can give a URL in place of a host. The rule then has the host and the
port of the URL. The path of the URL is the path of an http rule. A path that
ends with / is for all paths below it.`,
		Example: fmt.Sprintf(`  sandpit policy %[1]s network api.stripe.com --sandbox claude-my-app
  sandpit policy %[1]s network 10.1.2.3:22,192.168.50.0/24:5432
  sandpit policy %[1]s http api.github.com --method GET --path '/repos/**'`, verb),
		Args: minArgs(1, "a rule kind (network or http) and one or more hosts"),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
			switch {
			case len(args) == 0 && allow:
				return []string{"network", "http", "group", kindGitHubRepo}, cobra.ShellCompDirectiveNoFileComp
			case len(args) == 0:
				return []string{"network", "http"}, cobra.ShellCompDirectiveNoFileComp
			case allow && args[0] == string(api.Group):
				return completeGroups(cmd, args[1:], word)
			case allow && args[0] == kindGitHubRepo && len(args) == 1:
				return []string{originRemote + "\tthe Git remote of the current folder"}, cobra.ShellCompDirectiveNoFileComp
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
	}
	if allow {
		cmd.Use = "allow network|http HOST... | allow group NAME... | allow github-repo OWNER/NAME|origin"
		cmd.Short = "Allow hosts, a group of hosts or one repository on GitHub"
		cmd.Long += `

A group rule allows the hosts of common tools, for example playwright or
rust. "sandpit policy groups" lists the groups and their hosts.

With github-repo, the sandbox can use one repository on GitHub and no other
one: Git over HTTPS, the REST API of the repository, its files and its
releases. The command adds normal rules, which "sandpit policy ls" shows. With
--read-only, the sandbox can clone and read the repository, and it cannot
push. The word origin means the Git remote of the current folder. GraphQL
stays closed. "One repository on GitHub" in docs/network-policy.md tells what
stays open.`
		cmd.Example += `
  sandpit policy allow group playwright --sandbox claude-my-app
  sandpit policy allow github-repo octo-org/octo-app --sandbox claude-my-app
  sandpit policy allow github-repo origin --read-only --sandbox claude-my-app`
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		sandbox = strings.TrimSpace(sandbox)
		kind := api.RuleKind(args[0])
		m, p := splitList(methods), splitList(paths)
		if allow && args[0] == kindGitHubRepo {
			if len(m) > 0 || len(p) > 0 {
				return usagef(cmd, "--method and --path need the rule kind http")
			}
			return a.allowGitHubRepo(cmd, args[1:], sandbox, readOnly)
		}
		if readOnly {
			return usagef(cmd, "--read-only is only for allow github-repo; for an http rule, use --method GET --method HEAD")
		}
		if !kind.Valid() {
			return a.noRuleKind(cmd, verb, args, sandbox, m, p)
		}
		names := splitList(args[1:])
		if len(names) == 0 {
			if kind == api.Group {
				return usagef(cmd, "give one or more names of groups; \"%s\" lists them", a.sandpitCmd("policy groups"))
			}
			return usagef(cmd, "give one or more hosts")
		}
		if kind != api.Http && (len(m) > 0 || len(p) > 0) {
			return usagef(cmd, "--method and --path need the rule kind http")
		}
		req := api.PolicyRuleCreate{Decision: decision, Kind: kind}
		if kind == api.Group {
			if !allow {
				return usagef(cmd, "a group rule can only allow; to deny hosts, use: %s", a.sandpitCmd("policy deny network HOST"))
			}
			req.Hosts, req.Groups = []string{}, &names
		} else {
			hosts, urlPaths, err := a.ruleTargets(kind, verb, names)
			if err != nil {
				return usagef(cmd, "%v", err)
			}
			req.Hosts = hosts
			if len(p) == 0 {
				p = urlPaths
			}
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
		if client.IsNoGroups(err) {
			return a.noGroupsError()
		}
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
		if r.Existed != nil && *r.Existed {
			_, err = fmt.Fprintf(a.out, "Rule %s exists already: %s (%s).\n", clean(r.Id), ruleSummary(*r), clean(ruleScope(*r)))
		} else {
			_, err = fmt.Fprintf(a.out, "Added rule %s: %s (%s).\n", clean(r.Id), ruleSummary(*r), clean(ruleScope(*r)))
		}
		if err != nil {
			return err
		}
		switch {
		case kind == api.Group:
			a.groupNotes(cmd, c, names)
		case kind == api.Http && allow && (r.Existed == nil || !*r.Existed) && len(strs(r.Warnings)) == 0:
			a.narrowNote(*r)
		}
		for _, w := range strs(r.Warnings) {
			a.warnf("%s", oneLine(w))
		}
		return nil
	}
	cmd.Flags().StringVar(&sandbox, "sandbox", "", "scope of the rule: one sandbox (default: global)")
	_ = cmd.RegisterFlagCompletionFunc("sandbox", a.completeSandboxes)
	cmd.Flags().StringArrayVar(&methods, "method", nil, "HTTP method, for http rules (repeatable)")
	cmd.Flags().StringArrayVar(&paths, "path", nil, "HTTP path pattern, for http rules; * is one segment, ** is any depth (repeatable)")
	if allow {
		cmd.Flags().BoolVar(&readOnly, "read-only", false, "for github-repo: let the sandbox read the repository, and not push")
	}
	return cmd
}

// narrowNote tells what a new http allow rule stops: a request to its hosts
// that no http rule allows, also when a network rule or the preset allows the
// host.
func (a *app) narrowNote(r api.PolicyRule) {
	var only []string
	if m := strs(r.Methods); len(m) > 0 {
		only = append(only, "the method "+strings.Join(m, " or "))
	}
	if p := strs(r.Paths); len(p) > 0 {
		only = append(only, "the path "+strings.Join(p, " or "))
	}
	if len(only) == 0 {
		return // The rule allows all requests.
	}
	a.infof("%s", clean(fmt.Sprintf("Only requests with %s can now go to %s. The gateway blocks other requests, if no other http rule allows them. To allow more requests, add one more http rule.",
		strings.Join(only, " and "), strings.Join(r.Hosts, ", "))))
}

// ruleHosts returns what the rule names: the hosts, or the names of the
// groups of a group rule. The daemon also gives the hosts of the groups.
func ruleHosts(r api.PolicyRule) []string {
	if g := strs(r.Groups); len(g) > 0 {
		return g
	}
	return r.Hosts
}

// ruleSummary returns a rule as text, for example "allow network a.com".
func ruleSummary(r api.PolicyRule) string {
	desc := fmt.Sprintf("%s %s %s", r.Decision, r.Kind, strings.Join(ruleHosts(r), ", "))
	if len(strs(r.Methods)) > 0 {
		desc += " methods " + join(r.Methods)
	}
	if len(strs(r.Paths)) > 0 {
		desc += " paths " + join(r.Paths)
	}
	return clean(desc)
}

// noRuleKind returns the error for a policy allow or deny command whose
// first argument is not a rule kind. When the argument is a host, a URL or
// the name of a group, the error has the correct command.
func (a *app) noRuleKind(cmd *cobra.Command, verb string, args []string, sandbox string, methods, paths []string) error {
	names := splitList(args)
	kind := ""
	switch {
	case len(names) == 0:
	case verb == string(api.RuleDecisionAllow) && len(methods)+len(paths) == 0 && policy.CheckGroups(names) == nil:
		kind = string(api.Group)
	case strings.ContainsAny(names[0], ".:/*[") || names[0] == "localhost":
		kind = string(api.Network)
		if len(methods)+len(paths) > 0 {
			kind = string(api.Http)
		}
	}
	if kind == "" {
		kinds := "network or http"
		if verb == string(api.RuleDecisionAllow) {
			kinds = "network, http, group or github-repo"
		}
		return usagef(cmd, "unknown rule kind %q: use %s", args[0], kinds)
	}
	fix := []string{"policy", verb, kind}
	for _, n := range names {
		if h, _, err := urlTarget(n); err == nil && h != "" && kind == string(api.Network) {
			n = h // Not a user name or a password of the URL.
		} else if strings.Contains(n, "@") {
			n = "HOST"
		}
		fix = append(fix, shellquote.Word(n))
	}
	for _, m := range methods {
		fix = append(fix, "--method", shellquote.Word(m))
	}
	for _, p := range paths {
		fix = append(fix, "--path", shellquote.Word(p))
	}
	if sandbox != "" {
		fix = append(fix, "--sandbox", shellquote.Word(sandbox))
	}
	return &sandpitError{msg: fmt.Sprintf("policy %s needs a rule kind before the names", verb), hint: "Run: " + a.sandpitCmd(strings.Join(fix, " "))}
}

// urlPorts are the default ports of the URL schemes that a rule accepts.
var urlPorts = map[string]int{
	"http": 80, "ws": 80, "https": 443, "wss": 443, "ssh": 22, "git+ssh": 22, "sftp": 22, "git": 9418, "ftp": 21,
	"postgres": 5432, "postgresql": 5432, "mysql": 3306, "mariadb": 3306, "redis": 6379, "rediss": 6379,
	"mongodb": 27017, "amqp": 5672, "amqps": 5671, "ldap": 389, "ldaps": 636, "smtp": 25, "smtps": 465, "grpc": 443,
}

// urlTarget reads a URL as the target of a rule: the host with its port, and
// the path. host is empty when s is not a URL. An error does not repeat the
// URL, because it can have a password.
func urlTarget(s string) (host, path string, err error) {
	scheme, _, ok := strings.Cut(s, "://")
	if !ok {
		return "", "", nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return "", "", fmt.Errorf("the URL is not valid; give the host, for example api.example.com:443")
	}
	port := u.Port()
	if port == "" {
		n := urlPorts[strings.ToLower(scheme)]
		if n == 0 {
			return "", "", fmt.Errorf("the port of a %s URL is not known; give the host and the port, for example %s:443", clean(scheme), clean(u.Hostname()))
		}
		port = strconv.Itoa(n)
	}
	return net.JoinHostPort(u.Hostname(), port), u.EscapedPath(), nil
}

// ruleTargets returns the hosts of a new rule, and the path of a URL for an
// http rule. A path that ends with a slash is for all paths below it. A rule has each of its paths on each of its hosts, so a URL
// with a path must be the only target of an http rule.
func (a *app) ruleTargets(kind api.RuleKind, verb string, args []string) (hosts, paths []string, err error) {
	for _, s := range args {
		host, path, err := urlTarget(s)
		if err != nil {
			return nil, nil, err
		}
		if host == "" {
			hosts = append(hosts, s)
			continue
		}
		hosts = append(hosts, host)
		if path == "" || path == "/" {
			continue
		}
		if strings.HasSuffix(path, "/") {
			// A path rule for /repos/ matches this path only.
			path += "**"
		}
		if kind == api.Http {
			if !slices.Contains(paths, path) {
				paths = append(paths, path)
			}
			continue
		}
		also := "also add"
		if verb == string(api.RuleDecisionDeny) {
			also = "use in its place"
		}
		a.infof("The rule is for all paths of %s. For one path only, %s an http rule: %s", host, also,
			a.sandpitCmd("policy "+verb+" http "+shellquote.Word(host)+" --path "+shellquote.Word(path)))
	}
	if len(paths) > 0 && len(hosts) > 1 {
		return nil, nil, fmt.Errorf("a URL with a path must be the only host of an http rule; add one rule for each URL, or use --path")
	}
	return hosts, paths, nil
}
