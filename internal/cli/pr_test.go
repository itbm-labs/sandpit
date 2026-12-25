package cli

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// prEnv is a repository with a branch that the daemon made, a bare
// repository for the push, and a gh that writes its arguments to a log.
type prEnv struct {
	*harness
	repo, bare, bin, log string
	base, tip            string
}

func (e *prEnv) git(dir string, args ...string) string {
	e.t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=T", "-c", "user.email=t@example.com"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newPREnv(t *testing.T) *prEnv {
	if runtime.GOOS == "windows" {
		t.Skip("the fake gh is a shell script")
	}
	e := &prEnv{harness: newHarness(t)}
	dir := t.TempDir()
	e.repo, e.bare, e.bin, e.log = filepath.Join(dir, "app"), filepath.Join(dir, "bare.git"), filepath.Join(dir, "bin"), filepath.Join(dir, "gh.log")
	conf := filepath.Join(dir, "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", conf)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// The push goes to a folder, and gh gets the URL of the web service.
	writeFileT(t, conf, "[url \""+e.bare+"\"]\n\tinsteadOf = https://github.com/acme/app.git\n", 0o644)
	e.git(dir, "init", "-q", "-b", "main", e.repo)
	e.git(dir, "init", "-q", "--bare", e.bare)
	writeFileT(t, filepath.Join(e.repo, "a.txt"), "a\n", 0o644)
	e.git(e.repo, "add", "-A")
	e.git(e.repo, "commit", "-q", "-m", "first")
	e.git(e.repo, "push", "-q", e.bare, "main", "main:next")
	e.base = e.git(e.repo, "rev-parse", "HEAD")
	e.git(e.repo, "checkout", "-q", "-b", "sandpit/box")
	writeFileT(t, filepath.Join(e.repo, "b.txt"), "b\n", 0o644)
	e.git(e.repo, "add", "-A")
	e.git(e.repo, "commit", "-q", "-m", "Fix the login")
	e.tip = e.git(e.repo, "rev-parse", "HEAD")
	e.git(e.repo, "checkout", "-q", "main")
	e.git(e.repo, "remote", "add", "origin", "https://github.com/acme/app.git")
	e.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Workspace: &e.repo, Mode: api.Clone})
	e.srv.SetBranch(api.SandboxBranch{Created: true, Work: api.SandboxWork{Repository: e.repo, Base: e.base, Commit: e.tip, CommitCount: 1,
		Commits: []api.WorkCommit{{Id: e.tip, Author: "Agent", Subject: "Fix the login", Time: time.Now()}}}}, nil)
	path := os.Getenv("PATH")
	t.Setenv("PATH", e.bin+string(os.PathListSeparator)+path)
	return e
}

func writeFileT(t *testing.T, name, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// gh installs a fake gh. list is the answer of pr list.
func (e *prEnv) gh(list string) {
	writeFileT(e.t, filepath.Join(e.bin, "gh"), `#!/bin/sh
echo "$*" >>`+e.log+`
case "$1 $2" in
"pr list") echo '`+list+`' ;;
"pr create") cat >>`+e.log+`; echo https://github.com/acme/app/pull/7 ;;
esac
`, 0o755)
}

func (e *prEnv) calls() string {
	b, _ := os.ReadFile(e.log)
	return string(b)
}

func (e *prEnv) pushed() string {
	cmd := exec.Command("git", "rev-parse", "--verify", "-q", "refs/heads/sandpit/box")
	cmd.Dir = e.bare
	out, _ := cmd.Output()
	return strings.TrimSpace(string(out))
}

func TestPRWithGH(t *testing.T) {
	e := newPREnv(t)
	e.gh("[]")
	e.term.isTerm = true
	e.stdin = strings.NewReader("d\ny\n")
	if code := e.run("pr", "box", "--base", "main", "--draft", "--body", "The text"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.stderr)
	}
	out := e.stdout.String()
	for _, want := range []string{"Fix the login (Agent)", "added", "b.txt (+1 -0)", "+b", "https://github.com/acme/app/pull/7"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in the output:\n%s", want, out)
		}
	}
	if e.pushed() != e.tip {
		t.Error("the branch was not pushed")
	}
	if got := e.calls(); !strings.Contains(got, "pr create --repo github.com/acme/app --head sandpit/box --title=Fix the login --body-file - --base main --draft\nThe text") {
		t.Errorf("gh calls:\n%s", got)
	}

	// An open pull request stays.
	e.gh(`[{"url":"https://github.com/other/app/pull/1","headRepositoryOwner":{"login":"other"}},{"url":"https://github.com/acme/app/pull/3","headRepositoryOwner":{"login":"acme"}}]`)
	_ = os.Remove(e.log)
	if code := e.run("pr", "box", "--yes"); code != 0 || !strings.HasSuffix(e.stdout.String(), "https://github.com/acme/app/pull/3\n") {
		t.Errorf("exit %d: %s", code, e.stdout)
	}
	if strings.Contains(e.calls(), "pr create") {
		t.Error("pr made a second pull request")
	}
}

// A base branch that the remote does not have stops the command before the
// push. When the remote gives no answer, the push tells the cause.
func TestPRBaseNotOnRemote(t *testing.T) {
	e := newPREnv(t)
	e.gh("[]")
	e.mustRun(125, "pr", "box", "--yes", "--base", "develop")
	wantTexts(t, "pr", e.errs(), "the remote origin has no branch develop", "Nothing was pushed", "--base")
	if e.pushed() != "" || e.calls() != "" {
		t.Errorf("pushed %q, gh calls %q", e.pushed(), e.calls())
	}
	// The pull request goes to the remote upstream.
	e.git(e.repo, "remote", "add", "upstream", "https://github.com/up/app.git")
	up := filepath.Join(filepath.Dir(e.bare), "up.git")
	e.git(e.repo, "init", "-q", "--bare", up)
	e.git(e.repo, "push", "-q", up, "main:trunk")
	e.git(e.repo, "config", "--global", "url."+up+".insteadOf", "https://github.com/up/app.git")
	e.mustRun(125, "pr", "box", "--yes", "--base", "next")
	wantTexts(t, "pr", e.errs(), "the remote upstream has no branch next")
	if e.pushed() != "" {
		t.Error("the branch was pushed")
	}
	e.mustRun(0, "pr", "box", "--yes", "--base", "trunk")
	if e.pushed() != e.tip {
		t.Error("the branch was not pushed")
	}
	if err := os.RemoveAll(up); err != nil {
		t.Fatal(err)
	}
	e.mustRun(0, "pr", "box", "--yes", "--base", "trunk")
	wantTexts(t, "pr", e.errs(), "cannot check that the remote upstream has the branch trunk")

	// The check does not ask for a login, because the push asks.
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer web.Close()
	t.Setenv("NO_PROXY", "127.0.0.1")
	t.Setenv("no_proxy", "127.0.0.1")
	e.git(e.repo, "config", "--global", "--remove-section", "url."+up)
	e.git(e.repo, "config", "--global", "url."+web.URL+"/up.git.insteadOf", "https://github.com/up/app.git")
	e.mustRun(0, "pr", "box", "--yes", "--base", "trunk")
	wantTexts(t, "pr", e.errs(), "Git asks for your login, so pr does not first check that the remote upstream has the branch trunk")
	if strings.Contains(e.errs(), "terminal prompts") || strings.Contains(e.errs(), "Warning: cannot check") {
		t.Errorf("stderr %q", e.errs())
	}
}

func TestPRQuestion(t *testing.T) {
	e := newPREnv(t)
	e.gh("[]")
	if code := e.run("pr", "box"); code == 0 || !strings.Contains(e.stderr.String(), "sandpit pr --yes box") {
		t.Errorf("no terminal: exit %d: %s", code, e.stderr)
	}
	e.term.isTerm = true
	e.stdin = strings.NewReader("\n")
	if code := e.run("pr", "box"); code == 0 || !strings.Contains(e.stderr.String(), "Nothing was pushed") {
		t.Errorf("answer no: exit %d: %s", code, e.stderr)
	}
	if code := e.run("pr", "box", "--no-push"); code != 0 {
		t.Errorf("--no-push: exit %d: %s", code, e.stderr)
	}
	if e.pushed() != "" || e.calls() != "" {
		t.Errorf("pushed %q, gh calls %q", e.pushed(), e.calls())
	}
	e.srv.SetBranch(api.SandboxBranch{Work: api.SandboxWork{Repository: e.repo, Base: e.base, Commit: e.base}}, nil)
	if code := e.run("pr", "box", "--yes"); code == 0 || !strings.Contains(e.stderr.String(), "has no work") {
		t.Errorf("no work: exit %d: %s", code, e.stderr)
	}
	e.srv.SetBranch(api.SandboxBranch{}, &api.Error{Code: "conflict", Message: "the branch has other commits"})
	if code := e.run("pr", "box", "--yes"); code == 0 || !strings.Contains(e.stderr.String(), "other commits") {
		t.Errorf("conflict: exit %d: %s", code, e.stderr)
	}
}

// The question shows what the push publishes: also the commits of the user
// that the remote does not have.
func TestPRLocalCommits(t *testing.T) {
	e := newPREnv(t)
	e.gh("[]")
	e.git(e.repo, "update-ref", "refs/remotes/origin/main", e.base)
	e.git(e.repo, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	writeFileT(t, filepath.Join(e.repo, "mine.txt"), "mine\n", 0o644)
	e.git(e.repo, "add", "-A")
	e.git(e.repo, "commit", "-q", "-m", "A commit of the user")
	start := e.git(e.repo, "rev-parse", "HEAD")
	e.git(e.repo, "checkout", "-q", "-B", "sandpit/box")
	writeFileT(t, filepath.Join(e.repo, "b.txt"), "b\n", 0o644)
	e.git(e.repo, "add", "-A")
	e.git(e.repo, "commit", "-q", "-m", "Fix the login")
	e.tip = e.git(e.repo, "rev-parse", "HEAD")
	e.git(e.repo, "checkout", "-q", "main")
	work := api.SandboxWork{Repository: e.repo, Base: start, Commit: e.tip, CommitCount: 1, Commits: []api.WorkCommit{{Id: e.tip, Author: "T", Subject: "Fix the login"}}}
	e.srv.SetBranch(api.SandboxBranch{Created: true, Work: work}, nil)
	e.term.isTerm = true
	e.stdin = strings.NewReader("d\nn\n")
	if code := e.run("pr", "box"); code == 0 {
		t.Fatal("the answer n did not stop the command")
	}
	out := e.stdout.String()
	for _, want := range []string{"2 commits after " + e.base[:10], "Fix the login (T)\n", "A commit of the user (T), not from the sandbox\n", "mine.txt (+1 -0)", "+mine"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in the output:\n%s", want, out)
		}
	}
	if s := e.stderr.String(); !strings.Contains(s, "also has 1 commit that is not from the sandbox, because the branch main of the remote origin does not have it") || !strings.Contains(s, "Title:  Fix the login\n") {
		t.Errorf("messages:\n%s", s)
	}
	// Only the work, when the base has the commit of the user.
	e.git(e.repo, "update-ref", "refs/remotes/origin/next", start)
	if code := e.run("pr", "box", "--yes", "--base", "next"); code != 0 || strings.Contains(e.stdout.String(), "mine.txt") || strings.Contains(e.stderr.String(), "not from the sandbox") {
		t.Errorf("--base next: exit %d\n%s%s", code, e.stdout, e.stderr)
	}
}

// taskSandbox makes the sandbox of the attempt 1 of a task. The attempt has
// the result tip.
func (e *prEnv) taskSandbox() api.Task {
	id := "0123456789ab"
	sb := e.srv.AddSandbox(api.Sandbox{Name: "fix-1", Agent: "claude", Workspace: &e.repo, Mode: api.Clone, Labels: &map[string]string{taskLabel: id, attemptLabel: "1"}})
	return api.Task{Id: id, Name: "fix", Prompt: "Fix the login\nwith a test", Attempts: []api.TaskAttempt{{Number: 1, Agent: "claude", Sandbox: "fix-1", SandboxId: &sb.Id, State: api.TaskStateSucceeded,
		Result: &api.TaskResult{Work: api.SandboxWork{Repository: e.repo, Base: e.base, Commit: e.tip, CommitCount: 1, Uncommitted: 1, Warnings: []string{},
			Commits: []api.WorkCommit{{Id: e.tip, Author: "Agent", Subject: "The result", Time: time.Now()}}}}}}}
}

// The sandbox of a task also has the files of the check. They are not in the
// pull request.
func TestPROfTask(t *testing.T) {
	e := newPREnv(t)
	task := e.taskSandbox()
	e.srv.SetTasks(task)
	run := func(args ...string) string {
		t.Helper()
		if code := e.run(append([]string{"pr", "fix-1", "--no-push"}, args...)...); code != 0 {
			t.Fatalf("exit %d: %s", code, e.stderr)
		}
		return e.stdout.String() + e.stderr.String()
	}
	if out := run(); !strings.Contains(out, "The result (Agent)") || !strings.Contains(out, "sandpit/fix-1") || !strings.Contains(out, "saved result of attempt 1 of task fix") {
		t.Errorf("default:\n%s", out)
	}
	if out := run("--from", "sandbox"); !strings.Contains(out, "Fix the login (Agent)") || strings.Contains(out, "saved result") {
		t.Errorf("--from sandbox:\n%s", out)
	}
	for args, want := range map[string]string{
		"pr fix-1 --committed":  "--from sandbox",
		"pr fix-1 --message x":  "--from sandbox",
		"pr fix-1 --from x":     "must be result or sandbox",
		"pr box --from result":  "has no saved result",
		"pr fix-1 --from=other": "must be result or sandbox",
	} {
		if code := e.run(strings.Fields(args)...); code == 0 || !strings.Contains(e.stderr.String(), want) {
			t.Errorf("%s: exit %d: %s", args, code, e.stderr)
		}
	}
	// The agent changed no file.
	task.Attempts[0].Result.Work.Commit = e.base
	task.Attempts[0].Result.Work.Warnings = []string{"The branch does not have the changes in \"sub\"."}
	e.srv.SetTasks(task)
	if code := e.run("pr", "fix-1"); code == 0 || !strings.Contains(e.stderr.String(), "attempt 1 of task fix changed no file") || !strings.Contains(e.stderr.String(), `changes in "sub"`) {
		t.Errorf("empty result: exit %d: %s", code, e.stderr)
	}
	// There is no result yet, and the task can be gone.
	task.Attempts[0].Result = nil
	e.srv.SetTasks(task)
	if out := run(); !strings.Contains(out, "Fix the login (Agent)") {
		t.Errorf("no result yet:\n%s", out)
	}
	e.srv.SetTasks()
	if out := run(); !strings.Contains(out, "Fix the login (Agent)") {
		t.Errorf("no task:\n%s", out)
	}
}

// The daemon does not move a branch that has newer work of the sandbox than
// the saved result. Then pr does not publish the newer work as the result.
func TestPROfTaskWithNewerWork(t *testing.T) {
	e := newPREnv(t)
	e.gh("[]")
	task := e.taskSandbox()
	e.srv.SetTasks(task)
	head := func(repo string) string {
		t.Helper()
		return e.git(repo, "for-each-ref", "--format=%(objectname)", "refs/heads/sandpit/fix-1")
	}
	commit := func(body, message string) string {
		t.Helper()
		writeFileT(t, filepath.Join(e.repo, "b.txt"), body, 0o644)
		e.git(e.repo, "commit", "-q", "-a", "-m", message)
		return e.git(e.repo, "rev-parse", "HEAD")
	}
	// An earlier pr --from sandbox made the branch from later work.
	e.git(e.repo, "checkout", "-q", "-b", "sandpit/fix-1", e.tip)
	newer := commit("newer\n", "Later work")
	work := func(tip string, n int) api.SandboxWork {
		return api.SandboxWork{Repository: e.repo, Base: e.base, Commit: tip, CommitCount: n, Commits: []api.WorkCommit{{Id: tip, Author: "Agent", Subject: "Later work"}},
			Warnings: []string{"The branch sandpit/fix-1 has newer work of the sandbox, so it stays as it is."}}
	}
	e.git(e.repo, "checkout", "-q", "main")
	e.srv.SetNewerWork(work(newer, 2))
	for _, args := range []string{"--yes --from result", "--yes", "--no-push", "--no-push --json"} {
		e.mustRun(125, append([]string{"pr", "fix-1"}, strings.Fields(args)...)...)
		wantTexts(t, "pr "+args, e.errs(), "the branch sandpit/fix-1 has newer work of the sandbox than the saved result of attempt 1 of task fix",
			"Nothing was pushed", "--from sandbox", "--branch NAME")
		if strings.Contains(e.errs(), "The branch has the saved result") || strings.Contains(e.stdout.String(), "Later work") {
			t.Errorf("pr %s shows the newer work as the result:\n%s%s", args, e.stdout, e.errs())
		}
	}
	if head(e.bare) != "" || e.calls() != "" || head(e.repo) != newer {
		t.Errorf("pushed %q, gh calls %q, the branch has %s, want %s", head(e.bare), e.calls(), head(e.repo), newer)
	}

	// A later commit with the files of the result is not newer work.
	e.git(e.repo, "checkout", "-q", "sandpit/fix-1")
	same := commit("b\n", "The files of the result")
	e.git(e.repo, "checkout", "-q", "main")
	e.srv.SetNewerWork(work(same, 3))
	e.mustRun(0, "pr", "fix-1", "--yes", "--from", "result")
	if head(e.bare) != same {
		t.Errorf("pushed %q, want %s", head(e.bare), same)
	}
}

// When the agent made no commit, the message of the commit of Sandpit is not a
// good title.
func TestPRTitle(t *testing.T) {
	e := newPREnv(t)
	e.gh("[]")
	e.srv.SetBranch(api.SandboxBranch{Created: true, Work: api.SandboxWork{Repository: e.repo, Base: e.base, Commit: e.tip, CommitCount: 1, Uncommitted: 1,
		Commits: []api.WorkCommit{{Id: e.tip, Author: "T", Subject: "Changes of sandbox box", Time: time.Now()}}}}, nil)
	if code := e.run("pr", "box", "--yes"); code != 0 || !strings.Contains(e.stderr.String(), "Set the title with: --title TEXT") {
		t.Errorf("--yes: exit %d: %s", code, e.stderr)
	}
	e.term.isTerm = true
	for in, want := range map[string]string{"A better title\ny\n": "--title=A better title", "\ny\n": "--title=Changes of sandbox box"} {
		_ = os.Remove(e.log)
		e.stdin = strings.NewReader(in)
		if code := e.run("pr", "box"); code != 0 || !strings.Contains(e.calls(), want+" ") {
			t.Errorf("answer %q: exit %d: %s\n%s", in, code, e.stderr, e.calls())
		}
	}
	for _, args := range [][]string{{"--title", "Mine"}, {"--message", "A message"}} {
		e.stdin = strings.NewReader("y\n")
		if code := e.run(append([]string{"pr", "box"}, args...)...); code != 0 || strings.Contains(e.stderr.String(), "made no commit") {
			t.Errorf("%q: exit %d: %s", args, code, e.stderr)
		}
	}
}

func TestPRAgainCommand(t *testing.T) {
	e := newPREnv(t)
	e.gh("[]")
	for want, args := range map[string][]string{
		`sandpit pr --yes --base=main --branch=fix/x --draft --title='It'\''s $HOME' box`: {"--branch", "fix/x", "--base", "main", "--title", "It's $HOME", "--draft"},
		"run the same command again with --yes":                                           {"--body", strings.Repeat("long ", 100)},
	} {
		if code := e.run(append([]string{"pr", "box"}, args...)...); code == 0 || !strings.Contains(e.stderr.String(), want) {
			t.Errorf("no %q: exit %d: %s", want, code, e.stderr)
		}
	}
}

// An empty work can still have a warning, for example for a submodule.
func TestPRNoWorkWarning(t *testing.T) {
	e := newPREnv(t)
	e.srv.SetBranch(api.SandboxBranch{Work: api.SandboxWork{Repository: e.repo, Base: e.base, Commit: e.base, Warnings: []string{"The branch does not have the changes in \"sub\"."}}}, nil)
	if code := e.run("pr", "box", "--yes"); code == 0 || !strings.Contains(e.stderr.String(), `Warning: The branch does not have the changes in "sub".`) || !strings.Contains(e.stderr.String(), "has no work") {
		t.Errorf("exit %d: %s", code, e.stderr)
	}
}

// A remote that exists but that a push cannot use is not a remote that is
// missing.
func TestPRRefusedRemote(t *testing.T) {
	e := newPREnv(t)
	e.git(e.repo, "remote", "set-url", "origin", "../bare.git")
	for _, args := range [][]string{{}, {"--remote", "origin"}} {
		e.mustRun(125, append([]string{"pr", "box", "--yes"}, args...)...)
		wantTexts(t, "pr", e.errs(), "cannot push to the remote origin: the URL is a relative path", "git remote set-url origin URL")
	}
	// The push does not go to origin when the user has set another remote.
	e.git(e.repo, "remote", "set-url", "origin", e.bare)
	e.git(e.repo, "remote", "add", "fork", "../fork.git")
	e.git(e.repo, "config", "remote.pushDefault", "fork")
	e.mustRun(125, "pr", "box", "--yes")
	wantTexts(t, "pr", e.errs(), "cannot push to the remote fork")
	e.git(e.repo, "config", "--unset", "remote.pushDefault")
	e.git(e.repo, "remote", "remove", "fork")
	e.git(e.repo, "remote", "remove", "origin")
	e.mustRun(125, "pr", "box", "--yes")
	// The branch is there already, so the error names it.
	wantTexts(t, "pr", e.errs(), "there is no remote for the push", "git remote add origin URL", "The branch sandpit/box is in your repository. Nothing was pushed.", "run the same command again")
}

func TestPRWithoutGH(t *testing.T) {
	e := newPREnv(t)
	// Only git is in PATH.
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	only := t.TempDir()
	if err := os.Symlink(git, filepath.Join(only, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", only)
	if code := e.run("pr", "box", "--yes", "--base", "main"); code != 0 {
		t.Fatalf("exit %d: %s", code, e.stderr)
	}
	if !strings.HasSuffix(e.stdout.String(), "https://github.com/acme/app/compare/main...sandpit/box?expand=1\n") || e.pushed() != e.tip {
		t.Errorf("output %s", e.stdout)
	}
}

func TestNewPRPage(t *testing.T) {
	gh := func(owner string) workspace.HostedRepo {
		return workspace.HostedRepo{Host: "github.com", Owner: owner, Name: "app"}
	}
	gl := workspace.HostedRepo{Host: "gitlab.example.com", Owner: "a/b", Name: "app"}
	for _, c := range []struct {
		p        prPlan
		from, to workspace.HostedRepo
		want     string
	}{
		{prPlan{branch: "x/y"}, gh("acme"), gh("acme"), "https://github.com/acme/app/compare/x/y?expand=1"},
		{prPlan{branch: "x#y", base: "main"}, gh("me"), gh("acme"), "https://github.com/acme/app/compare/main...me:x%23y?expand=1"},
		{prPlan{branch: "x", base: "main"}, gl, gl, "https://gitlab.example.com/a/b/app/-/merge_requests/new?merge_request%5Bsource_branch%5D=x&merge_request%5Btarget_branch%5D=main"},
		{prPlan{branch: "x"}, workspace.HostedRepo{Host: "example.com", Owner: "a", Name: "b"}, workspace.HostedRepo{Host: "example.com", Owner: "a", Name: "b"}, ""},
	} {
		if got := newPRPage(c.p, c.from, c.to); got != c.want {
			t.Errorf("page %q, want %q", got, c.want)
		}
	}
}
