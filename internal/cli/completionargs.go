package cli

import (
	"context"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/mcpserve"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the shell completion of the arguments that are not the name
// of a sandbox, for example secrets, saved hosts and MCP servers. It sets
// the completion by the path of the command, after rootCmd made the tree.
// A command that sets its own completion keeps it.

// maxCompletionDesc is the longest description of a name, in characters.
const maxCompletionDesc = 100

// freeArgs are the commands whose arguments the user makes up, with the
// reason. Their completion gives nothing, and no file names.
var freeArgs = map[string]string{
	"host add":                 "a new name and a URL",
	"kit pull":                 "a reference in a registry",
	"mcp add":                  "a new name, and a URL or a command in a sandbox",
	"policy check":             "a URL or a host",
	"system tls client create": "a new name",
	"template pull":            "a reference in a registry",
	"token create":             "a new name",
}

// argCompletions returns the completions of the arguments, by the path of
// the command with no "sandpit".
func (a *app) argCompletions() map[string]cobra.CompletionFunc {
	kits := orFolders(a.completeKits)
	return map[string]cobra.CompletionFunc{
		"agent add":          completeFiles,
		"env down":           a.completeEnvKeys,
		"env up":             a.completeEnvKeys,
		"fix-ownership":      completeFolders,
		"history export":     firstArg(a.completeHistory),
		"history restore":    a.completeHistoryRestore,
		"history rm":         a.completeHistory,
		"history show":       firstArg(a.completeHistory),
		"host rm":            a.completeSavedHosts,
		"host use":           firstArg(a.completeHosts),
		"init":               firstArg(completeFolders),
		"kit build":          firstArg(completeFolders),
		"kit grant":          kits,
		"kit host-mounts rm": a.completeHostMounts,
		"kit inspect":        kits,
		"kit push":           firstArg(completeFolders),
		"kit revoke":         a.completeKitGrants,
		"kit rm":             a.completeKits,
		"kit volumes rm":     a.completeVolumes,
		"mcp approve":        firstArg(a.completeMCP(func(s api.McpServer) bool { return s.Approved != nil && !*s.Approved })),
		"mcp disable":        firstArg(a.completeMCP(func(s api.McpServer) bool { return s.Enabled == nil || *s.Enabled })),
		"mcp enable":         firstArg(a.completeMCP(func(s api.McpServer) bool { return s.Enabled != nil && !*s.Enabled })),
		"mcp inspect":        firstArg(a.completeMCP(nil)),
		"mcp login":          firstArg(a.completeMCP(isRemoteMCP)),
		"mcp logout":         firstArg(a.completeMCP(isRemoteMCP)),
		"mcp rm":             a.completeMCP(nil),
		// The policy file and the folder of an organisation policy.
		"policy org sign":         firstArg(completeFiles),
		"policy org verify":       firstArg(completeFolders),
		"policy rm":               a.completeRules,
		"secret helpers keys":     firstArg(a.completeSecretHelpers),
		"secret import":           a.completeServices(nil),
		"secret import-env":       firstArg(a.completeServiceEnv),
		"secret login":            firstArg(a.completeServices(func(s api.Service) bool { return s.LoginMethods != nil && len(*s.LoginMethods) > 0 })),
		"secret rm":               a.completeSecrets(nil),
		"secret set":              firstArg(a.completeServices(nil)),
		"secret set-custom":       firstArg(a.completeSecrets(func(s api.Secret) bool { return s.Kind == api.SecretKindCustom })),
		"secret verify":           firstArg(a.completeSecrets(func(s api.Secret) bool { return s.Kind == api.SecretKindService })),
		"skill add":               firstArg(completeFolders),
		"system sinks credential": firstArg(a.completeSinks),
		"template build":          firstArg(completeFolders),
		"template load":           firstArg(completeFiles),
		"token rm":                a.completeTokens,
	}
}

// completeArgs sets the completion of the arguments and of the flags of all
// commands that have none.
func (a *app) completeArgs(root *cobra.Command) {
	comps := a.argCompletions()
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.ValidArgsFunction == nil && len(cmd.ValidArgs) == 0 && cmd.Runnable() {
			path := commandKey(cmd)
			switch f := comps[path]; {
			case f != nil:
				cmd.ValidArgsFunction = f
			case freeArgs[path] != "", takesNoArgs(cmd):
				cmd.ValidArgsFunction = cobra.NoFileCompletions
			}
		}
		// Not LocalFlags: it adds the global flags to the command, and the
		// help then shows [flags] for each command.
		cmd.Flags().VisitAll(func(f *pflag.Flag) { a.completeFlag(cmd, f) })
		for _, c := range cmd.Commands() {
			walk(c)
		}
	}
	walk(root)
	// The target of a move is a second argument, after the sandbox.
	if move, _, err := root.Find([]string{"move"}); err == nil && move != root {
		move.ValidArgsFunction = func(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 1 {
				return a.completeHosts(cmd, args, word)
			}
			return a.completeFirstSandbox(cmd, args, word)
		}
	}
}

// commandKey returns the path of a command with no "sandpit".
func commandKey(cmd *cobra.Command) string {
	_, path, _ := strings.Cut(cmd.CommandPath(), " ")
	return path
}

// takesNoArgs tells if a command takes no arguments.
func takesNoArgs(cmd *cobra.Command) bool {
	return cmd.Args != nil && reflect.ValueOf(cmd.Args).Pointer() == reflect.ValueOf(noArgs).Pointer()
}

// fixedFlagValues are flags with a fixed list of values. One name can have
// different values in different commands: the first entry whose values are
// all in the text of the flag is the correct one.
var fixedFlagValues = []struct {
	name   string
	values []string
}{
	{"auth-kind", []string{"bearer", "header", "basic-password"}},
	{"color", []string{"auto", "always", "never"}},
	{"decision", []string{"allow", "deny"}},
	{"format", []string{"table", "json", "markdown"}},
	{"format", []string{"table", "json", "ocsf"}},
	{"format", []string{"sandpit", "ocsf"}},
	{"forward", []string{"sampling", "elicitation"}},
	{"in", []string{"header", "query", "body"}},
	{"kit-skills-host-mode", []string{"readonly", "off"}},
	{"method", []string{"browser", "manual", "device"}},
	{"method", []string{"browser", "manual"}},
	{"preset", []string{"allow-all", "balanced", "deny-all"}},
	{"scope", []string{"read", "run", "admin"}},
	{"scope", []string{"once", "sandbox", "always"}},
}

var (
	// fileFlagText finds a flag that takes a file or a folder of this
	// computer, by its text.
	fileFlagText = regexp.MustCompile(`(?i)\b(file|folder|socket|SRC:DST)\b`)
	// guestFlags are flags whose text names a folder, but whose value is
	// not a path of this computer.
	guestFlags = []string{"exclude", "name", "path", "ref", "rm-mount", "rm-shadow", "shadow", "workdir"}
	// folderFlags are flags that take a folder of this computer.
	folderFlags = []string{"kit-skills-host-store", "layout", "root"}
)

// completeFlag sets the completion of a flag that has none. A flag that
// takes no file gets no file names.
func (a *app) completeFlag(cmd *cobra.Command, f *pflag.Flag) {
	if _, ok := cmd.GetFlagCompletionFunc(f.Name); ok || f.Value.Type() == "bool" {
		return
	}
	set := func(fn cobra.CompletionFunc) { _ = cmd.RegisterFlagCompletionFunc(f.Name, fn) }
	list := f.Value.Type() == "stringSlice"
	for _, fx := range fixedFlagValues {
		if fx.name == f.Name && !slices.ContainsFunc(fx.values, func(v string) bool { return !strings.Contains(f.Usage, v) }) {
			set(completeValues(fx.values, list))
			return
		}
	}
	switch f.Name {
	case "agent":
		set(a.completeAgentFlag)
	case "auth-secret":
		set(a.completeSecrets(nil))
	case "helper":
		set(a.completeSecretHelpers)
	case "official":
		set(completeValues(strings.Split(officialNames(), ", "), false))
	case "rule":
		set(a.completeRules)
	case "service":
		set(a.completeServices(nil))
	case "skip":
		set(completeValues(setupSteps, list))
	case "tools":
		set(completeValues(mcpserve.ToolNames(mcpserve.ScopeAdmin), list))
	default:
		switch {
		case slices.Contains(folderFlags, f.Name):
			set(completeFolders)
		case slices.Contains(guestFlags, f.Name) || !fileFlagText.MatchString(f.Usage):
			set(cobra.NoFileCompletions)
		}
	}
}

// completeValues completes a fixed list of values. With list, the word can
// have more than one value, with commas between them.
func completeValues(values []string, list bool) cobra.CompletionFunc {
	return func(_ *cobra.Command, _ []string, word string) ([]string, cobra.ShellCompDirective) {
		i := strings.LastIndexByte(word, ',') + 1
		if !list || i == 0 {
			return values, cobra.ShellCompDirectiveNoFileComp
		}
		given := strings.Split(word[:i], ",")
		var out []string
		for _, v := range values {
			if !slices.Contains(given, v) {
				out = append(out, word[:i]+v)
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
}

// firstArg completes only the first argument with f.
func firstArg(f cobra.CompletionFunc) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return f(cmd, args, word)
	}
}

// orFolders completes a path as a folder of this computer, and another word
// with f.
func orFolders(f cobra.CompletionFunc) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
		if looksLikePath(word) {
			return completeFolders(cmd, args, word)
		}
		return f(cmd, args, word)
	}
}

func completeFolders(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveFilterDirs
}

func completeFiles(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	return nil, cobra.ShellCompDirectiveDefault
}

// completeAgentFlag completes a flag with the name of an agent. When the
// daemon does not answer, it gives the built-in agents.
func (a *app) completeAgentFlag(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	names := a.agentWords(cmd, func(api.AgentInfo) bool { return true })
	if len(names) == 0 {
		names = agentNames()
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

// completeSavedHosts completes the saved hosts that are not in args.
func (a *app) completeSavedHosts(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	names, dir := a.completeHosts(cmd, args, word)
	return slices.DeleteFunc(names, func(n string) bool { return n == "local" || slices.Contains(args, n) }), dir
}

// completeEnvKeys completes the entries of the environment file.
func (a *app) completeEnvKeys(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	o := envFileFlags{file: flagText(cmd, "file"), lookup: true}
	o.args, _ = cmd.Flags().GetStringArray("arg")
	o.noLocal, _ = cmd.Flags().GetBool("no-local")
	f, err := a.loadEnvFile(cmd, &o, nil)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	keys := slices.DeleteFunc(f.Keys(), func(k string) bool { return slices.Contains(args, k) })
	return keys, cobra.ShellCompDirectiveNoFileComp
}

// nameList is a list of names with descriptions, for a completion.
type nameList []string

// add adds a name once. The name and the description can come from another
// daemon: a name with a space or a control character is not a name.
func (l *nameList) add(name, desc string) {
	if name == "" || strings.ContainsFunc(name, func(r rune) bool { return r <= ' ' || r == 0x7f }) || clean(name) != name {
		return
	}
	if slices.ContainsFunc(*l, func(n string) bool { return completionName(n) == name }) {
		return
	}
	if desc = oneLine(desc); desc != "" {
		if r := []rune(desc); len(r) > maxCompletionDesc {
			desc = string(r[:maxCompletionDesc-3]) + "..."
		}
		name += "\t" + desc
	}
	*l = append(*l, name)
}

// completionName returns the name of a completion with no description.
func completionName(s string) string {
	name, _, _ := strings.Cut(s, "\t")
	return name
}

// completeNames makes a completion from a function that adds names to a
// list. It uses completeFrom.
func (a *app) completeNames(list func(ctx context.Context, cmd *cobra.Command, c *client.Client, l *nameList) error) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		return a.completeFrom(cmd, args, func(ctx context.Context, c *client.Client) ([]string, error) {
			var l nameList
			err := list(ctx, cmd, c, &l)
			return l, err
		})
	}
}

// flagText returns the value of a text flag, or "" when the command does
// not have it.
func flagText(cmd *cobra.Command, name string) string {
	v, err := cmd.Flags().GetString(name)
	if err != nil {
		return ""
	}
	return v
}

// completeSecrets completes the secrets in the scope of --sandbox or
// --account, else the global secrets.
func (a *app) completeSecrets(keep func(api.Secret) bool) cobra.CompletionFunc {
	return a.completeNames(func(ctx context.Context, cmd *cobra.Command, c *client.Client, l *nameList) error {
		scope := secretScope(flagText(cmd, "sandbox"))
		if account := flagText(cmd, "account"); account != "" {
			scope = secrets.AccountScope(account)
		}
		list, err := c.ListSecrets(ctx)
		for _, s := range list {
			if s.Scope == scope && (keep == nil || keep(s)) {
				l.add(s.Name, string(s.Kind)+" "+join(s.Hosts))
			}
		}
		return err
	})
}

// completeServices completes the services with a secret.
func (a *app) completeServices(keep func(api.Service) bool) cobra.CompletionFunc {
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.ListServices(ctx)
		for _, s := range list {
			if keep == nil || keep(s) {
				l.add(s.Name, strings.Join(s.Env, ", "))
			}
		}
		return err
	})
}

// completeServiceEnv completes the variables of the services that this
// shell has.
func (a *app) completeServiceEnv(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.ListServices(ctx)
		for _, s := range list {
			for _, v := range s.Env {
				if a.d.Getenv(v) != "" {
					l.add(v, s.Name)
				}
			}
		}
		return err
	})(cmd, args, word)
}

// completeSecretHelpers completes the credential helpers.
func (a *app) completeSecretHelpers(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.SecretHelpers(ctx)
		for _, h := range list {
			l.add(h.Name, "")
		}
		return err
	})(cmd, args, word)
}

// completeTokens completes the names of the API tokens.
func (a *app) completeTokens(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.ListTokens(ctx)
		for _, t := range list {
			l.add(t.Name, string(t.Scope)+" "+str(t.Description))
		}
		return err
	})(cmd, args, word)
}

// isRemoteMCP tells if an MCP server is a remote server, which can have a
// login.
func isRemoteMCP(s api.McpServer) bool { return s.Url != nil && *s.Url != "" }

// completeHistory completes with the IDs of the conversations in the history.
// The description has the sandbox and the title.
func (a *app) completeHistory(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.ListHistory(ctx, &api.ListHistoryParams{})
		for _, e := range list {
			l.add(e.Id, e.Sandbox+" "+str(e.Title))
		}
		return err
	})(cmd, args, word)
}

// completeHistoryRestore completes a conversation, then a sandbox.
func (a *app) completeHistoryRestore(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	switch len(args) {
	case 0:
		return a.completeHistory(cmd, args, word)
	case 1:
		return a.completeSandboxes(cmd, nil, word)
	}
	return nil, cobra.ShellCompDirectiveNoFileComp
}

// completeMCP completes the MCP server definitions in the scope of
// --sandbox, else the global definitions.
func (a *app) completeMCP(keep func(api.McpServer) bool) cobra.CompletionFunc {
	return a.completeNames(func(ctx context.Context, cmd *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.ListMCPServers(ctx, &api.ListMcpServersParams{Scope: ptr(secretScope(flagText(cmd, "sandbox")))})
		for _, s := range list {
			if keep == nil || keep(s) {
				l.add(str(s.Name), string(s.Transport))
			}
		}
		return err
	})
}

// fixedRules are the sources of the rules that policy rm refuses.
var fixedRules = []api.PolicyRuleSource{api.PolicyRuleSourcePreset, api.PolicyRuleSourceOrg, api.PolicyRuleSourceTemplate, api.PolicyRuleSourceKit}

// completeRules completes the IDs of the rules that the user can remove,
// with the rule as the description. For --rule of the policy log, it also
// gives the rules of the preset.
func (a *app) completeRules(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, cmd *cobra.Command, c *client.Client, l *nameList) error {
		params := &api.ListPolicyRulesParams{}
		if sb := flagText(cmd, "sandbox"); sb != "" {
			params.Sandbox = &sb
		}
		remove := cmd.Name() == "rm"
		if !remove {
			params.IncludePreset = ptr(true)
		}
		list, err := c.ListPolicyRules(ctx, params)
		for _, r := range list {
			if remove && slices.Contains(fixedRules, r.Source) {
				continue
			}
			l.add(r.Id, ruleSummary(r)+" ("+ruleScope(r)+")")
		}
		return err
	})(cmd, args, word)
}

// completePublished completes the sandbox, then its published ports: the host
// port, or the host address too when the word has one or when the host port
// is published on more than one address.
func (a *app) completePublished(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return a.completeSandboxes(cmd, args, word)
	}
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		ports, err := c.ListPorts(ctx, args[0])
		sortPorts(ports)
		count := map[int]int{}
		for _, p := range ports {
			count[p.HostPort]++
		}
		for _, p := range ports {
			name := strconv.Itoa(p.HostPort)
			if count[p.HostPort] > 1 || strings.ContainsAny(word, ".:[") {
				name = portHost(p)
			}
			l.add(name, portString(p))
		}
		return err
	})(cmd, args, word)
}

// completeKits completes the references of the kits of the daemon.
func (a *app) completeKits(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.ListKits(ctx)
		for _, k := range list {
			l.add(k.Ref, str(k.DisplayName))
		}
		return err
	})(cmd, args, word)
}

// completeKitGrants completes the IDs of the kit grants.
func (a *app) completeKitGrants(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.ListKitGrants(ctx)
		for _, g := range list {
			l.add(g.Id, g.Identity)
		}
		return err
	})(cmd, args, word)
}

// completeHostMounts completes the IDs of the host folders of the kits.
func (a *app) completeHostMounts(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.ListHostMounts(ctx, nil)
		for _, m := range list {
			l.add(m.Id, m.Identity+" "+m.Path)
		}
		return err
	})(cmd, args, word)
}

// completeVolumes completes the volumes of the kits. With --sandbox, it
// completes the volumes of that sandbox.
func (a *app) completeVolumes(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, cmd *cobra.Command, c *client.Client, l *nameList) error {
		sandbox := flagText(cmd, "sandbox")
		list, err := c.ListVolumes(ctx, nil)
		for _, v := range list {
			if sandbox == "" || v.Sandbox == sandbox {
				l.add(v.Name, v.Sandbox)
			}
		}
		return err
	})(cmd, args, word)
}

// completeSinks completes the names of the event sinks.
func (a *app) completeSinks(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	return a.completeNames(func(ctx context.Context, _ *cobra.Command, c *client.Client, l *nameList) error {
		list, err := c.EventSinks(ctx)
		for _, s := range list {
			l.add(s.Name, string(s.Type))
		}
		return err
	})(cmd, args, word)
}
