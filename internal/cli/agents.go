package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agentdef/agentapi"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

func (a *app) agentCmd() *cobra.Command {
	cmd := groupCmd("agent", "Show and update the agents, and add agents of your own")
	cmd.Aliases = []string{"agents"}
	cmd.Long = `Sandpit has built-in agents, for example claude and codex. You can add an
agent of your own with an agent file: one YAML file that tells how to
install and start the agent, and which credentials and hosts it needs. An
agent file with the name of a built-in agent changes that agent.

The daemon keeps the agent files. You can also edit them in the folder that
sandpit agent show gives. A change applies to new sandboxes. An existing
sandbox keeps the values that it was made with.

Each official agent template has one version of its agent. The Sandpit
project tests that version: it is the pinned version. You can also use the
newest version of the agent, or a version number.

The setting agents.NAME.version of the daemon selects the version for new
sandboxes: pinned (the default), latest or a version number. An existing
sandbox keeps the version that it has.`
	cmd.AddCommand(a.agentLsCmd(), a.agentAddCmd(), a.agentShowCmd(), a.agentRmCmd(), a.agentUpdateCmd())
	return cmd
}

func (a *app) agentLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the agents and their versions",
		Long: `Ls shows the built-in agents and your own agents, with these values:

  - SOURCE: "built-in", "agent file", or "changed" for a built-in agent
    that an agent file changes
  - VERSION: the version of the agent in a new sandbox
  - SETTING: the setting agents.NAME.version, which is pinned, latest or a
    version number. "custom template" tells that the settings have a
    template for the agent.
  - NEWEST: the newest version at the time of the last check
  - CHECKED: the time of the last check
  - TEMPLATE: "ready" when the template of a new sandbox is on the host. If
    not, the next create of a sandbox builds it or pulls it. "ready on
    full" tells that the host has the template only on the base template
    full.

Ls makes no request to the network. To look for newer versions, use
sandpit agent update --check.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := a.listAgents(cmd.Context(), c, false)
			if err != nil {
				return err
			}
			if err := a.printAgents(list); err != nil {
				return err
			}
			if a.jsonOut() {
				return nil
			}
			for _, ag := range list {
				if ag.Error != nil {
					a.warnf("%s", oneLine(*ag.Error))
				}
			}
			if newer := newerAgents(list); len(newer) > 0 {
				a.newerHint(newer)
			} else if !slices.ContainsFunc(list, func(ag api.AgentInfo) bool { return ag.LatestVersion != nil }) {
				a.infof("To look for newer versions, run: sandpit agent update --check")
			}
			return nil
		},
	}
}

// agentUpdateOpts are the options of agent update.
type agentUpdateOpts struct {
	version string
	check   bool
}

func (a *app) agentUpdateCmd() *cobra.Command {
	var o agentUpdateOpts
	cmd := &cobra.Command{
		Use:   "update [--version VERSION] [--check] [AGENT...]",
		Short: "Give new sandboxes another version of an agent",
		Long: `Update gives new sandboxes the newest version of an agent. The daemon gets
the version and its checksums from the vendor, and makes the template. Then
it changes the setting agents.AGENT.version. When the update fails, the
setting does not change.

With no AGENT, update changes each agent that has a template on the host or
a version in the settings.

VERSION is one of these values:

  - a number: use this version, for example 1.2.3. The setting keeps the
    number until the next update.
  - latest: use the newest version now, and look for a newer version each
    day when you make a sandbox
  - pinned: use the version that the Sandpit project tested with this
    Sandpit version

Without --version, an agent with the setting latest keeps this setting. For
another agent, the setting changes to the number of the newest version.
Some agents, for example cursor, have only the version of this Sandpit
version. To get another one, upgrade Sandpit.

An existing sandbox keeps the version that it has. To use the new version,
save your work, and make the sandbox again: sandpit rm NAME, then sandpit
run AGENT in the same folder. The remove deletes the disk of the sandbox.

Press Ctrl-C to cancel the update.`,
		Example: `  sandpit agent update --check
  sandpit agent update claude
  sandpit agent update claude --version latest
  sandpit agent update codex --version 0.150.0
  sandpit agent update codex --version pinned`,
		Args: cobra.ArbitraryArgs,
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			var names []string
			for _, tp := range officialtemplates.All() {
				if !tp.Fixed && !slices.Contains(args, tp.Agent) {
					names = append(names, tp.Agent)
				}
			}
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			o.version = strings.TrimSpace(o.version)
			if flagChanged(cmd.Flags(), "version") {
				switch {
				case o.version == "":
					return usagef(cmd, "--version is empty: use pinned, latest or a version number")
				case o.check:
					return usagef(cmd, "--check only shows the newest versions, so it does not work with --version")
				case len(args) == 0:
					return usagef(cmd, "--version needs an AGENT")
				case len(args) > 1 && o.version != config.VersionPinned && o.version != config.VersionLatest:
					return usagef(cmd, "a version number is for one AGENT: give one name, or use --version latest or pinned")
				}
			}
			names := []string{}
			for _, n := range args {
				if n = strings.TrimSpace(n); n == "" {
					return usagef(cmd, "the name of an AGENT is empty")
				}
				if !slices.Contains(names, n) {
					names = append(names, n)
				}
			}
			if o.check {
				return a.checkAgents(cmd, names)
			}
			return a.updateAgents(cmd, names, o.version)
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&o.version, "version", "", "version for new sandboxes: a number such as 1.2.3, latest or pinned (the default is the newest version)")
	fs.BoolVar(&o.check, "check", false, "only show if there are newer versions, and change nothing")
	return cmd
}

// listAgents returns the agents of the daemon. With check, the daemon
// first asks the vendors for the newest versions.
func (a *app) listAgents(ctx context.Context, c *client.Client, check bool) ([]api.AgentInfo, error) {
	list, err := c.ListAgents(ctx, check)
	if !client.IsNotFound(err) {
		return list, err
	}
	// An older daemon does not have this endpoint.
	e := &cmdError{
		msg:  "the daemon does not know the versions of the agents, because it is older than this CLI",
		hint: "Restart the daemon, so that it runs the installed version: sandpit daemon restart",
	}
	if c.Remote() {
		e.hint = "Install the Sandpit version of this CLI on the server, and start its daemon again."
	}
	return nil, e
}

// selectAgents returns the agents of list with the names, in the order of
// names. With no names, it returns all the agents.
func selectAgents(list []api.AgentInfo, names []string) ([]api.AgentInfo, error) {
	if len(names) == 0 {
		return list, nil
	}
	var known []string
	for _, ag := range list {
		known = append(known, ag.Name)
	}
	out := []api.AgentInfo{}
	for _, n := range names {
		i := slices.Index(known, n)
		if i < 0 {
			return nil, &cmdError{msg: fmt.Sprintf("unknown agent %q", clean(n)), hint: "Use one of these names: " + strings.Join(known, ", ")}
		}
		out = append(out, list[i])
	}
	return out, nil
}

// printAgents shows the agents on stdout.
func (a *app) printAgents(list []api.AgentInfo) error {
	switch {
	case a.jsonOut():
		return a.printJSON(list)
	case a.quiet:
		for _, ag := range list {
			fmt.Fprintln(a.out, clean(ag.Name))
		}
		return nil
	}
	t := newTable(a.out, "AGENT", "SOURCE", "VERSION", "SETTING", "NEWEST", "CHECKED", "TEMPLATE")
	for _, ag := range list {
		setting, state := str(ag.VersionSetting), agentapi.TemplateText(ag)
		if ag.CustomTemplate {
			setting = "custom template"
		}
		version := str(ag.Version)
		if version == "" && ag.PinnedVersion != nil {
			version = "unknown"
		}
		if bases := strs(ag.TemplateBases); !ag.TemplateReady && len(bases) > 0 {
			state = "ready on " + strings.Join(bases, ", ")
		}
		checked := ""
		if ag.CheckedAt != nil {
			checked = ago(*ag.CheckedAt)
		}
		t.row(ag.Name, agentapi.SourceText(ag), version, setting, str(ag.LatestVersion), checked, state)
	}
	return t.flush()
}

// newerAgents returns the agents with a newer version than the version of
// a new sandbox. An agent with a custom template is not one of them,
// because Sandpit cannot update it.
func newerAgents(list []api.AgentInfo) []api.AgentInfo {
	var out []api.AgentInfo
	for _, ag := range list {
		if ag.LatestVersion == nil || ag.Version == nil || ag.CustomTemplate {
			continue
		}
		if officialtemplates.CompareVersions(*ag.LatestVersion, *ag.Version) > 0 {
			out = append(out, ag)
		}
	}
	return out
}

// newerHint names the agents of newerAgents, and the command that updates
// the ones that the user has: an update of the others makes templates that
// the user does not need.
func (a *app) newerHint(newer []api.AgentInfo) {
	var texts, names []string
	for _, ag := range newer {
		texts = append(texts, clean(ag.Name)+" "+clean(str(ag.LatestVersion)))
		if inUse(ag) {
			names = append(names, clean(ag.Name))
		}
	}
	if len(names) == 0 {
		names = []string{"AGENT"}
	}
	a.infof("Newer versions: %s. To use the newest version in new sandboxes, run: sandpit agent update %s", strings.Join(texts, ", "), strings.Join(names, " "))
}

// oneVersion tells if an agent has only the version of this Sandpit version,
// so that the daemon does not look for a newer one.
func oneVersion(name string) bool {
	tp, ok := officialtemplates.ForAgent(name)
	return ok && tp.Fixed
}

// inUse tells if the user has the agent: its template is on the host, also
// on another base template than the one of the settings, or the settings
// select its version.
func inUse(ag api.AgentInfo) bool {
	return ag.TemplateReady || len(strs(ag.TemplateBases)) > 0 || str(ag.VersionSetting) != config.VersionPinned
}

// checkAgents is agent update --check. An agent whose vendor does not
// answer gives a warning. When no vendor answers, the command fails.
func (a *app) checkAgents(cmd *cobra.Command, names []string) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	a.infof("Looking for the newest versions of the agents...")
	all, err := a.listAgents(cmd.Context(), c, true)
	if err != nil {
		return err
	}
	list, err := selectAgents(all, names)
	if err != nil {
		return err
	}
	if err := a.printAgents(list); err != nil {
		return err
	}
	checked, failed := 0, 0
	for _, ag := range list {
		switch {
		case ag.CheckError != nil:
			failed++
			a.warnf("%s", oneLine(*ag.CheckError))
		case oneVersion(ag.Name):
			if len(names) > 0 {
				a.infof("A new version of %s comes with a new version of Sandpit.", clean(ag.Name))
			}
		case ag.PinnedVersion != nil:
			checked++
		}
	}
	if failed > 0 && checked == 0 {
		return &cmdError{msg: "Sandpit could not get the newest versions", hint: "Check the network of the computer with the daemon, then try again."}
	}
	if newer := newerAgents(list); len(newer) > 0 {
		a.newerHint(newer)
	} else if failed == 0 && checked > 0 {
		a.infof("There are no newer versions.")
	}
	return nil
}

// updateListTimeout limits the requests for the result of an update.
const updateListTimeout = 30 * time.Second

// updateTexts are the texts for the cancel of an agent update.
var updateTexts = cancelTexts{
	what:   "agent update",
	done:   "To see the versions of the agents, run: sandpit agent ls",
	goesOn: "The update continues on the daemon. To see the result, run: sandpit agent ls",
}

// errUpdateCancelled is the error of an agent update that Ctrl-C
// cancelled.
var errUpdateCancelled = &stopError{code: exitInterrupted, msg: "the agent update was cancelled", hint: updateTexts.done}

// updateAgents is agent update. With no names, it updates each agent that
// the user has: one with a template on the host, or with a version in the
// settings.
func (a *app) updateAgents(cmd *cobra.Command, names []string, version string) error {
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	list, err := a.listAgents(ctx, c, false)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		for _, ag := range list {
			if ag.PinnedVersion == nil {
				continue
			}
			switch {
			case ag.CustomTemplate:
				a.infof("Skipped %s: the settings have a template for this agent.", clean(ag.Name))
			case oneVersion(ag.Name):
				if ag.TemplateReady {
					a.infof("Skipped %s: a new version comes with a new version of Sandpit.", clean(ag.Name))
				}
			case inUse(ag):
				names = append(names, ag.Name)
			}
		}
		if len(names) == 0 {
			return &cmdError{
				msg:  "no agent has a template on the host, so there is nothing to update",
				hint: "Name the agent, for example: sandpit agent update claude",
			}
		}
	} else if _, err := selectAgents(list, names); err != nil {
		return err
	}

	cancelled := false
	var done []string
	err = a.each(names, func(name string) error {
		if cancelled {
			return nil
		}
		if err := a.updateAgent(ctx, c, name, version); err != nil {
			if cancelled = ctx.Err() != nil; cancelled && len(names) > 1 {
				return nil
			}
			return err
		}
		done = append(done, name)
		return nil
	})
	if len(done) > 0 {
		// Ctrl-C can come between two agents. The updates before it are
		// complete, so the command shows them.
		if perr := a.showUpdated(context.WithoutCancel(ctx), c, list, done); perr != nil && err == nil {
			err = perr
		}
	}
	if cancelled && err == nil {
		return errUpdateCancelled
	}
	return err
}

// updateAgent updates one agent and waits for the end. Ctrl-C cancels the
// update on the daemon.
func (a *app) updateAgent(ctx context.Context, c *client.Client, name, version string) error {
	if ctx.Err() != nil {
		return errUpdateCancelled
	}
	sctx, cancel := startContext(ctx)
	op, err := c.UpdateAgent(sctx, name, version)
	cancel()
	if err != nil {
		return err
	}
	if op, err = a.waitCancel(ctx, c, op.Id, "update "+name, updateTexts); err != nil {
		return err
	}
	a.opWarnings(op)
	return nil
}

// showUpdated shows the result of the updates of the agents names. before
// is the state before the updates.
func (a *app) showUpdated(ctx context.Context, c *client.Client, before []api.AgentInfo, names []string) error {
	ctx, cancel := context.WithTimeout(ctx, updateListTimeout)
	defer cancel()
	now, err := a.listAgents(ctx, c, false)
	if err != nil {
		return err
	}
	list, err := selectAgents(now, names)
	if err != nil {
		return err
	}
	switch {
	case a.jsonOut():
		if err := a.printJSON(list); err != nil {
			return err
		}
	case a.quiet:
		return a.printAgents(list)
	default:
		for _, ag := range list {
			old := ""
			if i := slices.IndexFunc(before, func(b api.AgentInfo) bool { return b.Name == ag.Name }); i >= 0 {
				old = str(before[i].Version)
			}
			fmt.Fprintln(a.out, updatedText(ag, old))
		}
	}
	a.untestedHint(list)
	a.oldSandboxesHint(ctx, c, list)
	return nil
}

// updatedText is the result of the update of one agent. old is the version
// of a new sandbox before the update, or empty when it is not known.
func updatedText(ag api.AgentInfo, old string) string {
	s := fmt.Sprintf("New sandboxes get %s %s", clean(ag.Name), clean(str(ag.Version)))
	switch old {
	case "":
		s += "."
	case str(ag.Version):
		s += ", as before."
	default:
		s += fmt.Sprintf(" (before: %s).", clean(old))
	}
	if str(ag.VersionSetting) == config.VersionLatest {
		s += " Sandpit looks for a newer version each day, when you make a sandbox."
	}
	return s
}

// untestedHint names the versions that are not the pinned versions, and
// the command that selects the pinned version again.
func (a *app) untestedHint(list []api.AgentInfo) {
	var texts, names []string
	for _, ag := range list {
		if v := str(ag.Version); v != "" && v != str(ag.PinnedVersion) {
			texts = append(texts, clean(ag.Name)+" "+clean(v))
			names = append(names, clean(ag.Name))
		}
	}
	if len(names) == 0 {
		return
	}
	a.infof("The Sandpit project did not test %s. To use the tested version again, run: sandpit agent update %s --version %s",
		strings.Join(texts, ", "), strings.Join(names, " "), config.VersionPinned)
}

// oldSandboxesHint names the sandboxes that have another version of the
// agents of list, and tells how to make them again. It also names the
// official templates of these agents that have another version and that no
// sandbox uses. The hints are an extra, so an error of the daemon gives no
// hint.
func (a *app) oldSandboxesHint(ctx context.Context, c *client.Client, list []api.AgentInfo) {
	sandboxes, err := c.ListSandboxes(ctx, nil)
	if err != nil {
		return
	}
	tpls, err := c.ListTemplates(ctx)
	if err != nil {
		return
	}
	versions := map[string]string{}
	for _, t := range tpls {
		versions[normalRef(t.Ref)] = str(t.AgentVersion)
	}
	var keep, names, commands, unused []string
	for _, ag := range list {
		now := normalRef(str(ag.Template))
		if now == "" {
			continue
		}
		for _, sb := range sandboxes {
			ref := normalRef(sb.Template.Ref)
			if _, _, official := officialtemplates.ParseRef(ref); sb.Agent != ag.Name || !official || ref == now {
				continue
			}
			v := versions[ref]
			if v != "" && v == str(ag.Version) {
				continue
			}
			if v == "" {
				v = "of an older template"
			}
			keep = append(keep, fmt.Sprintf("%s (%s %s)", clean(sb.Name), clean(ag.Name), clean(v)))
			names = append(names, clean(sb.Name))
			if run := "sandpit run " + clean(ag.Name); !slices.Contains(commands, run) {
				commands = append(commands, run)
			}
		}
		for _, t := range tpls {
			ref := normalRef(t.Ref)
			// The template of the update can have another base image than
			// the settings select, so only the version tells that a
			// template is old.
			v := str(t.AgentVersion)
			if _, _, official := officialtemplates.ParseRef(ref); official && !t.InUse && str(t.Agent) == ag.Name && ref != now &&
				v != "" && str(ag.Version) != "" && v != str(ag.Version) {
				unused = append(unused, clean(t.Ref))
			}
		}
	}
	switch len(names) {
	case 0:
	case 1:
		a.infof("The sandbox %s keeps the version that it has. To change its version, save your work and make the sandbox again: sandpit rm %s, then %s in the same folder. The remove deletes the disk of the sandbox.",
			keep[0], names[0], commands[0])
	default:
		a.infof("These sandboxes keep the version that they have: %s. To change the version of a sandbox, save your work and make the sandbox again: sandpit rm NAME, then %s in the same folder. The remove deletes the disk of the sandbox.",
			strings.Join(keep, ", "), strings.Join(commands, " or "))
	}
	if len(unused) > 0 {
		a.infof("No sandbox uses these templates of other versions. To free disk space, run: sandpit template rm %s", strings.Join(unused, " "))
	}
}

// normalRef returns the full form of an image reference, or ref when it
// has no valid form.
func normalRef(ref string) string {
	if n, err := imageref.Normalise(strings.TrimSpace(ref)); err == nil {
		return n
	}
	return ref
}
