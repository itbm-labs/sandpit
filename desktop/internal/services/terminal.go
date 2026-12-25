package services

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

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
	// Number is the number of a shell of the sandbox, from 1. The agent
	// session has no number.
	Number int `json:"number,omitempty"`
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
	// Number is the number of a shell of the sandbox, from 1. The registry
	// sets it.
	Number int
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

// commit puts a session into the slot that reserve took. It gives a shell
// the smallest number that no other shell of the sandbox has, and returns
// the session.
func (e *Execs) commit(x ExecInfo) ExecInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pending--
	x.Number = 0
	if x.Kind == TerminalShell {
		used := map[int]bool{}
		for _, o := range e.m {
			if o.Sandbox == x.Sandbox {
				used[o.Number] = true
			}
		}
		for x.Number = 1; used[x.Number]; {
			x.Number++
		}
	}
	e.m[x.ID] = x
	return x
}

// shells returns the shells of a sandbox, in the order of their numbers.
func (e *Execs) shells(sandbox string) []ExecInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []ExecInfo
	for _, x := range e.m {
		if x.Sandbox == sandbox && x.Kind == TerminalShell {
			out = append(out, x)
		}
	}
	slices.SortFunc(out, func(a, b ExecInfo) int { return cmp.Compare(a.Number, b.Number) })
	return out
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
	info := terminalInfo(s.d.Execs.commit(ExecInfo{ID: x.Id, Sandbox: sandbox, Kind: kind}))
	info.Started = x.Started != nil && *x.Started
	info.Resumed = info.Started && x.Resumed != nil && *x.Resumed
	return info, nil
}

func terminalInfo(x ExecInfo) *TerminalInfo {
	return &TerminalInfo{ExecID: x.ID, Sandbox: x.Sandbox, Kind: x.Kind, Number: x.Number, Stream: StreamAttach}
}

// Shells returns the shells of a sandbox that Open made in this app run
// and that still run, in the order of their numbers. The front end attaches
// to them again after the user leaves the terminals of the sandbox and
// comes back: the output of the time between is in the buffer of the
// session. Shells forgets the shells that ended.
func (s *TerminalService) Shells(ctx context.Context, sandbox string) ([]TerminalInfo, error) {
	if err := checkID("sandbox", sandbox); err != nil {
		return nil, err
	}
	out := []TerminalInfo{}
	for _, x := range s.d.Execs.shells(sandbox) {
		e, err := s.d.Client.GetExec(ctx, x.ID)
		switch {
		case err != nil && AsError(err).Code == CodeNotFound, err == nil && e.ExitCode != nil:
			s.d.Execs.Remove(x.ID)
		case err != nil:
			return nil, err
		default:
			out = append(out, *terminalInfo(x))
		}
	}
	return out, nil
}

// Times that End waits for the end of a shell after each signal.
const (
	hangUpWait = 2 * time.Second
	killWait   = time.Second
)

// End ends a shell and forgets it. It sends SIGHUP, as a terminal does when
// its window closes, and SIGKILL when the shell does not end. End does not
// end the agent session: this session belongs to the sandbox. End of an
// unknown session does nothing.
func (s *TerminalService) End(ctx context.Context, execID string) error {
	if err := checkID("terminal", execID); err != nil {
		return err
	}
	x, ok := s.d.Execs.Lookup(execID)
	if !ok {
		return nil
	}
	if x.Kind != TerminalShell {
		return invalidf("the app ends only a shell; the agent session keeps running")
	}
	sess, err := s.d.Client.Attach(ctx, x.ID, client.AttachOptions{})
	if err != nil {
		if AsError(err).Code == CodeNotFound {
			s.d.Execs.Remove(x.ID)
			return nil
		}
		return err
	}
	defer sess.Close()
	for _, step := range []struct {
		signal string
		wait   time.Duration
	}{{"SIGHUP", hangUpWait}, {"SIGKILL", killWait}} {
		if err := sess.Signal(step.signal); err != nil {
			// The shell or the connection ended.
			break
		}
		t := time.NewTimer(step.wait)
		select {
		case <-sess.Done():
		case <-t.C:
			continue
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		}
		t.Stop()
		break
	}
	s.d.Execs.Remove(x.ID)
	return nil
}

// Limits of Paste.
const (
	// MaxPaste is the longest text in bytes that Paste returns.
	MaxPaste = 1 << 20
	// maxShownPaste is the longest part of the text in bytes that the
	// dialog shows, and maxShownLines the most lines.
	maxShownPaste = 300
	maxShownLines = 8
)

// Paste returns the text of the clipboard, for the Paste entry of the
// terminal menu. The page cannot read the clipboard, and the text goes to a
// sandbox. Paste therefore takes the ID of an open terminal, shows the
// start of the text in a native dialog, and returns the text only when the
// user selects Paste. It returns "" when the user cancels. No error text
// holds a part of the clipboard.
func (s *TerminalService) Paste(ctx context.Context, execID string) (string, error) {
	if err := checkID("terminal", execID); err != nil {
		return "", err
	}
	if _, ok := s.d.Execs.Lookup(execID); !ok {
		return "", &Error{Code: CodeNotFound, Message: "the terminal is not open", Hint: "Connect the terminal again, then try again."}
	}
	if s.d.Dialogs == nil || s.d.Clipboard == nil {
		return "", errorf(CodeUnavailable, "the app cannot read the clipboard")
	}
	text, ok := s.d.Clipboard.Text()
	if !ok || text == "" {
		return "", &Error{Code: CodeNotFound, Message: "the clipboard has no text", Hint: "Copy a text, then try again."}
	}
	if len(text) > MaxPaste {
		return "", invalidf("the text of the clipboard has more than %d bytes", MaxPaste)
	}
	text = strings.ToValidUTF8(text, "\uFFFD")
	yes, err := s.d.Dialogs.Confirm(ctx, "Paste into the terminal", pasteQuestion(text), "Paste")
	if err != nil && !errors.Is(err, context.Canceled) {
		return "", err
	}
	if err != nil || !yes {
		return "", nil
	}
	return text, nil
}

// pasteQuestion returns the text of the dialog of Paste.
func pasteQuestion(text string) string {
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	shown := lines[:min(len(lines), maxShownLines)]
	var b strings.Builder
	for _, l := range shown {
		b.WriteString(cleanText(l, maxShownPaste))
		b.WriteByte('\n')
	}
	part := strings.TrimSuffix(b.String(), "\n")
	cut := len(lines) > len(shown)
	if len(part) > maxShownPaste {
		part, cut = strings.ToValidUTF8(part[:maxShownPaste], ""), true
	}
	if cut {
		part += "..."
	}
	size := "1 line"
	if len(lines) != 1 {
		size = fmt.Sprintf("%d lines", len(lines))
	}
	msg := "Send the text of the clipboard to the sandbox (" + size + ")?\n\n" + part
	if len(lines) > 1 {
		msg += "\n\nA program in the terminal can run each line at once."
	}
	return msg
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
