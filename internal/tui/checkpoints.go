package tui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// checkpointsMsg is the result of a list of the checkpoints of a sandbox.
type checkpointsMsg struct {
	p    *checkpointsPart
	list []api.Checkpoint
	err  error
}

// checkpointDoneMsg is the end of an action of the Checkpoints part. The app
// shows the result, also when the user closed the view.
type checkpointDoneMsg struct {
	p *checkpointsPart
	// done is the text of an action that worked, and what is the text before
	// the error of one that did not. They are clean.
	done, what string
	err        error
}

// checkpointKeys are the keys of the Checkpoints part.
type checkpointKeys struct {
	nav                   navKeys
	create, restore, fork key.Binding
	rm                    key.Binding
}

// checkpointsPart is the Checkpoints part of the detail view: the
// checkpoints of a sandbox, the newest first. It makes a checkpoint, and it
// restores, forks and removes the selected one.
type checkpointsPart struct {
	e       *env
	sandbox string
	list    []api.Checkpoint
	loaded  bool
	loading bool
	again   bool
	err     error
	// running tells that an action of this part runs. The part starts only
	// one action at a time.
	running bool
	nav     listNav
	keyMap  checkpointKeys
}

func newCheckpointsPart(e *env, sandbox string) *checkpointsPart {
	return &checkpointsPart{e: e, sandbox: sandbox, keyMap: checkpointKeys{
		nav:     newNavKeys(),
		create:  key.NewBinding(key.WithKeys("n"), key.WithHelp("n", "new")),
		restore: key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "restore")),
		fork:    key.NewBinding(key.WithKeys("f"), key.WithHelp("f", "fork")),
		rm:      key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "remove")),
	}}
}

func (p *checkpointsPart) keys() []key.Binding {
	k := p.keyMap
	return []key.Binding{k.nav.up, k.nav.down, k.create, k.restore, k.fork, k.rm}
}

func (p *checkpointsPart) fullKeys() []key.Binding {
	k := p.keyMap
	return append(k.nav.all(), k.create, k.restore, k.fork, k.rm)
}

// load returns the command that lists the checkpoints. When a list runs,
// the part lists again at its end.
func (p *checkpointsPart) load() tea.Cmd {
	if p.loading {
		p.again = true
		return nil
	}
	p.loading = true
	c, ctx := p.e.c, p.e.ctx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, callTimeout)
		defer cancel()
		list, err := c.ListCheckpoints(ctx, p.sandbox)
		return checkpointsMsg{p: p, list: list, err: err}
	}
}

// update handles a message that is not a key.
func (p *checkpointsPart) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case checkpointsMsg:
		if msg.p == p {
			return p.setList(msg)
		}
	case checkpointDoneMsg:
		if msg.p == p {
			p.running = false
			return p.load()
		}
	case refreshMsg:
		return p.load()
	case sandboxesMsg:
		// Another client or the daemon can make and remove checkpoints.
		if i := p.e.find("", p.sandbox); i >= 0 && p.loaded && p.e.rows[i].sb.Checkpoints != nil && min(*p.e.rows[i].sb.Checkpoints, maxRows) != len(p.list) {
			return p.load()
		}
	case tea.WindowSizeMsg:
		p.fix()
	}
	return nil
}

func (p *checkpointsPart) setList(msg checkpointsMsg) tea.Cmd {
	p.loading = false
	var next tea.Cmd
	if p.again {
		p.again = false
		next = p.load()
	}
	if p.err = msg.err; msg.err != nil {
		return next
	}
	list := slices.Clone(msg.list)
	slices.Reverse(list)
	p.list, p.loaded = list[:min(len(list), maxRows)], true
	p.fix()
	return next
}

func (p *checkpointsPart) keysOf() []string {
	keys := make([]string, len(p.list))
	for i, cp := range p.list {
		keys[i] = cp.Id
	}
	return keys
}

// tableHeight is the number of checkpoints on the screen: the body less the
// line of the parts, the header and the note.
func (p *checkpointsPart) tableHeight() int { return max(p.e.bodyHeight-4, 1) }

func (p *checkpointsPart) fix() { p.nav.fix(p.keysOf(), p.tableHeight()) }

// selected returns the selected checkpoint, or nil.
func (p *checkpointsPart) selected() *api.Checkpoint {
	if len(p.list) == 0 {
		return nil
	}
	return &p.list[p.nav.index(p.keysOf())]
}

func (p *checkpointsPart) key(k tea.KeyPressMsg) tea.Cmd {
	km := p.keyMap
	if p.nav.key(k, km.nav, p.keysOf(), p.tableHeight()) {
		return nil
	}
	if !key.Matches(k, km.create, km.restore, km.fork, km.rm) {
		return nil
	}
	if p.running {
		p.e.setStatus("Another action on a checkpoint runs. Wait for its end.")
		return nil
	}
	if key.Matches(k, km.create) {
		return p.create()
	}
	cp := p.selected()
	if cp == nil {
		p.e.setStatus("There is no checkpoint. Press n to make one.")
		return nil
	}
	switch {
	case key.Matches(k, km.restore):
		p.e.ask(p.restorePrompt(*cp))
	case key.Matches(k, km.fork):
		if cp.Disk == nil {
			p.e.setStatus("The checkpoint has no disk, so it cannot make a fork.")
			return nil
		}
		p.e.ask(p.forkPrompt(*cp))
	case key.Matches(k, km.rm):
		p.e.ask(p.removePrompt(*cp))
	}
	return nil
}

// checkpointName names a checkpoint for the screen. The text is clean.
func checkpointName(cp api.Checkpoint) string {
	if n := orEmpty(cp.Name); n != "" {
		return termtext.OneLine(n, maxText)
	}
	return termtext.OneLine(cp.Id, maxText)
}

// run returns the command of an action: it shows the text doing, and then
// waits for the operation of call. done gives the text of the result. The
// text what tells what did not work.
func (p *checkpointsPart) run(doing, what string, call func(context.Context) (*api.Operation, error), done func(*api.Operation) string) tea.Cmd {
	p.running = true
	c, ctx := p.e.c, p.e.ctx
	return tea.Sequence(
		func() tea.Msg { return statusMsg{text: doing + "…"} },
		func() tea.Msg {
			op, err := call(ctx)
			if err == nil {
				op, err = c.Wait(ctx, op.Id)
			}
			if err != nil {
				return checkpointDoneMsg{p: p, what: what, err: err}
			}
			return checkpointDoneMsg{p: p, done: done(op)}
		},
	)
}

func (p *checkpointsPart) create() tea.Cmd {
	c, name := p.e.c, termtext.OneLine(p.sandbox, maxText)
	return p.run("Making a checkpoint of "+name, "Cannot make a checkpoint of "+name,
		func(ctx context.Context) (*api.Operation, error) {
			return c.CreateCheckpoint(ctx, p.sandbox, api.CheckpointCreate{})
		},
		func(op *api.Operation) string {
			if op.Checkpoint == nil {
				return "Made a checkpoint of " + name + "."
			}
			s := "Made the checkpoint " + checkpointName(*op.Checkpoint) + "."
			if w := op.Checkpoint.Warnings; w != nil && len(*w) > 0 {
				s += " " + termtext.OneLine((*w)[0], maxErrorText)
			}
			return s
		})
}

// sandboxRow returns the sandbox of the part, or a sandbox with only its
// name.
func (p *checkpointsPart) sandboxRow() api.Sandbox {
	if i := p.e.find("", p.sandbox); i >= 0 {
		return p.e.rows[i].sb
	}
	return api.Sandbox{Name: p.sandbox}
}

// restorePrompt returns the question before a restore.
func (p *checkpointsPart) restorePrompt(cp api.Checkpoint) prompt {
	c, sb := p.e.c, p.sandboxRow()
	name, label := termtext.OneLine(p.sandbox, maxText), checkpointName(cp)
	// As the daemon does: in review mode, the workspace has the files of
	// the user, so only the disk goes back.
	files := cp.Workspace != nil && !(cp.Disk != nil && sb.Mode == api.Review)
	var lines []string
	if cp.Disk != nil {
		lines = append(lines, "The disk of the sandbox goes back to the checkpoint.")
		if sb.State == api.SandboxStateRunning {
			lines = append(lines, "The sandbox is running. Sandpit stops it, and starts it again after the restore. The agent stops.")
		}
	}
	if files {
		lines = append(lines, "The files of the workspace on the host go back to the checkpoint. The files that Git ignores do not change.")
	}
	lines = append(lines, "Sandpit first keeps the state of now in a new checkpoint.")
	return prompt{
		question: "Restore " + name + " to the checkpoint " + label + "?",
		lines:    lines,
		yesLabel: "restore",
		yes: p.later(func() tea.Cmd {
			return p.run("Restoring "+name, "Cannot restore "+name,
				func(ctx context.Context) (*api.Operation, error) {
					return c.RestoreCheckpoint(ctx, p.sandbox, cp.Id, api.CheckpointRestore{})
				},
				func(op *api.Operation) string {
					s := name + " is back to the checkpoint " + label + "."
					if op.Checkpoint != nil {
						s += " The state from before is " + checkpointName(*op.Checkpoint) + "."
					}
					return s
				})
		}),
	}
}

// forkPrompt returns the question before a fork.
func (p *checkpointsPart) forkPrompt(cp api.Checkpoint) prompt {
	c, sb := p.e.c, p.sandboxRow()
	name, label := termtext.OneLine(p.sandbox, maxText), checkpointName(cp)
	lines := []string{"The fork is a new, stopped sandbox with a copy of the disk of the checkpoint. " + name + " does not change."}
	if sb.Mode == api.Direct || sb.Mode == api.Review {
		lines = append(lines, "The fork uses the same workspace folder as "+name+". To give it its own files, run: sandpit fork "+name+" --checkpoint "+label+" --worktree BRANCH")
	}
	return prompt{
		question: "Make a fork of " + name + " from the checkpoint " + label + "?",
		lines:    lines,
		yesLabel: "fork",
		yes: p.later(func() tea.Cmd {
			return p.run("Making a fork of "+name, "Cannot make a fork of "+name,
				func(ctx context.Context) (*api.Operation, error) {
					return c.ForkSandbox(ctx, p.sandbox, api.SandboxFork{Checkpoint: &cp.Id})
				},
				func(op *api.Operation) string {
					if op.Sandbox == nil {
						return "Made a fork of " + name + "."
					}
					return "Made the sandbox " + termtext.OneLine(op.Sandbox.Name, maxText) + "."
				})
		}),
	}
}

// removePrompt returns the question before the remove of a checkpoint.
func (p *checkpointsPart) removePrompt(cp api.Checkpoint) prompt {
	c, ctx, label := p.e.c, p.e.ctx, checkpointName(cp)
	return prompt{
		question: "Remove the checkpoint " + label + "?",
		lines:    []string{"You cannot go back to this state after the remove. The sandbox does not change."},
		yesLabel: "remove",
		yes: func() tea.Msg {
			ctx, cancel := context.WithTimeout(ctx, callTimeout)
			defer cancel()
			if _, err := c.RemoveCheckpoint(ctx, p.sandbox, cp.Id); err != nil && !client.IsNotFound(err) {
				return checkpointDoneMsg{p: p, what: "Cannot remove the checkpoint " + label, err: err}
			}
			return checkpointDoneMsg{p: p, done: "Removed the checkpoint " + label + "."}
		},
	}
}

// startCheckpointMsg starts an action in the event loop. Only the event loop
// changes the part, and the answer yes of a prompt is a command, which runs
// in another goroutine.
type startCheckpointMsg struct{ start func() tea.Cmd }

// later returns a command that starts an action in the event loop.
func (p *checkpointsPart) later(start func() tea.Cmd) tea.Cmd {
	return func() tea.Msg { return startCheckpointMsg{start: start} }
}

// Widths of the columns of the checkpoints table.
const (
	colCheckpointID = 11
	minCheckpoint   = 12
	maxCheckpoint   = 32
	colReason       = 7
	colFiles        = 12
)

func (p *checkpointsPart) view(w, h int) string {
	st := p.e.st
	nameW := minCheckpoint
	for _, cp := range p.list {
		nameW = max(nameW, width(termtext.OneLine(orEmpty(cp.Name), maxCheckpoint)))
	}
	nameW = min(nameW, maxCheckpoint)
	cells := func(marker, created, id, name, reason, disk, files string) string {
		return pad(marker, colMarker) + pad(created, colPulled) + " " + pad(truncate(id, colCheckpointID), colCheckpointID) + " " +
			pad(truncate(name, nameW), nameW) + " " + pad(truncate(reason, colReason), colReason) + " " + padLeft(disk, colSize) + "  " + padLeft(files, colFiles)
	}
	lines := []string{st.header.Render(truncate(cells("", "CREATED", "ID", "NAME", "REASON", "DISK", "WORKSPACE"), w))}
	switch {
	case !p.loaded && p.err != nil:
		return strings.Join(append(lines, "  Cannot list the checkpoints: "+termtext.OneLine(p.err.Error(), maxErrorText)), "\n")
	case !p.loaded:
		return strings.Join(append(lines, "  Loading the checkpoints…"), "\n")
	case len(p.list) == 0:
		return strings.Join(append(lines, "  No checkpoints. Press n to save the state of the sandbox."), "\n")
	}
	sel := p.nav.index(p.keysOf())
	end := min(p.nav.offset+max(min(p.tableHeight(), h-1), 1), len(p.list))
	for i := p.nav.offset; i < end; i++ {
		cp := p.list[i]
		marker, disk, files := "", "-", "-"
		if i == sel {
			marker = ">"
		}
		if cp.Disk != nil {
			disk = humanSize(cp.Disk.Bytes)
		}
		if cp.Workspace != nil {
			files = count(cp.Workspace.Files, "file", "files")
		}
		line := cells(marker, localTime(cp.CreatedAt).Format("2006-01-02 15:04"), termtext.OneLine(cp.Id, maxText), termtext.OneLine(orEmpty(cp.Name), maxText),
			termtext.OneLine(string(cp.Reason), maxText), disk, files)
		if i == sel {
			lines = append(lines, st.selected.Render(pad(truncate(line, w), w)))
		} else {
			lines = append(lines, truncate(strings.TrimRight(line, " "), w))
		}
	}
	return strings.Join(lines, "\n")
}

func (p *checkpointsPart) info() string {
	if !p.loaded {
		return ""
	}
	var disk int64
	for _, cp := range p.list {
		if cp.Disk != nil {
			disk += cp.Disk.Bytes
		}
	}
	return fmt.Sprintf("%s, %s.", count(len(p.list), "checkpoint", "checkpoints"), humanSize(disk))
}
