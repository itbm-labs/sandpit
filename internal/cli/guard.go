package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

const (
	// maxGuardNotes limits the alerts that one command prints.
	maxGuardNotes = 5
	// guardFound is the action of an alert for a change that is still there.
	guardFound = "found"
	hostFile   = "host-file"
)

// guardHintTimeout limits the check of the guards after an agent session. A
// test changes it.
var guardHintTimeout = 20 * time.Second

func (a *app) guardCmd() *cobra.Command {
	cmd := groupCmd("guard", "See and undo changes that can run code on the host")
	cmd.Long = `Some files of a workspace run programs on the host: the Git hooks, some values
in the Git config, and files such as .vscode/tasks.json, .envrc and the
install scripts of package.json. An agent can write them. Sandpit tells you
at the end of a session, and keeps an alert until you close it.

  - Git hooks: Sandpit removes a hook that is new, and restores one that
    changed. It cannot know if you or the agent wrote the hook, so it always
    keeps a copy. For example, "pre-commit install" on the host while a
    sandbox runs needs "sandpit guard restore ID" after it.
  - Git config: Sandpit does the same for a value that runs a program, for
    example core.fsmonitor and core.hooksPath. With the setting
    guard.revert_git_config set to false, it only tells you.
  - Other files: Sandpit does not change them. It compares them with the
    start of the session, and tells you what changed.

The copies stay when you remove the sandbox.`
	cmd.AddCommand(a.guardLsCmd(), a.guardShowCmd(), a.guardRestoreCmd(), a.guardAcceptCmd(), a.guardRmCmd())
	return cmd
}

func (a *app) guardLsCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:     "ls [SANDBOX]",
		Aliases: []string{"list"},
		Short:   "List the alerts of the guards",
		Long: `List shows the open alerts, the newest first. Use -a to show also the alerts
that you accepted or restored. Sandpit deletes these after 30 days. SANDBOX
can be the name of a sandbox that you removed.

The column ACTION tells what Sandpit did:

  - removed: it removed a new hook or value.
  - restored: it wrote the earlier hook or value again.
  - lost: it removed a changed hook, and had no copy of the earlier hook.
  - moved: it moved the file away in the Git directory.
  - found: it did not change the file.
  - failed: it could not check the file. Do not run Git there.
  - replaced: you restored an alert, and this is the file that was there.`,
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			name := ""
			if len(args) == 1 {
				name = args[0]
			}
			list, err := c.GuardAlerts(cmd.Context(), name, all)
			if err != nil {
				return guardErr(err)
			}
			switch {
			case a.jsonOut():
				return a.printJSON(list)
			case a.quiet:
				for _, al := range list {
					fmt.Fprintln(a.out, clean(al.Id))
				}
				return nil
			case len(list) == 0:
				a.infof("There is no alert.")
				return nil
			}
			head := []string{"ID", "SANDBOX", "ACTION", "WHAT", "LAST"}
			if all {
				head = append(head, "STATE")
			}
			t := newTable(a.out, head...)
			for i := range list {
				al := &list[i]
				row := []string{al.Id, al.Sandbox, al.Action, guardWhat(al), ago(al.LastAt)}
				if all {
					row = append(row, al.State)
				}
				t.row(row...)
			}
			return t.flush()
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "show also the alerts that you accepted or restored")
	return cmd
}

func (a *app) guardShowCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "show ID...",
		Short: "Show alerts with their changes",
		Long: `Show prints an alert and its change. For a file that is still there, the
change is the difference from the start of the session. For a hook or a value
that Sandpit removed, it is the removed text. The text comes from the
sandbox, so show writes control characters as escape sequences.`,
		Args:              minArgs(1, "one or more alert IDs"),
		ValidArgsFunction: a.completeGuardAlerts,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list := []api.GuardChange{}
			err = a.each(args, func(id string) error {
				ch, err := c.GuardChange(cmd.Context(), id)
				if err != nil {
					return guardErr(err)
				}
				list = append(list, *ch)
				return nil
			})
			if a.jsonOut() {
				if perr := a.printJSON(list); perr != nil {
					return perr
				}
				return err
			}
			for i := range list {
				if i > 0 {
					fmt.Fprintln(a.out)
				}
				a.printGuardChange(&list[i])
			}
			return err
		},
	}
}

func (a *app) printGuardChange(ch *api.GuardChange) {
	al := &ch.Alert
	t := newTable(a.out)
	t.row("ID:", al.Id)
	t.row("Sandbox:", al.Sandbox)
	t.row("What:", guardWhat(al))
	t.row("Message:", oneLine(al.Message))
	when := clock(al.LastAt)
	if al.Count > 1 {
		when = fmt.Sprintf("%s (%d times since %s)", when, al.Count, clock(al.FirstAt))
	}
	t.row("Last:", when)
	t.row("State:", al.State)
	if p := str(al.Copy); p != "" {
		t.row("Copy:", p)
	}
	if p := str(al.MovedTo); p != "" {
		t.row("Moved to:", p)
	}
	if c := str(al.Command); c != "" {
		t.row("Undo:", c)
	}
	_ = t.flush()
	if ch.Diff != "" {
		fmt.Fprintf(a.out, "\n%s", escapeTerminal(ch.Diff))
		if !strings.HasSuffix(ch.Diff, "\n") {
			fmt.Fprintln(a.out)
		}
	}
}

func (a *app) guardRestoreCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "restore ID...",
		Short: "Put the copies of alerts back",
		Long: `Restore puts a file back from the copy of an alert:

  - a Git hook or a value in the Git config that Sandpit removed. The guards
    then trust it, and protect it against changes.
  - a file such as .vscode/tasks.json, as it was at the start of the session.
    A file that was not there goes.

When another file is in the place, Sandpit keeps it as the copy of a closed
alert. See it with "sandpit guard ls -a".

Look at the change first: a hook from the agent runs on the host.`,
		Example: `  sandpit guard show g-1a2b3c4d
  sandpit guard restore g-1a2b3c4d`,
		Args:              minArgs(1, "one or more alert IDs"),
		ValidArgsFunction: a.completeGuardAlerts,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.guardEach(args, func(id string) (*api.GuardAlert, error) { return c.RestoreGuardAlert(cmd.Context(), id) },
				func(al *api.GuardAlert) string { return "Restored " + guardWhat(al) + "." })
		},
	}
}

func (a *app) guardAcceptCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "accept ID|SANDBOX...",
		Short: "Close alerts, and keep the files as they are now",
		Long: `Accept closes alerts. It changes no file: a hook that Sandpit removed stays
away, and a file that changed stays as it is. To put a hook back, use
"sandpit guard restore ID". With the name of a sandbox, accept closes all open
alerts of the sandbox.`,
		Example: `  sandpit guard accept g-1a2b3c4d
  sandpit guard accept claude-my-app`,
		Args: minArgs(1, "one or more alert IDs or sandbox NAMEs"),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			ids, d := a.completeGuardAlerts(cmd, args, toComplete)
			names, _ := a.completeSandboxes(cmd, args, toComplete)
			return append(ids, names...), d
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			var ids []string
			for _, arg := range args {
				if isGuardID(arg) {
					ids = append(ids, arg)
					continue
				}
				list, err := c.GuardAlerts(cmd.Context(), arg, false)
				if err != nil {
					return guardErr(err)
				}
				if len(list) == 0 {
					a.infof("Sandbox %s has no open alert.", clean(arg))
				}
				for _, al := range list {
					ids = append(ids, al.Id)
				}
			}
			return a.guardEach(ids, func(id string) (*api.GuardAlert, error) { return c.AcceptGuardAlert(cmd.Context(), id) },
				func(al *api.GuardAlert) string { return "Closed the alert for " + guardWhat(al) + "." })
		},
	}
}

func (a *app) guardRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "rm ID...",
		Aliases:           []string{"remove"},
		Short:             "Delete alerts and their copies",
		Args:              minArgs(1, "one or more alert IDs"),
		ValidArgsFunction: a.completeGuardAlerts,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.each(args, func(id string) error {
				if err := c.DeleteGuardAlert(cmd.Context(), id); err != nil {
					return guardErr(err)
				}
				if !a.jsonOut() {
					fmt.Fprintln(a.out, clean(id))
				}
				return nil
			})
		},
	}
}

// guardEach runs f for each alert, and prints the results.
func (a *app) guardEach(ids []string, f func(id string) (*api.GuardAlert, error), text func(*api.GuardAlert) string) error {
	list := []api.GuardAlert{}
	err := a.each(ids, func(id string) error {
		al, err := f(id)
		if err != nil {
			return guardErr(err)
		}
		list = append(list, *al)
		switch {
		case a.jsonOut():
		case a.quiet:
			fmt.Fprintln(a.out, clean(al.Id))
		default:
			fmt.Fprintln(a.out, text(al))
		}
		return nil
	})
	if a.jsonOut() {
		if perr := a.printJSON(list); perr != nil {
			return perr
		}
	}
	return err
}

// isGuardID tells if s has the form of an alert ID, which no sandbox name of
// the daemon has by accident: "g-" and 8 hex digits.
func isGuardID(s string) bool {
	h, ok := strings.CutPrefix(s, "g-")
	return ok && len(h) == 8 && !strings.ContainsFunc(h, func(r rune) bool { return !strings.ContainsRune("0123456789abcdef", r) })
}

// guardErr explains the answer of an older daemon, which has no path for the
// guards.
func guardErr(err error) error {
	var e *client.Error
	if errors.As(err, &e) && e.Status == http.StatusNotFound && strings.HasPrefix(e.Message, "no API endpoint") {
		return &sandpitError{msg: "the daemon is older than this command and has no guard alerts", hint: "Restart the daemon with the new version: sandpit daemon stop, then sandpit daemon start"}
	}
	return err
}

func (a *app) completeGuardAlerts(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	c, err := a.client()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	list, err := c.GuardAlerts(cmd.Context(), "", false)
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for i := range list {
		out = append(out, clean(list[i].Id)+"\t"+oneLine(guardWhat(&list[i])))
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// guardWhat names the subject of an alert.
func guardWhat(al *api.GuardAlert) string {
	p := str(al.Path)
	if k := str(al.Key); k != "" {
		return k + " in " + p
	}
	if parts := strs(al.Parts); len(parts) > 0 {
		return p + " (" + strings.Join(parts, ", ") + ")"
	}
	return p
}

// guardText is the text of an alert at the end of a command: what happened, and
// the command of the user.
func guardText(al *api.GuardAlert) string {
	s := oneLine(al.Message)
	c := clean(str(al.Command))
	switch {
	case al.Kind == hostFile && al.Action == guardFound:
		return s + " To see the change, run: sandpit guard show " + clean(al.Id)
	case c == "":
		return s
	case al.Action == guardFound:
		return s + " To remove the value, run: " + c
	case al.Action == "restored":
		return s + " To put the change back, run: " + c
	}
	return s + " To put it back, run: " + c
}

// guardNotes prints the alerts of the sandbox name that no command showed yet.
// It runs after an agent session and after a stop. An error gives no error: the
// alerts stay in "sandpit guard ls". An older daemon does not have the call.
func (a *app) guardNotes(ctx context.Context, c *client.Client, name string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), guardHintTimeout)
	defer cancel()
	list, err := c.CheckGuards(ctx, name)
	if err != nil {
		return
	}
	for i := range list {
		if i == maxGuardNotes {
			a.warnf("%s. To see them, run: sandpit guard ls %s", plural(len(list)-i, "more alert"), clean(name))
			break
		}
		a.warnf("%s", guardText(&list[i]))
	}
	if n := len(list); n > 0 {
		a.infof("To close %s, run: sandpit guard accept %s", map[bool]string{true: "the alert", false: "all alerts"}[n == 1], clean(name))
	}
}

// alertsCell is the cell ALERTS of ls.
func alertsCell(sb *api.Sandbox) string {
	if sb.Guard == nil || sb.Guard.Open == 0 {
		return ""
	}
	return fmt.Sprint(sb.Guard.Open)
}

// guardRows adds the rows of inspect for the open alerts.
func guardRows(t *table, sb *api.Sandbox) {
	if sb.Guard == nil {
		return
	}
	for i := range sb.Guard.Alerts {
		if i == maxGuardNotes {
			break
		}
		t.row("Alert:", guardText(&sb.Guard.Alerts[i]))
	}
	if more := sb.Guard.Open - min(len(sb.Guard.Alerts), maxGuardNotes); more > 0 {
		t.row("Alert:", fmt.Sprintf("%s (see them with: sandpit guard ls %s)", plural(more, "more alert"), sb.Name))
	}
}
