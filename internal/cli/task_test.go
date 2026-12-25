package cli

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func testTask() api.Task {
	start := time.Now().Add(-90 * time.Second)
	end := start.Add(75 * time.Second)
	code := 2
	msg := "the agent ended with the exit code 2\x1b[2J"
	check := "make test"
	return api.Task{Id: "0123456789ab", Name: "fix", Prompt: "Fix the\nlogin", Repository: "/w/app", Base: strings.Repeat("a", 40), Mode: api.Clone, CreatedAt: start, Check: &check,
		Attempts: []api.TaskAttempt{
			{Number: 1, Agent: "claude", Sandbox: "fix-1", State: api.TaskStateSucceeded, StartedAt: &start, EndedAt: &end,
				Result: &api.TaskResult{Files: 3, LinesAdded: 10, LinesDeleted: 2, Work: api.SandboxWork{CommitCount: 2, Base: "a", Commit: "b", Commits: []api.WorkCommit{}, Warnings: []string{"A CI service can run x."}}},
				Check:  &api.TaskCheck{Passed: true}},
			{Number: 2, Agent: "codex", Sandbox: "fix-2", State: api.TaskStateFailed, StartedAt: &start, EndedAt: &end, Error: &msg, Check: &api.TaskCheck{ExitCode: &code}},
		}}
}

func TestTaskRun(t *testing.T) {
	h := newHarness(t)
	if code := h.run("task", "run", "-n", "2", "--agent", "claude,codex", "--check", "make test", "--parallel", "3", "--timeout", "10m", "--name", "fix", "Fix it", "--", "--model", "x"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	if out := h.stdout.String(); !strings.Contains(out, "Task fix has 4 attempts") {
		t.Errorf("output %q", out)
	}
	var req api.TaskCreate
	reqs := h.srv.RequestsTo("POST", "/v1/tasks")
	if len(reqs) != 1 {
		t.Fatalf("%d requests", len(reqs))
	}
	if err := json.Unmarshal([]byte(reqs[0].Body), &req); err != nil {
		t.Fatal(err)
	}
	if req.Prompt != "Fix it" || *req.Count != 2 || len(*req.Agents) != 2 || *req.Check != "make test" || *req.Parallel != 3 || *req.TimeoutS != 600 ||
		*req.Sandbox.Mode != api.Clone || *req.Sandbox.Workspace != h.wd || strings.Join(*req.Sandbox.AgentArgs, " ") != "--model x" {
		t.Errorf("request %s", reqs[0].Body)
	}
	h.stdin = strings.NewReader("From stdin\n")
	if code := h.run("task", "run", "-q", "-"); code != 0 || h.srv.Tasks()[0].Prompt != "From stdin" {
		t.Errorf("prompt from stdin: exit %d: %s", code, h.stderr)
	}
	for _, args := range [][]string{{}, {"a", "b"}, {" "}, {"-n", "9", "--agent", "claude,codex", "x"}, {"--mode", "direct", "x"}, {"--parallel", "0", "x"}, {"--agent", "", "x"}} {
		if code := h.run(append([]string{"task", "run"}, args...)...); code != 2 && code != 125 {
			t.Errorf("task run %q: exit %d", args, code)
		}
	}
}

func TestTaskCompare(t *testing.T) {
	h := newHarness(t)
	h.srv.SetTasks(testTask())
	if code := h.run("task", "ls"); code != 0 || !strings.Contains(h.stdout.String(), "1 succeeded, 1 failed") || !strings.Contains(h.stdout.String(), "Fix the login") {
		t.Errorf("exit %d: %s", code, h.stdout)
	}
	if code := h.run("task", "ls", "fix"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	out := h.stdout.String()
	for _, want := range []string{"1m15s", "+10 -2", "passed", "failed (2)", "Attempt 2: the agent ended", "A CI service can run"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("a control character of the sandbox is in the output: %q", out)
	}
}

func TestTaskFailed(t *testing.T) {
	check, code := "make test", 1
	attempt := func(n int, state api.TaskState, c *api.TaskCheck) api.TaskAttempt {
		return api.TaskAttempt{Number: n, State: state, Check: c}
	}
	bad := attempt(1, api.TaskStateFailed, nil)
	for name, c := range map[string]struct {
		check      *string
		attempts   []api.TaskAttempt
		text, hint string
	}{
		"no check":         {nil, []api.TaskAttempt{bad, attempt(2, api.TaskStateSucceeded, nil)}, "", ""},
		"one passed":       {&check, []api.TaskAttempt{attempt(1, api.TaskStateSucceeded, &api.TaskCheck{ExitCode: &code}), attempt(2, api.TaskStateSucceeded, &api.TaskCheck{Passed: true})}, "", ""},
		"no agent":         {&check, []api.TaskAttempt{bad}, "no attempt succeeded", "sandpit task logs fix 1"},
		"no check passed":  {&check, []api.TaskAttempt{bad, attempt(2, api.TaskStateSucceeded, &api.TaskCheck{ExitCode: &code})}, "no attempt passed the check", "sandpit task logs --check fix 2"},
		"check with error": {&check, []api.TaskAttempt{attempt(1, api.TaskStateSucceeded, &api.TaskCheck{Error: ptr("x")})}, "no attempt passed the check", "sandpit task logs --check fix 1"},
	} {
		err := taskFailed(&api.Task{Name: "fix", Check: c.check, Attempts: c.attempts})
		var ce *stopError
		if c.text == "" && err != nil || c.text != "" && (!errors.As(err, &ce) || ce.msg != c.text || ce.code != exitFailed || !strings.HasSuffix(ce.hint, c.hint)) {
			t.Errorf("%s: %+v", name, err)
		}
	}
}

// The error of a check and the folder of the task are in the output. The
// question of rm shows the warnings about work that is only in the sandbox.
func TestTaskDetails(t *testing.T) {
	h := newHarness(t)
	task := testTask()
	task.Folder = ptr("web/app")
	task.Attempts[0].Check = &api.TaskCheck{Error: ptr("the command did not end in the time limit")}
	task.Attempts[0].Result.Work.Warnings = []string{"The branch does not have the changes in \"sub\"."}
	h.srv.SetTasks(task)
	if code := h.run("task", "ls", "fix"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.stderr)
	}
	for _, want := range []string{"Folder:     web/app\n", "Attempt 1: The check has no result: the command did not end in the time limit"} {
		if !strings.Contains(h.stdout.String(), want) {
			t.Errorf("no %q in:\n%s", want, h.stdout)
		}
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("n\n")
	if code := h.run("task", "rm", "fix"); code == 0 || !strings.Contains(h.stderr.String(), `Warning: Attempt 1: The branch does not have the changes in "sub".`) {
		t.Errorf("rm: exit %d: %s", code, h.stderr)
	}
}

func TestTaskResults(t *testing.T) {
	h := newHarness(t)
	h.srv.SetTasks(testTask())
	h.srv.SetTaskText(1, "log", "hello\n")
	h.srv.SetTaskText(1, "check", "ok\n")
	h.srv.SetTaskText(1, "diff", "patch\n")
	h.srv.SetTaskText(1, "diff:2", "delta\n")
	for _, c := range []struct {
		want string
		args []string
	}{
		{"hello\n", []string{"logs", "fix", "1"}},
		{"hello\n", []string{"logs", "-f", "fix", "1"}},
		{"ok\n", []string{"logs", "--check", "fix", "1"}},
		{"patch\n", []string{"diff", "fix", "1"}},
		{"delta\n", []string{"diff", "fix", "1", "2"}},
		{"Branch try has 2 commits.\n", []string{"pick", "fix", "1", "--branch", "try"}},
	} {
		if code := h.run(append([]string{"task"}, c.args...)...); code != 0 || h.stdout.String() != c.want {
			t.Errorf("task %q: exit %d, %q, %s", c.args, code, h.stdout, h.stderr)
		}
	}
	h.srv.SetTaskText(1, "check", "")
	if code := h.run("task", "logs", "--check", "fix", "1"); code != 0 || !strings.Contains(h.stderr.String(), "The check of attempt 1 has no output.") {
		t.Errorf("logs with no output: exit %d: %q", code, h.stderr)
	}
	plain := testTask()
	plain.Name, plain.Id, plain.Check = "plain", "0123456789ac", nil
	h.srv.SetTasks(testTask(), plain)
	if code := h.run("task", "logs", "--check", "plain", "1"); code != 0 || !strings.Contains(h.stderr.String(), "Task plain has no check. Give a task one with: sandpit task run --check COMMAND") {
		t.Errorf("logs of a task with no check: exit %d: %q", code, h.stderr)
	}
	h.srv.SetTasks(testTask())
	if code := h.run("task", "logs", "fix", "x"); code == 0 {
		t.Error("a bad number passed")
	}
	if code := h.run("task", "rm", "fix"); code == 0 || !strings.Contains(h.stderr.String(), "sandpit task rm --force fix") {
		t.Errorf("rm with no terminal: exit %d: %s", code, h.stderr)
	}
	if code := h.run("task", "rm", "--force", "fix"); code != 0 || len(h.srv.Tasks()) != 0 {
		t.Errorf("rm: exit %d: %s", code, h.stderr)
	}
}
