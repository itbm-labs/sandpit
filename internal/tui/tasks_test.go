package tui

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// addTasks adds two tasks to the fake daemon: one with an attempt that runs,
// and one that ended.
func (h *harness) addTasks() {
	at := time.Date(2026, 12, 2, 10, 15, 0, 0, time.UTC)
	end := func(d time.Duration) *time.Time { return ptr(at.Add(d)) }
	base := strings.Repeat("a", 40)
	result := func(commits, files, added, deleted int, subject string) *api.TaskResult {
		w := api.SandboxWork{Base: base, Commit: strings.Repeat("b", 40), CommitCount: commits, Commits: []api.WorkCommit{}, Warnings: []string{}}
		for range commits {
			w.Commits = append(w.Commits, api.WorkCommit{Id: strings.Repeat("b", 40), Subject: subject})
		}
		return &api.TaskResult{Files: files, LinesAdded: added, LinesDeleted: deleted, Work: w}
	}
	h.srv.SetTasks(
		api.Task{Id: "0123456789ab", Name: "fix-login", Prompt: "Fix the login\ntest", Repository: "/home/dev/app", Folder: ptr("services/web"), Base: base, Mode: api.Clone,
			Check: ptr("make test"), Active: true, CreatedAt: at,
			Attempts: []api.TaskAttempt{
				{Number: 1, Agent: "claude", Sandbox: "fix-login-1-claude", State: api.TaskStateSucceeded, StartedAt: end(0), EndedAt: end(252 * time.Second),
					Result: result(2, 3, 40, 8, "Fix the login test"), Check: &api.TaskCheck{Passed: true, ExitCode: ptr(0)}},
				{Number: 2, Agent: "codex", Sandbox: "fix-login-2-codex", State: api.TaskStateFailed, StartedAt: end(0), EndedAt: end(90 * time.Second),
					Result: result(0, 0, 0, 0, ""), Check: &api.TaskCheck{ExitCode: ptr(2)},
					Error: ptr("the agent ended with the exit code 1\x1b[2J"), Hint: ptr("Read its log.")},
				{Number: 3, Agent: "claude", Sandbox: "fix-login-3-claude", State: api.TaskStateQueued},
			}},
		api.Task{Id: "ba9876543210", Name: "dark-mode", Prompt: "Add a dark mode", Repository: "/home/dev/site", Base: base, Mode: api.Review,
			CreatedAt: at.Add(-time.Hour), Attempts: []api.TaskAttempt{
				{Number: 1, Agent: "claude", Sandbox: "dark-mode-1-claude", State: api.TaskStateSucceeded, StartedAt: end(0), EndedAt: end(time.Minute),
					Result: result(1, 1, 5, 0, "Add a dark mode"), Branch: ptr("sandpit/dark-mode-1-claude")},
			}},
	)
}

// tasksTabOf returns the Tasks tab.
func tasksTabOf(m *model) *tasksTab {
	for _, t := range m.tabs {
		if tt, ok := t.(*tasksTab); ok {
			return tt
		}
	}
	return nil
}

// TestTasks checks the list of the tasks, the comparison of the attempts, a
// branch from a result, the stop of an attempt and the remove of a task.
func TestTasks(t *testing.T) {
	h := newHarness(t)
	h.addTasks()
	h.start()
	h.waitReady()
	h.press("7")
	h.waitText("fix-login-2-codex")
	h.goldenSub("list")

	h.press("enter")
	h.waitText("sandpit task logs fix-login 1")
	h.goldenSub("task")

	// An attempt with no change and one that did not end give no branch.
	h.press("down", "p")
	h.waitText("The attempt 2 has no change to make a branch from.")
	h.waitText(`Error: the agent ended with the exit code 1\x1b[2J`)
	h.press("down", "p")
	h.waitText("The attempt 3 did not end. Wait for its result.")

	h.press("up", "up", "p")
	h.waitText("Make the branch sandpit/fix-login-1-claude?")
	h.goldenSub("pick")
	h.press("n")
	if n := len(h.srv.RequestsTo("POST", "/v1/tasks/0123456789ab/attempts/1/pick")); n != 0 {
		t.Fatalf("the answer no made %d branches", n)
	}
	h.press("p", "y")
	h.waitText("The branch sandpit/fix-login-1-claude has the result of the attempt 1.")
	h.waitFor("the branch in the table", func(m *model) bool {
		b := tasksTabOf(m).list[0].Attempts[0].Branch
		return b != nil && *b == "sandpit/fix-login-1-claude"
	})

	// The daemon keeps a branch that has newer work, so the dashboard does not
	// tell that the branch has the result.
	newer := h.srv.Tasks()[0].Attempts[0].Result.Work
	newer.Warnings = []string{"The branch sandpit/fix-login-1-claude has newer work of the sandbox."}
	h.srv.SetNewerWork(newer)
	h.press("p", "y")
	h.waitText("The branch sandpit/fix-login-1-claude has newer work of the sandbox.")

	// s stops only the selected attempt in the view of a task.
	h.press("s")
	h.waitText("Nothing to stop: the attempt 1 of the task fix-login ended.")
	h.press("down", "down", "s")
	h.waitText("Stop the attempt 3 of the task fix-login?")
	h.press("y")
	h.waitText("Stopped the attempt 3 of the task fix-login.")
	if st := h.srv.Tasks()[0].Attempts[2].State; st != api.TaskStateStopped {
		t.Errorf("the attempt 3 is %s, want stopped", st)
	}

	// x removes the task, and its view tells so.
	h.press("x")
	h.waitText("Remove the task fix-login?")
	h.press("y")
	h.waitText("Removed the task fix-login.")
	h.waitText("The daemon does not have this task any more.")
	h.press("esc")
	h.waitText("dark-mode-1-claude")
	if n := len(h.srv.Tasks()); n != 1 {
		t.Errorf("the daemon has %d tasks, want 1", n)
	}
}

// TestTasksFollow checks that the tab reads the tasks again while an attempt
// runs, and after the event of a new sandbox.
func TestTasksFollow(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	h.press("7")
	h.waitText("No tasks. To start one, run: sandpit task run")
	h.addTasks()
	h.srv.Publish("sandbox.state", "fix-login-1-claude", map[string]any{"state": "creating"})
	h.waitText("fix-login-2-codex")

	list := h.srv.Tasks()
	list[0].Attempts[2].State = api.TaskStateRunning
	h.srv.SetTasks(list...)
	h.tm.Send(tickMsg{})
	h.waitText("1 succeeded, 1 failed, 1 running")
	h.waitFor("a read that ended", func(m *model) bool { return !tasksTabOf(m).listing })

	// A task that ended needs no more reads.
	list[0].Active = false
	h.srv.SetTasks(list...)
	h.tm.Send(tickMsg{})
	h.waitFor("the end of the task", func(m *model) bool { tt := tasksTabOf(m); return !tt.active() && !tt.listing })
	n := len(h.srv.RequestsTo("GET", "/v1/tasks"))
	h.tm.Send(tickMsg{})
	h.waitIdle()
	if got := len(h.srv.RequestsTo("GET", "/v1/tasks")); got != n {
		t.Errorf("%d reads of the tasks with no active task, want %d", got, n)
	}
}

// TestTasksOldDaemon checks the text for a daemon that has no tasks. It is
// not an error on the other tabs.
func TestTasksOldDaemon(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	h.waitFor("the first list", func(m *model) bool { return tasksTabOf(m).loaded })
	h.inspect(func(m *model) {
		tt := tasksTabOf(m)
		tt.setList(tasksMsg{t: tt, err: &client.Error{Status: http.StatusNotFound, Code: client.CodeNotFound, Message: "no API endpoint GET /v1/tasks"}})
		if m.e.banner != "" {
			t.Errorf("banner %q", m.e.banner)
		}
	})
	h.press("7")
	h.waitText("The daemon is older than this dashboard and has no tasks.")
	h.press("r")
	h.waitText("No tasks. To start one")
}
