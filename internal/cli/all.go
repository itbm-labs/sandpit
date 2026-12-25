package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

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

// removeQuestion returns the question before the remove of the sandboxes of
// list. what is their number, for example "3 stopped sandboxes". The
// question tells what goes: the names, the sandboxes that run, the changes
// of review mode that are not applied, and the commits of clone mode.
func removeQuestion(what string, list []api.Sandbox) string {
	list = slices.Clone(list)
	slices.SortFunc(list, func(x, y api.Sandbox) int { return strings.Compare(x.Name, y.Name) })
	var running, clones, changes []string
	pending := 0
	for _, sb := range list {
		if sb.State == api.SandboxStateRunning {
			running = append(running, sb.Name)
		}
		if sb.Mode == api.Clone {
			clones = append(clones, sb.Name)
		}
		if sb.Review != nil && sb.Review.Pending > 0 {
			pending += sb.Review.Pending
			changes = append(changes, fmt.Sprintf("%s: %d", sb.Name, sb.Review.Pending))
		}
	}
	join := func(l []string) string { return clean(strings.Join(l, ", ")) }
	disks := "their disks"
	if len(list) == 1 {
		disks = "its disk"
	}
	q := fmt.Sprintf("Remove %s and %s (%s)", what, disks, join(sandboxNames(list)))
	if len(changes) > 0 {
		q += fmt.Sprintf(", and lose %s of review mode that you did not apply (%s)", plural(pending, "change"), join(changes))
	}
	q += "?"
	if len(clones) > 0 {
		q += fmt.Sprintf(" The commits of clone mode that you did not fetch are lost (%s).", join(clones))
	}
	if len(running) > 0 {
		q += fmt.Sprintf(" Running now: %s.", join(running))
	}
	return q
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
