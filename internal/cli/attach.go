package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

type attachOpts struct {
	// name is the sandbox name, for messages.
	name string
	// agent tells that the session is the agent session, which sandpit
	// attach can attach to again.
	agent bool
	// tty is a TTY session: raw mode when stdin is a terminal, resize
	// frames, and the detach keys.
	tty bool
	// stdin sends stdin to the session.
	stdin bool
	// detachKeys turns on the keys that detach (TTY sessions only).
	detachKeys bool
	// closeStdin sends close-stdin at EOF of stdin.
	closeStdin bool
	// notes gets the messages about a lost connection while the session
	// has the terminal. Nil is stderr.
	notes io.Writer
	// ended, when it is not nil, is set to true when the session ended and
	// gave its exit code. It stays false after a detach and after a lost
	// connection.
	ended *bool
	// signalCode gives the exit code of a signal (130 for Ctrl-C) when the
	// CLI sent an end signal to a command with no TTY, and the command then
	// ended with code 0. Some agents do, and a script would take the
	// interrupted task as a success.
	signalCode bool
}

// attachExec attaches the terminal to a command session. It returns nil
// for exit code 0, an *exitError for another exit code, and nil after a
// detach. It restores the terminal on each path: the mode of the input, and
// the modes that the output of the session set (modeWriter). When the
// connection of a TTY session closes, for example because the daemon
// restarts, it connects again (reattach).
func (a *app) attachExec(ctx context.Context, c *client.Client, x *api.Exec, o attachOpts) error {
	opts := client.AttachOptions{Stdout: a.out, Stderr: a.errOut}
	opts.CloseStdin = o.stdin && o.closeStdin
	isTerm := a.term.StdinIsTerminal()
	var modes *modeWriter
	var clip *sessionClipboard
	if o.tty && a.term.StdoutIsTerminal() {
		modes = newModeWriter(a.out)
		clip = a.newSessionClipboard(ctx, c, x.SandboxId, o, modes)
		defer clip.close()
		modes.clip = clip
		opts.Stdout = modes
	}
	if o.tty {
		if cols, rows, err := a.term.Size(); err == nil {
			opts.Cols, opts.Rows = cols, rows
		}
		if o.detachKeys && isTerm && o.stdin {
			opts.DetachKeys = a.detachKeys()
		}
	}
	var in *sessionInput
	switch {
	case o.stdin && o.tty:
		stdin := a.stdin
		if clip != nil && isTerm {
			stdin = clip.reader(stdin)
		}
		in = newSessionInput(stdin, opts.DetachKeys)
		defer in.close()
		opts.Stdin = in.next()
	case o.stdin:
		opts.Stdin = a.stdin
	}
	restore := func() {}
	if o.tty && o.stdin && isTerm {
		r, err := a.term.MakeRaw()
		if err != nil {
			return &sandpitError{msg: "cannot put the terminal in raw mode: " + err.Error()}
		}
		var once sync.Once
		restore = func() { once.Do(func() { _ = r() }) }
	}
	defer restore()
	stopNotes := func(bool) {}
	if o.agent && modes != nil {
		n := a.newAgentNotes(ctx, c, o.name, modes)
		opts.Stdout, stopNotes = n, n.stop
	}
	defer func() { stopNotes(false) }()

	s, err := c.Attach(ctx, x.Id, opts)
	if err != nil {
		return err
	}
	defer func() { s.Close() }()

	sigs := make(chan os.Signal, 8)
	if o.tty {
		// A TTY session gets no signals, as in docker: Ctrl-C is a byte in
		// raw mode, and a closed terminal (SIGHUP) must not stop the agent.
		// A signal to the CLI ends the attach, and the session keeps
		// running.
		a.d.Notify(sigs, endSignals...)
	} else {
		a.d.Notify(sigs, forwardSignals...)
	}
	defer a.d.StopNotify(sigs)
	winch := make(chan os.Signal, 1)
	if o.tty && sigWinch != nil {
		a.d.Notify(winch, sigWinch)
		defer a.d.StopNotify(winch)
	}

	var code int
	var sent os.Signal
	var sig os.Signal
	for short := 0; ; {
		if clip != nil {
			clip.session.Store(s)
		}
		start := time.Now()
		code, sig, err = a.waitSession(s, o, sigs, winch, &sent)
		if !o.tty || sig != nil || !errors.Is(err, client.ErrNoExitCode) {
			break
		}
		if time.Since(start) < shortSession {
			short++
		} else {
			short = 0
		}
		if short > maxShortSessions {
			break
		}
		var ns *client.Session
		if ns, sig, err = a.reattach(ctx, c, x, o, opts, in, sigs, short); ns == nil {
			break
		}
		s = ns
	}
	stopNotes(sig == nil)
	switch {
	case modes == nil:
	case sig != nil && sig == sigHup:
		// The terminal of a SIGHUP is gone: write nothing to it.
		modes.end()
	default:
		// Before restore: in raw mode, the mouse and focus reports that
		// come until the reset do not show.
		modes.reset(err != nil)
	}
	restore()
	switch {
	case sig != nil, errors.Is(err, client.ErrDetached):
		if sig != nil {
			// The terminal of a SIGHUP is gone: write nothing to it.
			if sig != sigHup {
				a.detached(x, o)
			}
			return &exitError{code: signalExit(sig), signal: true}
		}
		a.detached(x, o)
		return nil
	case errors.Is(err, errWaitStopped):
		a.detached(x, o)
		return &exitError{code: signalExit(os.Interrupt), signal: true}
	case errors.Is(err, errNoDaemonBack):
		return noDaemonBack(x, o)
	case errors.Is(err, client.ErrNoExitCode):
		return lostSession(c, x, o)
	case err != nil:
		return err
	}
	if o.ended != nil {
		*o.ended = true
	}
	if code > 128 {
		a.warnStopReason(c, x, o, code)
	}
	if sent != nil && code == 0 && o.signalCode {
		return &exitError{code: signalExit(sent)}
	}
	return exitFor(code)
}

// waitSession waits until the connection s ends, and gives it the signals
// and the new sizes of the terminal. sig is the signal that ended the
// attach to a TTY session, or nil. For a session with no TTY, sent gets the
// last end signal that the session got.
func (a *app) waitSession(s *client.Session, o attachOpts, sigs, winch <-chan os.Signal, sent *os.Signal) (code int, sig os.Signal, err error) {
	for {
		select {
		case got := <-sigs:
			if o.tty {
				_ = s.Close()
				code, err := s.Wait()
				if err == nil {
					// The command exited a moment before.
					return code, nil, nil
				}
				return code, got, err
			}
			if slices.Contains(endSignals, got) {
				*sent = got
			}
			_ = s.Signal(signalName(got))
		case <-winch:
			if cols, rows, err := a.term.Size(); err == nil {
				_ = s.Resize(cols, rows)
			}
		case <-s.Done():
			code, err := s.Wait()
			return code, nil, err
		}
	}
}

// warnStopReason tells the user when a signal ended a command because the
// sandbox stops, and no user asked for that stop, or because the kernel of
// the host killed a process in the sandbox. The exit code alone does not show
// it.
func (a *app) warnStopReason(c *client.Client, x *api.Exec, o attachOpts, code int) {
	ctx, cancel := context.WithTimeout(context.Background(), lostSessionWait)
	defer cancel()
	sb, err := c.GetSandbox(ctx, x.SandboxId)
	if err != nil {
		return
	}
	what := "command"
	if o.agent {
		what = "agent"
	}
	msg := ""
	switch sb.State {
	case api.SandboxStateStopping, api.SandboxStateStopped:
		if why := str(sb.Error); why != "" && str(sb.StopReason) != "" {
			msg = fmt.Sprintf("the %s ended because sandbox %s stopped: %s", what, clean(sb.Name), clean(why))
		}
	case api.SandboxStateRunning:
		// The daemon and the exec have the same clock.
		if k := sb.MemoryKill; k != nil && code == killedExit && !k.At.Before(x.CreatedAt) {
			msg = memoryKillText(sb, what)
		}
	}
	if msg == "" {
		return
	}
	if o.tty {
		// The command can end in the middle of a line.
		fmt.Fprint(a.errOut, "\r\n")
	}
	a.warnf("%s", msg)
}

// killedExit is the exit code of a command that SIGKILL ended.
const killedExit = 128 + 9

// memoryKillText tells that the kernel of the host killed a process in the
// running sandbox sb while what ran.
func memoryKillText(sb *api.Sandbox, what string) string {
	name := clean(sb.Name)
	text := fmt.Sprintf("the kernel of the host stopped a process in sandbox %s while the %s ran, because ", name, what)
	switch sb.MemoryKill.Reason {
	case "memory-limit":
		limit := ""
		if n := val(sb.Resources.MemoryBytes); n > 0 {
			limit = " of " + termtext.Size(n)
		}
		return text + fmt.Sprintf("the sandbox needed more than its memory limit%s. To give it more memory, run: sandpit update %s --memory SIZE. Then run: sandpit restart %[2]s", limit, name)
	case "host-memory":
		return text + "the host had no free memory. Close other programs on the host, then try again."
	}
	return text + "it needed too much memory"
}

// lostSessionWait is how long lostSession waits for the daemon to see that
// a sandbox stopped. The connection of a session closes a moment before.
const lostSessionWait = 5 * time.Second

// lostSession returns the error for a session whose connection closed with
// no exit code. It asks the daemon what happened, so that the user knows if
// the command still runs, and why a sandbox stopped.
func lostSession(c *client.Client, x *api.Exec, o attachOpts) error {
	// The context of the command can be at its end.
	ctx, cancel := context.WithTimeout(context.Background(), lostSessionWait)
	defer cancel()
	name, what := o.name, "the command"
	if name == "" {
		name = x.SandboxId
	}
	if o.agent {
		what = "the agent"
	}
	for {
		ex, err := c.GetExec(ctx, x.Id)
		switch {
		case err == nil && ex.ExitCode != nil:
			// The command exited, but the stream ended before its exit
			// frame, so the output can be incomplete. A silent exit code
			// would hide that.
			return &sandpitError{
				msg:  fmt.Sprintf("the connection to the session closed before all the output came; %s exited with code %d", what, *ex.ExitCode),
				hint: "The output can be incomplete. If an older version of Sandpit started the sandbox, stop it and start it again: the old version drops a slow reader.",
			}
		}
		sb, serr := c.GetSandbox(ctx, x.SandboxId)
		switch {
		case client.IsNotFound(serr):
			return &sandpitError{msg: fmt.Sprintf("sandbox %s was removed before %s exited", name, what)}
		case serr == nil && (sb.State == api.SandboxStateStopped || sb.State == api.SandboxStateError):
			msg := fmt.Sprintf("sandbox %s stopped before %s exited", name, what)
			if e := str(sb.Error); e != "" && str(sb.StopReason) != "" {
				// The text has the next step.
				return &sandpitError{msg: msg + ": " + e}
			}
			return &sandpitError{msg: msg, hint: "Start it again with: sandpit start " + name}
		case err == nil && ex.Running && !(serr == nil && sb.State == api.SandboxStateStopping):
			// The daemon can see the stop of a sandbox before the end of
			// its commands, so the state of the sandbox comes first.
			hint := "To see its processes, run: sandpit exec " + name + " -- ps"
			if o.agent {
				hint = "Attach again with: sandpit attach " + name
			}
			return &sandpitError{msg: fmt.Sprintf("the connection to the session closed, but %s still runs in sandbox %s", what, name), hint: hint}
		}
		select {
		case <-ctx.Done():
			if serr == nil {
				return &sandpitError{msg: fmt.Sprintf("the connection to the session closed before %s exited", what), hint: "Look at the sandbox with: sandpit inspect " + name}
			}
			return &sandpitError{
				msg:  fmt.Sprintf("the connection to the daemon closed before %s exited", what),
				hint: "A sandbox keeps running when the daemon stops. Look at the daemon with: sandpit daemon status",
			}
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// noDaemonBack returns the error for a TTY session whose daemon did not
// come back.
func noDaemonBack(x *api.Exec, o attachOpts) error {
	name := o.name
	if name == "" {
		name = x.SandboxId
	}
	hint := "A sandbox keeps running when the daemon stops. Look at the daemon with: sandpit daemon status"
	if o.agent {
		hint = "The agent keeps running when the daemon stops. Attach again with: sandpit attach " + name
	}
	return &sandpitError{msg: fmt.Sprintf("the connection to the daemon closed, and the daemon did not answer again within %s", reattachWait), hint: hint}
}

// detached tells the user that the attach ended and the session runs.
func (a *app) detached(x *api.Exec, o attachOpts) {
	name := o.name
	if name == "" {
		name = x.SandboxId
	}
	if o.agent {
		fmt.Fprintf(a.errOut, "\r\nDetached from %s. The session keeps running. Attach again with: sandpit attach %s\n", clean(name), clean(name))
		return
	}
	// sandpit attach attaches to the agent session, not to this command.
	fmt.Fprintf(a.errOut, "\r\nDetached from the command session %s in %s. It keeps running until it exits or the sandbox stops. Only the API can attach to it again: GET /v1/execs/%s/attach\n",
		clean(x.Id), clean(name), clean(x.Id))
}

func exitFor(code int) error {
	if code == 0 {
		return nil
	}
	return &exitError{code: code}
}
