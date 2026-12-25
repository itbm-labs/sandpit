package cli

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// completeTimeout is the time that a completion waits for the daemon.
const completeTimeout = 2 * time.Second

// flagValues are the values of the flags that have a fixed list of values,
// for the shell completion. The key is the name of the flag.
var flagValues = map[string][]string{
	"mode":    {"direct", "mountless", "clone", "review"},
	"backend": {"auto", "gvisor", "libkrun", "vz", "openvmm", "microvm"},
	"restart": {"no", "unless-stopped"},
	"source":  {"agent", "helper"},
}

// completeFlags registers the shell completion of the flags of all commands
// that take a sandbox, or a value of a fixed list. A command that has its
// own completion for a flag keeps it.
func (a *app) completeFlags(root *cobra.Command) {
	_ = root.RegisterFlagCompletionFunc("format", cobra.FixedCompletions([]string{"table", "json"}, cobra.ShellCompDirectiveNoFileComp))
	_ = root.RegisterFlagCompletionFunc("host", a.completeHosts)
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.Flags().Lookup("sandbox") != nil {
			_ = cmd.RegisterFlagCompletionFunc("sandbox", a.completeSandboxes)
		}
		if cmd.Flags().Lookup("template") != nil {
			_ = cmd.RegisterFlagCompletionFunc("template", a.completeTemplates)
		}
		for name, vals := range flagValues {
			// Another command can have a flag with this name and other
			// values.
			if f := cmd.Flags().Lookup(name); f != nil && strings.Contains(f.Usage, vals[1]) {
				_ = cmd.RegisterFlagCompletionFunc(name, cobra.FixedCompletions(vals, cobra.ShellCompDirectiveNoFileComp))
			}
		}
		for _, c := range cmd.Commands() {
			walk(c)
		}
	}
	walk(root)
}

// completeFrom calls list with a client of the daemon, for a completion. An
// error gives no names: a completion cannot show it.
func (a *app) completeFrom(cmd *cobra.Command, args []string, list func(ctx context.Context, c *client.Client) ([]string, error)) ([]string, cobra.ShellCompDirective) {
	c, err := a.client()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), completeTimeout)
	defer cancel()
	names, err := list(ctx, c)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	// A name that is on the command line already is not a new name.
	names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(args, completionName(n)) })
	return names, cobra.ShellCompDirectiveNoFileComp
}

// completeSandboxes completes sandbox names.
func (a *app) completeSandboxes(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	return a.completeStates()(cmd, args, toComplete)
}

// completeStates returns a completion of the names of the sandboxes in one
// of states. With no states, it completes the names of all sandboxes.
func (a *app) completeStates(states ...api.SandboxState) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
		// A command with --all takes no names (allFlag).
		if all, err := cmd.Flags().GetBool("all"); err == nil && all {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return a.completeFrom(cmd, args, func(ctx context.Context, c *client.Client) ([]string, error) {
			list, err := c.ListSandboxes(ctx, nil)
			var names []string
			for _, sb := range list {
				if len(states) == 0 || slices.Contains(states, sb.State) {
					names = append(names, sb.Name)
				}
			}
			return names, err
		})
	}
}

// completeTemplates completes the references of the templates of the daemon.
func (a *app) completeTemplates(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	return a.completeFrom(cmd, args, func(ctx context.Context, c *client.Client) ([]string, error) {
		list, err := c.ListTemplates(ctx)
		var refs []string
		for _, t := range list {
			refs = append(refs, t.Ref)
		}
		return refs, err
	})
}

// completeSkills completes the names of the skills on the host.
func (a *app) completeSkills(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	return a.completeFrom(cmd, args, func(ctx context.Context, c *client.Client) ([]string, error) {
		list, err := c.ListSkills(ctx)
		var names []string
		for _, s := range list {
			names = append(names, s.Name)
		}
		slices.Sort(names)
		return slices.Compact(names), err
	})
}

// completeHosts completes the names of the saved remote hosts.
func (a *app) completeHosts(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
	names := []string{"local"}
	if hs, err := a.hostStore(); err == nil {
		if list, _, err := hs.List(); err == nil {
			for _, h := range list {
				names = append(names, h.Name)
			}
		}
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

// completeCreate completes the arguments of run and create: the agent, then
// the folders of the workspace.
func (a *app) completeCreate(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 || looksLikePath(toComplete) {
		return nil, cobra.ShellCompDirectiveFilterDirs
	}
	// The daemon also knows the agents of the user.
	names := a.agentWords(cmd, func(api.AgentInfo) bool { return true })
	if len(names) > 0 {
		return names, cobra.ShellCompDirectiveNoFileComp
	}
	for _, ag := range agents.Builtin() {
		if ag.Available() {
			names = append(names, ag.Name)
		}
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

// completeCp completes an argument of cp: the NAME: of a sandbox, else a path
// of the host.
func (a *app) completeCp(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 1 || looksLikePath(toComplete) || strings.ContainsRune(toComplete, ':') {
		return nil, cobra.ShellCompDirectiveDefault
	}
	names, _ := a.completeSandboxes(cmd, nil, toComplete)
	for i, n := range names {
		names[i] = n + ":"
	}
	return names, cobra.ShellCompDirectiveNoSpace
}
