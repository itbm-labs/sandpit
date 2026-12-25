package cli

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The preview of a pull request: the JSON output of "sandpit pr --no-push".
// It has what the command shows before its question, so that a program, for
// example the desktop app, can ask the user itself. The program then runs
// "sandpit pr --yes" with --expect, --expect-remote and --expect-target, which
// pushes only the commit that the preview had, and only to the same remote.

// maxPreviewFiles is the largest number of files in a preview.
const maxPreviewFiles = 1000

// prPreview is the pull request that "sandpit pr" would open. The texts of
// the commits and the paths come from the sandbox, so they are untrusted.
type prPreview struct {
	Title string `json:"title"`
	// TitleIsDefault tells that the agent made no commit, so Title does not
	// describe the work.
	TitleIsDefault bool   `json:"title_is_default,omitempty"`
	Body           string `json:"body"`
	// Base is the branch that gets the changes. It is empty when the
	// repository does not know the default branch of the remote.
	Base string `json:"base,omitempty"`
	// Remote gets the push, and Target the pull request.
	Remote *prRemoteInfo `json:"remote,omitempty"`
	Target *prRemoteInfo `json:"target,omitempty"`
	// Problem tells why the branch cannot go to a remote.
	Problem *prProblem `json:"problem,omitempty"`
	// From is the commit that the changes start from.
	From        string     `json:"from"`
	CommitCount int        `json:"commit_count"`
	Commits     []prCommit `json:"commits"`
	// LocalCommits is the number of the commits that are not from the
	// sandbox. The push publishes them too.
	LocalCommits int      `json:"local_commits,omitempty"`
	FileCount    int      `json:"file_count"`
	LinesAdded   int      `json:"lines_added"`
	LinesDeleted int      `json:"lines_deleted"`
	Files        []prFile `json:"files"`
	Warnings     []string `json:"warnings"`
}

type prRemoteInfo struct {
	Name string `json:"name"`
	// URL has no user and no password.
	URL string `json:"url"`
}

type prProblem struct {
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

type prCommit struct {
	api.WorkCommit
	// Local tells that the commit is not from the sandbox.
	Local bool `json:"local,omitempty"`
}

type prFile struct {
	Path         string `json:"path"`
	Change       string `json:"change"`
	Binary       bool   `json:"binary,omitempty"`
	LinesAdded   int    `json:"lines_added"`
	LinesDeleted int    `json:"lines_deleted"`
}

// previewPR makes the preview of a branch. remoteErr tells why there is no
// remote.
func previewPR(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch, v *prView, p prPlan, remoteErr error, ignored []string) (*prPreview, error) {
	d, err := branchFiles(ctx, store, b, v)
	if err != nil {
		return nil, err
	}
	sum := d.Totals()
	out := &prPreview{
		Title: p.title, Body: p.body, Base: p.base, From: v.from, CommitCount: v.count, Commits: []prCommit{}, LocalCommits: v.local,
		FileCount: sum.Files, LinesAdded: sum.LinesAdded, LinesDeleted: sum.LinesDeleted, Files: []prFile{}, Warnings: append([]string{}, b.Work.Warnings...),
	}
	var ce *cmdError
	switch {
	case errors.As(remoteErr, &ce):
		out.Problem = &prProblem{Message: ce.msg, Hint: ce.hint}
	case remoteErr != nil:
		out.Problem = &prProblem{Message: remoteErr.Error()}
	default:
		out.Remote = &prRemoteInfo{Name: p.remote.Name, URL: hideUserInfo(p.remote.URL)}
		out.Target = &prRemoteInfo{Name: p.target.Name, URL: hideUserInfo(p.target.URL)}
	}
	for _, c := range v.commits {
		out.Commits = append(out.Commits, prCommit{WorkCommit: c, Local: v.local > 0 && !isOwn(b, c.Id)})
	}
	for _, c := range d.Changes[:min(len(d.Changes), maxPreviewFiles)] {
		out.Files = append(out.Files, prFile{Path: c.Path, Change: string(c.Kind), Binary: c.Binary, LinesAdded: c.LinesAdded, LinesDeleted: c.LinesDeleted})
	}
	if w := toolWarning(d); w != "" {
		out.Warnings = append(out.Warnings, w)
	}
	if w := localWarning(v, p); w != "" {
		out.Warnings = append(out.Warnings, w)
	}
	if w := ignoredNote(ignored); w != "" {
		out.Warnings = append(out.Warnings, w)
	}
	return out, nil
}

// branchFiles compares the branch with the commit that its changes start
// from.
func branchFiles(ctx context.Context, store *workspace.ObjectStore, b *api.SandboxBranch, v *prView) (*review.Diff, error) {
	pr, pw := io.Pipe()
	go func() {
		pw.CloseWithError(store.Diff(ctx, pw, workspace.CloneDiffOptions{List: true}, v.from, b.Work.Commit, nil))
	}()
	d, err := review.ParseGitDiff(pr)
	pr.CloseWithError(io.ErrClosedPipe)
	if err != nil {
		return nil, &cmdError{msg: "cannot compare the branch: " + err.Error()}
	}
	return d, nil
}

// toolWarning names the changed files that a tool on a computer can run. The
// daemon warns about the files that a CI service can run.
func toolWarning(d *review.Diff) string {
	var tools []string
	for _, c := range d.Changes {
		if c.New != nil && review.RunsOnHost(c.Path) && !review.RunsInCI(c.Path) {
			tools = append(tools, oneLine(c.Path))
		}
	}
	if len(tools) == 0 {
		return ""
	}
	return "Tools on a computer can run " + strings.Join(tools[:min(3, len(tools))], ", ") + ". Read the changes of these files first."
}

// ignoredNote tells which settings of the repository the push does not use.
func ignoredNote(ignored []string) string {
	if len(ignored) == 0 {
		return ""
	}
	return "The push does not use these settings of the repository: " + strings.Join(ignored, ", ")
}
