package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

const (
	// maxCreateField is the largest number of bytes of a field of the
	// create form.
	maxCreateField = 4096
	// createAnswerWait limits the wait for the answer to the create request.
	createAnswerWait = 30 * time.Second
	// maxCreateWarnings is the number of warnings that the offer to attach
	// shows.
	maxCreateWarnings = 3
)

// CreateOptions let the dashboard create a sandbox.
type CreateOptions struct {
	// Defaults are the values that the form shows first.
	Defaults CreateSpec
	// Agents are the names of the agents that Sandpit knows. The form also
	// takes another name.
	Agents []string
	// Prepare checks the answers of the form and makes the request, as
	// sandpit run does. It can take long, for example for the build of a
	// template. It then gives its state to progress. An error goes back to
	// the form. Prepare must not use the terminal.
	Prepare func(ctx context.Context, s CreateSpec, progress func(string)) (*CreatePlan, error)
}

// CreateSpec has the answers of the create form.
type CreateSpec struct {
	Agent string
	// Folder is the workspace, as the user typed it, or "".
	Folder string
	// Mode is direct, clone, review or mountless.
	Mode string
	// Name is the name of the sandbox. The daemon chooses the name when it
	// is "".
	Name string
	// Template is an image reference, or "" for the template of the agent.
	Template string
}

// CreatePlan is what the dashboard does with the answers of the form.
type CreatePlan struct {
	// Request is the request for a new sandbox.
	Request api.SandboxCreate
	// Existing is the name of the sandbox that is there already for the
	// same agent and folder, or "". The dashboard then creates none.
	Existing string
}

// createModes are the modes of the form. The first is the default.
var createModes = []string{"direct", "clone", "review", "mountless"}

// createMsg is a change of a create: a new progress text, or the end.
type createMsg struct{ j *createJob }

// createState is the state of a create.
type createState struct {
	progress string
	// note is a text in place of the progress, or "".
	note  string
	opID  string
	ended bool
	// sandbox is the name of the sandbox at the end, and existing tells
	// that it was there before.
	sandbox  string
	existing bool
	// warnings are the warnings of the new sandbox. They are not clean.
	warnings []string
	// prepared tells that the daemon got the request.
	prepared  bool
	cancelled bool
	err       error
}

// createJob is a create that the dashboard runs. A command (run) makes the
// request and waits for the end of the operation, and next gives each
// change to the tab.
type createJob struct {
	spec CreateSpec
	wake chan struct{}
	// stop ends the wait for the request.
	stop context.CancelFunc

	mu sync.Mutex
	st createState
	// cancel tells that the user cancelled the create.
	cancel bool
}

func (j *createJob) change(f func(*createState)) {
	j.mu.Lock()
	f(&j.st)
	j.mu.Unlock()
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

func (j *createJob) state() createState {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.st
}

func (j *createJob) finish(err error) {
	j.change(func(s *createState) { s.ended, s.err = true, err })
}

// run creates the sandbox. The wait ends when the dashboard quits: the
// daemon continues the create.
func (j *createJob) run(ctx context.Context, c *client.Client, prepare func(context.Context, CreateSpec, func(string)) (*CreatePlan, error)) tea.Cmd {
	pctx, stop := context.WithCancel(ctx)
	j.stop = stop
	return func() tea.Msg {
		defer stop()
		plan, err := prepare(pctx, j.spec, func(s string) {
			j.change(func(st *createState) { st.progress = termtext.OneLine(s, maxText) })
		})
		j.mu.Lock()
		cancelled := j.cancel
		j.mu.Unlock()
		switch {
		case cancelled:
			j.change(func(s *createState) { s.ended, s.cancelled = true, true })
			return nil
		case err != nil:
			j.finish(err)
			return nil
		case plan.Existing != "":
			j.change(func(s *createState) { s.ended, s.existing, s.sandbox = true, true, plan.Existing })
			return nil
		}
		j.change(func(s *createState) { s.prepared, s.progress = true, "" })
		// A cancel does not stop the request, because the cancel needs the
		// ID of the operation.
		rctx, rstop := context.WithTimeout(ctx, createAnswerWait)
		op, err := c.CreateSandbox(rctx, plan.Request)
		rstop()
		if err != nil {
			j.finish(err)
			return nil
		}
		j.mu.Lock()
		j.st.opID = op.Id
		cancelled = j.cancel
		j.mu.Unlock()
		if cancelled {
			j.cancelOp(ctx, c, op.Id)
		}
		final, err := c.Wait(ctx, op.Id, client.OnProgress(func(op api.Operation) {
			j.change(func(s *createState) { s.progress = termtext.OneLine(orEmpty(op.Progress), maxText) })
		}))
		j.change(func(s *createState) {
			s.ended, s.err = true, err
			if final != nil {
				s.cancelled = operationCancelled(final)
				s.sandbox = orEmpty(final.Target)
				if final.Sandbox != nil {
					s.sandbox = final.Sandbox.Name
					if w := final.Sandbox.Warnings; w != nil {
						s.warnings = *w
					}
				}
			}
		})
		return nil
	}
}

// operationCancelled tells if op failed because a client cancelled it. The
// API gives such an operation the code conflict and this message.
func operationCancelled(op *api.Operation) bool {
	return op.State == api.OperationStateFailed && op.Error != nil &&
		op.Error.Code == client.CodeConflict && op.Error.Message == "the operation was cancelled"
}

// cancelOp asks the daemon to cancel the create. An error goes to the
// progress text, because the create then goes on.
func (j *createJob) cancelOp(ctx context.Context, c *client.Client, id string) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	_, err := c.CancelOperation(ctx, id)
	if err == nil {
		return
	}
	if op, gerr := c.GetOperation(ctx, id); gerr == nil && op.State != api.OperationStatePending && op.State != api.OperationStateRunning {
		return // the create ended a moment before
	}
	// For example, a daemon of an older version, which cannot cancel a
	// create.
	j.mu.Lock()
	j.cancel = false
	j.mu.Unlock()
	j.change(func(s *createState) {
		s.note = "the daemon did not cancel the create, so it goes on"
	})
}

// requestCancel cancels the create.
func (j *createJob) requestCancel(ctx context.Context, c *client.Client) tea.Cmd {
	j.mu.Lock()
	j.cancel = true
	id, prepared := j.st.opID, j.st.prepared
	j.mu.Unlock()
	if !prepared {
		j.stop()
		return nil
	}
	if id == "" {
		return nil // run cancels the operation when it has its ID
	}
	return func() tea.Msg {
		j.cancelOp(ctx, c, id)
		return nil
	}
}

// next returns a command that waits for the next change.
func (j *createJob) next(ctx context.Context) tea.Cmd {
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case <-j.wake:
			return createMsg{j: j}
		}
	}
}

// creator is the part of the Sandboxes tab that creates a sandbox: the
// form, the create that runs, and the offer to attach at its end.
type creator struct {
	e *env
	t *sandboxesTab
	// form is the open form, or nil.
	form *form
	// job is the create that runs, or nil. The dashboard runs one at a
	// time.
	job *createJob
	// last has the answers of a create that failed, for the next form.
	last        *CreateSpec
	add, cancel key.Binding
}

func newCreator(e *env, t *sandboxesTab) *creator {
	c := &creator{e: e, t: t,
		add:    key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "new")),
		cancel: key.NewBinding(key.WithKeys("C"), key.WithHelp("C", "cancel the create"), key.WithDisabled()),
	}
	c.add.SetEnabled(e.o.Create != nil && e.o.Create.Prepare != nil)
	return c
}

// lines is the number of lines above the table.
func (c *creator) lines() int {
	if c.job == nil {
		return 0
	}
	return 1
}

// view renders the create that runs.
func (c *creator) view(w int) string {
	s := c.job.state()
	what := "Creating a sandbox for " + termtext.OneLine(c.job.spec.Agent, maxText)
	if n := c.job.spec.Name; n != "" {
		what = "Creating " + termtext.OneLine(n, maxText)
	}
	text := s.progress
	c.job.mu.Lock()
	cancel := c.job.cancel
	c.job.mu.Unlock()
	switch {
	case cancel:
		text = "cancelling"
	case s.note != "":
		text = s.note
	case text == "" && !s.prepared:
		text = "checking the answers"
	case text == "":
		text = "waiting for the daemon"
	}
	return c.e.st.warn.Render(truncate(" "+what+": "+text, w))
}

// key handles a key of the form, and the keys that start and cancel a
// create. It tells if it used the key.
func (c *creator) key(k tea.KeyPressMsg) (used bool, cmd tea.Cmd) {
	switch {
	case c.form != nil:
		closed, cmd := c.form.key(k)
		if closed {
			c.form = nil
		}
		return true, cmd
	case key.Matches(k, c.add) && c.add.Enabled():
		if c.job != nil {
			c.e.setStatus("The dashboard creates a sandbox now. Wait for its end, or press C to cancel it.")
			return true, nil
		}
		spec := c.e.o.Create.Defaults
		if c.last != nil {
			spec = *c.last
		}
		c.form = c.newForm(spec, "")
		return true, nil
	case key.Matches(k, c.cancel) && c.job != nil:
		return true, c.job.requestCancel(c.e.ctx, c.e.c)
	}
	return false, nil
}

// newForm returns the create form with the answers spec. problem tells why
// the last answers did not work, or is "".
func (c *creator) newForm(spec CreateSpec, problem string) *form {
	agents := c.e.o.Create.Agents
	field := func(label, value, hint string, choices []string, check func(string) string) *textField {
		f := &textField{label: label, hint: hint, max: maxCreateField, choices: choices}
		f.insert(value)
		if check != nil {
			f.check = func(b []byte) string { return check(string(b)) }
		}
		return f
	}
	if spec.Mode == "" {
		spec.Mode = createModes[0]
	}
	folder := "The folder that the agent works in."
	if c.e.c.Remote() {
		folder = "A folder of the server, with its absolute path. Leave it empty for a sandbox with no folder."
	}
	f := &form{
		title:       "Create a sandbox",
		lines:       []string{"Left and Right select a value of Agent and Mode."},
		submitLabel: "create",
		problem:     problem,
		fields: []*textField{
			field("Agent", spec.Agent, "For example "+strings.Join(agents[:min(len(agents), 5)], ", ")+".", agents, func(s string) string {
				if s == "" {
					return "Type the name of an agent."
				}
				return ""
			}),
			field("Folder", spec.Folder, folder, nil, nil),
			field("Mode", spec.Mode, "direct: the agent writes to the folder. clone: it works in a Git clone. review: you apply its changes. mountless: no folder.", createModes, func(s string) string {
				if !slices.Contains(createModes, s) {
					return "The mode is " + strings.Join(createModes[:len(createModes)-1], ", ") + " or " + createModes[len(createModes)-1] + "."
				}
				return ""
			}),
			field("Name", spec.Name, "Leave it empty for a name from the agent and the folder.", nil, nil),
			field("Template", spec.Template, "An image reference. Leave it empty for the template of the agent.", nil, nil),
		},
	}
	f.submit = func(v [][]byte) tea.Cmd {
		return c.start(CreateSpec{Agent: string(v[0]), Folder: string(v[1]), Mode: string(v[2]), Name: string(v[3]), Template: string(v[4])})
	}
	return f
}

// start starts a create.
func (c *creator) start(spec CreateSpec) tea.Cmd {
	j := &createJob{spec: spec, wake: make(chan struct{}, 1)}
	c.job, c.last = j, nil
	c.cancel.SetEnabled(true)
	c.t.fix()
	return tea.Batch(j.run(c.e.ctx, c.e.c, c.e.o.Create.Prepare), j.next(c.e.ctx))
}

// update handles a message that is not a key.
func (c *creator) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		if c.form != nil {
			c.form.paste(msg.Content)
		}
	case createMsg:
		if msg.j != c.job || c.job == nil {
			return nil
		}
		s := c.job.state()
		if !s.ended {
			return c.job.next(c.e.ctx)
		}
		return c.end(s)
	}
	return nil
}

// end shows the result of a create. When the user is in the Sandboxes tab
// and types nothing, it asks if the terminal attaches to the new sandbox, or
// opens the form again after an error.
func (c *creator) end(s createState) tea.Cmd {
	spec := c.job.spec
	c.job = nil
	c.cancel.SetEnabled(false)
	c.t.fix()
	name := termtext.OneLine(s.sandbox, maxText)
	free := c.e.idle != nil && c.e.idle(c.t)
	switch {
	case c.e.ctx.Err() != nil:
		return nil
	case s.cancelled && !s.prepared:
		c.e.setStatus("The create was cancelled. Sandpit made no sandbox.")
		return nil
	case s.cancelled:
		c.e.setStatus("The create was cancelled, and the daemon removes the new sandbox.")
		return c.e.list()
	case s.err != nil:
		c.last = &spec
		if free {
			c.form = c.newForm(spec, termtext.OneLine(s.err.Error(), maxErrorText))
		} else {
			c.e.setError("Cannot create the sandbox", s.err)
		}
		return c.e.list()
	}
	c.t.cursor = s.sandbox
	text := "Sandbox " + name + " is ready."
	if s.existing {
		text = fmt.Sprintf("The sandbox %s is there already for this agent and this folder.", name)
	}
	status := text
	if n := len(s.warnings); n > 0 {
		status += " It has " + count(n, "warning", "warnings") + ". To see them, run: sandpit inspect " + name
	}
	c.e.setStatus(status)
	if !free || attachSandbox == nil || c.e.o.Attach == nil {
		return c.e.list()
	}
	lines := []string{text}
	for i, w := range s.warnings {
		if i == maxCreateWarnings {
			lines = append(lines, "To see all the warnings, run: sandpit inspect "+name)
			break
		}
		lines = append(lines, "Warning: "+termtext.OneLine(w, maxErrorText))
	}
	if k := c.e.o.DetachKeys; k != "" {
		lines = append(lines, "To go back to the dashboard from the agent, press "+termtext.OneLine(k, maxText)+".")
	}
	c.e.ask(prompt{
		question: "Attach to " + name + "?",
		lines:    lines,
		yesLabel: "attach",
		yes:      attachSandbox(c.e, s.sandbox, SessionAgent),
	})
	return c.e.list()
}
