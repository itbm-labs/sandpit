package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func init() { registerTab(7, newTasksTab) }

// taskCallTimeout is the time limit of an action on a task. The daemon can
// stop and remove more than one sandbox before it answers.
const taskCallTimeout = 2 * time.Minute

// Messages of the Tasks tab.
type (
	// tasksMsg is the result of a list of the tasks.
	tasksMsg struct {
		t    *tasksTab
		list []api.Task
		err  error
	}
	// taskDoneMsg is the result of an action on a task.
	taskDoneMsg struct {
		t    *tasksTab
		done string
		what string
		err  error
	}
)

// taskKeys are the keys of the Tasks tab and of the view of a task.
type taskKeys struct {
	nav                  navKeys
	open, pick, stop, rm key.Binding
}

func newTaskKeys() taskKeys {
	return taskKeys{
		nav:  newNavKeys(),
		open: key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "open")),
		pick: key.NewBinding(key.WithKeys("p"), key.WithHelp("p", "make a branch")),
		stop: key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "stop")),
		rm:   key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "remove")),
	}
}

// tasksTab lists the tasks, and compares the attempts of the selected task.
// It reads the tasks at each refresh while an attempt runs, and after an
// event about a sandbox.
type tasksTab struct {
	e       *env
	list    []api.Task
	total   int
	loaded  bool
	listing bool
	again   bool
	// err is the error of the last list, or nil. The body shows it, and not
	// the banner: a daemon with no tasks is no reason for an error on each
	// screen.
	err    error
	stream *streamState
	nav    listNav
	filter string
	keyMap taskKeys
}

func newTasksTab(e *env) tab { return &tasksTab{e: e, keyMap: newTaskKeys()} }

func (t *tasksTab) title() string { return "Tasks" }

func (t *tasksTab) init() tea.Cmd { return t.load() }

func (t *tasksTab) keys() []key.Binding {
	return []key.Binding{t.keyMap.open, t.keyMap.stop, t.keyMap.rm}
}

func (t *tasksTab) fullKeys() []key.Binding { return append(t.keyMap.nav.all(), t.keys()...) }

func (t *tasksTab) setFilter(text string) {
	t.filter = text
	t.fix()
}

// load returns the command that lists the tasks. When a list runs, the tab
// lists again at its end.
func (t *tasksTab) load() tea.Cmd {
	if t.listing {
		t.again = true
		return nil
	}
	t.listing = true
	t.stream = t.e.stream
	c, ctx := t.e.c, t.e.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		list, err := c.ListTasks(ctx)
		return tasksMsg{t: t, list: list, err: err}
	}
}

func (t *tasksTab) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tasksMsg:
		if msg.t == t {
			return t.setList(msg)
		}
	case taskDoneMsg:
		if msg.t != t {
			return nil
		}
		if msg.err != nil {
			t.e.status = ""
			t.e.setError(msg.what, msg.err)
		} else {
			t.e.status = msg.done
		}
		return t.load()
	case refreshMsg:
		return t.load()
	case sandboxesMsg:
		// Events can be lost while the stream is down, so a new connection
		// needs a new list.
		s := t.e.stream
		if t.active() || s != nil && s.up && s != t.stream {
			return t.load()
		}
	case eventsMsg:
		// Each attempt has a sandbox: a task that another client starts or
		// removes gives an event of a sandbox.
		if t.err != nil {
			return nil
		}
		for _, ev := range msg.events {
			if ev.Type == events.TypeSandboxState {
				return t.load()
			}
		}
	case tea.WindowSizeMsg:
		t.fix()
	case tea.KeyPressMsg:
		return t.key(msg)
	}
	return nil
}

// active tells if a task has an attempt that did not end.
func (t *tasksTab) active() bool {
	for _, task := range t.list {
		if task.Active {
			return true
		}
	}
	return false
}

func (t *tasksTab) setList(msg tasksMsg) tea.Cmd {
	t.listing = false
	var next tea.Cmd
	if t.again {
		t.again = false
		next = t.load()
	}
	if msg.err != nil {
		if t.e.ctx.Err() == nil {
			t.err = msg.err
		}
		return next
	}
	t.total = len(msg.list)
	t.list = msg.list[:min(len(msg.list), maxRows)]
	t.loaded, t.err = true, nil
	t.fix()
	return next
}

// find returns the task with the ID id, or nil.
func (t *tasksTab) find(id string) *api.Task {
	for i := range t.list {
		if t.list[i].Id == id {
			return &t.list[i]
		}
	}
	return nil
}

// visible returns the tasks that match the filter.
func (t *tasksTab) visible() []api.Task {
	if t.filter == "" {
		return t.list
	}
	f := strings.ToLower(t.filter)
	var out []api.Task
	for _, task := range t.list {
		text := task.Name + " " + task.Repository + " " + task.Prompt
		if strings.Contains(strings.ToLower(text), f) {
			out = append(out, task)
		}
	}
	return out
}

func taskIDs(list []api.Task) []string {
	keys := make([]string, len(list))
	for i, task := range list {
		keys[i] = task.Id
	}
	return keys
}

// selected returns the selected task, or nil.
func (t *tasksTab) selected() *api.Task {
	list := t.visible()
	if len(list) == 0 {
		return nil
	}
	return &list[t.nav.index(taskIDs(list))]
}

// tableHeight is the number of tasks on the screen. The comparison of the
// selected task takes the lower part.
func (t *tasksTab) tableHeight() int { return max((t.e.bodyHeight-2)/2, 1) }

func (t *tasksTab) fix() { t.nav.fix(taskIDs(t.visible()), t.tableHeight()) }

func (t *tasksTab) key(k tea.KeyPressMsg) tea.Cmd {
	km := t.keyMap
	if t.nav.key(k, km.nav, taskIDs(t.visible()), t.tableHeight()) {
		return nil
	}
	task := t.selected()
	if task == nil {
		return nil
	}
	switch {
	case key.Matches(k, km.open):
		return openView(newTaskView(t, *task))
	case key.Matches(k, km.stop):
		t.askStop(*task, nil)
	case key.Matches(k, km.rm):
		t.askRemove(*task)
	}
	return nil
}

// act returns the command of an action on a task. what is the text of an
// error, and f returns the text of the result.
func (t *tasksTab) act(what string, f func(ctx context.Context, c *client.Client) (string, error)) tea.Cmd {
	c, ctx := t.e.c, t.e.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, taskCallTimeout)
		defer cancel()
		done, err := f(ctx, c)
		return taskDoneMsg{t: t, done: done, what: what, err: err}
	}
}

// askStop asks before it stops a task, or only the attempt at.
func (t *tasksTab) askStop(task api.Task, at *api.TaskAttempt) {
	name, n := "the task "+taskName(task), 0
	ended := !task.Active
	if at != nil {
		name, n = fmt.Sprintf("the attempt %d of %s", at.Number, name), at.Number
		ended = attemptEnded(*at)
	}
	if ended {
		t.e.setStatus("Nothing to stop: " + name + " ended.")
		return
	}
	t.e.ask(prompt{
		question: "Stop " + name + "?",
		lines:    []string{"The agent stops now, and its sandbox stops too. Sandpit keeps the log and the sandbox."},
		yesLabel: "stop",
		yes: t.act("Cannot stop "+name, func(ctx context.Context, c *client.Client) (string, error) {
			_, err := c.StopTask(ctx, task.Id, n)
			return "Stopped " + name + ".", err
		}),
	})
}

func (t *tasksTab) askRemove(task api.Task) {
	name := "the task " + taskName(task)
	lines := []string{
		"Sandpit removes the logs, the results and the sandboxes of " + count(len(task.Attempts), "attempt", "attempts") + ".",
		"The branches that you made from the results stay.",
	}
	if task.Active {
		lines = append(lines, "The attempts that run stop first.")
	}
	t.e.ask(prompt{
		question: "Remove " + name + "?",
		lines:    lines,
		yesLabel: "remove",
		yes: t.act("Cannot remove "+name, func(ctx context.Context, c *client.Client) (string, error) {
			return "Removed " + name + ".", c.RemoveTask(ctx, task.Id, task.Active)
		}),
	})
}

// Widths of the columns of the tables.
const (
	minTaskName   = 12
	maxTaskName   = 32
	colTaskState  = 7
	minTaskCounts = 12
	maxTaskCounts = 36
	colAttempt    = 3
	minAttAgent   = 5
	maxAttAgent   = 12
	minSandbox    = 12
	maxSandbox    = 36
	colAttState   = 9
	colTook       = 9
	colCommits    = 7
	colTaskFiles  = 6
	minDiff       = 5
	maxDiff       = 17
	colCheck      = 12
)

func (t *tasksTab) view(w, h int) string {
	st := t.e.st
	list := t.visible()
	nameW, countW := minTaskName, minTaskCounts
	for _, task := range list {
		nameW = max(nameW, width(taskName(task)))
		countW = max(countW, width(taskCounts(task)))
	}
	nameW, countW = min(nameW, maxTaskName), min(countW, maxTaskCounts)
	cells := func(marker, name, state, counts, created, prompt string) string {
		return pad(marker, colMarker) + pad(truncate(name, nameW), nameW) + " " + pad(state, colTaskState) + " " +
			pad(truncate(counts, countW), countW) + " " + pad(created, colPulled) + " " + prompt
	}
	lines := []string{st.header.Render(truncate(cells("", "NAME", "STATE", "ATTEMPTS", "CREATED", "PROMPT"), w))}
	switch {
	case t.err != nil:
		return strings.Join(append(lines, taskErrorLines(t.err, w)...), "\n")
	case !t.loaded:
		return strings.Join(append(lines, "  Loading the tasks…"), "\n")
	case len(t.list) == 0:
		return strings.Join(append(lines, truncate(`  No tasks. To start one, run: sandpit task run -n 3 "PROMPT"`, w)), "\n")
	case len(list) == 0:
		return strings.Join(append(lines, "  No task matches the filter."), "\n")
	}
	sel := t.nav.index(taskIDs(list))
	end := min(t.nav.offset+t.tableHeight(), len(list))
	for i := t.nav.offset; i < end; i++ {
		task := list[i]
		marker, state := "", "ended"
		if i == sel {
			marker = ">"
		}
		if task.Active {
			state = "running"
		}
		line := cells(marker, taskName(task), state, taskCounts(task), localTime(task.CreatedAt).Format("2006-01-02 15:04"),
			promptText(task))
		lines = append(lines, t.e.tableLine(line, w, i == sel))
	}
	lines = append(lines, st.faint.Render(st.rule(w)))
	lines = append(lines, attemptTable(t.e, list[sel], -1, w)...)
	return strings.Join(lines[:min(len(lines), h)], "\n")
}

func (t *tasksTab) info() string {
	if !t.loaded || t.err != nil {
		return ""
	}
	s := count(t.total, "task", "tasks")
	if t.total > len(t.list) {
		s += fmt.Sprintf(" (the dashboard shows the first %d)", len(t.list))
	}
	if t.filter != "" {
		s += fmt.Sprintf(". Filter %q: %d shown", t.filter, len(t.visible()))
	}
	return s + "."
}

// tableLine renders a line of a table. The selected line fills the width.
func (e *env) tableLine(line string, w int, selected bool) string {
	if selected {
		return e.st.selected.Render(pad(truncate(line, w), w))
	}
	return truncate(strings.TrimRight(line, " "), w)
}

// taskErrorLines tell why the tab has no list. A daemon of an older version
// has no endpoint for the tasks.
func taskErrorLines(err error, w int) []string {
	var e *client.Error
	text := "Cannot list the tasks: " + err.Error() + " Press r to try again."
	if errors.As(err, &e) && e.Status == http.StatusNotFound {
		text = "The daemon is older than this dashboard and has no tasks. Restart the daemon: sandpit daemon stop, then sandpit daemon start."
	}
	var out []string
	for _, l := range wrap(termtext.OneLine(text, maxErrorText), max(w-2, 1)) {
		out = append(out, "  "+l)
	}
	return out
}

func taskName(task api.Task) string { return termtext.OneLine(task.Name, maxText) }

// promptText is the prompt of a task on one line.
func promptText(task api.Task) string {
	return termtext.OneLine(strings.Join(strings.Fields(task.Prompt), " "), maxText)
}

// attemptEnded tells if an attempt has its result.
func attemptEnded(at api.TaskAttempt) bool {
	return at.State == api.TaskStateSucceeded || at.State == api.TaskStateFailed || at.State == api.TaskStateStopped
}

// taskCounts counts the attempts of a task by their result.
func taskCounts(task api.Task) string {
	n := map[api.TaskState]int{}
	for _, at := range task.Attempts {
		if attemptEnded(at) || at.State == api.TaskStateQueued {
			n[at.State]++
		} else {
			n[api.TaskStateRunning]++
		}
	}
	var out []string
	for _, s := range []api.TaskState{api.TaskStateSucceeded, api.TaskStateFailed, api.TaskStateStopped, api.TaskStateRunning, api.TaskStateQueued} {
		if n[s] > 0 {
			out = append(out, fmt.Sprintf("%d %s", n[s], s))
		}
	}
	return strings.Join(out, ", ")
}

// attemptTable compares the attempts of a task. sel is the index of the
// selected attempt, or -1.
func attemptTable(e *env, task api.Task, sel, w int) []string {
	agentW, boxW, diffW := minAttAgent, minSandbox, minDiff
	for _, at := range task.Attempts {
		agentW = max(agentW, width(termtext.OneLine(at.Agent, maxText)))
		boxW = max(boxW, width(termtext.OneLine(at.Sandbox, maxText)))
		diffW = max(diffW, width(linesText(at.Result)))
	}
	agentW, boxW, diffW = min(agentW, maxAttAgent), min(boxW, maxSandbox), min(diffW, maxDiff)
	cells := func(marker, n, agent, box, state, took, commits, files, diff, check, branch string) string {
		return pad(marker, colMarker) + padLeft(n, colAttempt) + " " + pad(truncate(agent, agentW), agentW) + " " + pad(truncate(box, boxW), boxW) + " " +
			pad(truncate(state, colAttState), colAttState) + " " + padLeft(took, colTook) + " " + padLeft(commits, colCommits) + " " +
			padLeft(files, colTaskFiles) + " " + padLeft(truncate(diff, diffW), diffW) + "  " + pad(check, colCheck) + " " + branch
	}
	lines := []string{e.st.header.Render(truncate(cells("", "#", "AGENT", "SANDBOX", "STATE", "TIME", "COMMITS", "FILES", "LINES", "CHECK", "BRANCH"), w))}
	for i, at := range task.Attempts {
		marker, commits, files := "", "-", "-"
		if i == sel {
			marker = ">"
		}
		if r := at.Result; r != nil {
			commits, files = strconv.Itoa(r.Work.CommitCount), strconv.Itoa(r.Files)
		}
		line := cells(marker, strconv.Itoa(at.Number), termtext.OneLine(at.Agent, maxText), termtext.OneLine(at.Sandbox, maxText),
			termtext.OneLine(string(at.State), maxText), attemptTime(at, e.o.Now()), commits, files, linesText(at.Result), checkText(at.Check),
			termtext.OneLine(orEmpty(at.Branch), maxText))
		lines = append(lines, e.tableLine(line, w, i == sel))
	}
	return lines
}

// linesText is the number of lines that a result adds and deletes, or "-".
func linesText(r *api.TaskResult) string {
	if r == nil {
		return "-"
	}
	return fmt.Sprintf("+%d -%d", r.LinesAdded, r.LinesDeleted)
}

// attemptTime is the time that the agent ran, or "-".
func attemptTime(at api.TaskAttempt, now time.Time) string {
	if at.StartedAt == nil {
		return "-"
	}
	switch {
	case at.EndedAt != nil:
		now = *at.EndedAt
	case at.FinishedAt != nil:
		now = *at.FinishedAt
	}
	return max(0, now.Sub(*at.StartedAt)).Round(time.Second).String()
}

func checkText(c *api.TaskCheck) string {
	switch {
	case c == nil:
		return "-"
	case c.Passed:
		return "passed"
	case c.ExitCode != nil:
		return fmt.Sprintf("failed (%d)", *c.ExitCode)
	}
	return "failed"
}

// taskView shows one task: the comparison of its attempts, and the details
// of the selected attempt. It reads the task from the list of the tab.
type taskView struct {
	t    *tasksTab
	id   string
	name string
	nav  listNav
}

func newTaskView(t *tasksTab, task api.Task) *taskView {
	return &taskView{t: t, id: task.Id, name: task.Name}
}

func (v *taskView) title() string { return v.name }

func (v *taskView) init() tea.Cmd { return nil }

func (v *taskView) keys() []key.Binding {
	km := v.t.keyMap
	return []key.Binding{km.pick, km.stop, km.rm}
}

func (v *taskView) fullKeys() []key.Binding { return append(v.t.keyMap.nav.all(), v.keys()...) }

func attemptKeys(task *api.Task) []string {
	keys := make([]string, len(task.Attempts))
	for i, at := range task.Attempts {
		keys[i] = strconv.Itoa(at.Number)
	}
	return keys
}

func (v *taskView) update(msg tea.Msg) tea.Cmd {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	task := v.t.find(v.id)
	if task == nil || len(task.Attempts) == 0 {
		return nil
	}
	km, keys := v.t.keyMap, attemptKeys(task)
	if v.nav.key(k, km.nav, keys, len(keys)) {
		return nil
	}
	at := task.Attempts[v.nav.index(keys)]
	switch {
	case key.Matches(k, km.pick):
		v.askPick(*task, at)
	case key.Matches(k, km.stop):
		v.t.askStop(*task, &at)
	case key.Matches(k, km.rm):
		v.t.askRemove(*task)
	}
	return nil
}

// askPick asks before it makes a branch from the result of an attempt.
func (v *taskView) askPick(task api.Task, at api.TaskAttempt) {
	e := v.t.e
	name := fmt.Sprintf("the attempt %d", at.Number)
	switch {
	case !attemptEnded(at):
		e.setStatus(fmt.Sprintf("The attempt %d did not end. Wait for its result.", at.Number))
		return
	case at.Result == nil || at.Result.Work.CommitCount == 0:
		e.setStatus(fmt.Sprintf("The attempt %d has no change to make a branch from.", at.Number))
		return
	}
	e.ask(prompt{
		question: "Make the branch sandpit/" + termtext.OneLine(at.Sandbox, maxText) + "?",
		lines: []string{
			"The branch gets " + count(at.Result.Work.CommitCount, "commit", "commits") + " of " + name + " in " + termtext.OneLine(task.Repository, maxText) + ".",
			"Your files and your current branch do not change.",
		},
		yesLabel: "make the branch",
		yes: v.t.act("Cannot make a branch from "+name, func(ctx context.Context, c *client.Client) (string, error) {
			b, err := c.PickTaskAttempt(ctx, task.Id, at.Number, "")
			if err != nil {
				return "", err
			}
			// The daemon can keep a branch that has newer work, and then tells
			// it in a warning that the result does not have.
			for _, w := range b.Work.Warnings {
				if !slices.Contains(at.Result.Work.Warnings, w) {
					return termtext.OneLine(w, maxText), nil
				}
			}
			return "The branch " + termtext.OneLine(b.Branch, maxText) + " has the result of " + name + ".", nil
		}),
	})
}

func (v *taskView) view(w, h int) string {
	e := v.t.e
	task := v.t.find(v.id)
	if task == nil {
		return "  The daemon does not have this task any more. Press Esc to go back."
	}
	field := func(name, value string) string {
		return truncate("  "+pad(name, 12)+termtext.OneLine(value, maxText), w)
	}
	lines := []string{
		field("Prompt", promptText(*task)),
		field("Repository", fmt.Sprintf("%s at %.10s", task.Repository, task.Base)),
	}
	if task.Folder != nil {
		lines = append(lines, field("Folder", *task.Folder))
	}
	if task.Check != nil {
		lines = append(lines, field("Check", *task.Check))
	}
	lines = append(lines, "")
	if len(task.Attempts) == 0 {
		return strings.Join(lines, "\n")
	}
	sel := v.nav.index(attemptKeys(task))
	lines = append(lines, attemptTable(e, *task, sel, w)...)
	lines = append(lines, e.st.faint.Render(e.st.rule(w)))
	lines = append(lines, attemptDetails(*task, task.Attempts[sel], w)...)
	return strings.Join(lines[:min(len(lines), h)], "\n")
}

// attemptDetails are the error, the warnings and the commits of an attempt,
// and the commands that show more.
func attemptDetails(task api.Task, at api.TaskAttempt, w int) []string {
	var out []string
	add := func(text string) {
		for _, l := range wrap(termtext.OneLine(text, maxErrorText), max(w-2, 1)) {
			out = append(out, "  "+l)
		}
	}
	if at.Error != nil {
		add("Error: " + *at.Error)
		if at.Hint != nil {
			add(*at.Hint)
		}
	}
	if at.Check != nil && at.Check.Error != nil {
		add("Check: " + *at.Check.Error)
	}
	if at.Result != nil {
		for _, warning := range at.Result.Work.Warnings {
			add("Warning: " + warning)
		}
		for _, c := range at.Result.Work.Commits {
			out = append(out, truncate(fmt.Sprintf("  %.10s %s", termtext.OneLine(c.Id, maxText), termtext.OneLine(c.Subject, maxText)), w))
		}
	}
	key := fmt.Sprintf("%s %d", taskName(task), at.Number)
	out = append(out, truncate("  Log:   sandpit task logs "+key, w))
	if at.Result != nil {
		out = append(out, truncate("  Patch: sandpit task diff "+key, w))
	}
	return out
}

func (v *taskView) info() string { return "" }

var (
	_ filterer  = (*tasksTab)(nil)
	_ fullKeyer = (*tasksTab)(nil)
	_ fullKeyer = (*taskView)(nil)
)
