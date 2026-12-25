package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The command "sandpit pr": a pull request from the work of a sandbox.
//
//  1. The daemon makes a branch of the host repository from the work
//     (createSandboxBranch). For the sandbox of a task, it uses the saved
//     result of the attempt (pickTaskAttempt).
//  2. The CLI shows the commits and the changes that the base branch of the
//     remote does not have, and asks.
//  3. The CLI pushes the branch with git on the host, with the credentials
//     of the user (workspace.ObjectStore.Push). No hook and no command from
//     the repository runs, and the push never forces.
//  4. With gh, the CLI opens the pull request. Else it prints the URL of the
//     page for a new one.
//
// The sandbox gets no credential, and it takes no part in the steps 2 to 4.

const (
	// prShown is the largest number of commits and of files that pr lists.
	prShown = 20
	// ghTimeout limits each gh command.
	ghTimeout = 2 * time.Minute
	// maxPRTitle is the longest default title.
	maxPRTitle = 200
	// maxPRCommits is the largest number of commits that pr reads. The daemon
	// gives the same number.
	maxPRCommits = 100
	// maxAgainCommand is the longest command of a hint.
	maxAgainCommand = 300
	// taskLabel and attemptLabel are the labels of the sandbox of an attempt.
	taskLabel    = "io.sandpit.task"
	attemptLabel = "io.sandpit.task.attempt"
)

type prOpts struct {
	branch, base, title, body, bodyFile, remote, message, from string
	expect, expectRemote, expectTarget                         string
	draft, committed, yes, noPush, patch                       bool
}

func (a *app) prCmd() *cobra.Command {
	var o prOpts
	cmd := &cobra.Command{
		Use:   "pr SANDBOX",
		Short: "Open a pull request with the work of a sandbox",
		Long: `Pr makes a branch in your repository from the work of a sandbox, shows its
commits and changes, and asks you. After a yes, it pushes the branch with your
Git credentials and opens a pull request with gh. When gh is not installed or
has no login for the host, pr prints the URL of the page for a new pull
request. The sandbox never gets your credentials.

The branch has the commits of the agent, and one more commit with the files
that are not in a commit. In review mode, it has the changes that wait for a
review. Pr does not change your files or the branch that you use.

For the sandbox of a task, the branch has the saved result of the attempt, as
with "sandpit task pick". The result does not have the files that the check
made, or later work in the sandbox. To use the files that the sandbox has now,
give --from sandbox.

The push does not run the hooks of the repository and does not use its
settings for connections, because an agent can change them. It uses your own
Git configuration. Pr never pushes with force. Run pr again after more work of
the agent: the branch moves forward, and an open pull request gets the new
commits.

A program can ask the user itself. With --no-push --json, pr makes the branch
and gives the preview of the pull request in the field pull_request. After a
yes of the user, run pr with --yes and with the values of this preview:
--expect with work.commit, --expect-remote with pull_request.remote.url, and
--expect-target with pull_request.target.url. When one of them is different
now, pr pushes nothing. An agent in direct mode can change the remotes of the
repository.`,
		Example: `  sandpit pr claude-my-app
  sandpit pr claude-my-app --branch fix-login --title "Fix the login" --draft
  sandpit pr claude-my-app --no-push
  sandpit pr claude-my-app --no-push --json`,
		Args:              exactArgs(1, "one SANDBOX"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE:              func(cmd *cobra.Command, args []string) error { return a.pr(cmd, args[0], o) },
	}
	fs := cmd.Flags()
	fs.StringVar(&o.branch, "branch", "", "name of the branch (default sandpit/<sandbox name>, or the branch of a linked worktree in direct mode)")
	fs.StringVar(&o.base, "base", "", "branch that gets the changes (default: the default branch of the repository)")
	fs.StringVar(&o.title, "title", "", "title of the pull request (default: the subject of the first commit)")
	fs.StringVar(&o.body, "body", "", "text of the pull request (default: the list of the commits)")
	fs.StringVar(&o.bodyFile, "body-file", "", "file with the text of the pull request; - reads stdin")
	fs.StringVar(&o.remote, "remote", "", "Git remote for the push (default: remote.pushDefault, then origin)")
	fs.StringVar(&o.message, "message", "", "message for the commit with the files that are not in a commit")
	fs.StringVar(&o.from, "from", "", "for the sandbox of a task: result (the saved result) or sandbox (the files that the sandbox has now) (default: the result when there is one)")
	fs.StringVar(&o.expect, "expect", "", "ID of the commit that the branch must have; with another commit, pr pushes nothing")
	fs.StringVar(&o.expectRemote, "expect-remote", "", "URL that the remote for the push must have; with another URL, pr pushes nothing")
	fs.StringVar(&o.expectTarget, "expect-target", "", "URL that the remote for the pull request must have; with another URL, pr pushes nothing")
	fs.BoolVar(&o.committed, "committed", false, "leave out the files that are not in a commit")
	fs.BoolVar(&o.draft, "draft", false, "open the pull request as a draft")
	fs.BoolVar(&o.patch, "patch", false, "show the changes as a patch and not as a list")
	fs.BoolVar(&o.noPush, "no-push", false, "only make the branch")
	fs.BoolVarP(&o.yes, "yes", "y", false, "push and open the pull request without a question")
	return cmd
}

func (a *app) pr(cmd *cobra.Command, key string, o prOpts) error {
	ctx := cmd.Context()
	fs := cmd.Flags()
	switch {
	case a.remote():
		return &cmdError{msg: "sandpit pr works only with the local daemon, because the push uses your Git credentials",
			hint: "Run the command on the server, or get the commits of a clone with: git fetch sandpit-" + key}
	case flagChanged(fs, "body") && flagChanged(fs, "body-file"):
		return usagef(cmd, "give --body or --body-file, not both")
	case o.bodyFile == "-" && !o.yes:
		return usagef(cmd, "--body-file - needs --yes, because stdin cannot also answer a question")
	case flagChanged(fs, "from") && o.from != "result" && o.from != "sandbox":
		return usagef(cmd, "--from must be result or sandbox, not %q", o.from)
	case flagChanged(fs, "expect") && !workspace.ValidObjectID(o.expect):
		return usagef(cmd, "--expect: %q is not the complete ID of a commit", o.expect)
	case flagChanged(fs, "expect-remote") && o.expectRemote == "" || flagChanged(fs, "expect-target") && o.expectTarget == "":
		return usagef(cmd, "--expect-remote and --expect-target need a URL")
	}
	for _, f := range []struct{ name, value string }{{"branch", o.branch}, {"base", o.base}} {
		if flagChanged(fs, f.name) && !workspace.ValidBranch(f.value) {
			return usagef(cmd, "--%s: %q is not a valid name for a Git branch", f.name, f.value)
		}
	}
	body, err := a.prBody(o)
	if err != nil {
		return err
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	sb, err := c.GetSandbox(ctx, key)
	if err != nil {
		return err
	}
	b, named, err := a.prBranch(cmd, c, sb, o)
	if err != nil {
		return err
	}
	if o.expect != "" && b.Work.Commit != o.expect {
		return &cmdError{msg: fmt.Sprintf("the work of sandbox %s changed: the branch %s has the commit %.10s now, and not %.10s", clean(sb.Name), clean(b.Branch), b.Work.Commit, o.expect),
			hint: "Nothing was pushed. Look at the changes again."}
	}
	store, err := workspace.OpenObjects(ctx, b.Work.Repository)
	if err != nil {
		return &cmdError{msg: "cannot read the repository: " + err.Error()}
	}
	defer store.Close()
	p := prPlan{branch: b.Branch, base: o.base, body: body, draft: o.draft}
	v := newPRView(b)
	// A program that makes only the branch also gets the pull request that
	// the user can open.
	preview := o.noPush && a.jsonOut()
	var remoteErr error
	var ignored []string
	if !o.noPush || preview {
		if p.remote, p.target, ignored, remoteErr = prRemote(ctx, b.Work.Repository, o); remoteErr == nil {
			if note := ignoredNote(ignored); note != "" && !preview {
				a.infof("%s", clean(note))
			}
			if p.base == "" {
				p.base = p.target.Head
			}
			if err := v.compare(ctx, store, b, p.target.Name, p.base); err != nil {
				return &cmdError{msg: "cannot compare the branch with the remote " + clean(p.target.Name) + ": " + err.Error()}
			}
		}
	}
	if !a.jsonOut() && !a.quiet {
		if err := a.showBranch(ctx, store, b, v, o.patch); err != nil {
			return err
		}
	}
	if preview {
		p.title, p.body = strings.TrimSpace(o.title), body
		standard := false
		if p.title == "" {
			p.title, standard = defaultPRTitle(o, b, v, named)
		}
		if p.body == "" {
			p.body = prCommitList(v)
		}
		if remoteErr == nil {
			remoteErr = p.checkBase()
		}
		pre, err := previewPR(ctx, store, b, v, p, remoteErr, ignored)
		if err != nil {
			return err
		}
		pre.TitleIsDefault = standard
		return a.printJSON(prResult{SandboxBranch: b, Preview: pre})
	}
	if w := localWarning(v, p); w != "" {
		a.warnf("%s", w)
	}
	if o.noPush {
		return a.printPR(b, prOpened{})
	}
	if remoteErr != nil {
		return branchStays(remoteErr, b)
	}
	remote := p.remote
	if err := p.checkExpected(o); err != nil {
		return err
	}
	if p.title, err = a.prTitle(o, b, v, named); err != nil {
		return err
	}
	if body == "" && !flagChanged(fs, "body") && !flagChanged(fs, "body-file") {
		p.body = prCommitList(v)
	}
	if err := p.checkBase(); err != nil {
		return err
	}
	a.infof("Title:  %s", clean(p.title))
	a.infof("Push:   %s to %s (%s)", clean(p.branch), clean(remote.Name), clean(hideUserInfo(remote.URL)))
	if !o.yes {
		if err := a.confirmPR(ctx, store, b, v, againCommand(cmd, []string{key})); err != nil {
			return err
		}
	}
	text := newGuestText(a.errOut, 64<<10)
	if o.base != "" {
		if err := a.checkRemoteBase(ctx, store, p, text); err != nil {
			return err
		}
	}
	a.infof("Pushing the branch...")
	if err := store.Push(ctx, remote.URL, b.Work.Commit, p.branch, text); err != nil {
		return &cmdError{msg: "cannot push the branch " + clean(p.branch) + ": " + err.Error(),
			hint: fmt.Sprintf("Read the messages of git above. The branch is in your repository. When the remote branch has other commits, give another name with --branch. To push with the settings of the repository, run: git push %s %s", clean(remote.Name), clean(p.branch))}
	}
	opened, err := a.openPR(ctx, p)
	if err != nil {
		return err
	}
	return a.printPR(b, opened)
}

// prBranch makes the branch with the work of sb. The names in b are valid.
// named tells that the commit with the files of the sandbox has a message that
// describes the work.
//
// The sandbox of a task also has the files that the check made. So prBranch
// uses the saved result of the attempt, when the user does not want the files
// of the sandbox.
func (a *app) prBranch(cmd *cobra.Command, c *client.Client, sb *api.Sandbox, o prOpts) (b *api.SandboxBranch, named bool, err error) {
	ctx, name := cmd.Context(), clean(sb.Name)
	t, at, err := a.prAttempt(ctx, c, sb)
	if err != nil {
		return nil, false, err
	}
	saved := at != nil && at.Result != nil
	switch {
	case o.from == "result" && !saved:
		return nil, false, &cmdError{msg: "sandbox " + name + " has no saved result", hint: "Leave out --from. Only the sandbox of a task has a saved result, after its agent ended."}
	case saved && o.from != "sandbox":
		if o.committed || o.message != "" {
			return nil, false, usagef(cmd, "sandbox %s has the saved result of a task, and its commits do not change: use --committed and --message only with --from sandbox", name)
		}
		which := fmt.Sprintf("attempt %d of task %s", at.Number, clean(t.Name))
		if at.Result.Work.Base == at.Result.Work.Commit {
			for _, w := range at.Result.Work.Warnings {
				a.warnf("%s", clean(w))
			}
			return nil, false, &cmdError{msg: which + " changed no file", hint: "To use the files that the sandbox has now, add: --from sandbox"}
		}
		if b, err = c.PickTaskAttempt(ctx, t.Id, at.Number, o.branch); err != nil {
			return nil, false, a.taskErr(err)
		}
		if err := checkPRBranch(b); err != nil {
			return nil, false, err
		}
		has, err := hasResult(ctx, b, at.Result.Work.Commit)
		if err != nil {
			return nil, false, &cmdError{msg: "cannot compare the branch " + clean(b.Branch) + " with the saved result: " + err.Error()}
		}
		if !has {
			return nil, false, &cmdError{msg: fmt.Sprintf("the branch %s has newer work of the sandbox than the saved result of %s", clean(b.Branch), which),
				hint: "Nothing was pushed, and the branch stays as it is. To use the files that the sandbox has now, give: --from sandbox. To use the saved result, give another name with: --branch NAME"}
		}
		a.infof("The branch has the saved result of %s. To use the files that the sandbox has now, add: --from sandbox", which)
		return b, true, nil
	}
	req := api.SandboxBranchCreate{}
	if o.branch != "" {
		req.Branch = &o.branch
	}
	if o.committed {
		req.Committed = ptr(true)
	}
	switch {
	case o.message != "":
		req.Message = &o.message
	case t != nil:
		// The daemon uses the same text for the commit of a result.
		line, _, _ := strings.Cut(strings.TrimSpace(t.Prompt), "\n")
		req.Message = ptr(shortText(line, 72))
	}
	op, err := a.runCheckpointOp(ctx, c, "branch", sb.Name, func(ctx context.Context) (*api.Operation, error) {
		op, err := c.CreateBranch(ctx, sb.Id, req)
		return op, a.oldDaemonErr(err, "make a branch from a sandbox")
	})
	if err != nil {
		return nil, false, err
	}
	if b = op.Branch; b == nil {
		return nil, false, &sandpitError{msg: "the daemon did not return the branch"}
	}
	if b.Branch == "" {
		for _, w := range b.Work.Warnings {
			a.warnf("%s", clean(w))
		}
		return nil, false, &cmdError{msg: "sandbox " + name + " has no work: there is no new commit and no changed file", hint: "Look at its files with: sandpit exec " + name + " -- git status"}
	}
	return b, req.Message != nil, checkPRBranch(b)
}

// checkPRBranch checks the names that the daemon returned.
func checkPRBranch(b *api.SandboxBranch) error {
	if !workspace.ValidBranch(b.Branch) || !workspace.ValidObjectID(b.Work.Commit) || !workspace.ValidObjectID(b.Work.Base) {
		return &sandpitError{msg: "the daemon returned a branch that is not valid"}
	}
	return nil
}

// hasResult tells if the branch b has the files of the commit result, which
// is the saved result of an attempt. The daemon leaves a branch as it is when
// it has newer work of the sandbox, because the result would undo this work.
// The branch then does not have the result, and pr must not publish it as the
// result. A branch that moved forward to the result has another commit with
// the same files.
func hasResult(ctx context.Context, b *api.SandboxBranch, result string) (bool, error) {
	if b.Work.Commit == result {
		return true, nil
	}
	store, err := workspace.OpenObjects(ctx, b.Work.Repository)
	if err != nil {
		return false, err
	}
	defer store.Close()
	want, err := store.TreeOf(ctx, result)
	if err != nil {
		return false, err
	}
	got, err := store.TreeOf(ctx, b.Work.Commit)
	return err == nil && got == want, err
}

// prAttempt returns the task and the attempt of the sandbox sb, or nil.
func (a *app) prAttempt(ctx context.Context, c *client.Client, sb *api.Sandbox) (*api.Task, *api.TaskAttempt, error) {
	if sb.Labels == nil || (*sb.Labels)[taskLabel] == "" {
		return nil, nil, nil
	}
	t, err := c.GetTask(ctx, (*sb.Labels)[taskLabel])
	if client.IsNotFound(err) || client.IsNotImplemented(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	for i, at := range t.Attempts {
		if strconv.Itoa(at.Number) == (*sb.Labels)[attemptLabel] && at.SandboxId != nil && *at.SandboxId == sb.Id {
			return t, &t.Attempts[i], nil
		}
	}
	return nil, nil, nil
}

// prView is what a pull request shows: the commits and the changes of the
// branch that the base branch of the remote does not have. With no push, these
// are the commits and the changes of the sandbox.
type prView struct {
	// from is the commit that the changes start from.
	from  string
	count int
	// commits are the newest commits, and own the ones from the sandbox.
	commits, own []api.WorkCommit
	// local is the number of commits that are not from the sandbox.
	local int
}

func newPRView(b *api.SandboxBranch) *prView {
	return &prView{from: b.Work.Base, count: b.Work.CommitCount, commits: b.Work.Commits, own: b.Work.Commits}
}

// compare finds the commits that the branch base of remote does not have. The
// repository knows the state of the remote at the last fetch. When it does not
// know the branch, compare uses all branches of the remote.
func (v *prView) compare(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch, remote, base string) error {
	refs, err := workspace.Refs(ctx, b.Work.Repository)
	if err != nil {
		return err
	}
	var one, all []string
	for _, r := range refs {
		if name, ok := strings.CutPrefix(r.Name, "refs/remotes/"+remote+"/"); ok {
			all = append(all, r.Object)
			if name == base {
				one = append(one, r.Object)
			}
		}
	}
	if len(one) > 0 {
		all = one
	}
	have, err := store.HasCommits(ctx, all)
	if err != nil {
		return err
	}
	tips := slices.Sorted(maps.Keys(have))
	from, err := store.MergeBase(ctx, b.Work.Commit, tips)
	if err != nil || from == "" {
		return err
	}
	count, err := store.CountCommits(ctx, []string{b.Work.Commit}, tips)
	if err != nil || count == 0 {
		// The remote has all commits. Then the user sees the work.
		return err
	}
	if v.local, err = store.CountCommits(ctx, []string{b.Work.Base}, tips); err != nil {
		return err
	}
	list, err := store.Log(ctx, b.Work.Commit, tips, maxPRCommits)
	if err != nil {
		return err
	}
	v.from, v.count, v.commits, v.own = from, count, nil, nil
	for _, c := range list {
		wc := api.WorkCommit{Id: c.ID, Author: c.Author, Subject: c.Subject, Time: c.Time}
		v.commits = append(v.commits, wc)
		if isOwn(b, c.ID) {
			v.own = append(v.own, wc)
		}
	}
	return nil
}

// localWarning tells that the push publishes commits that are not from the
// sandbox.
func localWarning(v *prView, p prPlan) string {
	if v.local == 0 {
		return ""
	}
	where := "the remote " + clean(p.target.Name)
	if p.base != "" {
		where = "the branch " + clean(p.base) + " of " + where
	}
	if v.local == 1 {
		return "The pull request also has 1 commit that is not from the sandbox, because " + where + " does not have it. The push publishes this commit."
	}
	return fmt.Sprintf("The pull request also has %d commits that are not from the sandbox, because %s does not have them. The push publishes these commits.", v.local, where)
}

// isOwn tells if a commit is from the sandbox.
func isOwn(b *api.SandboxBranch, id string) bool {
	return slices.ContainsFunc(b.Work.Commits, func(c api.WorkCommit) bool { return c.Id == id })
}

// againCommand is the command line of cmd with --yes, for a hint. It is "" when
// the command is long or has text that a terminal does not show.
func againCommand(cmd *cobra.Command, args []string) string {
	words := append(strings.Fields(cmd.CommandPath()), "--yes")
	cmd.Flags().Visit(func(f *pflag.Flag) {
		switch {
		case f.Name == "yes":
		case f.Value.Type() == "bool" && f.Value.String() == "true":
			words = append(words, "--"+f.Name)
		default:
			words = append(words, "--"+f.Name+"="+shellquote.Word(f.Value.String()))
		}
	})
	if len(args) > 0 {
		words = append(words, shellquote.Command(args...))
	}
	s := strings.Join(words, " ")
	if len(s) > maxAgainCommand || clean(s) != s || strings.Contains(s, "\n") {
		return ""
	}
	return s
}

// prBody reads the text of the pull request.
func (a *app) prBody(o prOpts) (string, error) {
	if o.bodyFile == "" {
		return o.body, nil
	}
	in := a.stdin
	if o.bodyFile != "-" {
		f, err := os.Open(o.bodyFile)
		if err != nil {
			return "", &cmdError{msg: "cannot read the text of the pull request: " + err.Error()}
		}
		defer f.Close()
		in = f
	}
	b, err := io.ReadAll(io.LimitReader(in, 1<<20))
	if err != nil {
		return "", &cmdError{msg: "cannot read the text of the pull request: " + err.Error()}
	}
	return string(b), nil
}

// defaultPRTitle returns the subject of the oldest commit from the sandbox.
// When the agent made no commit, Sandpit made this commit, and its message
// does not describe the work: standard is then true. named tells that it does.
func defaultPRTitle(o prOpts, b *api.SandboxBranch, v *prView, named bool) (title string, standard bool) {
	title = b.Branch
	if n := len(v.own); n > 0 {
		if t := strings.TrimSpace(oneLine(v.own[n-1].Subject)); t != "" {
			title = shortText(t, maxPRTitle)
		}
	}
	return title, !named && !o.committed && b.Work.Uncommitted != 0 && b.Work.CommitCount == 1
}

// prTitle returns the title of the user or the default title. It asks for a
// title when the default one does not describe the work.
func (a *app) prTitle(o prOpts, b *api.SandboxBranch, v *prView, named bool) (string, error) {
	if t := strings.TrimSpace(o.title); t != "" {
		return t, nil
	}
	title, standard := defaultPRTitle(o, b, v, named)
	if !standard {
		return title, nil
	}
	if o.yes || !a.canAsk() {
		a.infof("The agent made no commit, so the title is a standard text. Set the title with: --title TEXT")
		return title, nil
	}
	fmt.Fprintf(a.errOut, "The agent made no commit. Title of the pull request [%s]: ", clean(title))
	ans, err := a.readLine()
	if err != nil {
		return "", &cmdError{msg: "no answer: " + err.Error(), hint: prNotPushed(b)}
	}
	if ans != "" {
		title = ans
	}
	return title, nil
}

// prCommitList is the default text of a pull request with more than one
// commit.
func prCommitList(v *prView) string {
	if len(v.own) < 2 {
		return ""
	}
	var s strings.Builder
	for _, c := range slices.Backward(v.own) {
		s.WriteString("- " + shortText(oneLine(c.Subject), maxPRTitle) + "\n")
	}
	return s.String()
}

// showBranch prints the commits and the changes of a branch.
func (a *app) showBranch(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch, v *prView, patch bool) error {
	state := "has the work already"
	switch {
	case b.Created:
		state = "is new"
	case b.Moved:
		state = "moved forward"
	}
	fmt.Fprintf(a.out, "Repository: %s\nBranch:     %s (%s)\n\n%s after %.10s:\n", clean(b.Work.Repository), clean(b.Branch), state, plural(v.count, "commit"), clean(v.from))
	for i, c := range v.commits {
		if i == prShown {
			fmt.Fprintf(a.out, "  ... and %d more\n", v.count-prShown)
			break
		}
		other := ""
		if v.local > 0 && !isOwn(b, c.Id) {
			other = ", not from the sandbox"
		}
		fmt.Fprintf(a.out, "  %.10s %s (%s)%s\n", clean(c.Id), oneLine(c.Subject), oneLine(c.Author), other)
	}
	fmt.Fprintln(a.out)
	if patch {
		if err := a.showBranchPatch(ctx, store, b, v); err != nil {
			return err
		}
	} else if err := a.showBranchFiles(ctx, store, b, v); err != nil {
		return err
	}
	for _, w := range b.Work.Warnings {
		a.warnf("%s", clean(w))
	}
	return nil
}

func (a *app) showBranchFiles(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch, v *prView) error {
	d, err := branchFiles(ctx, store, b, v)
	if err != nil {
		return err
	}
	for i, c := range d.Changes {
		if i == prShown {
			fmt.Fprintf(a.out, "  ... and %d more\n", len(d.Changes)-prShown)
			break
		}
		lines := fmt.Sprintf("+%d -%d", c.LinesAdded, c.LinesDeleted)
		if c.Binary {
			lines = "binary"
		}
		fmt.Fprintf(a.out, "  %-12s %s (%s)\n", string(c.Kind), oneLine(c.Path), lines)
	}
	sum := d.Totals()
	fmt.Fprintf(a.out, "%s, +%d -%d lines\n", plural(sum.Files, "file"), sum.LinesAdded, sum.LinesDeleted)
	if w := toolWarning(d); w != "" {
		a.warnf("%s", w)
	}
	return nil
}

func (a *app) showBranchPatch(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch, v *prView) error {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(store.Diff(ctx, pw, workspace.CloneDiffOptions{Context: review.DefaultContext}, v.from, b.Work.Commit, nil))
	}()
	err := a.copyPatch(pr, a.useColor("auto"))
	pr.CloseWithError(io.ErrClosedPipe)
	return err
}

// prNotPushed is the hint when the user does not push.
func prNotPushed(b *api.SandboxBranch) string {
	return "The branch " + clean(b.Branch) + " is in your repository. Nothing was pushed."
}

// branchStays adds to the error of prRemote that the branch is in the
// repository already, and how to go on.
func branchStays(err error, b *api.SandboxBranch) error {
	var e *cmdError
	if !errors.As(err, &e) {
		return err
	}
	hint := prNotPushed(b) + " Correct the remote, then run the same command again."
	if e.hint != "" {
		hint = e.hint + "\n" + hint
	}
	return &cmdError{msg: e.msg, hint: hint}
}

// confirmPR asks for the push. The answer d shows the patch. again is the
// command that pushes with no question, or "".
func (a *app) confirmPR(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch, v *prView, again string) error {
	local := prNotPushed(b)
	if !a.canAsk() {
		if again == "" {
			return &cmdError{msg: "this command needs a confirmation", hint: local + " To push it, run the same command again with --yes."}
		}
		return &cmdError{msg: "this command needs a confirmation", hint: local + " To push it, run: " + again}
	}
	for {
		fmt.Fprint(a.errOut, "Push the branch and open a pull request? [y/N/d, d shows the patch] ")
		ans, err := a.readLine()
		if err != nil {
			return &cmdError{msg: "no answer: " + err.Error(), hint: local}
		}
		switch strings.ToLower(ans) {
		case "y", "yes":
			return nil
		case "d", "diff":
			if err := a.showBranchPatch(ctx, store, b, v); err != nil {
				return err
			}
		default:
			return &stopError{code: exitFailed, msg: "cancelled", hint: local}
		}
	}
}

// prRemote returns the remote for the push and the remote that gets the pull
// request: the remote upstream when it exists, as gh does. ignored are the
// settings of the repository that the push does not use.
func prRemote(ctx context.Context, repo string, o prOpts) (push, target workspace.Remote, ignored []string, err error) {
	rs, err := workspace.ListRemotes(ctx, repo)
	if err != nil {
		return push, target, nil, &cmdError{msg: "cannot read the remotes: " + err.Error()}
	}
	find := func(name string) (workspace.Remote, bool) {
		i := slices.IndexFunc(rs.List, func(r workspace.Remote) bool { return r.Name == name })
		if name == "" || i < 0 {
			return workspace.Remote{}, false
		}
		return rs.List[i], true
	}
	// refused tells why the push cannot use a remote that exists.
	refused := func(name string) error {
		why, ok := rs.Refused[name]
		if !ok {
			return nil
		}
		return &cmdError{msg: fmt.Sprintf("Sandpit cannot push to the remote %s: %s", clean(name), why),
			hint: "Give it an HTTPS or SSH URL, or an absolute path: git remote set-url " + shellquote.Word(name) + " URL"}
	}
	ok := false
	if o.remote != "" {
		if push, ok = find(o.remote); !ok {
			if err := refused(o.remote); err != nil {
				return push, target, nil, err
			}
			return push, target, nil, &cmdError{msg: fmt.Sprintf("the repository has no remote %q that Sandpit can push to", o.remote), hint: "See the remotes with: git remote -v"}
		}
	} else if push, ok = find(rs.Default); !ok {
		if err := refused(rs.Default); err != nil {
			return push, target, nil, err
		}
		if push, ok = find("origin"); !ok && len(rs.List) == 1 {
			push, ok = rs.List[0], true
		}
	}
	if !ok {
		if err := refused("origin"); err != nil {
			return push, target, nil, err
		}
		hint := "Add one with: git remote add origin URL"
		if len(rs.List) > 1 {
			hint = "Give one with --remote. See the remotes with: git remote -v"
		}
		return push, target, nil, &cmdError{msg: "there is no remote for the push", hint: hint}
	}
	if target, ok = find("upstream"); !ok {
		target = push
	}
	return push, target, rs.Ignored, nil
}

// hideUserInfo removes the user and the password from a URL.
func hideUserInfo(u string) string {
	if v, err := url.Parse(u); err == nil && v.User != nil && v.Scheme != "ssh" {
		v.User = nil
		return v.String()
	}
	return u
}

// prPlan is a pull request to open.
type prPlan struct {
	branch, base, title, body string
	draft                     bool
	remote, target            workspace.Remote
}

// checkBase refuses a pull request from a branch into the same branch.
func (p *prPlan) checkBase() error {
	if p.base == p.branch && p.remote.URL == p.target.URL {
		return &cmdError{msg: fmt.Sprintf("the branch %s is the base of the pull request", clean(p.branch)), hint: "Give another branch with --branch."}
	}
	return nil
}

// checkRemoteBase refuses a base branch that the remote of the pull request
// does not have. Else only gh refuses it, after the push. It connects to the
// remote, so pr calls it only after the yes of the user. When there is no
// answer, it only warns, because the push tells the cause. When Git would ask
// for a login, there is no check, because the push would ask again.
func (a *app) checkRemoteBase(ctx context.Context, store *workspace.ObjectStore, p prPlan, text io.Writer) error {
	if p.target.URL != p.remote.URL {
		// The credentials of the user go only to the host of the push. pr
		// opens no pull request on another host.
		from, ok := workspace.ParseHosted(p.remote.URL)
		to, ok2 := workspace.ParseHosted(p.target.URL)
		if !ok || !ok2 || from.Host != to.Host {
			return nil
		}
	}
	has, err := store.HasRemoteBranch(ctx, p.target.URL, p.base, text)
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, workspace.ErrRemoteAsks):
		a.infof("Git asks for your login, so pr does not first check that the remote %s has the branch %s.", clean(p.target.Name), clean(p.base))
	case err != nil:
		a.warnf("cannot check that the remote %s has the branch %s: %s", clean(p.target.Name), clean(p.base), clean(err.Error()))
	case !has:
		return &cmdError{msg: fmt.Sprintf("the remote %s has no branch %s", clean(p.target.Name), clean(p.base)),
			hint: "Nothing was pushed. Give a branch of the remote with --base, or push this branch first."}
	}
	return nil
}

// checkExpected refuses a push or a pull request to another URL than the user
// agreed to: --expect-remote and --expect-target.
func (p *prPlan) checkExpected(o prOpts) error {
	for _, x := range []struct {
		what, want string
		remote     workspace.Remote
	}{{"push", o.expectRemote, p.remote}, {"pull request", o.expectTarget, p.target}} {
		if now := hideUserInfo(x.remote.URL); x.want != "" && now != hideUserInfo(x.want) {
			return &cmdError{msg: fmt.Sprintf("the remote for the %s changed: %s has the URL %s now, and not %s", x.what, clean(x.remote.Name), clean(now), clean(hideUserInfo(x.want))),
				hint: "Nothing was pushed. Look at the changes again. If you did not change the remote, the agent did it: see the remotes with: git remote -v"}
		}
	}
	return nil
}

// prOpened is the result of openPR.
type prOpened struct {
	// URL is the page of the pull request, or the page for a new one.
	URL string `json:"url,omitempty"`
	// Opened tells that there is a pull request. Else the user opens it on
	// the page.
	Opened bool `json:"opened,omitempty"`
	// Note tells why pr did not open the pull request.
	Note string `json:"note,omitempty"`
}

// openPR opens the pull request with gh, or returns the URL of the page for a
// new one. It returns the URL of a pull request that exists.
func (a *app) openPR(ctx context.Context, p prPlan) (prOpened, error) {
	from, ok := workspace.ParseHosted(p.remote.URL)
	to, ok2 := workspace.ParseHosted(p.target.URL)
	if !ok || !ok2 || from.Host != to.Host {
		note := "The branch is on the remote " + clean(p.remote.Name) + ". Open the pull request on its web page."
		a.infof("%s", note)
		return prOpened{Note: note}, nil
	}
	page := newPRPage(p, from, to)
	manual := func(why string) (prOpened, error) {
		a.infof("%s", why)
		if page == "" {
			next := "The branch is pushed. Open the pull request on the web page of " + clean(to.Host) + "."
			a.infof("%s", next)
			return prOpened{Note: why + " " + next}, nil
		}
		a.infof("The branch is pushed. Open the pull request on this page:")
		return prOpened{URL: page, Note: why}, nil
	}
	gh, err := exec.LookPath("gh")
	if err != nil {
		return manual("gh is not installed.")
	}
	if _, err := runGH(ctx, gh, "", "auth", "status", "--hostname", to.Host); err != nil {
		return manual("gh has no login for " + clean(to.Host) + ". To use gh, run: gh auth login --hostname " + clean(to.Host))
	}
	repo := to.Host + "/" + to.Owner + "/" + to.Name
	head := p.branch
	if from.Owner != to.Owner {
		head = from.Owner + ":" + p.branch
	}
	if out, err := runGH(ctx, gh, "", "pr", "list", "--repo", repo, "--head", p.branch, "--state", "open", "--json", "url,headRepositoryOwner", "--limit", "20"); err == nil {
		var list []struct {
			URL   string `json:"url"`
			Owner struct {
				Login string `json:"login"`
			} `json:"headRepositoryOwner"`
		}
		_ = json.Unmarshal([]byte(out), &list)
		for _, pr := range list {
			if strings.EqualFold(pr.Owner.Login, from.Owner) && strings.HasPrefix(pr.URL, "https://") {
				a.infof("The open pull request has the new commits:")
				return prOpened{URL: pr.URL, Opened: true}, nil
			}
		}
	}
	args := []string{"pr", "create", "--repo", repo, "--head", head, "--title=" + p.title, "--body-file", "-"}
	if p.base != "" {
		args = append(args, "--base", p.base)
	}
	if p.draft {
		args = append(args, "--draft")
	}
	out, err := runGH(ctx, gh, p.body, args...)
	if err != nil {
		hint := "The branch is pushed."
		if page != "" {
			hint += " Open the pull request on this page: " + page
		}
		return prOpened{}, &cmdError{msg: "gh cannot open the pull request: " + oneLine(err.Error()), hint: hint}
	}
	lines := strings.Fields(out)
	for _, l := range slices.Backward(lines) {
		if strings.HasPrefix(l, "https://") {
			return prOpened{URL: l, Opened: true}, nil
		}
	}
	return prOpened{Note: strings.TrimSpace(out), Opened: true}, nil
}

// runGH runs gh in a folder that is not a repository, so that gh reads no
// Git configuration that an agent can change.
func runGH(ctx context.Context, gh, stdin string, args ...string) (string, error) {
	dir, err := os.MkdirTemp("", "sandpit-gh-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, ghTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, gh, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GIT_CEILING_DIRECTORIES="+dir, "NO_COLOR=1")
	cmd.Stdin = strings.NewReader(stdin)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if s := strings.TrimSpace(errOut.String()); s != "" {
			return "", fmt.Errorf("%s", shortText(s, 500))
		}
		return "", err
	}
	return out.String(), nil
}

// newPRPage returns the URL of the page for a new pull request, or "" for a
// service that Sandpit does not know.
func newPRPage(p prPlan, from, to workspace.HostedRepo) string {
	esc := url.PathEscape
	// A branch can have slashes, and these services accept them.
	branch := strings.ReplaceAll(esc(p.branch), "%2F", "/")
	base := strings.ReplaceAll(esc(p.base), "%2F", "/")
	repo := func(r workspace.HostedRepo) string { return "https://" + r.Host + "/" + r.Owner + "/" + r.Name }
	switch {
	case strings.Contains(to.Host, "gitlab"):
		q := url.Values{"merge_request[source_branch]": {p.branch}}
		if p.base != "" && from == to {
			q.Set("merge_request[target_branch]", p.base)
		}
		return repo(from) + "/-/merge_requests/new?" + q.Encode()
	case to.Host == "bitbucket.org":
		return repo(from) + "/pull-requests/new?" + url.Values{"source": {p.branch}}.Encode()
	case strings.Contains(to.Host, "github"):
		if from.Owner != to.Owner {
			branch = esc(from.Owner) + ":" + branch
		}
		if base != "" {
			branch = base + "..." + branch
		}
		return repo(to) + "/compare/" + branch + "?expand=1"
	}
	return ""
}

// prResult is the JSON output of pr.
type prResult struct {
	*api.SandboxBranch
	prOpened
	// Preview is the pull request that pr did not open. Only with --no-push.
	Preview *prPreview `json:"pull_request,omitempty"`
}

func (a *app) printPR(b *api.SandboxBranch, o prOpened) error {
	switch {
	case a.jsonOut():
		return a.printJSON(prResult{SandboxBranch: b, prOpened: o})
	case o.URL != "":
		_, err := fmt.Fprintln(a.out, clean(o.URL))
		return err
	case a.quiet:
		_, err := fmt.Fprintln(a.out, clean(b.Branch))
		return err
	}
	return nil
}
