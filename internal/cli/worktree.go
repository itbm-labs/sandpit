package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// forceGetTimeout limits the get of the sandbox before rm --force.
const forceGetTimeout = 10 * time.Second

// This file has the texts about the host files of a sandbox: the copied
// files, a folder that more than one sandbox writes, the worktree that stays
// after a remove, and the work in the CHANGES column of ls.

// copiedText tells which host files a clone or a worktree has that Git did
// not give, or "". where comes after the number of files.
func copiedText(sb *api.Sandbox, where string) string {
	c := sb.CopiedFiles
	if c == nil || c.Count <= 0 {
		return ""
	}
	names := make([]string, 0, len(c.Names))
	for _, n := range c.Names {
		names = append(names, oneLine(n))
	}
	if more := c.Count - len(names); more > 0 {
		names = append(names, fmt.Sprintf("%d more", more))
	}
	return plural(c.Count, "host file") + where + ": " + cloneinfo.List(names)
}

// hostFileFlags puts the flags for the host files and the remote of a clone or
// a worktree into req.
func hostFileFlags(cmd *cobra.Command, f *createFlags, req *api.SandboxCreate) error {
	copies := f.mode == "clone" || f.worktree != ""
	switch {
	case f.from != "" && f.worktree == "":
		return usagef(cmd, "--from needs --worktree BRANCH: it is the start of the new branch")
	case len(f.include) > 0 && !copies:
		return usagef(cmd, "--include needs --mode clone or --worktree BRANCH; in the other modes, the sandbox has all files of the workspace")
	case f.uncommitted && !copies:
		return usagef(cmd, "--include-uncommitted needs --mode clone or --worktree BRANCH; in the other modes, the sandbox has all files of the workspace")
	case f.noOrigin && f.mode != "clone":
		return usagef(cmd, "--no-origin needs --mode clone")
	}
	if f.from != "" {
		req.WorktreeFrom = &f.from
	}
	if len(f.include) > 0 {
		inc := append([]string(nil), f.include...)
		req.Include = &inc
	}
	if f.uncommitted {
		req.IncludeUncommitted = ptr(true)
	}
	if f.noOrigin {
		req.CloneOrigin = ptr(false)
	}
	return nil
}

// createNotes tells what a new sandbox got from the host, and which other
// sandbox writes to its folder.
func (a *app) createNotes(sb *api.Sandbox) {
	where := " into the worktree"
	if sb.Mode == api.Clone {
		where = " into the clone"
	}
	if text := copiedText(sb, where); text != "" {
		a.infof("Sandpit copied %s.", text)
	}
	a.sharedNote(sb)
}

// sharedNote tells which other running sandboxes write to the workspace of
// sb. Two agents in one folder change the files of each other.
func (a *app) sharedNote(sb *api.Sandbox) {
	if sb == nil || len(strs(sb.SharedWith)) == 0 {
		return
	}
	names := make([]string, 0, len(*sb.SharedWith))
	for _, n := range *sb.SharedWith {
		names = append(names, clean(n))
	}
	who := "Sandbox " + names[0] + " also writes"
	if len(names) > 1 {
		who = "Sandboxes " + cloneinfo.List(names) + " also write"
	}
	a.infof("%s to the folder %s. For parallel agents, give each sandbox its own copy: use --mode clone or --worktree BRANCH.", who, clean(str(sb.Workspace)))
}

// removeCommand is the Git command that removes the worktree of sb. It keeps
// a worktree with files that are not committed.
func removeCommand(sb *api.Sandbox) string {
	wt := sb.Worktree
	s := gitCommand(wt.Repository, "worktree", "remove", str(sb.Workspace))
	if wt.NewBranch {
		s += " && " + gitCommand(wt.Repository, "branch", "-d", wt.Branch)
	}
	return s
}

// worktreeNotes is worktreeNote for the sandboxes of list, one time for each
// folder. An item can be nil.
func (a *app) worktreeNotes(ctx context.Context, c *client.Client, list []*api.Sandbox) {
	seen := map[string]bool{}
	for _, sb := range list {
		if sb != nil && !seen[str(sb.Workspace)] {
			seen[str(sb.Workspace)] = true
			a.worktreeNote(ctx, c, sb)
		}
	}
}

// worktreeNote tells how to remove the worktree of the sandbox sb, which rm
// removed. It prints nothing when another sandbox uses the folder, or when
// the folder is gone.
func (a *app) worktreeNote(ctx context.Context, c *client.Client, sb *api.Sandbox) {
	if sb == nil || sb.Worktree == nil || str(sb.Workspace) == "" {
		return
	}
	on := ""
	if a.remote() {
		on = " on the server"
	} else if !pathExists(*sb.Workspace) {
		return
	}
	if list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Workspace: sb.Workspace}); err == nil && len(list) > 0 {
		return
	}
	what := "worktree " + clean(*sb.Workspace)
	them := "it"
	if sb.Worktree.NewBranch {
		what += " and the branch " + clean(sb.Worktree.Branch)
		them = "them"
	}
	stay := "stays"
	if them == "them" {
		stay = "stay"
	}
	a.infof("The %s %s. When you do not need %s, run%s: %s", what, stay, them, on, removeCommand(sb))
}

// worktreeGone tells what rm --worktree did with the worktree of the sandbox
// sb, which rm removed with no warning. An older daemon ignores the option, so
// it checks the folder when it can.
func (a *app) worktreeGone(sb *api.Sandbox) {
	if sb == nil {
		return
	}
	ws := clean(str(sb.Workspace))
	switch {
	case a.remote() && sb.Worktree == nil:
		// Only a new daemon gives the worktree of a sandbox, but a sandbox
		// in a worktree that the user made has none.
		a.infof("Make sure on the server that the worktree %s is gone: an older daemon keeps it.", ws)
	case !a.remote() && pathExists(str(sb.Workspace)):
		a.warnf("the worktree %s is still there. An older daemon keeps it: to update the daemon, run sandpit daemon restart. To remove the worktree, run in its main repository: %s", ws, shellquote.Command("git", "worktree", "remove", str(sb.Workspace)))
	default:
		a.infof("Removed the worktree %s.", ws)
	}
}

// pathExists tells if the host path p exists. A path that it cannot read
// exists.
func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return !errors.Is(err, fs.ErrNotExist)
}

// beforeRemove gets the sandbox that rm removes. With force, it gives nil for
// a sandbox that it cannot get in a short time, so that a guest that does not
// answer cannot stop the remove.
func (a *app) beforeRemove(ctx context.Context, c *client.Client, name string, force bool) (*api.Sandbox, error) {
	if !force {
		return c.GetSandbox(ctx, name)
	}
	short, cancel := context.WithTimeout(ctx, forceGetTimeout)
	defer cancel()
	sb, err := c.GetSandbox(short, name)
	if client.IsNotFound(err) {
		return nil, err
	}
	if err != nil {
		return nil, ctx.Err()
	}
	return sb, nil
}

// changesCell is the cell of the CHANGES column of ls: the changes in review
// mode that are not applied, or the work of a clone that the user did not
// take. The numbers are those of the last check.
func changesCell(sb *api.Sandbox) string {
	if r := sb.Review; r != nil && r.Pending > 0 {
		return plural(r.Pending, "change")
	} else if r != nil && isTrue(r.Unchecked) && sb.State == api.SandboxStateStopped {
		return "not checked"
	}
	cl := sb.Clone
	if cl == nil || !cl.Ready {
		return ""
	}
	s := cloneinfo.Short(derefInt(cl.UnmergedCommits)+derefInt(cl.UnfetchedCommits), derefInt(cl.UncommittedFiles), derefInt(cl.Stashes))
	if s == "" && isTrue(cl.Unchecked) && sb.State == api.SandboxStateStopped {
		return "not checked"
	}
	return s
}

// printSandboxTable writes the table of ls. The columns ACTIVITY, CHANGES and
// ALERTS are there only when a sandbox has something in them. hidden is the
// number of stopped sandboxes that the table does not have, and total the
// number of all sandboxes.
func (a *app) printSandboxTable(list []api.Sandbox, hidden, total int) error {
	head := []string{"NAME", "AGENT", "STATE"}
	some, alerts, activity := false, false, false
	for i := range list {
		activity = activity || activityText(list[i].AgentStatus) != ""
		some = some || changesCell(&list[i]) != ""
		alerts = alerts || alertsCell(&list[i]) != ""
	}
	if activity {
		head = append(head, "ACTIVITY")
	}
	head = append(head, "MODE", "WORKSPACE", "BACKEND", "PORTS", "LAST USED", "CREATED")
	if some {
		head = append(head, "CHANGES")
	}
	if alerts {
		head = append(head, "ALERTS")
	}
	t := newTable(a.out, head...)
	for i := range list {
		sb := &list[i]
		agent := sb.Agent
		if h := sb.Helper; h != nil {
			if agent = "MCP helper"; h.Kind == api.SandboxHelperKindBuild {
				agent = "agent build"
			}
		}
		if sb.Builder != nil {
			agent = "builder"
		}
		row := []string{sb.Name, agent, stateText(sb)}
		if activity {
			row = append(row, activityText(sb.AgentStatus))
		}
		row = append(row, string(sb.Mode), str(sb.Workspace), sb.Backend, portList(sb), lastUsed(sb), ago(sb.CreatedAt))
		if some {
			row = append(row, changesCell(sb))
		}
		if alerts {
			row = append(row, alertsCell(sb))
		}
		t.row(row...)
	}
	if err := t.flush(); err != nil {
		return err
	}
	switch {
	case total == 0 && a.term.StdoutIsTerminal():
		a.infof("There are no sandboxes. To make one, go to a project folder and run: sandpit run claude")
	case hidden == 1:
		a.infof("1 stopped sandbox is not in this list. To show all sandboxes, run: sandpit ls -a")
	case hidden > 1:
		a.infof("%d stopped sandboxes are not in this list. To show all sandboxes, run: sandpit ls -a", hidden)
	}
	return nil
}

// hostRows adds the rows of inspect for the host files of a sandbox.
func hostRows(t *table, sb *api.Sandbox) {
	if wt := sb.Worktree; wt != nil {
		t.row("Worktree of:", clean(wt.Repository)+", branch "+clean(wt.Branch))
	}
	if text := copiedText(sb, ""); text != "" {
		t.row("Copied:", text)
	}
	if l := strs(sb.SharedWith); len(l) > 0 {
		t.row("Shared with:", strings.Join(l, ", ")+" (writes to the same folder)")
	}
}
