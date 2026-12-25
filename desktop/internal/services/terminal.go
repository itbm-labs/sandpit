package services

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Limits of the terminal sessions.
const (
	// MaxTerminals is the most terminal sessions that the app keeps open.
	MaxTerminals = 64
	// MaxTerminalSize is the largest number of columns or rows.
	MaxTerminalSize = 1000
)

// The kinds of terminal.
const (
	// TerminalAgent attaches to the agent session of the sandbox.
	TerminalAgent = "agent"
	// TerminalShell starts a login shell in the sandbox.
	TerminalShell = "shell"
)

// shellCommand starts a login shell in the guest: the login shell of the user
// when it is Zsh or fish, else bash when the guest has it, else sh. It is the
// command of the shell agent (agents.ShellCommand). The command is fixed; it
// holds no input of the front end.
var shellCommand = []string{"/bin/sh", "-c", `case "$SHELL" in */zsh|*/fish) [ -x "$SHELL" ] && exec "$SHELL" -l;; esac; command -v bash >/dev/null 2>&1 && exec bash -l; exec sh -l`}

// TerminalInfo tells the front end how to attach to a terminal session.
type TerminalInfo struct {
	// ExecID is the ID of the command session in the daemon.
	ExecID string `json:"exec_id"`
	// Sandbox is the sandbox of the session, as the front end gave it.
	Sandbox string `json:"sandbox"`
	// Kind is agent or shell.
	Kind string `json:"kind"`
	// Stream is the name of the Wails stream to open for the session.
	Stream string `json:"stream"`
	// Started tells that this call started the agent. It is false for a
	// shell, for an agent that ran already and for a daemon of an earlier
	// version.
	Started bool `json:"started"`
	// Resumed tells that this call started the agent with its last
	// conversation.
	Resumed bool `json:"resumed"`
}

// ExecInfo is a terminal session in the registry.
type ExecInfo struct {
	ID      string
	Sandbox string
	Kind    string
}

// Execs is the registry of the terminal sessions that TerminalService
// opened in this app run. The attach stream accepts only these sessions.
// It is safe for concurrent use. It is not a bound service.
type Execs struct {
	mu sync.Mutex
	m  map[string]ExecInfo
	// pending is the number of slots that reserve took for sessions that
	// Open makes now.
	pending int
	onClose []func(id string)
}

// NewExecs returns an empty registry.
func NewExecs() *Execs { return &Execs{m: map[string]ExecInfo{}} }

// reserve takes a slot for a session before Open makes it in the daemon.
// It refuses more than MaxTerminals sessions, with the sessions that Open
// makes now, so that the app never makes a session that it cannot keep.
func (e *Execs) reserve() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.m)+e.pending >= MaxTerminals {
		return errorf(CodeConflict, "the app has %d open terminals; close a terminal first", MaxTerminals)
	}
	e.pending++
	return nil
}

// commit puts a session into the slot that reserve took.
func (e *Execs) commit(x ExecInfo) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pending--
	e.m[x.ID] = x
}

// release gives back the slot that reserve took.
func (e *Execs) release() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pending--
}

// add adds a session. It refuses more than MaxTerminals sessions.
func (e *Execs) add(x ExecInfo) error {
	if err := e.reserve(); err != nil {
		return err
	}
	e.commit(x)
	return nil
}

// Lookup returns the session with this ID, if TerminalService opened it in
// this app run and did not close it.
func (e *Execs) Lookup(id string) (ExecInfo, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	x, ok := e.m[id]
	return x, ok
}

// Len returns the number of open sessions.
func (e *Execs) Len() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.m)
}

// OnClose adds a function that Remove calls with the ID of each session
// that it removes. The attach stream uses it to close its connection.
func (e *Execs) OnClose(fn func(id string)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.onClose = append(e.onClose, fn)
}

// Remove removes a session and calls the OnClose functions. It tells if
// the session was in the registry.
func (e *Execs) Remove(id string) bool {
	e.mu.Lock()
	_, ok := e.m[id]
	delete(e.m, id)
	fns := slices.Clone(e.onClose)
	e.mu.Unlock()
	if ok {
		for _, fn := range fns {
			fn(id)
		}
	}
	return ok
}

// TerminalService opens terminal sessions in sandboxes. The front end then
// attaches to a session through the stream StreamAttach.
type TerminalService struct {
	d *Deps
}

// Open makes a terminal session in a running sandbox. kind is "agent" (the
// agent session of the sandbox) or "shell" (a login shell). cols and rows
// are the size of the terminal, from 1 to 1000; 0 gives 80 by 24. The
// command starts when the front end attaches.
func (s *TerminalService) Open(ctx context.Context, sandbox, kind string, cols, rows int) (*TerminalInfo, error) {
	req := api.ExecCreate{}
	switch kind {
	case TerminalAgent:
		req.Agent = ptr(true)
	case TerminalShell:
		cmd := append([]string(nil), shellCommand...)
		req.Cmd = &cmd
	default:
		return nil, invalidf("the terminal kind must be agent or shell")
	}
	return s.open(ctx, sandbox, kind, req, cols, rows)
}

// Continue is Open for the agent session, but an agent that does not run
// goes on with its last conversation. An agent with no earlier conversation
// starts a new one, and an agent that runs keeps its conversation: Started
// and Resumed of the result tell this.
func (s *TerminalService) Continue(ctx context.Context, sandbox string, cols, rows int) (*TerminalInfo, error) {
	if err := checkID("sandbox", sandbox); err != nil {
		return nil, err
	}
	if err := checkAgentRun(ctx, s.d.Client); err != nil {
		return nil, err
	}
	info, err := s.open(ctx, sandbox, TerminalAgent, api.ExecCreate{Agent: ptr(true), Resume: ptr(true)}, cols, rows)
	var ce *client.Error
	if errors.As(err, &ce) && ce.Reason == client.ReasonAgentRunning {
		return s.open(ctx, sandbox, TerminalAgent, api.ExecCreate{Agent: ptr(true)}, cols, rows)
	}
	return info, err
}

// open makes the session of req with a terminal.
func (s *TerminalService) open(ctx context.Context, sandbox, kind string, req api.ExecCreate, cols, rows int) (*TerminalInfo, error) {
	if err := checkID("sandbox", sandbox); err != nil {
		return nil, err
	}
	if cols == 0 && rows == 0 {
		cols, rows = 80, 24
	}
	if cols < 1 || cols > MaxTerminalSize || rows < 1 || rows > MaxTerminalSize {
		return nil, invalidf("the terminal size must be from 1 to %d columns and rows", MaxTerminalSize)
	}
	req.Tty, req.Stdin, req.Cols, req.Rows = ptr(true), ptr(true), &cols, &rows
	if err := s.d.Execs.reserve(); err != nil {
		return nil, err
	}
	x, err := s.d.Client.CreateExec(ctx, sandbox, req)
	if err != nil {
		s.d.Execs.release()
		return nil, err
	}
	s.d.Execs.commit(ExecInfo{ID: x.Id, Sandbox: sandbox, Kind: kind})
	started := x.Started != nil && *x.Started
	return &TerminalInfo{
		ExecID: x.Id, Sandbox: sandbox, Kind: kind, Stream: StreamAttach,
		Started: started, Resumed: started && x.Resumed != nil && *x.Resumed,
	}, nil
}

// Close forgets a terminal session and closes its stream. The command in
// the sandbox keeps running, as after a detach in the CLI. Close of an
// unknown session does nothing.
func (s *TerminalService) Close(_ context.Context, execID string) error {
	if err := checkID("terminal", execID); err != nil {
		return err
	}
	s.d.Execs.Remove(execID)
	return nil
}
