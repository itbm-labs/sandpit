package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// allFlag is the --all flag of a command that takes sandbox NAMEs: with it,
// the command works on each sandbox that it can change.
type allFlag bool

func (f *allFlag) register(cmd *cobra.Command, usage string) {
	cmd.Flags().BoolVarP((*bool)(f), "all", "a", false, usage)
}

// args checks the arguments of the command: one or more NAMEs, or --all.
func (f *allFlag) args(cmd *cobra.Command, args []string) error {
	switch {
	case bool(*f) && len(args) > 0:
		return usagef(cmd, "%s takes sandbox NAMEs or --all, not both", cmd.CommandPath())
	case !bool(*f) && len(args) == 0:
		return usagef(cmd, "%s takes one or more sandbox NAMEs, or --all", cmd.CommandPath())
	}
	return nil
}

// names returns the names of args, or with --all the names of the sandboxes
// in one of states, sorted. It does not return the helper sandboxes of
// local MCP servers: the daemon starts, stops and removes them.
func (f *allFlag) names(ctx context.Context, c *client.Client, args []string, states ...api.SandboxState) ([]string, error) {
	if !bool(*f) {
		return args, nil
	}
	list, err := c.ListSandboxes(ctx, nil)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, sb := range list {
		if sb.Helper == nil && slices.Contains(states, sb.State) {
			names = append(names, sb.Name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// noneLeft ends a command with --all that has no sandbox to work on.
func (a *app) noneLeft(text string) error {
	if a.jsonOut() {
		return a.printJSON([]api.Operation{})
	}
	a.infof("%s", text)
	return nil
}

// sandboxNames returns the names of list, sorted.
func sandboxNames(list []api.Sandbox) []string {
	names := make([]string, 0, len(list))
	for _, sb := range list {
		names = append(names, sb.Name)
	}
	slices.Sort(names)
	return names
}

// losses is what the remove of some sandboxes takes away. Each list is sorted
// by the names of the sandboxes, and safe for a terminal.
type losses struct {
	// running are the names of the sandboxes that run.
	running []string
	// changes is the number of the changes of review mode that are not
	// applied, for example "3 changes", or "changes" when a number can be too
	// small. review has the number for each sandbox, for example "web: 3".
	changes string
	review  []string
	// checkpoints is the number of the checkpoints that the user made, for
	// example "2 checkpoints". made has the number for each sandbox. Only
	// lossesWith sets them.
	checkpoints string
	made        []string
	// work is the work of the sandboxes in clone mode that is not on the host,
	// for example "api: 1 commit that is not on the host".
	work []string
	// clones are the names of the sandboxes in clone mode of an older daemon,
	// which does not tell their work.
	clones []string
	// gaps are the names of the sandboxes with conversations that the history
	// can miss.
	gaps []string
}

// lossesOf returns the losses for list.
func lossesOf(list []api.Sandbox) losses {
	list = slices.Clone(list)
	slices.SortFunc(list, func(x, y api.Sandbox) int { return strings.Compare(x.Name, y.Name) })
	var l losses
	pending, exact := 0, true
	for i := range list {
		sb := &list[i]
		name := clean(sb.Name)
		if sb.State == api.SandboxStateRunning {
			l.running = append(l.running, name)
		}
		if text := clonePruneText(sb); text != "" {
			l.work = append(l.work, text)
		} else if sb.Mode == api.Clone && (sb.Clone == nil || sb.Clone.Ready && sb.Clone.Unchecked == nil) {
			l.clones = append(l.clones, name)
		}
		if str(sb.HistoryGap) != "" {
			l.gaps = append(l.gaps, name)
		}
		r := sb.Review
		if r == nil || r.Pending == 0 && !isTrue(r.Unchecked) {
			continue
		}
		pending += r.Pending
		text := strconv.Itoa(r.Pending)
		if isTrue(r.Unchecked) {
			exact = false
			text += " or more"
			if r.Pending == 0 {
				text = "not checked"
			}
		}
		l.review = append(l.review, name+": "+text)
	}
	l.changes = "changes"
	if exact {
		l.changes = plural(pending, "change")
	}
	return l
}

// lossesWith returns the losses for list with the checkpoints that the user
// made: these are in no list of sandboxes.
func (a *app) lossesWith(ctx context.Context, c *client.Client, list []api.Sandbox) (losses, error) {
	l, total := lossesOf(list), 0
	for i := range list {
		n, err := envfile.UserCheckpoints(ctx, c, &list[i])
		if err != nil {
			return l, err
		}
		if n > 0 {
			total += n
			l.made = append(l.made, clean(list[i].Name)+": "+strconv.Itoa(n))
		}
	}
	slices.Sort(l.made)
	l.checkpoints = plural(total, "checkpoint")
	return l, nil
}

// before are the sentences about the conversations and about the work in clone
// mode that come before a question, or "".
func (l losses) before() string {
	s := ""
	if len(l.gaps) > 0 {
		s = "The history can miss conversations of " + strings.Join(l.gaps, ", ") + ". "
	}
	if len(l.work) > 0 {
		s += "These sandboxes in clone mode have work that is lost with their disks (" + strings.Join(l.work, "; ") + "). "
	}
	return s
}

// after are the sentences that come after a question, or "".
func (l losses) after() string {
	s := ""
	if len(l.clones) > 0 {
		s += " The commits of clone mode that you did not fetch are lost (" + strings.Join(l.clones, ", ") + ")."
	}
	if len(l.running) > 0 {
		s += " Running now: " + strings.Join(l.running, ", ") + "."
	}
	return s
}

// lose is the part of a question about the changes of review mode and the
// checkpoints, or "". lead comes before it.
func (l losses) lose(lead string) string {
	var lost []string
	if len(l.review) > 0 {
		lost = append(lost, l.changes+" of review mode that you did not apply ("+strings.Join(l.review, ", ")+")")
	}
	if len(l.made) > 0 {
		lost = append(lost, l.checkpoints+" that you made ("+strings.Join(l.made, ", ")+")")
	}
	if len(lost) == 0 {
		return ""
	}
	return lead + strings.Join(lost, " and ")
}

// removeQuestion returns the question before the remove of the sandboxes of
// list. what is their number, for example "3 stopped sandboxes". The
// question tells what goes: the names, the sandboxes that run, the changes
// of review mode that are not applied, the checkpoints that the user made, the
// work of clone mode that is not on the host, and the conversations that the
// history can miss.
func (a *app) removeQuestion(ctx context.Context, c *client.Client, what string, list []api.Sandbox) (string, error) {
	l, err := a.lossesWith(ctx, c, list)
	if err != nil {
		return "", err
	}
	disks := "their disks"
	if len(list) == 1 {
		disks = "its disk"
	}
	return l.before() + fmt.Sprintf("Remove %s and %s (%s)", what, disks, clean(strings.Join(sandboxNames(list), ", "))) + l.lose(", and lose ") + "?" + l.after(), nil
}

// cpuCount is the value of --cpus. Its errors tell what a user can give:
// the value 0.5 of other tools does not work here.
type cpuCount int

func (n *cpuCount) String() string { return strconv.Itoa(int(*n)) }

func (n *cpuCount) Type() string { return "int" }

func (n *cpuCount) Set(s string) error {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	switch {
	case errors.Is(err, strconv.ErrRange):
		return errors.New("the number is too large")
	case err != nil:
		return errors.New("a sandbox gets whole CPUs: use a number such as 1 or 2")
	case v < 0:
		return errors.New("--cpus must not be negative")
	}
	*n = cpuCount(v)
	return nil
}
