package tui

import (
	"context"
	"errors"
	"io"

	tea "charm.land/bubbletea/v2"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

func init() { attachSandbox = attachCmd }

// ErrQuit tells the dashboard to stop after an attach. Options.Attach
// returns an error that wraps ErrQuit, for example when a signal ends the
// attach. Then Run returns nil. An error of Options.Attach that wraps
// ErrInterrupted makes Run return ErrInterrupted.
var ErrQuit = errors.New("tui: quit after the attach")

// Session tells what Options.Attach opens.
type Session int

const (
	// SessionAgent is the agent session. The agent starts when it does not
	// run.
	SessionAgent Session = iota
	// SessionContinue is the agent session, and an agent that does not run
	// goes on with its last conversation.
	SessionContinue
	// SessionShell is a new shell.
	SessionShell
)

// attachRun is the command that tea.Exec runs: it gives the terminal to
// Options.Attach. Options.Attach uses the terminal of the CLI, so the
// input and the outputs of Bubble Tea are not used.
type attachRun struct {
	ctx     context.Context
	attach  func(ctx context.Context, sandbox string, s Session) error
	sandbox string
	session Session
}

func (a *attachRun) Run() error          { return a.attach(a.ctx, a.sandbox, a.session) }
func (a *attachRun) SetStdin(io.Reader)  {}
func (a *attachRun) SetStdout(io.Writer) {}
func (a *attachRun) SetStderr(io.Writer) {}

// attachCmd returns the command that attaches the terminal to a session of a
// sandbox. Bubble Tea gives the terminal to Options.Attach, and takes it
// back when Attach returns.
func attachCmd(e *env, sandbox string, s Session) tea.Cmd {
	if e.o.Attach == nil {
		return nil
	}
	run := &attachRun{ctx: e.ctx, attach: e.o.Attach, sandbox: sandbox, session: s}
	return tea.Exec(run, func(err error) tea.Msg {
		return attachDone(sandbox, s, err)
	})
}

// attachDone returns the message after an attach: the result in the info
// line, or the error in the banner. An error that wraps ErrQuit stops the
// dashboard, and an error that wraps ErrInterrupted stops it with
// ErrInterrupted.
func attachDone(sandbox string, s Session, err error) tea.Msg {
	name := termtext.OneLine(sandbox, maxText)
	shell := s == SessionShell
	switch {
	case errors.Is(err, ErrInterrupted):
		return tea.InterruptMsg{}
	case errors.Is(err, ErrQuit):
		return tea.QuitMsg{}
	case err != nil && shell:
		return errorMsg{what: "Cannot open a shell in " + name, err: err}
	case err != nil:
		return errorMsg{what: "Cannot attach to " + name, err: err}
	case shell:
		return statusMsg{text: "Back from the shell in " + name + "."}
	}
	return statusMsg{text: "Back from the agent session of " + name + "."}
}
