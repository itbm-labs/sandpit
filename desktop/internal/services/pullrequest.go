package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/desktop/internal/opener"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

// A pull request with the work of a sandbox. The CLI does the work ("sandpit
// pr"), so the app and the CLI have the same rules for the remote, the
// credentials and the push:
//
//  1. PreparePullRequest runs "sandpit pr --no-push". The branch is then in
//     the repository of the user, and the app gets the commits and the files.
//  2. OpenPullRequest runs "sandpit pr --yes" with the commit and the URLs of
//     the remotes that the app showed (--expect, --expect-remote and
//     --expect-target). The CLI pushes nothing when one of them is different
//     now: an agent in direct mode can change the remotes at any time.
//
// The page gives the texts of the pull request, and the ID of a preview. The
// sandbox, the branch, the remote and the commit come from the preview.

// Limits of a pull request.
const (
	// maxPullRequests is the most previews that the app keeps.
	maxPullRequests = 20
	maxBranchName   = 255
	// maxPRTitle and maxPRBody are the longest texts in characters. GitHub
	// has the same limit for the body.
	maxPRTitle = 500
	maxPRBody  = 64 << 10
	// maxPRMessage is the longest message of a commit.
	maxPRMessage = 8 << 10
	// preparePRTime also has the start of a stopped sandbox, and openPRTime
	// the push.
	preparePRTime = 10 * time.Minute
	openPRTime    = 15 * time.Minute
)

// PullRequestSource selects the work of a pull request.
type PullRequestSource struct {
	// Branch is the name of the branch. Empty: the default of the CLI.
	Branch string `json:"branch,omitempty"`
	// Base is the branch that gets the changes. Empty: the default branch of
	// the remote.
	Base string `json:"base,omitempty"`
	// Message is the message of the commit with the files that are not in a
	// commit. Empty: a standard text.
	Message string `json:"message,omitempty"`
	// From is for the sandbox of a task: "result" (the saved result),
	// "sandbox" (the files that the sandbox has now) or "" (the result when
	// there is one).
	From string `json:"from,omitempty"`
}

// PullRequestPreview is a pull request before the push. The commits and the
// paths come from the sandbox: show them only as text.
type PullRequestPreview struct {
	// ID is for OpenPullRequest.
	ID         string `json:"id"`
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	Base       string `json:"base,omitempty"`
	// Commit is the newest commit of the branch.
	Commit string `json:"commit"`
	// Title and Body are the texts of the CLI for the user to change.
	Title string `json:"title"`
	// TitleIsDefault tells that the agent made no commit, so Title does not
	// describe the work.
	TitleIsDefault bool   `json:"title_is_default"`
	Body           string `json:"body"`
	// Remote and RemoteURL tell where the push goes.
	Remote    string `json:"remote,omitempty"`
	RemoteURL string `json:"remote_url,omitempty"`
	// Target and TargetURL tell which repository gets the pull request, when
	// it is not the one of the push: the remote upstream of a fork.
	Target    string `json:"target,omitempty"`
	TargetURL string `json:"target_url,omitempty"`
	// Problem and ProblemHint tell why the branch cannot go to a remote.
	// OpenPullRequest then fails.
	Problem      string              `json:"problem,omitempty"`
	ProblemHint  string              `json:"problem_hint,omitempty"`
	CommitCount  int                 `json:"commit_count"`
	Commits      []PullRequestCommit `json:"commits"`
	FileCount    int                 `json:"file_count"`
	LinesAdded   int                 `json:"lines_added"`
	LinesDeleted int                 `json:"lines_deleted"`
	Files        []PullRequestFile   `json:"files"`
	Warnings     []string            `json:"warnings"`
}

// PullRequestCommit is a commit that the pull request gets.
type PullRequestCommit struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	// Local tells that the commit is not from the sandbox. The push publishes
	// it too.
	Local bool `json:"local,omitempty"`
}

// PullRequestFile is a file that the pull request changes.
type PullRequestFile struct {
	Path string `json:"path"`
	// Change is added, modified, deleted and so on (api.ReviewChangeKind).
	Change       string `json:"change"`
	Binary       bool   `json:"binary,omitempty"`
	LinesAdded   int    `json:"lines_added"`
	LinesDeleted int    `json:"lines_deleted"`
}

// PullRequestText are the texts of the user.
type PullRequestText struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	// Draft opens the pull request as a draft.
	Draft bool `json:"draft,omitempty"`
}

// PullRequestResult is the result of OpenPullRequest.
type PullRequestResult struct {
	// Pushed is false when the user did not agree to the push.
	Pushed bool `json:"pushed"`
	// Opened tells that there is a pull request. Else the user opens it on the
	// page of URL.
	Opened bool `json:"opened"`
	// URL is the page of the pull request, or the page for a new one, or "".
	URL string `json:"url,omitempty"`
	// Note tells why the app did not open the pull request.
	Note string `json:"note,omitempty"`
}

// cliPullRequest is the JSON output of "sandpit pr".
type cliPullRequest struct {
	Branch string `json:"branch"`
	Work   struct {
		Repository string `json:"repository"`
		Commit     string `json:"commit"`
	} `json:"work"`
	URL    string `json:"url"`
	Opened bool   `json:"opened"`
	Note   string `json:"note"`
	PR     *struct {
		Title          string    `json:"title"`
		TitleIsDefault bool      `json:"title_is_default"`
		Body           string    `json:"body"`
		Base           string    `json:"base"`
		Remote         cliRemote `json:"remote"`
		Target         cliRemote `json:"target"`
		Problem        struct {
			Message string `json:"message"`
			Hint    string `json:"hint"`
		} `json:"problem"`
		CommitCount  int                 `json:"commit_count"`
		Commits      []PullRequestCommit `json:"commits"`
		FileCount    int                 `json:"file_count"`
		LinesAdded   int                 `json:"lines_added"`
		LinesDeleted int                 `json:"lines_deleted"`
		Files        []PullRequestFile   `json:"files"`
		Warnings     []string            `json:"warnings"`
	} `json:"pull_request"`
}

type cliRemote struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// pullRequests keeps the last previews of this app run. The zero value is
// ready.
type pullRequests struct {
	mu   sync.Mutex
	next int
	list []pullRequest
}

type pullRequest struct {
	id, sandbox string
	source      PullRequestSource
	preview     PullRequestPreview
	// remoteURL and targetURL are the URLs as the CLI gave them.
	remoteURL, targetURL string
}

func (p *pullRequests) add(x pullRequest) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next++
	x.id = "pr-" + strconv.Itoa(p.next)
	p.list = append(p.list, x)
	if n := len(p.list) - maxPullRequests; n > 0 {
		p.list = append([]pullRequest(nil), p.list[n:]...)
	}
	return x.id
}

func (p *pullRequests) get(id string) (pullRequest, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, x := range p.list {
		if x.id == id {
			return x, true
		}
	}
	return pullRequest{}, false
}

// PreparePullRequest makes a branch in the repository of the user from the
// work of a sandbox, and returns what a pull request with it has. It pushes
// nothing, and it does not change the files of the user.
func (s *SandboxService) PreparePullRequest(ctx context.Context, id string, src PullRequestSource) (*PullRequestPreview, error) {
	if err := checkID("sandbox", id); err != nil {
		return nil, err
	}
	for _, b := range []struct{ what, name string }{{"branch", src.Branch}, {"base branch", src.Base}} {
		if b.name != "" && (len(b.name) > maxBranchName || !workspace.ValidBranch(b.name)) {
			return nil, &Error{Code: CodeInvalid, Message: quoteText(b.name) + " is not a valid name for the " + b.what, Hint: "Use a name such as fix-login."}
		}
	}
	switch {
	case len(src.Message) > maxPRMessage || strings.ContainsRune(src.Message, 0):
		return nil, invalidf("the message of the commit is not valid")
	case src.From != "" && src.From != "result" && src.From != "sandbox":
		return nil, invalidf("the source must be result, sandbox or empty")
	}
	// The ID stays the same, also when the user renames the sandbox.
	sb, err := s.d.Client.GetSandbox(ctx, id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, preparePRTime)
	defer cancel()
	out, err := s.runPR(ctx, append(prArgs(sb.Id, src), "--no-push"))
	if err != nil {
		return nil, err
	}
	if out.PR == nil {
		return nil, &Error{Code: CodeNotImplemented, Message: "this version of the sandpit command-line tool cannot prepare a pull request", Hint: "Update Sandpit."}
	}
	if !workspace.ValidBranch(out.Branch) || !workspace.ValidObjectID(out.Work.Commit) {
		return nil, errorf(CodeInternal, "sandpit pr returned a branch that is not valid")
	}
	pr := out.PR
	p := PullRequestPreview{
		Repository: cleanText(out.Work.Repository, maxHostPath), Branch: out.Branch, Base: cleanText(pr.Base, maxBranchName), Commit: out.Work.Commit,
		Title: cleanText(pr.Title, utf8.UTFMax*maxPRTitle), TitleIsDefault: pr.TitleIsDefault, Body: pr.Body,
		Remote: cleanText(pr.Remote.Name, maxBranchName), RemoteURL: cleanText(pr.Remote.URL, maxHostPath),
		Problem: cleanText(pr.Problem.Message, maxErrorText), ProblemHint: cleanText(pr.Problem.Hint, maxErrorText),
		CommitCount: pr.CommitCount, Commits: pr.Commits, FileCount: pr.FileCount, LinesAdded: pr.LinesAdded, LinesDeleted: pr.LinesDeleted,
		Files: pr.Files, Warnings: []string{},
	}
	if pr.Target.URL != pr.Remote.URL {
		p.Target, p.TargetURL = cleanText(pr.Target.Name, maxBranchName), cleanText(pr.Target.URL, maxHostPath)
	}
	if p.Commits == nil {
		p.Commits = []PullRequestCommit{}
	}
	if p.Files == nil {
		p.Files = []PullRequestFile{}
	}
	for i := range p.Commits {
		c := &p.Commits[i]
		c.ID, c.Subject, c.Author = cleanText(c.ID, 64), cleanText(c.Subject, maxPRTitle), cleanText(c.Author, 256)
	}
	for i := range p.Files {
		f := &p.Files[i]
		f.Path, f.Change = cleanText(f.Path, maxHostPath), cleanText(f.Change, 32)
	}
	for _, w := range pr.Warnings {
		p.Warnings = append(p.Warnings, cleanText(w, maxErrorText))
	}
	src.Branch, src.Base = out.Branch, pr.Base
	p.ID = s.pulls.add(pullRequest{sandbox: sb.Id, source: src, preview: p, remoteURL: pr.Remote.URL, targetURL: pr.Target.URL})
	return &p, nil
}

// OpenPullRequest pushes the branch of a preview with the Git credentials of
// the user, and opens the pull request. It first asks the user in a native
// dialog. When the sandbox has other work than the preview, or when a remote
// has another URL, it pushes nothing.
func (s *SandboxService) OpenPullRequest(ctx context.Context, preview string, text PullRequestText) (*PullRequestResult, error) {
	title := strings.TrimSpace(text.Title)
	switch {
	case title == "":
		return nil, invalidf("type a title")
	case utf8.RuneCountInString(title) > maxPRTitle || hasControl(title):
		return nil, invalidf("the title is too long or has characters that are not valid")
	case utf8.RuneCountInString(text.Body) > maxPRBody || strings.ContainsRune(text.Body, 0):
		return nil, invalidf("the text is longer than %d characters or has a NUL character", maxPRBody)
	}
	x, ok := s.pulls.get(preview)
	switch {
	case !ok:
		return nil, &Error{Code: CodeNotFound, Message: "the app does not have this preview any more", Hint: "Look at the changes again."}
	case x.preview.Problem != "":
		return nil, &Error{Code: CodeConflict, Message: x.preview.Problem, Hint: x.preview.ProblemHint}
	case x.remoteURL == "" || x.targetURL == "":
		return nil, errorf(CodeInternal, "sandpit pr returned no remote for the push")
	case s.d.Dialogs == nil:
		return nil, errorf(CodeUnavailable, "the app cannot show dialogs")
	}
	p := x.preview
	target := ""
	if p.TargetURL != "" {
		target = "\nPull request in: " + p.TargetURL
	}
	msg := fmt.Sprintf("Push the branch %s to %s and open a pull request?\n\nRepository: %s\nRemote: %s%s\nCommit: %.10s\n\nThe push uses your Git credentials. Each person who can read the remote can then read the changes.",
		p.Branch, p.Remote, p.Repository, p.RemoteURL, target, p.Commit)
	yes, err := s.d.Dialogs.Confirm(ctx, "Open a pull request", msg, "Push")
	if err != nil {
		return nil, err
	}
	if !yes {
		return &PullRequestResult{}, nil
	}
	// A file, because a list of arguments has a limit on some systems.
	f, err := os.CreateTemp("", "sandpit-pr-*.md")
	if err != nil {
		return nil, errorf(CodeInternal, "cannot write the text of the pull request: %v", err)
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(strings.ReplaceAll(text.Body, "\r\n", "\n"))
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, errorf(CodeInternal, "cannot write the text of the pull request: %v", err)
	}
	args := append(prArgs(x.sandbox, x.source), "--yes", "--expect="+p.Commit, "--expect-remote="+x.remoteURL, "--expect-target="+x.targetURL, "--title="+title, "--body-file="+f.Name())
	if text.Draft {
		args = append(args, "--draft")
	}
	ctx, cancel := context.WithTimeout(ctx, openPRTime)
	defer cancel()
	out, err := s.runPR(ctx, args)
	if err != nil {
		return nil, err
	}
	res := &PullRequestResult{Pushed: true, Opened: out.Opened, Note: cleanText(out.Note, maxErrorText)}
	if u, err := opener.ParseURL(out.URL); err == nil {
		res.URL = u.String()
	}
	return res, nil
}

// prArgs returns the arguments of "sandpit pr" for a source.
func prArgs(sandbox string, src PullRequestSource) []string {
	args := []string{"--json", "pr", sandbox}
	for _, f := range []struct{ name, value string }{{"branch", src.Branch}, {"base", src.Base}, {"message", src.Message}, {"from", src.From}} {
		if f.value != "" {
			args = append(args, "--"+f.name+"="+f.value)
		}
	}
	return args
}

// runPR runs "sandpit pr" and reads its JSON output.
func (s *SandboxService) runPR(ctx context.Context, args []string) (*cliPullRequest, error) {
	res, err := s.d.CLI.Output(ctx, args...)
	if err != nil {
		var e *Error
		switch {
		case errors.As(err, &e):
			return nil, e
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return nil, &Error{Code: CodeUnavailable, Message: "the command sandpit pr did not end in time", Hint: "Run it in a terminal to see its messages."}
		case ctx.Err() != nil:
			return nil, ctx.Err()
		}
		return nil, errorf(CodeInternal, "cannot run sandpit pr: %v", err)
	}
	if res.Code != 0 {
		return nil, prError(res)
	}
	var out cliPullRequest
	if err := json.Unmarshal(res.Stdout, &out); err != nil {
		return nil, &Error{Code: CodeInternal, Message: "the app cannot read the answer of sandpit pr", Hint: "Run sandpit pr in a terminal."}
	}
	return &out, nil
}

// prError returns the error of "sandpit pr". Git and the server write the
// reason of a failed push before the report of the CLI, so it is a part of the
// hint.
func prError(res CLIResult) *Error {
	lines := strings.Split(res.Stderr, "\n")
	msg, hint := cliError(lines)
	if msg == "" {
		msg = "sandpit pr failed"
	}
	var reason []string
	for _, l := range lines {
		for _, k := range []string{"remote: ", "fatal: ", "error: ", " ! [", "ERROR: "} {
			if strings.HasPrefix(l, k) && !strings.EqualFold(strings.TrimSpace(l), "error: "+msg) {
				if l = cleanText(l, 200); len(reason) < 6 {
					reason = append(reason, l)
				}
				break
			}
		}
	}
	if strings.Contains(msg, "cannot push the branch") && len(reason) > 0 {
		hint = "Git tells: " + strings.Join(reason, " ") + " " + strings.TrimPrefix(hint, "Read the messages of git above. ")
	}
	return &Error{Code: CodeConflict, Message: msg, Hint: hint}
}
