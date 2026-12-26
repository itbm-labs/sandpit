//go:build e2e

package e2e

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// racerAgent is an agent that shows all that it can read in the repository of
// the host, and then makes a commit. The argument is a template that has git.
const racerAgent = `version: 1
name: racer
build:
  base: %s
  install:
    - |
      cat > /usr/local/bin/racer <<'EOF'
      #!/bin/sh
      set -e
      src() { git -c safe.directory='*' --git-dir=/run/sandbox/source/.git "$@"; }
      src for-each-ref --format='ref %%(refname)'
      src cat-file --batch-all-objects --batch-check='object %%(objectname)'
      echo "$2" > work.txt
      git add work.txt
      git -c user.name=Racer -c user.email=racer@example.com commit -q -m "the work"
      echo "commit $(git rev-parse HEAD)"
      EOF
      chmod 755 /usr/local/bin/racer
command: [racer]
prompt: [racer, -p, "{prompt}"]
`

// TestTask runs a task with two attempts in clone mode, one after the other.
// The second attempt can read the repository of the host, and it does not find
// the work of the first one there. The task has the two results, and pick makes
// a branch from one.
func TestTask(t *testing.T) {
	d := NewDaemon(t)
	tpl := GitTemplate()
	d.PullTemplateRef(t, tpl)
	d.addAgent(t, fmt.Sprintf(racerAgent, tpl))
	ws := newCloneWorkspace(t)
	git := newHostGit(t, d, ws)
	git.must("init", "-q", "-b", "main")
	writeFile(t, filepath.Join(ws, "a.txt"), "hello\n")
	git.must("add", "a.txt")
	git.must("-c", "user.name=Host", "-c", "user.email=host@example.com", "commit", "-q", "-m", "first")
	first := git.must("rev-parse", "HEAD")

	name := UniqueName("race")
	run := d.RunWith(t, RunOptions{Dir: ws}, "task", "run", "--agent", "racer", "-n", "2", "--parallel", "1", "--name", name, "--wait", "write the file")
	t.Cleanup(func() { d.Run(t, "task", "rm", "--force", name) })
	commits := make([]string, 2)
	for i := range commits {
		log := d.MustRun(t, "task", "logs", name, fmt.Sprint(i+1)).Stdout
		m := regexp.MustCompile(`(?m)^commit ([0-9a-f]{40})\r?$`).FindStringSubmatch(log)
		if m == nil || !strings.Contains(log, "ref refs/heads/main") || !strings.Contains(log, "object "+first) {
			t.Fatalf("the log of the attempt %d:\n%s\nthe run: %s", i+1, log, run)
		}
		commits[i] = m[1]
		if i == 1 && (strings.Contains(log, commits[0]) && commits[0] != commits[1] || strings.Contains(log, "refs/remotes/")) {
			t.Errorf("the second attempt sees the work of the first one:\n%s", log)
		}
	}
	if run.Code != 0 {
		t.Errorf("task run: %s", run)
	}
	if refs := git.must("for-each-ref", "refs/remotes"); refs != "" {
		t.Errorf("the task made branches in the repository:\n%s", refs)
	}
	for i := range commits {
		d.WaitState(t, fmt.Sprintf("%s-%d", name, i+1), api.SandboxStateStopped, stateTimeout)
	}

	d.MustRun(t, "task", "pick", name, "2", "--branch", "best")
	if got := git.must("rev-parse", "best"); got != commits[1] {
		t.Errorf("the branch has the commit %s, want %s", got, commits[1])
	}
	if got := git.must("show", "best:work.txt"); got != "write the file" {
		t.Errorf("the file of the branch: %q", got)
	}
	d.MustRun(t, "task", "rm", "--force", name)
	if got := git.must("rev-parse", "best"); got != commits[1] {
		t.Errorf("after the remove of the task, the branch has the commit %s", got)
	}
}
