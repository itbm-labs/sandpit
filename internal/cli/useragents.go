package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The commands of the agents: the built-in agents and the agent files of the
// user. The daemon keeps the agent files (see package agentdef). The sources
// of agent add are in useragents_add.go.

// agentFileDocs tells where the format of an agent file is.
const agentFileDocs = `The keys of an agent file are in docs/agents.md, in the section "Your own agents".`

func (a *app) userAgentCmd() *cobra.Command {
	cmd := groupCmd("agent", "Show the agents, and add agents of your own")
	cmd.Aliases = []string{"agents"}
	cmd.Long = `Sandpit has built-in agents, for example claude and codex. You can add an
agent of your own with an agent file: one YAML file that tells how to
install and start the agent, and which credentials and hosts it needs. An
agent file with the name of a built-in agent changes that agent.

The daemon keeps the agent files. You can also edit them in the folder that
sandpit agent show gives. A change applies to new sandboxes. An existing
sandbox keeps the values that it was made with.`
	cmd.AddCommand(a.userAgentLsCmd(), a.userAgentAddCmd(), a.userAgentShowCmd(), a.userAgentRmCmd())
	return cmd
}

// noAgentsErr changes the error of a daemon that does not have the calls of
// the agents. Another error stays as it is.
func noAgentsErr(err error) error {
	var e *client.Error
	if errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented) {
		return &sandpitError{msg: "this daemon does not know agent files, because it is older than this command",
			hint: "Update Sandpit on the computer of the daemon, and start the daemon again: sandpit daemon stop, then sandpit daemon start."}
	}
	return err
}

func (a *app) userAgentLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the agents",
		Long: `Ls shows the built-in agents and your own agents.

SOURCE is "built-in", "agent file", or "changed" for a built-in agent that
an agent file changes. TEMPLATE is "ready" when the template of the agent is
on the host. If not, the first sandbox of the agent builds it or pulls it.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListAgents(cmd.Context())
			if err != nil {
				return noAgentsErr(err)
			}
			switch {
			case a.jsonOut():
				if list == nil {
					list = []api.AgentInfo{}
				}
				return a.printJSON(list)
			case a.quiet:
				for _, ag := range list {
					fmt.Fprintln(a.out, oneLine(ag.Name))
				}
				return nil
			}
			t := newTable(a.out, "AGENT", "SOURCE", "TEMPLATE", "DESCRIPTION")
			for _, ag := range list {
				desc := ag.Description
				if ag.Error != nil {
					desc = "Error: " + *ag.Error
				}
				t.row(ag.Name, agentSource(ag), agentTemplate(ag), oneLine(truncateCell(desc)))
			}
			return t.flush()
		},
	}
}

// truncateCell cuts a text for the last column of a table.
func truncateCell(s string) string { return kitCell(s) }

// agentSource tells where an agent comes from.
func agentSource(ag api.AgentInfo) string {
	switch {
	case ag.Source != api.AgentSourceUser:
		return "built-in"
	case ag.Overrides != nil && *ag.Overrides:
		return "changed"
	}
	return "agent file"
}

// agentTemplate tells what the first sandbox of an agent does for its
// template.
func agentTemplate(ag api.AgentInfo) string {
	switch {
	case ag.Error != nil:
		return "-"
	case ag.Kits != nil:
		return "from kits"
	case ag.TemplateReady:
		return "ready"
	case ag.OfficialTemplate != nil, ag.Build != nil:
		return "build at first use"
	}
	return "pull at first use"
}

func (a *app) userAgentShowCmd() *cobra.Command {
	var yaml bool
	cmd := &cobra.Command{
		Use:   "show NAME [--yaml]",
		Short: "Show an agent",
		Long: `Show prints the commands, the template, the credentials and the hosts of an
agent. For an agent of your own, it also prints the path of the agent file.

With --yaml, show prints the agent file as the daemon has it.`,
		Example: `  sandpit agent show claude
  sandpit agent show my-agent --yaml > my-agent.yaml`,
		Args:              exactArgs(1, "one agent NAME"),
		ValidArgsFunction: a.completeAgents,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ag, err := a.getAgent(cmd.Context(), c, args[0])
			if err != nil {
				return err
			}
			switch {
			case yaml:
				if ag.Source != api.AgentSourceUser {
					return &cmdError{msg: fmt.Sprintf("%s is a built-in agent, and it has no agent file", oneLine(ag.Name)),
						hint: "To change the agent, add an agent file with its name. " + agentFileDocs}
				}
				if a.term.StdoutIsTerminal() {
					// The file can come from the internet.
					_, err = fmt.Fprint(a.out, clean(str(ag.Definition)))
				} else {
					_, err = fmt.Fprint(a.out, str(ag.Definition))
				}
				return err
			case a.jsonOut():
				return a.printJSON(ag)
			case a.quiet:
				_, err := fmt.Fprintln(a.out, oneLine(ag.Name))
				return err
			}
			return printAgent(a.out, *ag)
		},
	}
	cmd.Flags().BoolVar(&yaml, "yaml", false, "print the agent file")
	return cmd
}

func (a *app) userAgentRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm NAME...",
		Aliases: []string{"remove"},
		Short:   "Remove agents of your own",
		Long: `Rm removes the agent file of each agent, and the template that the daemon
made from it. A built-in agent that the file changed is then as before. The
sandboxes that exist do not change.`,
		Args:              minArgs(1, "one or more agent NAMEs"),
		ValidArgsFunction: a.completeUserAgents,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			return a.each(args, func(name string) error {
				if err := c.RemoveAgent(ctx, name); err != nil {
					if !client.IsNotFound(err) {
						return noAgentsErr(err)
					}
					if _, lerr := c.ListAgents(ctx); lerr != nil {
						return noAgentsErr(lerr)
					}
					return err
				}
				if a.quiet {
					_, err := fmt.Fprintln(a.out, oneLine(name))
					return err
				}
				if ag, err := c.Agent(ctx, name); err == nil && ag.Source == api.AgentSourceBuiltin {
					_, err := fmt.Fprintf(a.out, "Removed the agent file of %s. New sandboxes use the built-in agent.\n", oneLine(name))
					return err
				}
				_, err := fmt.Fprintf(a.out, "Removed the agent %s.\n", oneLine(name))
				return err
			})
		},
	}
}

// getAgent gets an agent for a command that needs it.
func (a *app) getAgent(ctx context.Context, c *client.Client, name string) (*api.AgentInfo, error) {
	ag, err := c.Agent(ctx, name)
	if client.IsNotFound(err) {
		// Also a daemon that does not have the call answers so.
		if _, lerr := c.ListAgents(ctx); lerr != nil {
			return nil, noAgentsErr(lerr)
		}
	}
	return ag, noAgentsErr(keepNotFound(err))
}

// keepNotFound changes the error for an unknown agent, so that noAgentsErr
// does not take it for the error of an older daemon.
func keepNotFound(err error) error {
	var e *client.Error
	if !errors.As(err, &e) || !client.IsNotFound(err) {
		return err
	}
	return &cmdError{msg: e.Message, hint: e.Hint}
}

// agentInfo returns what the daemon knows about the agent of a create
// request. It returns nil for an unknown agent, for an older daemon and at an
// error: the create then tells what is wrong.
func (a *app) agentInfo(ctx context.Context, c *client.Client, name string) *api.AgentInfo {
	ag, err := c.Agent(ctx, name)
	if err != nil {
		return nil
	}
	return ag
}

// warnAgentChanged tells that the agent file of a sandbox that exists
// changed after its create.
func (a *app) warnAgentChanged(ctx context.Context, c *client.Client, sb *api.Sandbox) {
	if sb.AgentChanged == nil {
		// Only getSandbox gives the value, and a list does not.
		nsb, err := c.GetSandbox(ctx, sb.Id)
		if err != nil {
			return
		}
		sb = nsb
	}
	if sb.AgentChanged != nil && *sb.AgentChanged {
		a.warnf("the agent file of %s changed after sandbox %s was made, and the sandbox keeps the earlier values. To use the new values, remove the sandbox first: sandpit rm -f %s", clean(sb.Agent), clean(sb.Name), clean(sb.Name))
	}
}

// completeAgents completes the name of an agent as the first argument. For
// the other arguments, and for a word that is no agent, the shell completes
// a path.
func (a *app) completeAgents(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveDefault
	}
	return a.agentWords(cmd, func(api.AgentInfo) bool { return true }), cobra.ShellCompDirectiveDefault
}

// completeUserAgents completes the names of the agents that have an agent
// file.
func (a *app) completeUserAgents(cmd *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
	return a.agentWords(cmd, func(ag api.AgentInfo) bool { return ag.Source == api.AgentSourceUser }), cobra.ShellCompDirectiveNoFileComp
}

func (a *app) agentWords(cmd *cobra.Command, want func(api.AgentInfo) bool) []string {
	c, err := a.client()
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
	defer cancel()
	list, err := c.ListAgents(ctx)
	if err != nil {
		return nil
	}
	var out []string
	for _, ag := range list {
		if want(ag) && agentdef.ValidName(ag.Name) {
			out = append(out, ag.Name)
		}
	}
	return out
}

// printAgent writes the values of an agent. The text of an agent file can
// come from the internet, so each value is on its own line and escaped. No
// value is cut, because the user decides with this text.
func printAgent(w io.Writer, ag api.AgentInfo) error {
	t := tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)
	row := func(key string, values ...string) {
		for i, v := range values {
			if i > 0 {
				key = ""
			}
			fmt.Fprintf(t, "%s\t%s\n", key, oneLine(v))
		}
	}
	list := func(key string, p *[]string) {
		if l := strs(p); len(l) > 0 {
			row(key, strings.Join(l, ", "))
		}
	}
	argv := func(key string, p *[]string) {
		if l := strs(p); len(l) > 0 {
			row(key, quoteArgs(l))
		}
	}
	row("Agent:", ag.Name)
	if ag.Description != "" {
		row("Description:", ag.Description)
	}
	switch source := agentSource(ag); {
	case ag.File != nil && source == "changed":
		row("Source:", "built-in, changed by "+*ag.File)
	case ag.File != nil:
		row("Source:", *ag.File)
	default:
		row("Source:", source)
	}
	if ag.Error != nil {
		row("Error:", *ag.Error)
		return t.Flush()
	}
	if e := str(ag.Extends); e != "" && e != ag.Name {
		row("Extends:", e)
	}
	if ag.Kits != nil {
		var refs []string
		for _, k := range *ag.Kits {
			ref := k.Ref
			if k.Args != nil && len(*k.Args) > 0 {
				// A value can be private.
				ref += " (arguments: " + strings.Join(slices.Sorted(maps.Keys(*k.Args)), ", ") + ")"
			}
			refs = append(refs, ref)
		}
		row("Kits:", refs...)
	}
	if b := ag.Build; b != nil {
		base := str(b.Base)
		if base == "" {
			base = "the template of the agent without the file"
			if str(ag.Extends) == "" {
				base = "the base image of the daemon"
			}
		}
		row("Built from:", base)
		var lines []string
		for _, in := range b.Install {
			for i, l := range strings.Split(strings.TrimRight(in.Run, "\n"), "\n") {
				if i == 0 {
					l = string(in.User) + ": " + l
				} else {
					l = "  " + l
				}
				lines = append(lines, l)
			}
		}
		row("Build lines:", lines...)
		list("Build hosts:", b.Hosts)
	}
	if ref := str(ag.Template); ref != "" {
		row("Template:", ref+" ("+agentTemplate(ag)+")")
	}
	argv("Start:", ag.Command)
	argv("One task:", ag.Prompt)
	argv("Resume:", ag.Resume)
	argv("Permission flags:", ag.PermissionFlags)
	list("Credentials:", ag.Services)
	list("Hosts:", ag.Hosts)
	if ag.Env != nil {
		var env []string
		for _, k := range slices.Sorted(maps.Keys(*ag.Env)) {
			env = append(env, k+"="+(*ag.Env)[k])
		}
		row("Environment:", env...)
	}
	list("Files:", ag.Files)
	return t.Flush()
}
