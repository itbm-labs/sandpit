package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// cloneHintTimeout limits the check of the clone after an agent session. A
// test changes it.
var cloneHintTimeout = 2 * time.Minute

// cloneLost tells what is only on the disk of a sandbox in clone mode, as far
// as the daemon knows. It returns "" when there is nothing, or when the
// daemon is older and gives no numbers.
func cloneLost(cl *api.CloneInfo) string {
	return cloneinfo.Lost(derefInt(cl.UnfetchedCommits), derefInt(cl.UncommittedFiles), derefInt(cl.Stashes))
}

// cloneRemoveQuestion returns the question before the remove of a stopped
// sandbox in clone mode, or "" when the remove loses nothing. An older daemon
// gives no unchecked field, and then there is no question. As in
// reviewRemoveQuestion, a clone with no check can be a new fork.
func cloneRemoveQuestion(sb *api.Sandbox) string {
	cl := sb.Clone
	if cl == nil || !cl.Ready {
		return ""
	}
	lost, unknown := cloneLost(cl), isTrue(cl.Unchecked)
	name := clean(sb.Name)
	switch {
	case unknown && lost != "":
		return fmt.Sprintf("Sandbox %s had %s at the last check, and it can have more. Remove the sandbox and lose this work?", name, lost)
	case unknown:
		return fmt.Sprintf("Sandpit did not check the clone of sandbox %s, so it can have commits that are not on the host. Remove the sandbox and lose this work?", name)
	case lost != "":
		return fmt.Sprintf("Sandbox %s has %s. Remove the sandbox and lose this work?", name, lost)
	}
	return ""
}

// clonePruneText returns the part about the sandbox sb in clone mode of the
// question of prune, or "".
func clonePruneText(sb *api.Sandbox) string {
	cl := sb.Clone
	if cl == nil || !cl.Ready {
		return ""
	}
	lost := cloneLost(cl)
	switch {
	case isTrue(cl.Unchecked) && lost != "":
		return clean(sb.Name) + ": " + lost + ", or more"
	case isTrue(cl.Unchecked):
		return clean(sb.Name) + ": not checked"
	case lost != "":
		return clean(sb.Name) + ": " + lost
	}
	return ""
}

// mergeText tells how to take the commits that the host repository has only
// in the branches of the sandbox.
func mergeText(cl *api.CloneInfo) string {
	if b := deref(cl.Branches); len(b) == 1 {
		return "Merge them with: " + gitCommand(cl.Source, "merge", cl.Remote+"/"+b[0].Name)
	}
	return "See them with: " + gitCommand(cl.Source, "log", "--oneline", "--remotes="+cl.Remote, "--not", "--branches")
}

// gitCommand returns a Git command in the repository repo for a message. The
// agent chooses the names of the branches, so each argument has quotes when it
// needs them.
func gitCommand(repo string, args ...string) string {
	return shellquote.Command(append([]string{"git", "-C", repo}, args...)...)
}

// cloneRows adds the rows of inspect for the work in the clone.
func cloneRows(t *table, sb *api.Sandbox) {
	cl := sb.Clone
	if !cl.Ready || cl.CheckedAt == nil {
		if note := str(cl.Note); note != "" {
			t.row("Clone note:", oneLine(note))
		}
		return
	}
	at := "checked " + clock(*cl.CheckedAt)
	if isTrue(cl.Unchecked) {
		at += "; there can be more now"
	}
	if n := derefInt(cl.UnmergedCommits); n > 0 {
		t.row("Clone commits:", fmt.Sprintf("%s to merge in %s/* (%s)", plural(n, "commit"), clean(cl.Remote), at))
	}
	lost := cloneLost(cl)
	if lost == "" {
		lost = "nothing"
	}
	t.row("Only in clone:", lost+" ("+at+")")
	if note := str(cl.Note); note != "" {
		t.row("Clone note:", oneLine(note))
	}
}

// cloneHint tells the user what the agent left in the clone of a sandbox in
// clone mode, after an attach ends. The daemon checks the clone, and gets the
// commits into the host repository. It prints nothing when there is nothing
// to take.
func (a *app) cloneHint(ctx context.Context, c *client.Client, sb *api.Sandbox) {
	if sb.Clone == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, cloneHintTimeout)
	defer cancel()
	name := clean(sb.Name)
	var got *api.Sandbox
	err := a.slow("Checking the commits of sandbox "+name, func() (err error) {
		got, err = c.CheckClone(ctx, sb.Name)
		return err
	})
	fetch := gitCommand(sb.Clone.Source, "fetch", sb.Clone.Remote)
	var e *client.Error
	switch {
	case errors.As(err, &e) && e.Status == http.StatusNotFound:
		// An older daemon.
		a.infof("Sandbox %s is in clone mode. To get its commits, run: %s", name, fetch)
		return
	case err != nil:
		a.warnf("cannot check the commits of sandbox %s: %s. To get them, run: %s", name, oneLine(apiMessage(err)), fetch)
		return
	case got.Clone == nil:
		return
	}
	cl := got.Clone
	if note := str(cl.Note); note != "" {
		a.warnf("%s", oneLine(note))
	}
	if n := derefInt(cl.UnmergedCommits); n > 0 {
		a.infof("Sandbox %s has %s that you did not merge. The branches %s/* of %s have them. %s",
			name, plural(n, "commit"), clean(cl.Remote), clean(cl.Source), mergeText(cl))
	}
	if n := derefInt(cl.UnfetchedCommits); n > 0 {
		a.infof("Sandbox %s has %s. To get %s, run: %s", name,
			cloneinfo.Count(n, "commit that is not on the host", "commits that are not on the host"), itThem(n), fetch)
	}
	if left := cloneinfo.Lost(0, derefInt(cl.UncommittedFiles), derefInt(cl.Stashes)); left != "" {
		a.infof("Sandbox %s has %s. A remove of the sandbox deletes this work. To see it, run: sandpit exec %s -- git status", name, left, name)
	}
}

// cloneDiffNote tells after a diff of the sandbox name in clone mode which
// commits the diff has, and how to take them. The daemon first gets the
// commits into the host repository. The diff is there already, so an error of
// the check gives no error: a token of the scope read cannot make it.
func (a *app) cloneDiffNote(ctx context.Context, c *client.Client, name string, d *api.CloneDiff) {
	if d.Commits <= 0 {
		if d.Uncommitted {
			a.infof("These changes are not committed. To merge them with Git, commit them in the sandbox first.")
		}
		return
	}
	what := plural(d.Commits, "commit")
	if b := str(d.Branch); b != "" {
		what += " of the branch " + clean(b)
	}
	if d.Base != "" {
		what += ", after the commit " + clean(d.Base[:min(len(d.Base), 12)])
	}
	a.infof("The clone has %s.", what)
	ctx, cancel := context.WithTimeout(ctx, cloneHintTimeout)
	defer cancel()
	var sb *api.Sandbox
	err := a.slow("Getting the commits of sandbox "+clean(name), func() (err error) {
		sb, err = c.CheckClone(ctx, name)
		return err
	})
	if err != nil || sb.Clone == nil {
		return
	}
	cl := sb.Clone
	if n := derefInt(cl.UncommittedFiles); n > 0 && d.Uncommitted {
		a.infof("The clone also has %s. To merge %s with Git, commit %s in the sandbox first.",
			cloneinfo.Count(n, "file that is not committed", "files that are not committed"), itThem(n), itThem(n))
	}
	switch {
	case derefInt(cl.UnfetchedCommits) > 0:
		a.infof("To get the commits, run: %s", gitCommand(cl.Source, "fetch", cl.Remote))
	case derefInt(cl.UnmergedCommits) > 0:
		a.infof("The branches %s/* of %s have the commits. %s", clean(cl.Remote), clean(cl.Source), mergeText(cl))
	}
}

// isTrue tells if p points to true.
func isTrue(p *bool) bool { return p != nil && *p }
