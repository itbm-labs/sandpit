package services

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

const prTip = "4f2a9c1b7e4f2a9c1b7e4f2a9c1b7e4f2a9c1b7e"

const prJSON = `{"branch":"sandpit/box","created":true,"work":{"repository":"/src/app","commit":"` + prTip + `"},
"pull_request":{"title":"Fix \u202e the login","body":"- a\n- b\n","base":"main","remote":{"name":"origin","url":"https://github.com/me/app.git"},"target":{"name":"upstream","url":"https://github.com/acme/app.git"},
"commit_count":1,"commits":[{"id":"` + prTip + `","subject":"Fix","author":"Agent"}],"file_count":1,"lines_added":2,"lines_deleted":1,
"files":[{"path":"a\u001b.txt","change":"modified","lines_added":2,"lines_deleted":1}],"warnings":["Read it."]}}`

func TestPullRequest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.set.Sandbox
	box := e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	var body string
	e.cli.output = func(args []string) (CLIResult, error) {
		if slices.Contains(args, "--no-push") {
			return CLIResult{Stdout: []byte(prJSON)}, nil
		}
		for _, a := range args {
			if name, ok := strings.CutPrefix(a, "--body-file="); ok {
				b, _ := os.ReadFile(name)
				body = string(b)
			}
		}
		return CLIResult{Stdout: []byte(`{"branch":"sandpit/box","url":"https://github.com/acme/app/pull/7","opened":true}`)}, nil
	}
	p, err := s.PreparePullRequest(ctx, "box", PullRequestSource{From: "sandbox", Message: "Work"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Branch != "sandpit/box" || p.Title != "Fix   the login" || p.Body != "- a\n- b\n" || p.Remote != "origin" || p.Target != "upstream" || p.Files[0].Path != "a .txt" || p.Commit != prTip || len(p.Warnings) != 1 {
		t.Errorf("preview %+v", p)
	}
	if got, want := e.cli.all()[0], []string{"--json", "pr", box.Id, "--message=Work", "--from=sandbox", "--no-push"}; !slices.Equal(got, want) {
		t.Errorf("CLI got %q, want %q", got, want)
	}

	// The limit of the title is for characters, not for bytes.
	title := strings.Repeat("\u4fee", maxPRTitle)
	// Nothing goes to the remote before the user agrees in the native dialog.
	text := PullRequestText{Title: " " + title + " ", Body: "Line 1\r\nLine 2", Draft: true}
	if r, err := s.OpenPullRequest(ctx, p.ID, text); err != nil || r.Pushed || len(e.cli.all()) != 1 {
		t.Errorf("no: %+v, %v", r, err)
	}
	if m := e.dialogs.messages[0]; !strings.Contains(m, "sandpit/box") || !strings.Contains(m, "Remote: https://github.com/me/app.git\nPull request in: https://github.com/acme/app.git\n") || !strings.Contains(m, prTip[:10]) {
		t.Errorf("the question is %q", m)
	}
	e.dialogs.answer = true
	r, err := s.OpenPullRequest(ctx, p.ID, text)
	if err != nil || !r.Pushed || !r.Opened || r.URL != "https://github.com/acme/app/pull/7" {
		t.Fatalf("yes: %+v, %v", r, err)
	}
	got := e.cli.all()[1]
	for _, want := range []string{box.Id, "--branch=sandpit/box", "--base=main", "--yes", "--expect=" + prTip, "--expect-remote=https://github.com/me/app.git", "--expect-target=https://github.com/acme/app.git", "--title=" + title, "--draft"} {
		if !slices.Contains(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
	if body != "Line 1\nLine 2" {
		t.Errorf("the text is %q", body)
	}
}

func TestPullRequestErrors(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	s := e.set.Sandbox
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	for name, src := range map[string]PullRequestSource{"branch": {Branch: "-x"}, "base": {Base: "a..b"}, "source": {From: "x"}, "message": {Message: "a\x00"}} {
		if _, err := s.PreparePullRequest(ctx, "box", src); errCode(err) != CodeInvalid {
			t.Errorf("a bad %s: %v", name, err)
		}
	}
	for _, text := range []PullRequestText{{}, {Title: "a\nb"}, {Title: strings.Repeat("x", maxPRTitle+1)}, {Title: "x", Body: strings.Repeat("x", maxPRBody+1)}} {
		if _, err := s.OpenPullRequest(ctx, "pr-1", text); errCode(err) != CodeInvalid {
			t.Errorf("a bad text: %v", err)
		}
	}
	if _, err := s.OpenPullRequest(ctx, "pr-1", PullRequestText{Title: "x"}); errCode(err) != CodeNotFound {
		t.Errorf("no preview: %v", err)
	}
	e.cli.output = func([]string) (CLIResult, error) {
		return CLIResult{Code: 125, Stderr: "Pushing the branch...\nremote: Permission to acme/app.git denied.\nfatal: unable to access\nError: cannot push the branch x: git push: exit status 128\nHint: Read the messages of git above. The branch is in your repository.\n"}, nil
	}
	_, err := s.PreparePullRequest(ctx, "box", PullRequestSource{})
	if x := AsError(err); !strings.HasPrefix(x.Message, "cannot push the branch x") || !strings.Contains(x.Hint, "Permission to acme/app.git denied") || !strings.HasSuffix(x.Hint, "The branch is in your repository.") {
		t.Errorf("a push that failed: %+v", x)
	}
	// There is no remote.
	e.cli.output = func([]string) (CLIResult, error) {
		return CLIResult{Stdout: []byte(`{"branch":"x","work":{"commit":"` + prTip + `"},"pull_request":{"problem":{"message":"there is no remote"}}}`)}, nil
	}
	p, err := s.PreparePullRequest(ctx, "box", PullRequestSource{})
	if err != nil || p.Problem == "" || p.Files == nil || p.Commits == nil {
		t.Fatalf("no remote: %+v, %v", p, err)
	}
	if _, err := s.OpenPullRequest(ctx, p.ID, PullRequestText{Title: "x"}); errCode(err) != CodeConflict || e.dialogs.confirms() != 0 {
		t.Errorf("a push with no remote: %v", err)
	}
}

func TestProgramPath(t *testing.T) {
	if got := programPath("/usr/bin:/home/me/bin"); got != "/usr/bin:/home/me/bin:/usr/local/bin:/opt/homebrew/bin:/bin" && openerGOOS != "windows" {
		t.Errorf("programPath = %q", got)
	}
}
