package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

type attachOpts struct {
	// name is the sandbox name, for messages.
	name string
	// tty is a TTY session: raw mode when stdin is a terminal, resize
	// frames, and the detach keys.
	tty bool
	// stdin sends stdin to the session.
	stdin bool
	// detachKeys turns on Ctrl-P Ctrl-Q (TTY sessions only).
	detachKeys bool
	// closeStdin sends close-stdin at EOF of stdin.
	closeStdin bool
}

// attachExec attaches the terminal to a command session. It returns nil
// for exit code 0, an *exitError for another exit code, and nil after a
// detach. It restores the terminal on each path.
func (a *app) attachExec(ctx context.Context, c *client.Client, x *api.Exec, o attachOpts) error {
	opts := client.AttachOptions{Stdout: a.out, Stderr: a.errOut}
	if o.stdin {
		opts.Stdin = a.stdin
		opts.CloseStdin = o.closeStdin
	}
	isTerm := a.term.StdinIsTerminal()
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
	a.d.Notify(sigs, forwardSignals...)
	defer a.d.StopNotify(sigs)
	winch := make(chan os.Signal, 1)
	if o.tty && sigWinch != nil {
		a.d.Notify(winch, sigWinch)
		defer a.d.StopNotify(winch)
	}
	go func() {
		for {
			select {
			case sig := <-sigs:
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
	restore()
	switch {
	case errors.Is(err, client.ErrDetached):
		name := o.name
		if name == "" {
			name = x.SandboxId
		}
		fmt.Fprintf(a.errOut, "\r\nDetached from %s. The session keeps running. Attach again with: sandpit attach %s\n", clean(name), clean(name))
		return nil
	case errors.Is(err, client.ErrNoExitCode):
		gctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if ex, gerr := c.GetExec(gctx, x.Id); gerr == nil && ex.ExitCode != nil {
			return exitFor(*ex.ExitCode)
		}
		return &sandpitError{msg: "the connection to the session closed before the command exited"}
	case err != nil:
		return err
	}
	return exitFor(code)
}

func exitFor(code int) error {
	if code == 0 {
		return nil
	}
	return &exitError{code: code}
}
