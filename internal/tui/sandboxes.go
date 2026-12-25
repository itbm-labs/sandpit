package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
)

func init() { registerTab(1, newSandboxesTab) }

// action is an action on a sandbox.
type action int

const (
	actStart action = iota
	actStop
	actRemove
)

// String returns the verb of the action, for example "start".
func (a action) String() string {
	switch a {
	case actStart:
		return "start"
	case actStop:
		return "stop"
	}
	return "remove"
}

// doing returns the text of an action that runs, for example "Starting".
func (a action) doing() string {
	switch a {
	case actStart:
		return "Starting"
	case actStop:
		return "Stopping"
	}
	return "Removing"
}

// done returns the text of an action that ended, for example "Started".
func (a action) done() string {
	switch a {
	case actStart:
		return "Started"
	case actStop:
		return "Stopped"
	}
	return "Removed"
}

// selectMsg selects a sandbox in the Sandboxes tab.
type selectMsg struct{ sandbox string }

// sandboxKeys are the keys of the Sandboxes tab.
type sandboxKeys struct {
	up, down, pageUp, pageDown, home, end key.Binding
	open, attach, resume, shell, editor   key.Binding
	start, stop, rm, usage                key.Binding
}

// sandboxesTab lists the sandboxes with their state and their use of CPU
// and memory.
type sandboxesTab struct {
	e *env
	// cursor is the name of the selected sandbox, and pos is its index
	// in the visible rows. When the sandbox goes away, the row at the
	// same index becomes the selected row.
	cursor string
	pos    int
	// offset is the index of the first row on the screen.
	offset int
	filter string
	keyMap sandboxKeys
	create *creator
}

func newSandboxesTab(e *env) tab {
	t := &sandboxesTab{e: e}
	t.keyMap = sandboxKeys{
		up:       key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "up")),
		down:     key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "down")),
		pageUp:   key.NewBinding(key.WithKeys("pgup"), key.WithHelp("pgup", "page up")),
		pageDown: key.NewBinding(key.WithKeys("pgdown"), key.WithHelp("pgdown", "page down")),
		home:     key.NewBinding(key.WithKeys("home", "g"), key.WithHelp("g", "first")),
		end:      key.NewBinding(key.WithKeys("end", "G"), key.WithHelp("G", "last")),
		open:     key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "details")),
		attach:   key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "attach")),
		resume:   key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "continue")),
		shell:    key.NewBinding(key.WithKeys("t"), key.WithHelp("t", "shell")),
		editor:   key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "editor")),
		start:    key.NewBinding(key.WithKeys("s"), key.WithHelp("s", "start")),
		stop:     key.NewBinding(key.WithKeys("S"), key.WithHelp("S", "stop")),
		rm:       key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "remove")),
		usage:    key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "tokens and cost")),
	}
	t.keyMap.open.SetEnabled(openDetail != nil)
	attach := attachSandbox != nil && e.o.Attach != nil
	t.keyMap.attach.SetEnabled(attach)
	t.keyMap.resume.SetEnabled(attach)
	t.keyMap.shell.SetEnabled(attach)
	t.keyMap.editor.SetEnabled(e.o.OpenEditor != nil)
	t.create = newCreator(e, t)
	return t
}

// capturing tells that the create form reads text.
func (t *sandboxesTab) capturing() bool { return t.create.form != nil }

func (t *sandboxesTab) title() string { return "Sandboxes" }

func (t *sandboxesTab) init() tea.Cmd { return nil }

func (t *sandboxesTab) keys() []key.Binding {
	if t.create.form != nil {
		return t.create.form.keys()
	}
	k := t.keyMap
	return []key.Binding{k.up, k.down, t.create.add, t.create.cancel, k.open, k.attach, k.resume, k.shell, k.editor, k.start, k.stop, k.rm}
}

// fullKeys returns all keys of the tab for the full help, also the
// movement keys that the short help leaves out.
func (t *sandboxesTab) fullKeys() []key.Binding {
	k := t.keyMap
	return []key.Binding{k.up, k.down, k.pageUp, k.pageDown, k.home, k.end, t.create.add, t.create.cancel, k.open, k.attach, k.resume, k.shell, k.editor, k.start, k.stop, k.rm, k.usage}
}

func (t *sandboxesTab) setFilter(text string) {
	t.filter = text
	t.fix()
}

// visible returns the rows that match the filter.
func (t *sandboxesTab) visible() []row {
	if t.filter == "" {
		return t.e.rows
	}
	f := strings.ToLower(t.filter)
	var out []row
	for _, r := range t.e.rows {
		sb := r.sb
		ws := ""
		if sb.Workspace != nil {
			ws = *sb.Workspace
		}
		for _, s := range []string{sb.Name, sb.Agent, string(sb.State), agentState(&sb).Label(), sb.Backend, ws} {
			if strings.Contains(strings.ToLower(termtext.OneLine(s, maxText)), f) {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

// index returns the index of the selected row in rows. rows must not be
// empty.
func (t *sandboxesTab) index(rows []row) int {
	for i, r := range rows {
		if r.sb.Name == t.cursor {
			return i
		}
	}
	return min(max(t.pos, 0), len(rows)-1)
}

// selected returns the selected row, or nil.
func (t *sandboxesTab) selected() *row {
	rows := t.visible()
	if len(rows) == 0 {
		return nil
	}
	r := rows[t.index(rows)]
	return &r
}

// fix keeps the cursor on a row that exists, and on the screen.
func (t *sandboxesTab) fix() {
	rows := t.visible()
	if len(rows) == 0 {
		t.offset = 0
		return
	}
	i := t.index(rows)
	t.cursor, t.pos = rows[i].sb.Name, i
	h := t.listHeight()
	if i < t.offset {
		t.offset = i
	}
	if i >= t.offset+h {
		t.offset = i - h + 1
	}
	t.offset = max(min(t.offset, len(rows)-h), 0)
}

// listHeight is the number of rows on the screen: the body less the
// header of the table and the create that runs.
func (t *sandboxesTab) listHeight() int { return max(t.e.bodyHeight-1-t.create.lines(), 1) }

// move moves the cursor by n rows.
func (t *sandboxesTab) move(n int) {
	rows := t.visible()
	if len(rows) == 0 {
		return
	}
	i := min(max(t.index(rows)+n, 0), len(rows)-1)
	t.cursor = rows[i].sb.Name
	t.fix()
}

func (t *sandboxesTab) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg, sandboxesMsg, eventsMsg, actionMsg:
		t.fix()
		return nil
	case selectMsg:
		t.cursor = msg.sandbox
		t.fix()
		return nil
	case tea.KeyPressMsg:
		return t.key(msg)
	}
	return t.create.update(msg)
}

func (t *sandboxesTab) key(k tea.KeyPressMsg) tea.Cmd {
	if used, cmd := t.create.key(k); used {
		return cmd
	}
	km := t.keyMap
	switch {
	case key.Matches(k, km.up):
		t.move(-1)
	case key.Matches(k, km.down):
		t.move(1)
	case key.Matches(k, km.pageUp):
		t.move(-t.listHeight())
	case key.Matches(k, km.pageDown):
		t.move(t.listHeight())
	case key.Matches(k, km.home):
		t.move(-maxRows)
	case key.Matches(k, km.end):
		t.move(maxRows)
	case key.Matches(k, km.usage):
		return openView(newUsageView(t.e, ""))
	}
	r := t.selected()
	if r == nil {
		return nil
	}
	name := r.sb.Name
	switch {
	case key.Matches(k, km.open) && km.open.Enabled():
		return openView(openDetail(t.e, name))
	case key.Matches(k, km.attach) && km.attach.Enabled():
		return attachSandbox(t.e, name, SessionAgent)
	case key.Matches(k, km.resume) && km.resume.Enabled():
		return attachSandbox(t.e, name, SessionContinue)
	case key.Matches(k, km.shell) && km.shell.Enabled():
		return attachSandbox(t.e, name, SessionShell)
	case key.Matches(k, km.editor) && km.editor.Enabled():
		return editorCmd(t.e, name)
	case key.Matches(k, km.start):
		if r.sb.State == api.SandboxStateRunning {
			t.e.setStatus(termtext.OneLine(name, maxText) + " is already running.")
			return nil
		}
		return t.run(actStart, name)
	case key.Matches(k, km.stop):
		if r.sb.State == api.SandboxStateStopped {
			t.e.setStatus(termtext.OneLine(name, maxText) + " is already stopped.")
			return nil
		}
		return t.run(actStop, name)
	case key.Matches(k, km.rm):
		t.e.ask(t.removePrompt(r.sb))
		return nil
	}
	return nil
}

// removePrompt returns the question before the remove of a sandbox.
func (t *sandboxesTab) removePrompt(sb api.Sandbox) prompt {
	name := termtext.OneLine(sb.Name, maxText)
	lines := []string{"Sandpit removes the sandbox, its disk, its sandbox rules and its sandbox secrets."}
	if sb.State == api.SandboxStateRunning {
		lines = append(lines, "The sandbox is running. Sandpit stops it first.")
	}
	if r := sb.Review; r != nil {
		unchecked := r.Unchecked != nil && *r.Unchecked
		switch {
		case r.Pending > 0 && unchecked:
			lines = append(lines, fmt.Sprintf("The changes that you did not apply are lost (%s, or more).", count(r.Pending, "change", "changes")))
		case r.Pending > 0:
			lines = append(lines, fmt.Sprintf("The changes that you did not apply are lost (%s).", count(r.Pending, "change", "changes")))
		case unchecked:
			lines = append(lines, "Changes that you did not apply are lost.")
		}
	}
	if sb.Checkpoints != nil && *sb.Checkpoints > 0 {
		lines = append(lines, "Its checkpoints are lost ("+count(*sb.Checkpoints, "checkpoint", "checkpoints")+").")
	}
	if gap := orEmpty(sb.HistoryGap); gap != "" {
		lines = append(lines, termtext.OneLine(gap, maxText), "To copy the conversations first, start the sandbox and stop it again.")
	}
	lines = append(lines, cloneRemoveLines(sb)...)
	if sb.Worktree != nil {
		lines = append(lines, "The Git worktree and its branch stay on the host. To remove them too, use sandpit rm --worktree "+name+".")
	}
	return prompt{
		question: "Remove the sandbox " + name + "?",
		lines:    lines,
		yesLabel: "remove",
		yes:      t.run(actRemove, sb.Name),
	}
}

// cloneRemoveLines tells what the remove of a sandbox in clone mode deletes.
// The numbers are from the last check of the daemon. An older daemon gives no
// numbers.
func cloneRemoveLines(sb api.Sandbox) []string {
	cl := sb.Clone
	if sb.Mode != api.Clone || cl == nil || !cl.Ready {
		return nil
	}
	lost := cloneinfo.Lost(derefInt(cl.UnfetchedCommits), derefInt(cl.UncommittedFiles), derefInt(cl.Stashes))
	unchecked := cl.Unchecked == nil || *cl.Unchecked
	var lines []string
	switch {
	case lost != "" && unchecked:
		lines = append(lines, "At the last check, the clone had "+lost+". This work is lost.")
	case lost != "":
		lines = append(lines, "The clone has "+lost+". This work is lost.")
	}
	if unchecked {
		lines = append(lines, "Commits that are not on the host are lost.")
	}
	return lines
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// run returns the command of an action on a sandbox. The command waits for
// the operation of the daemon.
func (t *sandboxesTab) run(a action, name string) tea.Cmd {
	c, ctx := t.e.c, t.e.ctx
	call := func(ctx context.Context) (*api.Operation, error) {
		switch a {
		case actStart:
			return c.StartSandbox(ctx, name)
		case actStop:
			return c.StopSandbox(ctx, name, nil)
		}
		// The user said yes to the question, which tells that a running
		// sandbox stops first.
		return c.RemoveSandbox(ctx, name, true)
	}
	return tea.Sequence(
		func() tea.Msg { return statusMsg{text: a.doing() + " " + termtext.OneLine(name, maxText) + "…"} },
		func() tea.Msg {
			op, err := call(ctx)
			if err == nil {
				_, err = c.Wait(ctx, op.Id)
			}
			return actionMsg{verb: a, sandbox: name, err: err}
		},
	)
}

// editorRun is the command that tea.Exec runs: it gives the terminal to
// Options.OpenEditor. OpenEditor can ask a question or show a warning in
// the terminal of the CLI, so the input and the outputs of Bubble Tea are
// not used.
type editorRun struct {
	ctx     context.Context
	open    func(ctx context.Context, sandbox string) error
	sandbox string
}

func (r *editorRun) Run() error          { return r.open(r.ctx, r.sandbox) }
func (r *editorRun) SetStdin(io.Reader)  {}
func (r *editorRun) SetStdout(io.Writer) {}
func (r *editorRun) SetStderr(io.Writer) {}

// editorCmd returns the command that opens a sandbox in an editor. As for
// an attach, Bubble Tea gives the terminal to Options.OpenEditor, and takes
// it back when OpenEditor returns.
func editorCmd(e *env, sandbox string) tea.Cmd {
	if e.o.OpenEditor == nil {
		return nil
	}
	run := &editorRun{ctx: e.ctx, open: e.o.OpenEditor, sandbox: sandbox}
	return tea.Exec(run, func(err error) tea.Msg {
		return editorDone(sandbox, err)
	})
}

// editorDone returns the message after OpenEditor: the result in the info
// line, or the error in the banner. An error that wraps ErrQuit stops the
// dashboard, and an error that wraps ErrInterrupted stops it with
// ErrInterrupted.
func editorDone(sandbox string, err error) tea.Msg {
	name := termtext.OneLine(sandbox, maxText)
	switch {
	case errors.Is(err, ErrInterrupted):
		return tea.InterruptMsg{}
	case errors.Is(err, ErrQuit):
		return tea.QuitMsg{}
	case err != nil:
		return errorMsg{what: "Cannot open " + name + " in an editor", err: err}
	}
	return statusMsg{text: "Opened " + name + " in the editor."}
}

// Columns of the table.
const (
	colMarker  = 2
	colAgent   = 12
	colState   = 9
	colBackend = 9
	colCPU     = 6
	colMemory  = 10
	minName    = 12
	maxName    = 32
	minWS      = 12
)

// columns returns the widths of the name and the workspace columns for a
// screen of w cells, and tells which other columns fit.
type columns struct {
	name, activity, workspace int
	backend, memory           bool
}

func (t *sandboxesTab) columns(rows []row, w int) columns {
	nameW := minName
	for _, r := range rows {
		nameW = max(nameW, width(termtext.OneLine(r.sb.Name, maxName)))
	}
	nameW = min(nameW, maxName)
	c := columns{name: nameW, activity: activityWidth(rows), backend: true, memory: true}
	fixed := func() int {
		n := colMarker + c.name + 1 + colAgent + 1 + colState + 1 + colCPU + 1
		if c.activity > 0 {
			n += c.activity + 1
		}
		if c.backend {
			n += colBackend + 1
		}
		if c.memory {
			n += colMemory + 1
		}
		return n
	}
	if w-fixed() < minWS {
		c.backend = false
	}
	if w-fixed() < minWS {
		c.memory = false
	}
	if w-fixed() < minWS {
		c.name = max(minName, w-fixed()+c.name-minWS)
	}
	if w < fixed() {
		c.activity = 0
	}
	c.workspace = max(w-fixed(), 0)
	return c
}

// line renders the cells of one row of the table.
func (c columns) line(marker, name, agent, state, activity, backend, cpu, memory, workspace string) []string {
	out := []string{pad(marker, colMarker) + pad(name, c.name), pad(agent, colAgent), pad(state, colState)}
	if c.activity > 0 {
		out = append(out, pad(activity, c.activity))
	}
	if c.backend {
		out = append(out, pad(backend, colBackend))
	}
	out = append(out, padLeft(cpu, colCPU))
	if c.memory {
		out = append(out, padLeft(memory, colMemory))
	}
	if c.workspace > 0 {
		out = append(out, truncateLeft(workspace, c.workspace))
	}
	return out
}

func (t *sandboxesTab) view(w, h int) string {
	st := t.e.st
	if t.create.form != nil {
		return t.create.form.view(st, w, h)
	}
	rows := t.visible()
	c := t.columns(rows, w-1)
	head := strings.Join(c.line("", "NAME", "AGENT", "STATE", "ACTIVITY", "BACKEND", "CPU", "MEMORY", "WORKSPACE"), " ")
	var lines []string
	if t.create.job != nil {
		lines = append(lines, t.create.view(w))
	}
	lines = append(lines, st.header.Render(truncate(head, w)))
	switch {
	case !t.e.loaded:
		lines = append(lines, "  Loading the sandboxes…")
	case len(t.e.rows) == 0:
		if t.create.add.Enabled() {
			lines = append(lines, "  No sandboxes. Press n to create one, or run: sandpit run AGENT")
		} else {
			lines = append(lines, "  No sandboxes. Start one with: sandpit run AGENT")
		}
	case len(rows) == 0:
		lines = append(lines, "  No sandbox matches the filter.")
	}
	sel := t.index(rows)
	end := min(t.offset+max(h-1-t.create.lines(), 0), len(rows))
	for i := t.offset; i < end; i++ {
		lines = append(lines, t.rowLine(rows[i], c, i == sel, w))
	}
	return strings.Join(lines, "\n")
}

// rowLine renders one sandbox.
func (t *sandboxesTab) rowLine(r row, c columns, selected bool, w int) string {
	st := t.e.st
	sb := r.sb
	cpu, mem := "-", "-"
	if r.cpu != nil {
		cpu = fmt.Sprintf("%.1f%%", *r.cpu)
	}
	if sb.MemoryUsageBytes != nil && sb.State == api.SandboxStateRunning {
		mem = humanSize(*sb.MemoryUsageBytes)
	}
	ws := "-"
	if sb.Workspace != nil && *sb.Workspace != "" {
		ws = termtext.OneLine(*sb.Workspace, maxText)
	}
	marker := ""
	if selected {
		marker = ">"
	}
	state := termtext.OneLine(string(sb.State), colState)
	act := activity(&sb, t.e.o.Now())
	if act == "" {
		act = "-"
	}
	cells := c.line(marker, termtext.OneLine(sb.Name, maxText), termtext.OneLine(sb.Agent, maxText), state, act,
		termtext.OneLine(sb.Backend, maxText), cpu, mem, ws)
	if selected {
		return st.selected.Render(pad(strings.Join(cells, " "), w))
	}
	// Colour only the state of the sandbox and of its agent.
	cells[2] = st.state(sb.State).Render(cells[2])
	if c.activity > 0 {
		cells[3] = st.activity(agentState(&sb)).Render(cells[3])
	}
	return strings.Join(cells, " ")
}

// problem returns the error of a sandbox that does not run, or "". For a
// sandbox that stopped with no request of a user, for example at its memory
// limit, it tells the reason.
func problem(sb *api.Sandbox) string {
	if (sb.State != api.SandboxStateError && sb.State != api.SandboxStateStopped) || sb.Error == nil {
		return ""
	}
	return termtext.OneLine(*sb.Error, maxErrorText)
}

// info tells the number of sandboxes, or why the selected sandbox does not
// run, or its open alerts.
func (t *sandboxesTab) info() string {
	if !t.e.loaded {
		return ""
	}
	if r := t.selected(); r != nil {
		if why := problem(&r.sb); why != "" {
			return termtext.OneLine(r.sb.Name, maxText) + ": " + why
		}
	}
	if r := t.selected(); r != nil && r.sb.Guard != nil && r.sb.Guard.Open > 0 {
		return fmt.Sprintf("%s: %s of the workspace guards. Press Enter to see them.", termtext.OneLine(r.sb.Name, maxText),
			count(r.sb.Guard.Open, "open alert", "open alerts"))
	}
	running := 0
	for _, r := range t.e.rows {
		if r.sb.State == api.SandboxStateRunning {
			running++
		}
	}
	s := fmt.Sprintf("%s, %d running", count(t.e.total, "sandbox", "sandboxes"), running)
	if n := t.e.waiting(); n > 0 {
		s += ", " + count(n, "agent waits for you", "agents wait for you")
	}
	if t.e.total > len(t.e.rows) {
		s += fmt.Sprintf(" (the dashboard shows the first %d)", len(t.e.rows))
	}
	if t.filter != "" {
		s += fmt.Sprintf(". Filter %q: %d shown", t.filter, len(t.visible()))
	}
	return s
}

// count returns "1 sandbox" or "N sandboxes".
func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

var (
	_ filterer = (*sandboxesTab)(nil)
	_ inputter = (*sandboxesTab)(nil)
)
