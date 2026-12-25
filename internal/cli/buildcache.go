package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The build cache of template build and kit build: the builder sandboxes
// that the daemon keeps (see builderBox).

// buildTarget is the form of a build stage: its name or its number.
var buildTarget = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// platformFrom finds the platform of a FROM instruction.
var platformFrom = regexp.MustCompile(`(?im)^[ \t]*FROM[ \t]+--platform=(\S+)`)

// maxDockerfile limits the Dockerfile that hasPlatform reads.
const maxDockerfile = 4 << 20

// hasPlatform tells if a FROM instruction of the Dockerfile names a
// platform. The template store has only images for the platform of the
// host, so such a build must get its images from the registries. The
// variables BUILDPLATFORM and TARGETPLATFORM are the platform of the host.
func hasPlatform(file string) bool {
	b, err := readSmallFile(file, maxDockerfile)
	if err != nil {
		return true
	}
	for _, m := range platformFrom.FindAllSubmatch(b, -1) {
		switch strings.Trim(string(m[1]), `"'`) {
		case "$BUILDPLATFORM", "${BUILDPLATFORM}", "$TARGETPLATFORM", "${TARGETPLATFORM}":
		default:
			return true
		}
	}
	return false
}

func (a *app) templateCacheCmd() *cobra.Command {
	cmd := groupCmd("cache", "Show and remove the build cache")
	cmd.Long = `The daemon keeps the builder sandboxes of template build and kit build with
their build cache, so that the next build is faster. A kept builder sandbox
is stopped between two builds. templates.build_cache_size in the settings
limits the size of the build cache, and 0 turns it off. sandpit df shows the
size.`
	cmd.AddCommand(a.templateCacheLsCmd(), a.templateCachePruneCmd())
	return cmd
}

func (a *app) templateCacheLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the builder sandboxes that keep a build cache",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := listBuilders(cmd.Context(), c)
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(list)
			case a.quiet:
				for _, sb := range list {
					fmt.Fprintln(a.out, clean(sb.Name))
				}
				return nil
			}
			t := newTable(a.out, "NAME", "CACHE", "TEMPLATE", "BACKEND", "IN USE", "LAST USED")
			for _, sb := range list {
				use, used := "no", ""
				if sb.Builder.InUse {
					use = "yes"
				}
				if sb.Builder.UsedAt != nil {
					used = ago(*sb.Builder.UsedAt)
				}
				t.row(sb.Name, str(sb.Builder.Cache), sb.Template.Ref, sb.Backend, use, used)
			}
			return t.flush()
		},
	}
}

// listBuilders returns the builder sandboxes, sorted by name. A daemon of an
// earlier version has none.
func listBuilders(ctx context.Context, c *client.Client) ([]api.Sandbox, error) {
	list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Helpers: ptr(true)})
	if err != nil {
		return nil, err
	}
	out := []api.Sandbox{}
	for _, sb := range list {
		if sb.Builder != nil {
			out = append(out, sb)
		}
	}
	slices.SortFunc(out, func(x, y api.Sandbox) int { return strings.Compare(x.Name, y.Name) })
	return out, nil
}

func (a *app) templateCachePruneCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "prune",
		Short: "Remove the build cache",
		Long: `Prune removes the builder sandboxes that keep a build cache. It does not
remove a builder sandbox that a build uses now. The next build starts with
an empty cache. Templates and kits stay.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			res, err := c.ClearBuildCache(cmd.Context())
			if noSuchCall(err) {
				return oldDaemonError("a build cache")
			}
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(res)
			}
			if a.quiet {
				return nil
			}
			fmt.Fprintf(a.out, "Removed the build cache (%s).\n", humanSize(res.FreedBytes))
			if res.InUse > 0 {
				a.infof("A build uses %d of the builder sandboxes. Run the command again after the build.", res.InUse)
			}
			return nil
		},
	}
}

// noSuchCall tells if err is the answer of a daemon of an earlier version
// that does not have the call. An object that does not exist also gives
// HTTP 404, so the message makes the difference.
func noSuchCall(err error) bool {
	var e *client.Error
	if !errors.As(err, &e) {
		return false
	}
	return e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented || e.Code == client.CodeNotImplemented ||
		e.Status == http.StatusNotFound && (e.Code != client.CodeNotFound || strings.HasPrefix(e.Message, "no API endpoint "))
}

// oldDaemonError is the error of a command that the daemon does not have.
func oldDaemonError(what string) error {
	return &sandpitError{msg: "the daemon does not have " + what, hint: "The daemon is older than this CLI. Install the same version of the two, then restart the daemon."}
}
