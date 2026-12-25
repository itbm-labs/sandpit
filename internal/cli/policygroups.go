package cli

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// groupsWidth is the width of the text of policy groups.
const groupsWidth = 78

func (a *app) policyGroupsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "groups [NAME...]",
		Short: "List the groups of hosts of common tools",
		Long: `Groups lists the groups of hosts that a group rule can allow, with their
hosts. With one or more names, it lists only these groups, with the web page
that names the hosts. A host with no port has the port 443.

To allow a group, use "sandpit policy allow group NAME".`,
		Example: `  sandpit policy groups
  sandpit policy groups playwright
  sandpit policy allow group playwright --sandbox claude-my-app`,
		ValidArgsFunction: completeGroups,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			all, err := c.PolicyGroups(cmd.Context())
			if noEndpoint(err) {
				return a.noGroupsError()
			}
			if err != nil {
				return err
			}
			list := all
			if len(args) > 0 {
				list = []api.PolicyGroup{}
				for _, n := range splitList(args) {
					i := slices.IndexFunc(all, func(g api.PolicyGroup) bool { return g.Name == strings.ToLower(n) })
					if i < 0 {
						return &sandpitError{msg: fmt.Sprintf("the daemon has no group %q", n), hint: "List the groups: " + a.sandpitCmd("policy groups")}
					}
					list = append(list, all[i])
				}
			}
			switch {
			case a.jsonOut():
				return a.printJSON(list)
			case a.quiet:
				for _, g := range list {
					fmt.Fprintln(a.out, clean(g.Name))
				}
				return nil
			}
			for i, g := range list {
				if i > 0 {
					fmt.Fprintln(a.out)
				}
				a.printGroup(g, len(args) > 0)
			}
			name := "NAME"
			if len(list) == 1 {
				name = clean(list[0].Name)
			}
			a.infof("\nTo allow a group, run: %s", a.sandpitCmd("policy allow group "+name))
			return nil
		},
	}
}

// printGroup writes one group. full adds the web page of the hosts.
func (a *app) printGroup(g api.PolicyGroup, full bool) {
	fmt.Fprintf(a.out, "%s: %s\n", clean(g.Name), oneLine(g.Description))
	var hosts []string
	for _, h := range g.Hosts {
		hosts = append(hosts, strings.TrimSuffix(h, ":443"))
	}
	if len(hosts) > 0 {
		fmt.Fprintln(a.out, wrapWords(oneLine(strings.Join(hosts, ", ")), "  ", groupsWidth))
	}
	for _, d := range deref(g.Downloads) {
		fmt.Fprintln(a.out, wrapWords(oneLine("Only downloads from "+strings.TrimSuffix(d.Host, ":443")+": "+strings.Join(d.Paths, ", ")), "  ", groupsWidth))
	}
	if n := str(g.Note); n != "" {
		fmt.Fprintln(a.out, wrapWords("Note: "+oneLine(n), "  ", groupsWidth))
	}
	if full {
		fmt.Fprintf(a.out, "  See: %s\n", oneLine(g.Docs))
	}
}

// groupNotes prints the notes of the groups of a new rule, for example that
// a host takes uploads. An error is not important: the rule is there.
func (a *app) groupNotes(cmd *cobra.Command, c *client.Client, names []string) {
	groups, err := c.PolicyGroups(cmd.Context())
	if err != nil {
		return
	}
	for _, g := range groups {
		if n := str(g.Note); n != "" && slices.Contains(names, g.Name) {
			a.infof("Note for %s: %s", clean(g.Name), oneLine(n))
		}
	}
	a.infof("To see the hosts, run: %s", a.sandpitCmd("policy groups "+strings.Join(names, " ")))
}

// noGroupsError is the error for a daemon that has no groups of hosts.
func (a *app) noGroupsError() error {
	return &sandpitError{msg: "the daemon has no groups of hosts, because it is older than this CLI",
		hint: "Update the daemon, or allow the hosts one by one: " + a.sandpitCmd("policy allow network HOST")}
}

// noEndpoint tells if err is the answer of a daemon that does not have the
// endpoint, because it is older than this CLI.
func noEndpoint(err error) bool {
	var e *client.Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented)
}

// completeGroups completes the names of the groups. It uses the groups of
// this CLI, so it needs no daemon.
func completeGroups(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	var out []string
	for _, g := range policy.Groups() {
		if !slices.Contains(args, g.Name) {
			out = append(out, g.Name+"\t"+g.Description)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}
