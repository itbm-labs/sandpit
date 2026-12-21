package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"github.com/muesli/cancelreader"
	"github.com/spf13/cobra"

	"github.com/itbm/sandpit/internal/tui"
	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
)

// tuiCmd opens the terminal dashboard (package tui).
func (a *app) tuiCmd() *cobra.Command {
	var (
		sandbox string
		refresh time.Duration
	)
	cmd := &cobra.Command{
		Use:   "tui",
		Short: "Open the terminal dashboard",
		Long: `Tui opens a dashboard in the terminal. The dashboard has these tabs:
  1. Sandboxes: the sandboxes with their state and their use of CPU and
     memory. The CPU use is a percentage of the CPUs of the sandbox.
  2. Approvals: the requests that wait for an answer.
  3. Network: the network log of all the sandboxes.
  4. Secrets: the names, the scopes and the kinds of the secrets. The
     dashboard never shows a value.
  5. Templates: the templates on the host.
  6. System: the information, the health, the disk use and the settings of
     the daemon.
The events of the daemon update the dashboard live. Each list keeps at most
1000 rows.

Keys in the Sandboxes tab:
  - Up and Down, or k and j: select a sandbox.
  - Enter: show the details of the selected sandbox.
  - a: attach to the agent session of the selected sandbox.
  - t: open a shell in the selected sandbox.
  - s: start the selected sandbox.
  - S: stop the selected sandbox.
  - x: remove the selected sandbox. The dashboard asks first.

The details of a sandbox have three parts: Info, Network and Ports. Left
and Right, or h and l, go to the previous or the next part. In the Info
part, the keys a, t, s and S work as in the Sandboxes tab. The Network part
shows the network log of the sandbox, and has the keys of the Network tab.
Esc closes the details. With --sandbox, the dashboard shows the details of
that sandbox first.

Keys in the Approvals tab:
  - Enter or o: allow the selected request once.
  - s: allow the request for its sandbox. A request for kits cannot be
    allowed for its sandbox.
  - A: allow the request always. The dashboard shows the warning and asks
    first. An SSH signature or a browser request cannot be allowed always.
  - d: deny the request.

Keys in the Network tab:
  - a: allow the host and port of the selected record for its sandbox.
  - A: allow the host and port for all the sandboxes.
  - d: deny the host and port for its sandbox.
  - D: deny the host and port for all the sandboxes.
  - f: stop or start the follow of new records.
  - b: show only the blocked records, or all the records.
Before it adds a rule, the dashboard shows the exact rule and asks. The
rule has no wildcard. A DNS query, a connection to a host port of a kit,
an MCP call or a blocked secret does not give a rule.

Keys in the Secrets tab:
  - n: set a new secret. A form asks for the name, the scope and the value.
  - Enter or s: set the value of the selected secret.
  - x: remove the selected secret. The dashboard asks first.
The form does not show the value: it shows one mask character for each
character. Type the value or paste it. The dashboard overwrites the value
after it sends it. Esc closes the form and sends nothing. While a form is
open, all keys go to the form, and only Ctrl-C quits. A secret from a
credential helper takes no value.

Keys in the Templates tab:
  - p: pull a template. A form asks for the image reference. The tab shows
    the progress of the pull, and of the template operations of other
    clients.
  - x: remove the selected template. The dashboard asks first. A template
    that a sandbox uses cannot be removed.

The System tab reads the daemon when the dashboard starts and when you
press r. Up and Down, or k and j, scroll the text.

An attach or a shell gives the terminal to the session. Press Ctrl-P Ctrl-Q
to go back to the dashboard. The session keeps running. A stopped sandbox
starts first.

Keys in all tabs:
  - Tab and Shift-Tab, or 1 to 9: go to a tab.
  - /: filter the rows. Enter keeps the filter, and Esc clears it.
  - r: read the data again.
  - ?: show all the keys.
  - q or Ctrl-C: quit.

The dashboard needs a terminal. It does not start with --no-input. Set
NO_COLOR to a value that is not empty, or set TERM=dumb, to show the
dashboard with no colours.`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if a.noInput {
				return &sandpitError{
					msg:  "sandpit tui is interactive, so it does not run with --no-input",
					hint: "For scripts, use sandpit ls, sandpit approvals and sandpit policy log.",
				}
			}
			if !a.term.StdinIsTerminal() || !a.term.StdoutIsTerminal() {
				return &sandpitError{
					msg:  "sandpit tui needs a terminal",
					hint: "Run sandpit tui in a terminal, and do not redirect its input or its output.",
				}
			}
			if refresh < tui.MinRefresh {
				return usagef(cmd, "--refresh must be %s or more", tui.MinRefresh)
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			// Check the daemon (and the sandbox) before the dashboard
			// takes the screen, so that an error stays on the terminal.
			if sandbox != "" {
				sb, gerr := c.GetSandbox(cmd.Context(), sandbox)
				if gerr != nil {
					return gerr
				}
				// --sandbox can be an ID. The dashboard finds the
				// sandbox by its name.
				sandbox = sb.Name
			} else if _, err = c.Health(cmd.Context()); err != nil {
				return err
			}
			// ended receives the signal that ended an attach and then
			// the dashboard, for the exit code.
			ended := make(chan os.Signal, 1)
			err = tui.Run(cmd.Context(), tui.Options{
				Client:  c,
				Stdin:   a.stdin,
				Stdout:  a.out,
				Getenv:  a.d.Getenv,
				Sandbox: sandbox,
				Refresh: refresh,
				Attach: func(ctx context.Context, name string, shell bool) error {
					return a.tuiAttach(ctx, c, name, shell, ended)
				},
			})
			select {
			case sig := <-ended:
				return &exitError{code: signalExit(sig)}
			default:
			}
			if errors.Is(err, tui.ErrInterrupted) {
				return &exitError{code: signalExit(os.Interrupt)}
			}
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&sandbox, "sandbox", "", "show this sandbox first")
	f.DurationVar(&refresh, "refresh", tui.DefaultRefresh, "time between two reads of the CPU and memory use (at least 500ms)")
	_ = cmd.RegisterFlagCompletionFunc("sandbox", a.completeSandboxes)
	return cmd
}

// tuiShell is the command of a shell from the dashboard: a login shell,
// bash when the image has it. The desktop app uses the same command.
var tuiShell = []string{"/bin/sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash -l; fi; exec sh -l"}

// tuiInputWait is the longest time that tuiAttach waits for the read of
// stdin of an attach to stop.
const tuiInputWait = time.Second

// tuiAttach attaches the terminal to the agent session of a sandbox, or to
// a new login shell when shell is true. The dashboard stops its input and
// its screen before it calls tuiAttach, and takes them back after. It
// starts a stopped sandbox first. A detach (Ctrl-P Ctrl-Q) and the end of
// the session return nil.
//
// An end signal (endSignals) stops the attach and then the dashboard: SIGINT
// returns tui.ErrInterrupted, and another end signal returns tui.ErrQuit.
// ended then receives the signal, for the exit code of the CLI.
func (a *app) tuiAttach(ctx context.Context, c *client.Client, name string, shell bool, ended chan<- os.Signal) error {
	sigs := make(chan os.Signal, 4)
	a.d.Notify(sigs, endSignals...)
	defer a.d.StopNotify(sigs)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var got os.Signal
	stop := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case got = <-sigs:
			// The signal stops a start or a wait before the attach.
			// attachExec stops the attach itself.
			cancel()
		case <-stop:
		}
	}()
	err := a.tuiSession(ctx, c, name, shell)
	close(stop)
	<-watched
	if got == nil {
		select {
		case got = <-sigs:
		default:
		}
	}
	if got == nil {
		return err
	}
	select {
	case ended <- got:
	default:
	}
	if got == os.Interrupt {
		return tui.ErrInterrupted
	}
	return tui.ErrQuit
}

// tuiSession starts the sandbox when it is stopped, makes the session and
// attaches the terminal to it.
func (a *app) tuiSession(ctx context.Context, c *client.Client, name string, shell bool) error {
	sb, err := c.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	if sb, err = a.ensureRunning(ctx, c, sb); err != nil {
		return err
	}
	req := api.ExecCreate{Tty: ptr(true), Stdin: ptr(true)}
	if shell {
		cmd := append([]string(nil), tuiShell...)
		req.Cmd = &cmd
	} else {
		req.Agent = ptr(true)
	}
	if cols, rows, err := a.term.Size(); err == nil {
		req.Cols, req.Rows = &cols, &rows
	}
	x, err := c.CreateExec(ctx, sb.Name, req)
	if err != nil {
		return err
	}
	in, err := newAttachInput(a.stdin)
	if err != nil {
		return &sandpitError{msg: "cannot read the terminal: " + err.Error()}
	}
	defer in.stop(tuiInputWait)
	if shell {
		a.infof("Opened a shell in %s. Exit the shell, or press Ctrl-P Ctrl-Q, to go back to the dashboard.", clean(sb.Name))
	} else {
		a.infof("Attached to %s. Press Ctrl-P Ctrl-Q to go back to the dashboard.", clean(sb.Name))
	}
	// The dashboard shows the result. The message of a detach tells how to
	// attach again from the shell, so it does not go to the terminal.
	b := *a
	b.stdin = in
	b.errOut = io.Discard
	err = b.attachExec(ctx, c, x, attachOpts{name: sb.Name, agent: !shell, tty: true, stdin: true, detachKeys: true})
	var ex *exitError
	if errors.As(err, &ex) {
		// The session ended with an exit code that is not 0, or a signal
		// ended the attach. tuiAttach handles the signal.
		return nil
	}
	return err
}

// attachInput is stdin for one attach from the dashboard. The attach reads
// stdin in a goroutine that can wait in a read after the session ends.
// stop ends that read, so that it does not take the next key of the
// dashboard.
type attachInput struct {
	r cancelreader.CancelReader

	mu      sync.Mutex
	reads   int
	stopped bool
	closed  bool
	// idle closes when the input stopped and no read runs.
	idle chan struct{}
}

func newAttachInput(stdin io.Reader) (*attachInput, error) {
	r, err := cancelreader.NewReader(stdin)
	if err != nil {
		return nil, err
	}
	return &attachInput{r: r, idle: make(chan struct{})}, nil
}

func (in *attachInput) Read(p []byte) (int, error) {
	in.mu.Lock()
	if in.stopped {
		in.mu.Unlock()
		return 0, cancelreader.ErrCanceled
	}
	in.reads++
	in.mu.Unlock()
	n, err := in.r.Read(p)
	in.mu.Lock()
	in.reads--
	in.closeIdle()
	in.mu.Unlock()
	return n, err
}

// stop cancels the reads, and waits at most wait for a read that runs. It
// returns false when a read still runs: a reader that is not a file cannot
// stop a read. That read then ends at the next input, and the last read
// closes the reader.
func (in *attachInput) stop(wait time.Duration) bool {
	in.mu.Lock()
	if !in.stopped {
		in.stopped = true
		in.r.Cancel()
		in.closeIdle()
	}
	in.mu.Unlock()
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-in.idle:
		return true
	case <-t.C:
		return false
	}
}

// closeIdle closes the reader when the input stopped and no read runs. The
// caller holds in.mu.
func (in *attachInput) closeIdle() {
	if in.stopped && in.reads == 0 && !in.closed {
		in.closed = true
		_ = in.r.Close()
		close(in.idle)
	}
}
