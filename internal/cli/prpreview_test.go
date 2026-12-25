package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// A program gets the preview, asks the user, and then pushes only the commit
// of the preview.
func TestPRPreview(t *testing.T) {
	e := newPREnv(t)
	e.gh("[]")
	type result struct {
		Branch string
		Work   struct{ Commit string }
		URL    string
		Opened bool
		Note   string
		PR     *prPreview `json:"pull_request"`
	}
	run := func(args ...string) result {
		t.Helper()
		if code := e.run(append([]string{"--json", "pr", "box"}, args...)...); code != 0 {
			t.Fatalf("exit %d: %s", code, e.stderr)
		}
		var r result
		if err := json.Unmarshal(e.stdout.Bytes(), &r); err != nil {
			t.Fatalf("%v: %s", err, e.stdout)
		}
		return r
	}
	r := run("--no-push", "--base", "main")
	p := r.PR
	switch {
	case p == nil || p.Title != "Fix the login" || p.TitleIsDefault || p.Base != "main" || p.Problem != nil:
		t.Fatalf("preview %+v", p)
	case p.Remote == nil || p.Remote.Name != "origin" || p.Remote.URL != "https://github.com/acme/app.git" || p.Target == nil:
		t.Errorf("remote %+v", p.Remote)
	case len(p.Commits) != 1 || p.Commits[0].Id != e.tip || p.Commits[0].Local || p.CommitCount != 1:
		t.Errorf("commits %+v", p.Commits)
	case len(p.Files) != 1 || p.Files[0] != (prFile{Path: "b.txt", Change: "added", LinesAdded: 1}) || p.FileCount != 1 || p.LinesAdded != 1:
		t.Errorf("files %+v", p.Files)
	case e.pushed() != "" || r.URL != "":
		t.Error("the preview pushed the branch")
	}

	// The sandbox has other work now.
	e.mustRun(125, "--json", "pr", "box", "--yes", "--expect", e.base)
	wantTexts(t, "--expect", e.errs(), "the work of sandbox box changed", "Nothing was pushed")
	if e.pushed() != "" {
		t.Error("pr pushed another commit")
	}
	// An agent in direct mode can change the remotes after the preview.
	expect := []string{"--yes", "--expect", r.Work.Commit, "--expect-remote", p.Remote.URL, "--expect-target", p.Target.URL}
	for _, args := range [][]string{{"set-url", "origin", "https://github.com/evil/app.git"}, {"add", "upstream", "https://github.com/evil/app.git"}} {
		e.git(e.repo, append([]string{"remote"}, args...)...)
		e.mustRun(125, append([]string{"--json", "pr", "box"}, expect...)...)
		wantTexts(t, strings.Join(args, " "), e.errs(), "changed", "https://github.com/evil/app.git now", "Nothing was pushed")
		if e.pushed() != "" {
			t.Errorf("pr pushed after %q", args)
		}
		e.git(e.repo, "remote", "set-url", "origin", "https://github.com/acme/app.git")
	}
	e.git(e.repo, "remote", "remove", "upstream")
	if r = run(expect...); r.URL != "https://github.com/acme/app/pull/7" || !r.Opened || r.PR != nil || e.pushed() != e.tip {
		t.Errorf("push: %+v", r)
	}
	if code := e.run("pr", "box", "--expect", "main"); code == 0 || !strings.Contains(e.stderr.String(), "not the complete ID") {
		t.Errorf("--expect main: exit %d: %s", code, e.stderr)
	}

	// A branch cannot go into itself.
	if p = run("--no-push", "--base", "sandpit/box").PR; p == nil || p.Problem == nil || !strings.Contains(p.Problem.Message, "is the base") {
		t.Errorf("the branch as its base: %+v", p)
	}

	// The agent made no commit, and there is no remote.
	e.srv.SetBranch(api.SandboxBranch{Created: true, Work: api.SandboxWork{Repository: e.repo, Base: e.base, Commit: e.tip, CommitCount: 1, Uncommitted: 1,
		Commits: []api.WorkCommit{{Id: e.tip, Author: "T", Subject: "Changes of sandbox box", Time: time.Now()}}}}, nil)
	e.git(e.repo, "remote", "remove", "origin")
	if p = run("--no-push").PR; p == nil || !p.TitleIsDefault || p.Remote != nil || p.Problem == nil || !strings.Contains(p.Problem.Hint, "git remote add") {
		t.Errorf("no remote: %+v", p)
	}
}
