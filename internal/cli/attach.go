package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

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
	// detachKeys turns on Ctrl-P Ctrl-Q (TTY sessions only).
	detachKeys bool
	// closeStdin sends close-stdin at EOF of stdin.
	closeStdin bool
	// ended, when it is not nil, is set to true when the session ended and
	// gave its exit code.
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
// the modes that the output of the session set (modeWriter).
func (a *app) attachExec(ctx context.Context, c *client.Client, x *api.Exec, o attachOpts) error {
	opts := client.AttachOptions{Stdout: a.out, Stderr: a.errOut}
	if o.stdin {
		opts.Stdin = a.stdin
		opts.CloseStdin = o.closeStdin
	}
	isTerm := a.term.StdinIsTerminal()
	var modes *modeWriter
	if o.tty && a.term.StdoutIsTerminal() {
		modes = newModeWriter(a.out)
		opts.Stdout = modes
	}
	if o.tty {
		if cols, rows, err := a.term.Size(); err == nil {
			opts.Cols, opts.Rows = cols, rows
		}
		if o.detachKeys && isTerm && o.stdin {
			opts.DetachKeys = client.DefaultDetachKeys
		}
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

	s, err := c.Attach(ctx, x.Id, opts)
	if err != nil {
		return err
	}
	defer s.Close()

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
	ended := make(chan os.Signal, 1)
	var sent atomic.Pointer[os.Signal]
	go func() {
		for {
			select {
			case sig := <-sigs:
				if o.tty {
					ended <- sig
					_ = s.Close()
					return
				}
				if slices.Contains(endSignals, sig) {
					sent.Store(&sig)
				}
				_ = s.Signal(signalName(sig))
			case <-winch:
				if cols, rows, err := a.term.Size(); err == nil {
					_ = s.Resize(cols, rows)
				}
			case <-s.Done():
				return
			}
		}
	}()

	code, err := s.Wait()
	var sig os.Signal
	select {
	case sig = <-ended:
	default:
	}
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
	case errors.Is(err, client.ErrDetached):
		if sig != nil {
			// The terminal of a SIGHUP is gone: write nothing to it.
			if sig != sigHup {
				a.detached(x, o)
			}
			return &exitError{code: signalExit(sig)}
		}
		a.detached(x, o)
		return nil
	case errors.Is(err, client.ErrNoExitCode):
		gctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if ex, gerr := c.GetExec(gctx, x.Id); gerr == nil && ex.ExitCode != nil {
			// The command exited, but the stream ended before its exit
			// frame, so the output can be incomplete. A silent exit code
			// would hide that.
			return &sandpitError{
				msg:  fmt.Sprintf("the connection to the session closed before all the output came; the command exited with code %d", *ex.ExitCode),
				hint: "The output can be incomplete. A reader that stops for a long time (for example a pager) can make the guest drop the session.",
			}
		}
		return &sandpitError{msg: "the connection to the session closed before the command exited"}
	case err != nil:
		return err
	}
	if o.ended != nil {
		*o.ended = true
	}
	if s := sent.Load(); s != nil && code == 0 && o.signalCode {
		return &exitError{code: signalExit(*s)}
	}
	return exitFor(code)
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
