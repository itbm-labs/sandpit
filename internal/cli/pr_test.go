package cli

import (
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
