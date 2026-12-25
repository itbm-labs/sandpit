package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The time limits of a checkpoint, a restore or a fork after Ctrl-C.
const (
	// cpStartTimeout limits the call that starts the operation. The daemon
	// only checks the request before it answers.
	cpStartTimeout = 30 * time.Second
	// cpCancelTimeout limits the call that cancels the operation.
	cpCancelTimeout = 10 * time.Second
	// cpCancelWait limits the wait for the end of a cancelled operation.
	// The end of a restore can include the start of the sandbox.
	cpCancelWait = 2 * time.Minute
)

func (a *app) checkpointCmd() *cobra.Command {
	cmd := groupCmd("checkpoint", "Save the state of a sandbox, compare it and go back to it")
	cmd.Aliases = []string{"checkpoints"}
	cmd.Long = `Checkpoint saves the state of a sandbox, so that you can go back to it. A
checkpoint has two parts:

  disk        what the sandbox wrote to its own disk: packages, the home
              folder, the changes of review mode, the clone of clone mode
              and the Docker data
  workspace   the files of the host workspace in direct and review mode,
              without the files that Git ignores

A checkpoint has no memory state: a program that runs in the sandbox is not
part of it. The volumes of a kit are also not part of it.

The daemon keeps the copy of the workspace in a private Git repository in
its data folder. It does not change your branches, your index or your
stash, and git log does not show the copy.

In each command, CHECKPOINT is the ID or the name of a checkpoint, or
"latest" for the newest one. The daemon can also make checkpoints itself:
see the settings checkpoints.before_run and checkpoints.before_apply.`
	cmd.AddCommand(a.checkpointCreateCmd(), a.checkpointLsCmd(), a.checkpointRestoreCmd(), a.checkpointDiffCmd(), a.checkpointRmCmd())
	return cmd
}

// partFlag adds the flag --only to a command. verb is the work of the
// command, for the help.
func partFlag(cmd *cobra.Command, only *string, verb string) {
	cmd.Flags().StringVar(only, "only", "", verb+" only one part: disk or workspace")
	_ = cmd.RegisterFlagCompletionFunc("only", cobra.FixedCompletions([]string{"disk", "workspace"}, cobra.ShellCompDirectiveNoFileComp))
}

// onlyParts returns the parts of --only. No flag gives nil: the daemon then
// takes its default.
func onlyParts(cmd *cobra.Command, only string) (*[]api.CheckpointPart, error) {
	if !flagChanged(cmd.Flags(), "only") {
		return nil, nil
	}
	p := api.CheckpointPart(only)
	if !p.Valid() {
		return nil, usagef(cmd, "unknown --only %q: use disk or workspace", only)
	}
	return &[]api.CheckpointPart{p}, nil
}

func (a *app) checkpointCreateCmd() *cobra.Command {
	var only string
	cmd := &cobra.Command{
		Use:   "create SANDBOX [NAME]",
		Short: "Make a checkpoint of a sandbox",
		Long: `Create saves the state of the sandbox SANDBOX. The sandbox can run on: the
daemon copies the disk, then it pauses the writes of the sandbox for a short
time and copies what changed. The programs in the sandbox do not stop.

NAME is a name for the checkpoint: 2 to 63 letters, digits, hyphens and
periods. Without NAME, the checkpoint has only an ID. The daemon never
removes a checkpoint that you make. Remove it with sandpit checkpoint rm.

When the file system of the host can share blocks (APFS, Btrfs, XFS), the
copy needs almost no time and no space. On another file system, the copy
needs as much space as the sandbox uses. Create stops before the copy when
the disk of the host has too little space.`,
		Example: `  sandpit checkpoint create claude-my-app
  sandpit checkpoint create claude-my-app before-refactor
  sandpit checkpoint create claude-my-app --only workspace`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 || len(args) > 2 {
				return usagef(cmd, "%s takes a SANDBOX and an optional NAME", cmd.CommandPath())
			}
			return nil
		},
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			parts, err := onlyParts(cmd, only)
			if err != nil {
				return err
			}
			req := api.CheckpointCreate{Parts: parts}
			if len(args) > 1 {
				if strings.TrimSpace(args[1]) == "" {
					return usagef(cmd, "the NAME of a checkpoint must not be empty")
				}
				req.Name = &args[1]
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			name := args[0]
			a.infof("Making a checkpoint of sandbox %s...", clean(name))
			op, err := a.runCheckpointOp(cmd.Context(), c, "checkpoint", name, func(ctx context.Context) (*api.Operation, error) {
				return c.CreateCheckpoint(ctx, name, req)
			})
			if err != nil {
				return err
			}
			return a.printCheckpoint(op, name)
		},
	}
	partFlag(cmd, &only, "copy")
	return cmd
}

// printCheckpoint shows the new checkpoint of op, the end of checkpoint
// create. name is the SANDBOX that the user gave.
func (a *app) printCheckpoint(op *api.Operation, name string) error {
	cp := op.Checkpoint
	if cp == nil {
		return &sandpitError{msg: "the daemon did not return the new checkpoint", hint: "List the checkpoints with: sandpit checkpoint ls " + name}
	}
	for _, w := range strs(cp.Warnings) {
		a.warnf("%s", oneLine(w))
	}
	switch {
	case a.jsonOut():
		return a.printJSON(cp)
	case a.quiet:
		_, err := fmt.Fprintln(a.out, clean(cp.Id))
		return err
	}
	if _, err := fmt.Fprintf(a.out, "Checkpoint %s of sandbox %s created (%s).\n", clean(checkpointName(cp)), clean(cp.Sandbox), checkpointParts(cp)); err != nil {
		return err
	}
	a.infof("To go back to it, run: sandpit checkpoint restore %s %s", clean(cp.Sandbox), clean(checkpointName(cp)))
	return nil
}

// checkpointName returns the name of a checkpoint, or its ID when it has no
// name.
func checkpointName(cp *api.Checkpoint) string {
	if n := str(cp.Name); n != "" {
		return n
	}
	return cp.Id
}

// checkpointParts returns a text with the parts of a checkpoint and their
// sizes, for example "disk 1.2 GiB, workspace 34 files".
func checkpointParts(cp *api.Checkpoint) string {
	var parts []string
	if cp.Disk != nil {
		parts = append(parts, "disk "+checkpointDisk(cp.Disk))
	}
	if ws := cp.Workspace; ws != nil {
		parts = append(parts, "workspace "+plural(ws.Files, "file"))
	}
	if len(parts) == 0 {
		return "no parts"
	}
	return strings.Join(parts, ", ")
}

// checkpointDisk returns the size of the disk part of a checkpoint.
func checkpointDisk(d *api.CheckpointDisk) string {
	s := humanSize(d.Bytes)
	if d.Shared != nil && *d.Shared {
		s += " (shared)"
	}
	return s
}

func (a *app) checkpointLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "ls SANDBOX",
		Aliases: []string{"list"},
		Short:   "List the checkpoints of a sandbox",
		Long: `Ls lists the checkpoints of the sandbox SANDBOX, the oldest first.

REASON tells who made the checkpoint. "manual" is a checkpoint that you
made. The daemon made the others: "run" before a run of the agent, "apply"
before an apply, and "restore" before a restore. The daemon keeps only the
newest ones of these (setting checkpoints.keep).

DISK is the size of the copy of the disk. "(shared)" tells that the copy
shares its blocks with the sandbox, so that it needs less space on the host
than its size. With -q, ls prints only the IDs.`,
		Args:              exactArgs(1, "one SANDBOX"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			list, err := c.ListCheckpoints(cmd.Context(), args[0])
			if err != nil {
				return a.checkpointErr(err)
			}
			switch {
			case a.jsonOut():
				if list == nil {
					list = []api.Checkpoint{}
				}
				return a.printJSON(list)
			case a.quiet:
				for _, cp := range list {
					fmt.Fprintln(a.out, clean(cp.Id))
				}
				return nil
			case len(list) == 0:
				a.infof("Sandbox %s has no checkpoints. Make one with: sandpit checkpoint create %s", clean(args[0]), clean(args[0]))
				return nil
			}
			t := newTable(a.out, "ID", "NAME", "REASON", "DISK", "WORKSPACE", "CREATED")
			for _, cp := range list {
				disk, ws := "", ""
				if cp.Disk != nil {
					disk = checkpointDisk(cp.Disk)
				}
				if cp.Workspace != nil {
					ws = plural(cp.Workspace.Files, "file")
				}
				t.row(cp.Id, str(cp.Name), string(cp.Reason), disk, ws, ago(cp.CreatedAt))
			}
			return t.flush()
		},
	}
}

func (a *app) checkpointRestoreCmd() *cobra.Command {
	var only string
	cmd := &cobra.Command{
		Use:   "restore SANDBOX CHECKPOINT",
		Short: "Put a sandbox back to the state of a checkpoint",
		Long: `Restore puts the sandbox SANDBOX back to the state of CHECKPOINT. The daemon
first saves the state of now in a new checkpoint, so you can also go back
from a restore. Restore prints the command for that.

A restore of the disk stops a running sandbox, and starts it again after the
restore. The agent and the other programs in the sandbox stop.

A restore of the workspace changes the files on the host. It writes the
files of the checkpoint, and removes the files that came after it. It does
not touch the files that Git ignores, your branches or your index. A file
that you change during the restore stays as it is, and restore shows a
warning.

In direct mode, clone mode and mountless mode, the default is each part of
the checkpoint. In review mode, the default is only the disk, because the
workspace has your own files. Use --only workspace to restore them.`,
		Example: `  sandpit checkpoint restore claude-my-app latest
  sandpit checkpoint restore claude-my-app before-refactor --only workspace`,
		Args:              exactArgs(2, "a SANDBOX and a CHECKPOINT"),
		ValidArgsFunction: a.completeCheckpoints(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			parts, err := onlyParts(cmd, only)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			return a.restoreCheckpoint(cmd.Context(), c, args[0], args[1], api.CheckpointRestore{Parts: parts})
		},
	}
	partFlag(cmd, &only, "restore")
	return cmd
}

// restoreCheckpoint restores the checkpoint key of the sandbox name, and
// shows the result.
func (a *app) restoreCheckpoint(ctx context.Context, c *client.Client, name, key string, req api.CheckpointRestore) error {
	// The restore can change what "latest" is, so the CLI finds the
	// checkpoint first.
	cp, err := c.GetCheckpoint(ctx, name, key)
	if err != nil {
		return a.checkpointErr(err)
	}
	// The result shows only the warnings that the restore adds.
	var before []string
	if sb, err := c.GetSandbox(ctx, name); err == nil {
		before = strs(sb.Warnings)
	}
	a.infof("Restoring sandbox %s to checkpoint %s...", clean(name), clean(checkpointName(cp)))
	op, err := a.runCheckpointOp(ctx, c, "restore", name, func(ctx context.Context) (*api.Operation, error) {
		return c.RestoreCheckpoint(ctx, name, cp.Id, req)
	})
	if op != nil {
		a.showSaveWarnings(op, before)
	}
	if err != nil {
		if op != nil && op.Checkpoint != nil {
			a.infof("The state from before the restore is checkpoint %s.", clean(op.Checkpoint.Id))
		}
		return err
	}
	switch {
	case a.jsonOut():
		return a.printJSON(op)
	case a.quiet:
		_, err := fmt.Fprintln(a.out, clean(cp.Id))
		return err
	}
	state := ""
	if op.Sandbox != nil {
		state = fmt.Sprintf(" (%s)", op.Sandbox.State)
	}
	if _, err := fmt.Fprintf(a.out, "Sandbox %s is back to checkpoint %s%s.\n", clean(cp.Sandbox), clean(checkpointName(cp)), state); err != nil {
		return err
	}
	if s := op.Checkpoint; s != nil {
		a.infof("The state from before the restore is checkpoint %s. To undo the restore, run: sandpit checkpoint restore %s %s",
			clean(s.Id), clean(cp.Sandbox), clean(s.Id))
	}
	return nil
}

func (a *app) checkpointRmCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "rm SANDBOX CHECKPOINT...",
		Aliases: []string{"remove"},
		Short:   "Remove checkpoints of a sandbox",
		Long: `Rm removes checkpoints of the sandbox SANDBOX. The sandbox and its
workspace do not change. A fork of a checkpoint also does not change. To
remove all checkpoints of a sandbox:

  sandpit checkpoint rm NAME $(sandpit checkpoint ls -q NAME)`,
		Args:              minArgs(2, "a SANDBOX and one or more CHECKPOINTs"),
		ValidArgsFunction: a.completeCheckpoints(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			gone := []api.Checkpoint{}
			err = a.each(args[1:], func(key string) error {
				cp, err := c.RemoveCheckpoint(cmd.Context(), args[0], key)
				if err != nil {
					return a.checkpointErr(err)
				}
				gone = append(gone, *cp)
				if !a.jsonOut() {
					fmt.Fprintln(a.out, clean(cp.Id))
				}
				return nil
			})
			if a.jsonOut() {
				if perr := a.printJSON(gone); perr != nil {
					return perr
				}
			}
			return err
		},
	}
}

func (a *app) checkpointDiffCmd() *cobra.Command {
	var only, color string
	var patch bool
	cmd := &cobra.Command{
		Use:   "diff SANDBOX CHECKPOINT [OTHER]",
		Short: "Show what changed since a checkpoint",
		Long: `Diff lists the files that changed from CHECKPOINT to OTHER. OTHER is another
checkpoint of the sandbox, or "current" for the state of now. The default is
"current".

The list has up to three parts: the disk of the sandbox, the changes that
wait for a review (review mode), and the workspace on the host. Each line
starts with A (added), M (modified) or D (deleted). With --patch, diff
prints only the changes of the workspace, as a patch in the format of git
diff.

Diff does not show the files that Git ignores, empty folders, shadow folders
and Docker data. For the state of now of a running microVM, the daemon makes
a short copy of the disk first. This can need some time.`,
		Example: `  sandpit checkpoint diff claude-my-app latest
  sandpit checkpoint diff claude-my-app before-refactor after-refactor --only disk
  sandpit checkpoint diff claude-my-app before-refactor --patch`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) < 2 || len(args) > 3 {
				return usagef(cmd, "%s takes a SANDBOX, a CHECKPOINT and an optional OTHER checkpoint", cmd.CommandPath())
			}
			return nil
		},
		ValidArgsFunction: a.completeCheckpoints(3),
		RunE: func(cmd *cobra.Command, args []string) error {
			parts, err := onlyParts(cmd, only)
			if err != nil {
				return err
			}
			switch color {
			case "auto", "always", "never":
			default:
				return usagef(cmd, "unknown --color %q: use auto, always or never", color)
			}
			params := &api.DiffCheckpointParams{Parts: parts}
			if patch {
				if parts != nil && (*parts)[0] != api.CheckpointPartWorkspace {
					return usagef(cmd, "--patch shows the workspace, so it does not work with --only %s", only)
				}
				if parts == nil && !a.jsonOut() {
					params.Parts = &[]api.CheckpointPart{api.CheckpointPartWorkspace}
				}
				params.Patch = &patch
			}
			if len(args) > 2 {
				params.To = &args[2]
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			d, err := c.DiffCheckpoint(ctx, args[0], args[1], params)
			if err != nil {
				return a.checkpointErr(err)
			}
			if a.jsonOut() {
				return a.printJSON(d)
			}
			return a.printCheckpointDiff(d, args[0], patch, a.useColor(color))
		},
	}
	partFlag(cmd, &only, "compare")
	cmd.Flags().BoolVarP(&patch, "patch", "p", false, "print the changes of the workspace as a patch")
	cmd.Flags().StringVar(&color, "color", "auto", "colour of the patch: auto, always or never")
	return cmd
}

// checkpointSection is one part of a comparison.
type checkpointSection struct {
	title string
	c     *api.CheckpointChanges
	// guest tells that the paths are guest paths, not paths in the
	// workspace.
	guest bool
}

// printCheckpointDiff shows a comparison. The notes of the daemon and the
// lists that are not complete go to stderr.
func (a *app) printCheckpointDiff(d *api.CheckpointDiff, name string, patch, color bool) error {
	for _, n := range strs(d.Notes) {
		a.infof("Note: %s", oneLine(n))
	}
	if patch {
		if str(d.Patch) == "" {
			a.infof("The workspace has no changes.")
			return nil
		}
		if err := a.copyPatch(strings.NewReader(*d.Patch), color); err != nil {
			return err
		}
		if d.PatchTruncated != nil && *d.PatchTruncated {
			return &cmdError{msg: "the patch is not complete, because it is too large", hint: "Do not use the patch. List the files without --patch."}
		}
		return nil
	}
	total := 0
	sections := []checkpointSection{{"Disk", d.Disk, true}, {"Changes that wait for a review", d.Review, false}, {"Workspace", d.Workspace, false}}
	sections = slices.DeleteFunc(sections, func(s checkpointSection) bool { return s.c == nil })
	for _, s := range sections {
		total += len(s.c.Changes)
		if s.c.Truncated != nil && *s.c.Truncated {
			a.warnf("the list of the part %q is not complete, because the part has too many changes.", s.title)
		}
	}
	if total == 0 {
		to := "now"
		if d.To != client.CheckpointCurrent {
			to = "checkpoint " + clean(d.To)
		}
		a.infof("Sandbox %s has no changes between checkpoint %s and %s.", clean(name), clean(d.From), to)
		return nil
	}
	w := a.out
	first := true
	for _, s := range sections {
		if len(s.c.Changes) == 0 {
			continue
		}
		if !a.quiet {
			if !first {
				fmt.Fprintln(w)
			}
			fmt.Fprintf(w, "%s (%s):\n", s.title, plural(len(s.c.Changes), "change"))
		}
		first = false
		for _, ch := range s.c.Changes {
			if err := a.printCheckpointChange(w, ch); err != nil {
				return err
			}
		}
	}
	return nil
}

// printCheckpointChange writes the line of one change. With -q, it writes
// only the path.
func (a *app) printCheckpointChange(w io.Writer, ch api.CheckpointChange) error {
	p := ch.Path
	if ch.Dir != nil && *ch.Dir {
		p += "/"
	}
	p = review.QuotePath(p)
	if a.quiet {
		_, err := fmt.Fprintln(w, p)
		return err
	}
	_, err := fmt.Fprintf(w, "%s %s%s\n", checkpointLetter(ch.Kind), p, checkpointChangeSize(ch))
	return err
}

// checkpointLetter returns the letter of the kind of a change, as kindLetter
// does for a review.
func checkpointLetter(k api.CheckpointChangeKind) string {
	switch k {
	case api.CheckpointChangeKindAdded:
		return "A"
	case api.CheckpointChangeKindModified:
		return "M"
	case api.CheckpointChangeKindDeleted:
		return "D"
	}
	return "?"
}

// checkpointChangeSize returns the size of a change for its line: the lines
// of a text file of the workspace, else the sizes of the file.
func checkpointChangeSize(ch api.CheckpointChange) string {
	if ch.LinesAdded != nil || ch.LinesDeleted != nil {
		return fmt.Sprintf(" (+%d -%d)", max(derefInt(ch.LinesAdded), 0), max(derefInt(ch.LinesDeleted), 0))
	}
	switch {
	case ch.OldSize != nil && ch.NewSize != nil && *ch.OldSize != *ch.NewSize:
		return fmt.Sprintf(" (%s -> %s)", humanSize(*ch.OldSize), humanSize(*ch.NewSize))
	case ch.NewSize != nil:
		return fmt.Sprintf(" (%s)", humanSize(*ch.NewSize))
	}
	return ""
}

// runCheckpointOp starts an operation of a checkpoint, a restore or a fork,
// and waits for its end. what is "checkpoint", "restore" or "fork", and name
// is the sandbox that the user gave. Ctrl-C cancels the operation on the
// daemon. The operation in the result can be set also with an error.
func (a *app) runCheckpointOp(ctx context.Context, c *client.Client, what, name string, start func(context.Context) (*api.Operation, error)) (*api.Operation, error) {
	ctx, cancel := a.signalContext(ctx)
	defer cancel()
	// Ctrl-C does not stop the call that starts the operation: the CLI needs
	// the ID to cancel it on the daemon.
	sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), cpStartTimeout)
	op, err := start(sctx)
	scancel()
	if err != nil {
		return nil, a.checkpointErr(err)
	}
	if ctx.Err() == nil {
		final, err := a.waitOp(ctx, c, op.Id, what)
		if ctx.Err() == nil {
			return final, err
		}
	}
	return a.cancelCheckpointOp(ctx, c, what, name, op.Id)
}

// cancelCheckpointOp cancels an operation of runCheckpointOp after Ctrl-C,
// and waits for its end. A second Ctrl-C stops the wait. The error is nil
// only when the operation completed before the cancel.
func (a *app) cancelCheckpointOp(ctx context.Context, c *client.Client, what, name, opID string) (*api.Operation, error) {
	see := "See the state of the sandbox with: sandpit inspect " + name
	if what == "fork" {
		see = "Look for the new sandbox with: sandpit ls -a"
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cpCancelTimeout)
	_, err := c.CancelOperation(cctx, opID)
	cancel()
	if err != nil && !client.IsConflict(err) {
		// A conflict tells that the operation has ended. The wait below then
		// gets its result.
		return nil, &cmdError{
			msg:  fmt.Sprintf("cannot cancel the %s: %s", what, oneLine(apiMessage(err))),
			hint: fmt.Sprintf("The %s continues on the daemon. %s", what, see),
		}
	}
	a.infof("Cancelling the %s. Press Ctrl-C again to stop the wait.", what)
	cancelled := "the " + what + " was cancelled"
	wctx, wcancel := a.signalContext(context.WithoutCancel(ctx))
	defer wcancel()
	wctx, tcancel := context.WithTimeout(wctx, cpCancelWait)
	defer tcancel()
	final, err := a.waitOp(wctx, c, opID, what)
	switch {
	case err == nil:
		a.infof("The %s completed before the cancel.", what)
		return final, nil
	case wctx.Err() != nil:
		return final, &cmdError{msg: cancelled, hint: fmt.Sprintf("The daemon still stops the %s. %s", what, see)}
	case isCancelled(final):
		return final, &cmdError{msg: cancelled}
	}
	return final, err
}

// checkpointErr explains the answer of an older daemon, which has no
// endpoints for checkpoints and forks. It returns another error as it is.
func (a *app) checkpointErr(err error) error {
	return a.oldDaemonErr(err, "no checkpoints and forks")
}

// oldDaemonErr explains the answer of a daemon that has no endpoint for a
// call. lacks tells what it does not have. It returns another error as it is.
func (a *app) oldDaemonErr(err error, lacks string) error {
	var e *client.Error
	if !errors.As(err, &e) || e.Status != http.StatusNotFound || !strings.HasPrefix(e.Message, "no API endpoint") {
		return err
	}
	return a.oldDaemon(lacks)
}

// oldDaemon is the error for a daemon that is older than this CLI. lacks tells
// what the daemon does not have.
func (a *app) oldDaemon(lacks string) error {
	hint := "Restart the daemon, so that it runs the installed version: sandpit daemon stop, then sandpit daemon start"
	if a.remote() {
		hint = "Update Sandpit on the server, then restart its daemon: sandpit daemon stop, then sandpit daemon start"
	}
	return &sandpitError{msg: "the daemon is older than this CLI and has " + lacks, hint: hint}
}

// completeCheckpoints completes a sandbox for the first argument, and its
// checkpoints for the next ones. limit is the largest number of arguments,
// or 0 for no limit.
func (a *app) completeCheckpoints(limit int) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) == 0 {
			return a.completeSandboxes(cmd, args, toComplete)
		}
		if limit > 0 && len(args) >= limit {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return a.checkpointKeys(cmd, args[0], args[1:])
	}
}

// checkpointKeys returns the names, or the IDs, of the checkpoints of a
// sandbox for a completion, without the ones in used.
func (a *app) checkpointKeys(cmd *cobra.Command, sandbox string, used []string) ([]string, cobra.ShellCompDirective) {
	c, err := a.client()
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
	defer cancel()
	list, err := c.ListCheckpoints(ctx, sandbox)
	if err != nil || len(list) == 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	keys := []string{client.CheckpointLatest}
	for _, cp := range list {
		keys = append(keys, checkpointName(&cp))
	}
	keys = slices.DeleteFunc(keys, func(k string) bool { return slices.Contains(used, k) })
	return keys, cobra.ShellCompDirectiveNoFileComp
}
