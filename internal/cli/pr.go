package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The command "sandpit pr": a pull request from the work of a sandbox.
//
//  1. The daemon makes a branch of the host repository from the work
//     (createSandboxBranch).
//  2. The CLI shows the commits and the changes, and asks.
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
)

type prOpts struct {
	branch, base, title, body, bodyFile, remote, message string
	draft, committed, yes, noPush, patch                 bool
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

The push does not run the hooks of the repository and does not use its
settings for connections, because an agent can change them. It uses your own
Git configuration. Pr never pushes with force. Run pr again after more work of
the agent: the branch moves forward, and an open pull request gets the new
commits.`,
		Example: `  sandpit pr claude-my-app
  sandpit pr claude-my-app --branch fix-login --title "Fix the login" --draft
  sandpit pr claude-my-app --no-push`,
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
	req := api.SandboxBranchCreate{}
	if o.branch != "" {
		req.Branch = &o.branch
	}
	if o.committed {
		req.Committed = ptr(true)
	}
	if o.message != "" {
		req.Message = &o.message
	}
	op, err := a.runCheckpointOp(ctx, c, "branch", sb.Name, func(ctx context.Context) (*api.Operation, error) {
		op, err := c.CreateBranch(ctx, sb.Id, req)
		return op, a.oldDaemonErr(err, "no branches from a sandbox")
	})
	if err != nil {
		return err
	}
	b := op.Branch
	if b == nil {
		return &sandpitError{msg: "the daemon did not return the branch"}
	}
	if b.Branch == "" {
		return &cmdError{msg: "sandbox " + clean(sb.Name) + " has no work: there is no new commit and no changed file", hint: "Look at its files with: sandpit exec " + clean(sb.Name) + " -- git status"}
	}
	if !workspace.ValidBranch(b.Branch) || !workspace.ValidObjectID(b.Work.Commit) || !workspace.ValidObjectID(b.Work.Base) {
		return &sandpitError{msg: "the daemon returned a branch that is not valid"}
	}
	store, err := workspace.OpenObjects(ctx, b.Work.Repository)
	if err != nil {
		return &cmdError{msg: "cannot read the repository: " + err.Error()}
	}
	defer store.Close()
	if !a.jsonOut() && !a.quiet {
		if err := a.showBranch(ctx, store, b, o.patch); err != nil {
			return err
		}
	}
	if o.noPush {
		return a.printPR(b, "")
	}
	remote, target, err := a.prRemote(ctx, b.Work.Repository, o)
	if err != nil {
		return err
	}
	p := prPlan{branch: b.Branch, base: o.base, title: prTitle(o, b), body: body, draft: o.draft, remote: remote, target: target}
	if body == "" && !flagChanged(fs, "body") && !flagChanged(fs, "body-file") {
		p.body = prCommitList(b)
	}
	if p.base == "" {
		p.base = target.Head
	}
	if p.base == p.branch && remote.URL == target.URL {
		return &cmdError{msg: fmt.Sprintf("the branch %s is the base of the pull request", clean(p.branch)), hint: "Give another branch with --branch."}
	}
	a.infof("Title:  %s", clean(p.title))
	a.infof("Push:   %s to %s (%s)", clean(p.branch), clean(remote.Name), clean(hideUserInfo(remote.URL)))
	if !o.yes {
		if err := a.confirmPR(ctx, store, b, sb.Name); err != nil {
			return err
		}
	}
	a.infof("Pushing the branch...")
	text := newGuestText(a.errOut, 64<<10)
	if err := store.Push(ctx, remote.URL, b.Work.Commit, p.branch, text); err != nil {
		return &cmdError{msg: "cannot push the branch " + clean(p.branch) + ": " + err.Error(),
			hint: fmt.Sprintf("Read the messages of git above. The branch is in your repository. When the remote branch has other commits, give another name with --branch. To push with the settings of the repository, run: git push %s %s", clean(remote.Name), clean(p.branch))}
	}
	link, err := a.openPR(ctx, p)
	if err != nil {
		return err
	}
	return a.printPR(b, link)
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

// prTitle returns the title: the subject of the oldest commit that the
// daemon gave.
func prTitle(o prOpts, b *api.SandboxBranch) string {
	if t := strings.TrimSpace(o.title); t != "" {
		return t
	}
	if n := len(b.Work.Commits); n > 0 {
		if t := strings.TrimSpace(oneLine(b.Work.Commits[n-1].Subject)); t != "" {
			return shortText(t, maxPRTitle)
		}
	}
	return b.Branch
}

// prCommitList is the default text of a pull request with more than one
// commit.
func prCommitList(b *api.SandboxBranch) string {
	if len(b.Work.Commits) < 2 {
		return ""
	}
	var s strings.Builder
	for _, c := range slices.Backward(b.Work.Commits) {
		s.WriteString("- " + shortText(oneLine(c.Subject), maxPRTitle) + "\n")
	}
	return s.String()
}

// showBranch prints the commits and the changes of a branch.
func (a *app) showBranch(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch, patch bool) error {
	state := "has the work already"
	switch {
	case b.Created:
		state = "is new"
	case b.Moved:
		state = "moved forward"
	}
	fmt.Fprintf(a.out, "Repository: %s\nBranch:     %s (%s)\n\n%s after %.10s:\n", clean(b.Work.Repository), clean(b.Branch), state, plural(b.Work.CommitCount, "commit"), clean(b.Work.Base))
	for i, c := range b.Work.Commits {
		if i == prShown {
			fmt.Fprintf(a.out, "  ... and %d more\n", b.Work.CommitCount-prShown)
			break
		}
		fmt.Fprintf(a.out, "  %.10s %s (%s)\n", clean(c.Id), oneLine(c.Subject), oneLine(c.Author))
	}
	fmt.Fprintln(a.out)
	if patch {
		if err := a.showBranchPatch(ctx, store, b); err != nil {
			return err
		}
	} else if err := a.showBranchFiles(ctx, store, b); err != nil {
		return err
	}
	for _, w := range b.Work.Warnings {
		a.warnf("%s", clean(w))
	}
	return nil
}

func (a *app) showBranchFiles(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch) error {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(store.Diff(ctx, pw, workspace.CloneDiffOptions{List: true}, b.Work.Base, b.Work.Commit, nil))
	}()
	d, err := review.ParseGitDiff(pr)
	pr.CloseWithError(io.ErrClosedPipe)
	if err != nil {
		return &cmdError{msg: "cannot compare the branch: " + err.Error()}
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
	var tools []string
	for _, c := range d.Changes {
		if c.New != nil && review.RunsOnHost(c.Path) && !review.RunsInCI(c.Path) {
			tools = append(tools, oneLine(c.Path))
		}
	}
	if len(tools) > 0 {
		a.warnf("Tools on a computer can run %s. Read the changes of these files first.", strings.Join(tools[:min(3, len(tools))], ", "))
	}
	return nil
}

func (a *app) showBranchPatch(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch) error {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(store.Diff(ctx, pw, workspace.CloneDiffOptions{Context: review.DefaultContext}, b.Work.Base, b.Work.Commit, nil))
	}()
	err := a.copyPatch(pr, a.useColor("auto"))
	pr.CloseWithError(io.ErrClosedPipe)
	return err
}

// confirmPR asks for the push. The answer d shows the patch.
func (a *app) confirmPR(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch, name string) error {
	local := "The branch " + clean(b.Branch) + " is in your repository. Nothing was pushed."
	if !a.canAsk() {
		return &cmdError{msg: "this command needs a confirmation", hint: local + " To push it, run: sandpit pr --yes " + clean(name)}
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
			if err := a.showBranchPatch(ctx, store, b); err != nil {
				return err
			}
		default:
			return &cmdError{msg: "cancelled", hint: local}
		}
	}
}

// prRemote returns the remote for the push and the remote that gets the pull
// request: the remote upstream when it exists, as gh does.
func (a *app) prRemote(ctx context.Context, repo string, o prOpts) (push, target workspace.Remote, err error) {
	rs, err := workspace.ListRemotes(ctx, repo)
	if err != nil {
		return push, target, &cmdError{msg: "cannot read the remotes: " + err.Error()}
	}
	find := func(name string) (workspace.Remote, bool) {
		i := slices.IndexFunc(rs.List, func(r workspace.Remote) bool { return r.Name == name })
		if name == "" || i < 0 {
			return workspace.Remote{}, false
		}
		return rs.List[i], true
	}
	ok := false
	if o.remote != "" {
		if push, ok = find(o.remote); !ok {
			return push, target, &cmdError{msg: fmt.Sprintf("the repository has no remote %q that Sandpit can push to", o.remote), hint: "See the remotes with: git remote -v"}
		}
	} else if push, ok = find(rs.Default); !ok {
		if push, ok = find("origin"); !ok && len(rs.List) == 1 {
			push, ok = rs.List[0], true
		}
	}
	if !ok {
		hint := "Add one with: git remote add origin URL"
		if len(rs.List) > 1 {
			hint = "Give one with --remote. See the remotes with: git remote -v"
		}
		return push, target, &cmdError{msg: "there is no remote for the push", hint: hint}
	}
	if len(rs.Ignored) > 0 {
		a.infof("The push does not use these settings of the repository: %s", clean(strings.Join(rs.Ignored, ", ")))
	}
	if target, ok = find("upstream"); !ok {
		target = push
	}
	return push, target, nil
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

// openPR opens the pull request with gh, or returns the URL of the page for a
// new one. It returns the URL of a pull request that exists.
func (a *app) openPR(ctx context.Context, p prPlan) (string, error) {
	from, ok := workspace.ParseHosted(p.remote.URL)
	to, ok2 := workspace.ParseHosted(p.target.URL)
	if !ok || !ok2 || from.Host != to.Host {
		a.infof("The branch is on the remote %s. Open the pull request on its web page.", clean(p.remote.Name))
		return "", nil
	}
	page := newPRPage(p, from, to)
	manual := func(why string) (string, error) {
		a.infof("%s", why)
		if page == "" {
			a.infof("The branch is pushed. Open the pull request on the web page of %s.", clean(to.Host))
			return "", nil
		}
		a.infof("The branch is pushed. Open the pull request on this page:")
		return page, nil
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
				return pr.URL, nil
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
		return "", &cmdError{msg: "gh cannot open the pull request: " + oneLine(err.Error()), hint: hint}
	}
	lines := strings.Fields(out)
	for _, l := range slices.Backward(lines) {
		if strings.HasPrefix(l, "https://") {
			return l, nil
		}
	}
	return strings.TrimSpace(out), nil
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
	// URL is the page of the pull request, or the page for a new one.
	URL string `json:"url,omitempty"`
}

func (a *app) printPR(b *api.SandboxBranch, link string) error {
	switch {
	case a.jsonOut():
		return a.printJSON(prResult{SandboxBranch: b, URL: link})
	case link != "":
		_, err := fmt.Fprintln(a.out, clean(link))
		return err
	case a.quiet:
		_, err := fmt.Fprintln(a.out, clean(b.Branch))
		return err
	}
	return nil
}
