package cli

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func (a *app) pruneCmd() *cobra.Command {
	var (
		force, dryRun bool
		filter        pruneFilter
	)
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove all stopped sandboxes",
		Long: `Prune removes all stopped sandboxes, their disks and their checkpoints. It asks
first. The question gives the checkpoints that you made, the changes of review
mode that are not applied, and the work in clone mode that is not on the host:
commits, files that are not committed and Git stash entries. This work is lost
with the disks. The numbers of the changes and of the work come from the last
check of each sandbox. The question also names the sandboxes whose
conversations are perhaps not in the history (sandpit history). To copy them,
start such a sandbox and stop it again.

--filter selects the sandboxes. You can give it more than one time, and a
sandbox must then agree with all filters:

  until=TIME      the sandboxes that nobody used since TIME. TIME is an age such
                  as 24h or 7d, or a date such as 2026-05-01 or
                  2026-05-01T12:00:00Z. For a sandbox that never ran, the time of
                  its create counts.
  label=KEY       the sandboxes with this label
  label=KEY=VALUE the sandboxes with this value of the label

--dry-run shows what prune removes, and removes nothing.

Prune does not remove templates and package caches. See sandpit template prune
and sandpit cache prune.`,
		Example: `  sandpit prune
  sandpit prune --dry-run
  sandpit prune --filter until=7d`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListSandboxes(cmd.Context(), nil)
			if err != nil {
				return err
			}
			list = slices.DeleteFunc(list, func(sb api.Sandbox) bool { return sb.State != api.SandboxStateStopped || !filter.labelsMatch(sb) })
			if !filter.until.IsZero() {
				// An older daemon does not tell when a sandbox was used.
				// The time of the create is not enough: somebody can use an
				// old sandbox each day.
				if slices.ContainsFunc(list, func(sb api.Sandbox) bool { return sb.RestartPolicy == nil }) {
					return a.oldDaemon("tell when a sandbox was used, so --filter until does not work")
				}
				list = slices.DeleteFunc(list, func(sb api.Sandbox) bool { return !lastUse(sb).Before(filter.until) })
			}
			slices.SortFunc(list, func(x, y api.Sandbox) int { return strings.Compare(x.Name, y.Name) })
			if dryRun {
				return a.printPruned(list)
			}
			if len(list) == 0 {
				if filter.text != nil {
					return a.noneLeft("No stopped sandboxes that agree with the filter.")
				}
				return a.noneLeft("No stopped sandboxes.")
			}
			if !force {
				argv := []string{"sandpit", "prune", "-f"}
				for _, f := range filter.text {
					argv = append(argv, "--filter", f)
				}
				q, err := a.removeQuestion(cmd.Context(), c, plural(len(list), "stopped sandbox"), list)
				if err != nil {
					return err
				}
				if err := a.confirm(q, quoteArgs(argv)); err != nil {
					return err
				}
			}
			names := sandboxNames(list)
			a.working("Removing", names)
			var gone []*api.Sandbox
			err = a.eachOperation(names, func(name string) (*api.Operation, error) {
				return a.removeSandbox(cmd.Context(), c, name, false, c.RemoveSandbox)
			}, func(name string, op *api.Operation) {
				_ = a.historyAfterRemove(cmd.Context(), c, str(op.Target), name, false)
				if i := slices.IndexFunc(list, func(sb api.Sandbox) bool { return sb.Name == name }); i >= 0 {
					gone = append(gone, &list[i])
				}
			})
			a.worktreeNotes(cmd.Context(), c, gone)
			return err
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what prune removes, and remove nothing")
	cmd.Flags().Var(&filter, "filter", "remove only the sandboxes that agree: until=TIME, label=KEY or label=KEY=VALUE")
	_ = cmd.RegisterFlagCompletionFunc("filter", cobra.FixedCompletions([]string{"until=", "label="}, cobra.ShellCompDirectiveNoFileComp|cobra.ShellCompDirectiveNoSpace))
	return cmd
}

// lastUse returns the last use of a sandbox, or the time of its create when
// it never ran.
func lastUse(sb api.Sandbox) time.Time {
	if sb.LastUsedAt != nil {
		return *sb.LastUsedAt
	}
	return sb.CreatedAt
}

// printPruned prints the sandboxes that prune removes.
func (a *app) printPruned(list []api.Sandbox) error {
	switch {
	case a.jsonOut():
		return a.printJSON(list)
	case a.quiet:
		for _, sb := range list {
			if _, err := fmt.Fprintln(a.out, clean(sb.Name)); err != nil {
				return err
			}
		}
		return nil
	case len(list) == 0:
		a.infof("Prune removes nothing: there is no stopped sandbox that agrees.")
		return nil
	}
	t := newTable(a.out, "NAME", "AGENT", "LAST USED", "DISK", "CHANGES")
	total := int64(0)
	for _, sb := range list {
		total += val(sb.DiskUsageBytes)
		t.row(sb.Name, sb.Agent, ago(lastUse(sb)), usedOf(sb.DiskUsageBytes, nil), cmp.Or(changesCell(&sb), "-"))
	}
	if err := t.flush(); err != nil {
		return err
	}
	a.infof("Prune removes %s and frees %s. This was a dry run: nothing is removed.", plural(len(list), "sandbox"), humanSize(total))
	return nil
}

// pruneFilter is the value of --filter of prune.
type pruneFilter struct {
	text   []string
	until  time.Time
	labels [][2]string
	// exact tells for each label if its value counts.
	exact []bool
}

func (f *pruneFilter) String() string { return strings.Join(f.text, ",") }

func (f *pruneFilter) Type() string { return "filter" }

func (f *pruneFilter) Set(s string) error {
	key, v, ok := strings.Cut(s, "=")
	if !ok || v == "" {
		return errors.New("use until=TIME, label=KEY or label=KEY=VALUE")
	}
	switch key {
	case "until":
		t, err := parseUntil(v, time.Now())
		if err != nil {
			return err
		}
		// With two times, both must agree: the earlier one counts.
		if f.until.IsZero() || t.Before(f.until) {
			f.until = t
		}
	case "label":
		k, v, exact := strings.Cut(v, "=")
		f.labels, f.exact = append(f.labels, [2]string{k, v}), append(f.exact, exact)
	default:
		return fmt.Errorf("unknown filter %q: use until or label", key)
	}
	f.text = append(f.text, s)
	return nil
}

func (f *pruneFilter) labelsMatch(sb api.Sandbox) bool {
	for i, l := range f.labels {
		v, ok := val(sb.Labels)[l[0]]
		if !ok || f.exact[i] && v != l[1] {
			return false
		}
	}
	return true
}

// parseUntil reads the time of the filter until: an age before now, for
// example "24h" or "7d", or a date.
func parseUntil(s string, now time.Time) (time.Time, error) {
	bad := errors.New("until needs an age such as 24h or 7d, or a date such as 2026-05-01")
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return time.Time{}, bad
		}
		return now.Add(-d), nil
	}
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if days, err := strconv.ParseUint(n, 10, 16); err == nil {
			return now.AddDate(0, 0, -int(days)), nil
		}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05", time.DateTime, time.DateOnly} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, bad
}

func (a *app) templatePruneCmd() *cobra.Command {
	var all, dryRun, force bool
	cmd := &cobra.Command{
		Use:   "prune",
		Short: "Remove templates and files that no sandbox uses",
		Long: `Prune frees the disk space of templates. It removes:

  - the files that a pull left when it stopped
  - the templates that lost their reference, because a newer image has it now
  - with --all, also each other template that no sandbox uses

It asks first when it removes templates. The next sandbox that needs a removed
template downloads it again.

A template of the build cache stays, because the builder sandboxes use it.
Remove the build cache first with sandpit template cache prune.

Prune does not remove kits. See sandpit kit rm.`,
		Example: `  sandpit template prune
  sandpit template prune --all --dry-run`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			res, err := c.PruneTemplates(cmd.Context(), all, true)
			if client.IsUnknownCall(err) {
				return a.oldDaemon("prune templates")
			}
			if err != nil {
				return err
			}
			if dryRun {
				return a.printTemplatePrune(res, true)
			}
			if res.FreedBytes == 0 && len(res.Templates) == 0 {
				return a.printTemplatePrune(res, false)
			}
			if !force && len(res.Templates) > 0 {
				var refs []string
				for _, t := range res.Templates {
					refs = append(refs, templateName(t))
				}
				q := fmt.Sprintf("Remove %s that no sandbox uses (%s)? This frees %s.", plural(len(refs), "template"), clean(strings.Join(refs, ", ")), humanSize(res.FreedBytes))
				command := "sandpit template prune -f"
				if all {
					command += " --all"
				}
				if err := a.confirm(q, command); err != nil {
					return err
				}
			}
			if res, err = c.PruneTemplates(cmd.Context(), all, false); err != nil {
				return err
			}
			return a.printTemplatePrune(res, false)
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "also remove the templates that have a reference, when no sandbox uses them")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show what prune removes, and remove nothing")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "do not ask for a confirmation")
	return cmd
}

// templateName returns the reference of a template, or its ID when it lost
// its reference.
func templateName(t api.Template) string {
	if t.Ref == "" {
		return t.Id
	}
	return t.Ref
}

func (a *app) printTemplatePrune(res *api.TemplatePruneResult, dryRun bool) error {
	if a.jsonOut() {
		return a.printJSON(res)
	}
	for _, t := range res.Templates {
		if _, err := fmt.Fprintln(a.out, clean(templateName(t))); err != nil {
			return err
		}
	}
	switch {
	case res.FreedBytes == 0 && len(res.Templates) == 0:
		a.infof("There is nothing to remove. To see the disk use, run: sandpit df --verbose")
	case dryRun:
		a.infof("Prune removes %s and %s of files that no template uses. This frees %s. This was a dry run: nothing is removed.",
			plural(len(res.Templates), "template"), humanSize(res.LeftoverBytes), humanSize(res.FreedBytes))
	default:
		a.infof("Removed %s. This freed %s.", plural(len(res.Templates), "template"), humanSize(res.FreedBytes))
	}
	return nil
}

func (a *app) dfCmd() *cobra.Command {
	var verbose bool
	cmd := &cobra.Command{
		Use:   "df",
		Short: "Show the disk usage of templates, sandboxes, checkpoints and caches",
		Long: `Df shows the disk space that Sandpit uses on the host.

--verbose also shows each template, the volumes of kits, and the state, the disk
limit and the last use of each sandbox. It helps to find what you can remove:

  sandpit prune                 the stopped sandboxes
  sandpit template prune        the files of pulls that stopped
  sandpit template prune --all  the templates that no sandbox uses
  sandpit template cache prune  the build cache
  sandpit cache prune           the package caches that no sandbox has
  sandpit checkpoint rm         a checkpoint of a sandbox
  sandpit task rm               a task, its results and its sandboxes
  sandpit kit volumes prune     the volumes of sandboxes that you removed`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			du, err := c.DiskUsage(cmd.Context())
			if err != nil {
				return err
			}
			if a.jsonOut() {
				return a.printJSON(du)
			}
			return a.printDiskUsage(du, verbose)
		},
	}
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "show each template and volume, and details of the sandboxes")
	return cmd
}

func (a *app) printDiskUsage(du *api.DiskUsage, verbose bool) error {
	slices.SortFunc(du.Sandboxes, func(x, y api.SandboxUsage) int { return strings.Compare(x.Name, y.Name) })
	cols := []string{"TYPE", "NAME", "SIZE"}
	if verbose {
		cols = append(cols, "DETAILS")
	}
	t := newTable(a.out, cols...)
	row := func(typ, name string, size int64, details string) {
		if verbose {
			t.row(typ, name, humanSize(size), details)
		} else {
			t.row(typ, name, humanSize(size))
		}
	}
	leftover, unused := val(du.LeftoverBytes), int64(0)
	templates := val(du.Templates)
	slices.SortFunc(templates, func(x, y api.Template) int { return strings.Compare(x.Ref, y.Ref) })
	layers := du.TemplatesBytes - leftover
	for _, tpl := range templates {
		// The space that a removal of this template frees.
		disk, shared := tpl.Space()
		n := disk - shared
		layers -= n
		details := "in use"
		if !tpl.InUse {
			details, unused = "no sandbox uses it", unused+n
		}
		if verbose {
			row("template", templateName(tpl), n, details)
		}
	}
	if verbose && du.Templates != nil {
		if du.LeftoverBytes == nil {
			row("layers", "", max(layers, 0), "the shared layers of the templates, the kits, and the files of a pull that runs")
		} else {
			row("layers", "", max(layers, 0), "the shared layers of the templates, and the kits")
			row("leftovers", "", leftover, "the files of pulls that stopped")
		}
	} else {
		row("templates", "", du.TemplatesBytes, "")
	}
	for _, s := range du.Sandboxes {
		var details []string
		if s.State != nil {
			details = append(details, string(*s.State))
		}
		if s.LastUsedAt != nil {
			details = append(details, "last used "+ago(*s.LastUsedAt))
		}
		if s.LimitBytes != nil {
			details = append(details, "limit "+humanSize(*s.LimitBytes))
		}
		row("sandbox", s.Name, s.Bytes, strings.Join(details, ", "))
		if n := val(s.CheckpointBytes); n > 0 {
			row("checkpoints", s.Name, n, "")
		}
	}
	volumes := int64(0)
	for _, v := range val(du.Volumes) {
		volumes += v.Bytes
		if verbose {
			row("volume", v.Name, v.Bytes, "of the sandbox "+v.Sandbox)
		}
	}
	if !verbose && volumes > 0 {
		row("volumes", "", volumes, "")
	}
	if n := val(du.PackageCacheBytes); n > 0 {
		row("package caches", "", n, "the caches of --cache that sandboxes share")
	}
	if n := val(du.TaskBytes); n > 0 {
		row("tasks", "", n, "the logs and the results of sandpit task run")
	}
	if du.MirrorBytes != nil {
		row("mirror", "", *du.MirrorBytes, "the cache of the registry mirror")
	}
	if n := val(du.BuildCacheBytes); n > 0 {
		row("build cache", "", n, "the builder sandboxes of template build and kit build")
	}
	row("total", "", du.TotalBytes, "")
	if err := t.flush(); err != nil {
		return err
	}
	if leftover > 0 {
		a.infof("%s are files of pulls that stopped. To remove them, run: sandpit template prune", humanSize(leftover))
	}
	if unused > 0 {
		a.infof("%s are templates that no sandbox uses. To remove them, run: sandpit template prune --all", humanSize(unused))
	}
	return nil
}
