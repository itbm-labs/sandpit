package cli

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/nearest"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The name of the agent and the flags of the agent on the command line of run
// and create.

// agentNames returns the names of the agents that this version supports.
func agentNames() []string {
	var out []string
	for _, ag := range agents.Builtin() {
		if ag.Available() {
			out = append(out, ag.Name)
		}
	}
	return out
}

// agentName returns the name of an agent for a word that differs from it only
// in capital letters, else the word.
func agentName(word string) string {
	if low := strings.ToLower(word); slices.Contains(agentNames(), low) {
		return low
	}
	return word
}

// checkAgent refuses an agent that does not exist, before the CLI asks for a
// login. A daemon of another version can know more agents, so it decides
// itself.
func (a *app) checkAgent(ctx context.Context, c *client.Client, cmd *cobra.Command, agent string) error {
	if _, ok := agents.Lookup(agent); ok {
		return nil
	}
	info, err := a.knownDaemon(ctx, c)
	if err != nil {
		return err
	}
	if info.Version != version.Version {
		return nil
	}
	names := agentNames()
	// The agent files of the user.
	if list, err := c.ListAgents(ctx, false); err == nil {
		names = names[:0]
		for _, ag := range list {
			names = append(names, oneLine(ag.Name))
		}
		if slices.Contains(names, agent) {
			return nil
		}
	}
	hint := ""
	if near := nearest.Matches(agent, names); len(near) > 0 {
		hint = "Did you mean " + strings.Join(near, " or ") + "? "
	} else if a.isLocalFolder(agent) {
		hint = "To use the folder " + truncate(oneLine(agent), 80) + ", name the agent first: " + cmd.CommandPath() + " claude " + shellquote.Word(truncate(agent, 80)) + ". "
	}
	return &sandpitError{msg: "unknown agent " + quoted(agent), hint: hint + "The agents are: " + strings.Join(names, ", ") + "."}
}

// isLocalFolder tells if name is a folder in the current folder.
func (a *app) isLocalFolder(name string) bool {
	wd, err := a.d.Getwd()
	if err != nil || a.remote() {
		return false
	}
	fi, err := a.probes.stat(filepath.Join(wd, name))
	return err == nil && fi.IsDir()
}

// quoted returns a word of the command line for a message.
func quoted(s string) string { return "\"" + truncate(oneLine(s), 64) + "\"" }

// secretFlag matches the name of a flag whose value can be a secret.
var secretFlag = regexp.MustCompile(`(?i)key|token|secret|pass|auth|credential`)

// nearFlagHint returns a question with the flags of cmd that an unknown long
// flag probably means, or "".
func nearFlagHint(cmd *cobra.Command, err error) string {
	var unknown *pflag.NotExistError
	if !errors.As(err, &unknown) || unknown.GetSpecifiedShortnames() != "" {
		return ""
	}
	var names []string
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if !f.Hidden {
			names = append(names, f.Name)
		}
	})
	found := nearest.Matches(unknown.GetSpecifiedName(), names)
	if len(found) == 0 {
		return ""
	}
	return "Did you mean --" + strings.Join(found, " or --") + "?"
}

// agentFlagHint returns the hint for a flag that run or create does not have.
// Such a flag is often a flag of the agent, which must come after "--". The
// hint shows only that flag: other words of the command line can hold
// secrets.
func (a *app) agentFlagHint(cmd *cobra.Command, err error) string {
	var unknown *pflag.NotExistError
	if !errors.As(err, &unknown) || !strings.Contains(cmd.Use, "AGENT_ARGS") {
		return ""
	}
	flag := "--" + unknown.GetSpecifiedName()
	if short := unknown.GetSpecifiedShortnames(); short != "" {
		flag = "-" + short
	}
	line := cmd.CommandPath()
	i := slices.IndexFunc(a.args, func(w string) bool { return w == flag || strings.HasPrefix(w, flag+"=") })
	if i < 0 {
		return ""
	}
	for _, w := range a.args[:i] {
		if n := agentName(w); slices.Contains(agentNames(), n) {
			line += " " + n
			break
		}
	}
	line += " -- "
	switch value := a.args[i][len(flag):]; {
	case secretFlag.MatchString(flag):
		line += flag + " ..."
	case value != "":
		line += shellquote.Word(flag + value)
	case i+1 < len(a.args) && !strings.HasPrefix(a.args[i+1], "-"):
		line += shellquote.Word(flag) + " " + shellquote.Word(a.args[i+1])
	default:
		line += shellquote.Word(flag)
	}
	if len(line) > maxShownArgs {
		line = truncate(line, maxShownArgs)
	}
	return "If " + truncate(flag, 40) + " is a flag of the agent, put it after --: " + oneLine(line) + "."
}
