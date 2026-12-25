package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The package caches that sandboxes share: --cache and --cache-scope of a
// new sandbox, and sandpit cache.

// packageCacheList is the list of the package caches in texts.
const packageCacheList = "npm, pip, uv, go, cargo, maven or gradle"

// cacheFlags are the package caches of a new sandbox.
type cacheFlags struct {
	names []string
	scope string
}

func (f *cacheFlags) register(fs *pflag.FlagSet) {
	fs.StringSliceVar(&f.names, "cache", nil, "share the download cache of a package manager with the other sandboxes of the project: "+packageCacheList+" (repeatable; see sandpit cache)")
	fs.StringVar(&f.scope, "cache-scope", "", "sandboxes that share the caches of --cache: project (default) or all; with all, a sandbox of one project can change the packages of another project")
}

// fill sets the package caches of a create request.
func (f *cacheFlags) fill(cmd *cobra.Command, req *api.SandboxCreate) error {
	if len(f.names) == 0 {
		if f.scope != "" {
			return usagef(cmd, "--cache-scope needs --cache")
		}
		return nil
	}
	var names []api.PackageCacheName
	for _, s := range f.names {
		n := api.PackageCacheName(strings.TrimSpace(s))
		if !n.Valid() {
			return usagef(cmd, "unknown --cache %q: use %s", s, packageCacheList)
		}
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	req.Caches = &names
	if f.scope != "" {
		scope := api.PackageCacheScope(f.scope)
		if !scope.Valid() {
			return usagef(cmd, "unknown --cache-scope %q: use project or all", f.scope)
		}
		req.CacheScope = &scope
	}
	return nil
}

// completeCacheFlags adds the completions of the cache flags.
func completeCacheFlags(cmd *cobra.Command) {
	_ = cmd.RegisterFlagCompletionFunc("cache", cobra.FixedCompletions([]string{"npm", "pip", "uv", "go", "cargo", "maven", "gradle"}, cobra.ShellCompDirectiveNoFileComp))
	_ = cmd.RegisterFlagCompletionFunc("cache-scope", cobra.FixedCompletions([]string{"project", "all"}, cobra.ShellCompDirectiveNoFileComp))
}

// cachesText returns the "Package caches" row of inspect.
func cachesText(c *api.SandboxCaches) string {
	names := make([]string, 0, len(c.Names))
	for _, n := range c.Names {
		names = append(names, string(n))
	}
	text := strings.Join(names, ", ")
	if c.Scope == api.PackageCacheScopeAll {
		return text + " (shared with sandboxes of all projects)"
	}
	return fmt.Sprintf("%s (project %s)", text, str(c.Project))
}

func (a *app) cacheCmd() *cobra.Command {
	cmd := groupCmd("cache", "Manage the package caches that sandboxes share")
	cmd.Long = `A package cache keeps the packages that a package manager downloaded, so that
another sandbox does not download them again. A sandbox gets a cache only when
you create it with --cache:

  sandpit create claude --cache npm,go

By default, only the sandboxes of the same project share a cache: the same
workspace folder, or the same Git repository with its worktrees. With
--cache-scope all, the sandboxes of all your projects share one cache.

WARNING: a sandbox can write to its caches. A bad program in one sandbox can
change a package in the cache, and another sandbox can then run that package.
Use a cache only for sandboxes that you trust to the same degree. Use
--cache-scope all only when you trust each project that uses it.

Only one running sandbox at a time can use a cargo, maven or gradle cache.`
	cmd.AddCommand(a.cacheLsCmd(), a.cacheRmCmd(), a.cachePruneCmd())
	return cmd
}

func (a *app) cacheLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "List the package caches",
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListPackageCaches(cmd.Context())
			if err != nil {
				return a.cacheErr(err)
			}
			switch {
			case a.jsonOut():
				return a.printJSON(append([]api.PackageCache{}, list...))
			case a.quiet:
				for _, pc := range list {
					fmt.Fprintln(a.out, clean(pc.Id))
				}
				return nil
			}
			return a.cacheTable(list)
		},
	}
}

// cacheTable prints package caches.
func (a *app) cacheTable(list []api.PackageCache) error {
	t := newTable(a.out, "ID", "CACHE", "PROJECT", "SIZE", "SANDBOXES", "IN USE", "LAST USE")
	for _, pc := range list {
		project := str(pc.Project)
		if pc.Scope == api.PackageCacheScopeAll {
			project = "(all projects)"
		}
		t.row(clean(pc.Id), string(pc.Name), clean(project), cacheSize(pc), clean(strings.Join(pc.Sandboxes, ", ")), yesNo(pc.InUse), ago(pc.UsedAt))
	}
	return t.flush()
}

func cacheSize(pc api.PackageCache) string {
	if pc.SizeBytes == nil {
		return ""
	}
	return humanSize(*pc.SizeBytes)
}

func (a *app) cacheRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm ID...",
		Aliases: []string{"remove"},
		Short:   "Remove package caches and their files",
		Long: `Rm removes package caches and their files. Stop the sandbox first when it uses
the cache. A sandbox that has the cache gets an empty one at its next start.
Remove a cache when you think that a sandbox put a bad package in it.`,
		Example: `  sandpit cache rm npm-0123456789abcdef`,
		Args:    minArgs(1, "one or more cache IDs"),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			c, err := a.client()
			if err != nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
			defer cancel()
			list, _ := c.ListPackageCaches(ctx)
			var ids []string
			for _, pc := range list {
				if !slices.Contains(args, pc.Id) {
					ids = append(ids, clean(pc.Id))
				}
			}
			return ids, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(id string) error {
				if err := c.RemovePackageCache(cmd.Context(), id); err != nil {
					return a.cacheErr(err)
				}
				_, err := fmt.Fprintln(a.out, clean(id))
				return err
			})
		},
	}
}

func (a *app) cachePruneCmd() *cobra.Command {
	var all, dryRun, force bool
	var filters []string
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove the package caches that no sandbox has",
		Long: `Prune removes the package caches that no sandbox has. With --all, it also
removes the caches of stopped sandboxes. It never removes a cache that a
running sandbox uses. It asks first.

The filter until=TIME selects only the caches with a last use before TIME. TIME
is an age such as 24h or 7d, or a date such as 2026-05-01.`,
		Example: `  sandpit cache prune --dry-run
  sandpit cache prune --all --filter until=30d`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			before, err := cacheUntil(filters, time.Now())
			if err != nil {
				return usagef(cmd, "%s", err)
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListPackageCaches(cmd.Context())
			if err != nil {
				return a.cacheErr(err)
			}
			old := []api.PackageCache{}
			ids := map[string]api.PackageCache{}
			var names []string
			total := int64(0)
			for _, pc := range list {
				if pc.InUse || !all && len(pc.Sandboxes) > 0 || !before.IsZero() && !pc.UsedAt.Before(before) {
					continue
				}
				old = append(old, pc)
				ids[pc.Id] = pc
				names = append(names, pc.Id)
				if pc.SizeBytes != nil {
					total += *pc.SizeBytes
				}
			}
			if len(old) == 0 || dryRun {
				if a.jsonOut() {
					return a.printJSON(old)
				}
				if len(old) == 0 {
					a.infof("No package caches to remove.")
					return nil
				}
				a.infof("Prune would remove %s and free %s:", plural(len(old), "package cache"), humanSize(total))
				return a.cacheTable(old)
			}
			if !force {
				q := fmt.Sprintf("Remove %s (%s) and free %s?", plural(len(old), "package cache"), clean(strings.Join(names, ", ")), humanSize(total))
				if err := a.confirm(q, "sandpit cache prune -f"); err != nil {
					return err
				}
			}
			gone := []api.PackageCache{}
			freed := int64(0)
			err = a.each(names, func(id string) error {
				if err := c.RemovePackageCache(cmd.Context(), id); err != nil && !client.IsNotFound(err) {
					return err
				}
				gone = append(gone, ids[id])
				if n := ids[id].SizeBytes; n != nil {
					freed += *n
				}
				if a.jsonOut() {
					return nil
				}
				_, err := fmt.Fprintln(a.out, clean(id))
				return err
			})
			if a.jsonOut() {
				if jerr := a.printJSON(gone); err == nil {
					err = jerr
				}
				return err
			}
			a.infof("Removed %s and freed %s.", plural(len(gone), "package cache"), humanSize(freed))
			return err
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "also remove the caches of stopped sandboxes")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what prune would remove, and remove nothing")
	cmd.Flags().StringArrayVar(&filters, "filter", nil, "select caches: until=TIME (repeatable)")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	return cmd
}

// cacheUntil reads the filters of cache prune. It returns the earliest time
// of the filters until, or the zero time.
func cacheUntil(filters []string, now time.Time) (time.Time, error) {
	var out time.Time
	for _, f := range filters {
		k, v, ok := strings.Cut(f, "=")
		if !ok || k != "until" {
			return out, fmt.Errorf("unknown --filter %q: use until=TIME", f)
		}
		t, ok := timeBefore(v, now)
		if !ok {
			return out, fmt.Errorf("bad --filter %q: until needs an age such as 24h or 7d, or a date such as 2026-05-01", f)
		}
		if out.IsZero() || t.Before(out) {
			out = t
		}
	}
	return out, nil
}

// timeBefore reads an age before now, or a date.
func timeBefore(s string, now time.Time) (time.Time, bool) {
	if d, err := time.ParseDuration(s); err == nil {
		return now.Add(-d), d >= 0
	}
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if days, err := strconv.ParseUint(n, 10, 16); err == nil {
			return now.AddDate(0, 0, -int(days)), true
		}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, true
	}
	t, err := time.ParseInLocation(time.DateOnly, s, time.Local)
	return t, err == nil
}

// cacheErr explains the answer of an older daemon, which has no endpoints
// for package caches. It returns another error as it is.
func (a *app) cacheErr(err error) error { return a.oldDaemonErr(err, noCaches) }

// noCaches tells what an older daemon does not have.
const noCaches = "no package caches"

// createErr explains the answer of an older daemon to a create request with
// package caches: it does not know the fields of the request. It returns
// another error as it is.
func (a *app) createErr(err error, req api.SandboxCreate) error {
	var e *client.Error
	if req.Caches == nil || !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		return err
	}
	for _, field := range []string{"caches", "cache_scope"} {
		if strings.Contains(e.Message, fmt.Sprintf("unknown field %q", field)) {
			return a.oldDaemon(noCaches)
		}
	}
	return err
}

// clearCaches removes all package caches for sandpit reset. It returns the
// number of the caches that it removed. An older daemon has none.
func clearCaches(ctx context.Context, c *client.Client) (int, error) {
	list, err := c.ListPackageCaches(ctx)
	var e *client.Error
	if errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusNotImplemented) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, pc := range list {
		// A sandbox that reset could not remove can still use a cache.
		// The error of that sandbox tells what to do.
		if pc.InUse {
			continue
		}
		if err := c.RemovePackageCache(ctx, pc.Id); err != nil && !client.IsNotFound(err) {
			return n, err
		}
		n++
	}
	return n, nil
}

// kitVolumesPruneCmd removes the volumes of removed sandboxes.
func (a *app) kitVolumesPruneCmd() *cobra.Command {
	var dryRun, force bool
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove the volumes of sandboxes that you removed",
		Long: `Prune removes each volume of a kit, and its data, when no sandbox has the name
that the volume belongs to. It asks first.

A volume stays after its sandbox is removed, so that a new sandbox with the
same name and kit gets the data again. After prune, that data is lost.`,
		Example: `  sandpit kit volumes prune --dry-run`,
		Args:    noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			list, err := c.ListVolumes(ctx, nil)
			if err != nil {
				return err
			}
			// Read the sandboxes after the volumes: the volume of a new
			// sandbox then has its sandbox in the list.
			have, err := sandboxNames(ctx, c)
			if err != nil {
				return err
			}
			old := []api.Volume{}
			total := int64(0)
			for _, v := range list {
				if v.InUse || v.Storage != api.VolumeStorageBlock || have[v.Sandbox] {
					continue
				}
				old = append(old, v)
				if v.UsedBytes != nil {
					total += *v.UsedBytes
				}
			}
			if len(old) == 0 || dryRun {
				if a.jsonOut() {
					return a.printJSON(old)
				}
				if len(old) == 0 {
					a.infof("No volumes of removed sandboxes.")
					return nil
				}
				a.infof("Prune would remove %s and free %s:", plural(len(old), "volume"), humanSize(total))
				t := newTable(a.out, "NAME", "SANDBOX", "PATH", "USED")
				for _, v := range old {
					used := ""
					if v.UsedBytes != nil {
						used = humanSize(*v.UsedBytes)
					}
					t.row(kitCell(v.Name), kitCell(v.Sandbox), kitCell(v.Path), used)
				}
				return t.flush()
			}
			if !force {
				var of []string
				for _, v := range old {
					if !slices.Contains(of, v.Sandbox) {
						of = append(of, v.Sandbox)
					}
				}
				q := fmt.Sprintf("Remove %s of removed sandboxes (%s) and free %s? The data is lost.", plural(len(old), "volume"), clean(strings.Join(of, ", ")), humanSize(total))
				if err := a.confirm(q, "sandpit kit volumes prune -f"); err != nil {
					return err
				}
			}
			// The question can take long. Look again for a new sandbox with
			// the name of a volume.
			if have, err = sandboxNames(ctx, c); err != nil {
				return err
			}
			gone := []api.Volume{}
			byKey := map[string]api.Volume{}
			var keys []string
			for _, v := range old {
				k := v.Sandbox + "/" + v.Name
				if !have[v.Sandbox] {
					byKey[k], keys = v, append(keys, k)
				}
			}
			err = a.each(keys, func(k string) error {
				v := byKey[k]
				if err := c.RemoveVolume(ctx, v.Name, &api.RemoveVolumeParams{Sandbox: &v.Sandbox}); err != nil && !client.IsNotFound(err) {
					return err
				}
				gone = append(gone, v)
				if a.jsonOut() {
					return nil
				}
				_, err := fmt.Fprintln(a.out, clean(k))
				return err
			})
			if a.jsonOut() {
				if jerr := a.printJSON(gone); err == nil {
					err = jerr
				}
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what prune would remove, and remove nothing")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	return cmd
}

// sandboxNames returns the names of all sandboxes.
func sandboxNames(ctx context.Context, c *client.Client) (map[string]bool, error) {
	list, err := c.ListSandboxes(ctx, nil)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, sb := range list {
		out[sb.Name] = true
	}
	return out, nil
}
