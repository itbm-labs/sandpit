package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/muesli/cancelreader"
	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/detachkeys"
	"github.com/itbm-labs/sandpit/internal/editor"
	"github.com/itbm-labs/sandpit/internal/tui"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// tuiCmd opens the terminal dashboard (package tui).
func (a *app) tuiCmd() *cobra.Command {
	var (
		sandbox string
		refresh time.Duration
		edName  string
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
  - n: create a sandbox. A form asks for the agent, the folder, the mode,
    the name and the template. The tab shows the progress, and then offers
    to attach. C cancels the create.
  - Enter: show the details of the selected sandbox.
  - a: attach to the agent session of the selected sandbox.
  - c: attach too, but an agent that does not run goes on with its last
    conversation, as sandpit run --continue does.
  - t: open a shell in the selected sandbox.
  - e: open the selected sandbox in an editor, as sandpit editor open does.
  - s: start the selected sandbox.
  - S: stop the selected sandbox.
  - x: remove the selected sandbox. The dashboard asks first.

The details of a sandbox have these parts: Info, Network, Ports, Changes
and MCP. Left and Right, or h and l, go to the previous or the next part.
In the Info part, the keys a, c, t, s and S work as in the Sandboxes tab. The
Network part shows the network log of the sandbox, and has the keys of the
Network tab. In the Ports part, p publishes a port and x removes one. Esc
closes the details. With --sandbox, the dashboard shows the details of that
sandbox first.

The Changes part lists the changes of a sandbox in review mode:
  - Enter: show the patch of the selected change.
  - Space: select the change for apply and discard. * selects all or none.
  - a: apply the selected changes to the host. The dashboard asks first.
  - d: discard the selected changes. The dashboard asks first.
The MCP part lists the MCP servers with their state and their last error,
and shows the command that approves or logs in to a server. Enter connects
to the servers and checks them.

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
starts first. The setting detach_keys changes these keys.

The key e gives the terminal to sandpit editor open for a short time. It
can ask to add the Include line to ~/.ssh/config. It waits for Enter after
a warning, after an error, and when ~/.ssh/config does not have the
Include line. Press Enter to go back to the dashboard. With no --editor,
the dashboard uses VS Code if it is on this computer, else Cursor.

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
			if edName != "" {
				if _, ok := editor.Lookup(edName); !ok {
					return usagef(cmd, "unknown editor %q: use %s", edName, editor.NameList())
				}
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
				Client:     c,
				Stdin:      a.stdin,
				Stdout:     a.out,
				Getenv:     a.d.Getenv,
				Sandbox:    sandbox,
				Refresh:    refresh,
				Create:     a.tuiCreate(cmd, c),
				DetachKeys: detachkeys.Text(a.detachKeys()),
				Attach: func(ctx context.Context, name string, s tui.Session) error {
					return a.tuiAttach(ctx, c, name, s, ended)
				},
				OpenEditor: func(ctx context.Context, name string) error {
					return a.tuiHandover(ctx, ended, func(ctx context.Context) error {
						return a.tuiEditor(ctx, name, edName)
					})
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
	f.StringVar(&edName, "editor", "", "the editor of the key e: "+editor.NameList()+"; the default is the first of these on this computer")
	_ = cmd.RegisterFlagCompletionFunc("sandbox", a.completeSandboxes)
	_ = cmd.RegisterFlagCompletionFunc("editor", completeEditors)
	return cmd
}

// tuiShell is the command of a shell from the dashboard: a login shell,
// bash when the image has it. The desktop app uses the same command.
var tuiShell = []string{"/bin/sh", "-c", "if command -v bash >/dev/null 2>&1; then exec bash -l; fi; exec sh -l"}

// tuiInputWait is the longest time that tuiAttach waits for the read of
// stdin of an attach to stop.
const tuiInputWait = time.Second

// tuiAttach attaches the terminal to the agent session of a sandbox, or to
// a new login shell. The dashboard stops its input and its screen before it
// calls tuiAttach, and takes them back after. It starts a stopped sandbox
// first. A detach (Ctrl-P Ctrl-Q) and the end of the session return nil.
//
// An end signal (endSignals) stops the attach and then the dashboard: SIGINT
// returns tui.ErrInterrupted, and another end signal returns tui.ErrQuit.
// ended then receives the signal, for the exit code of the CLI.
func (a *app) tuiAttach(ctx context.Context, c *client.Client, name string, s tui.Session, ended chan<- os.Signal) error {
	return a.tuiHandover(ctx, ended, func(ctx context.Context) error {
		return a.tuiSession(ctx, c, name, s)
	})
}

// tuiHandover runs fn while the dashboard gives the terminal to the CLI.
// An end signal (endSignals) cancels the context of fn, and then stops the
// dashboard: SIGINT returns tui.ErrInterrupted, and another end signal
// returns tui.ErrQuit. ended then receives the signal, for the exit code
// of the CLI.
func (a *app) tuiHandover(ctx context.Context, ended chan<- os.Signal, fn func(context.Context) error) error {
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
			// The signal stops a start, a wait or a question. In an
			// attach, attachExec stops the attach itself.
			cancel()
		case <-stop:
		}
	}()
	err := fn(ctx)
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
func (a *app) tuiSession(ctx context.Context, c *client.Client, name string, s tui.Session) error {
	shell, r := s == tui.SessionShell, agentRun{resume: s == tui.SessionContinue}
	sb, err := c.GetSandbox(ctx, name)
	if err != nil {
		return err
	}
	start := c.StartSandbox
	if !shell {
		// As for sandpit run, the exec call below starts the agent.
		ok, err := a.hasFeature(ctx, c, api.FeatureAgentRun)
		switch {
		case err != nil:
			return err
		case ok:
			start = c.StartSandboxNoAgent
		case r.resume:
			return a.oldDaemon("continue a conversation of the agent")
		}
	}
	if sb, err = a.ensureRunningWith(ctx, c, sb, start); err != nil {
		return err
	}
	req := a.sessionRequest(r)
	if shell {
		cmd := append([]string(nil), tuiShell...)
		req.Agent, req.Cmd = nil, &cmd
	}
	x, err := c.CreateExec(ctx, sb.Name, req)
	var ae *client.Error
	if r.resume && errors.As(err, &ae) && ae.Reason == client.ReasonAgentRunning {
		a.infof("The agent of sandbox %s runs already, so it goes on with its current conversation.", clean(sb.Name))
		r = agentRun{}
		x, err = c.CreateExec(ctx, sb.Name, a.sessionRequest(r))
	}
	if err != nil {
		return err
	}
	if !shell {
		a.tellRun(sb, x, r, "press c")
	}
	in, err := newAttachInput(a.stdin)
	if err != nil {
		return &sandpitError{msg: "cannot read the terminal: " + err.Error()}
	}
	defer in.stop(tuiInputWait)
	if shell {
		a.infof("Opened a shell in %s. Exit the shell to go back to the dashboard.%s", clean(sb.Name), a.detachHint("to go back while it runs"))
	} else {
		a.infof("Attached to %s.%s", clean(sb.Name), a.detachHint("to go back to the dashboard"))
	}
	// The dashboard shows the result. The message of a detach tells how to
	// attach again from the shell, so it does not go to the terminal.
	b := *a
	b.stdin = in
	b.errOut = io.Discard
	err = b.attachExec(ctx, c, x, attachOpts{name: sb.Name, agent: !shell, tty: true, stdin: true, detachKeys: true, notes: a.errOut})
	var ex *exitError
	if errors.As(err, &ex) {
		// The session ended with an exit code that is not 0, or a signal
		// ended the attach. tuiAttach handles the signal.
		return nil
	}
	return err
}

// tuiEditor opens a sandbox in an editor from the dashboard, as sandpit
// editor open does with no flags but --editor. The dashboard gives the
// terminal to tuiEditor, so that the CLI can ask to add the Include line
// to ~/.ssh/config. The user must read a warning, an error, or the
// Include line that is still necessary. Then tuiEditor waits for Enter
// before it gives the terminal back.
func (a *app) tuiEditor(ctx context.Context, name, edName string) error {
	in, err := newAttachInput(a.stdin)
	if err != nil {
		return &sandpitError{msg: "cannot read the terminal: " + err.Error()}
	}
	defer in.stop(tuiInputWait)
	// A signal cancels ctx. Then a question stops at once.
	stopInput := context.AfterFunc(ctx, func() { in.stop(0) })
	defer stopInput()
	out := &warnWatch{w: a.errOut}
	b := *a
	b.stdin = byteReader{in}
	b.lines = nil
	b.errOut = out
	// The dashboard shows the result, so the output is always text.
	b.format = "table"
	err = b.editorOpen(ctx, name, editorOpenOptions{editor: edName})
	if ctx.Err() != nil {
		return err
	}
	pause := out.warned() || !b.editorIncluded()
	if err != nil {
		b.report(err)
		pause = true
	}
	if pause {
		fmt.Fprint(out, "Press Enter to go back to the dashboard. ")
		_, _ = b.readLine()
	}
	return err
}

// editorIncluded tells if the SSH configuration of the user includes the
// configuration of sandpit editor. An error gives false.
func (a *app) editorIncluded() bool {
	userCfg, err := editor.UserConfigPath(a.d.Getenv, "")
	if err != nil {
		return false
	}
	files, err := a.editorFiles()
	if err != nil {
		return false
	}
	ok, err := editor.Included(userCfg, files)
	return err == nil && ok
}

// byteReader reads one byte at a time. Then the read of an answer line
// does not take the keys after the line: they go to the dashboard.
type byteReader struct{ r io.Reader }

func (br byteReader) Read(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	return br.r.Read(p)
}

// warnWatch passes the output to w, and records a warning. a.warnf writes
// each warning with one Write that starts with "Warning: ".
type warnWatch struct {
	w    io.Writer
	seen atomic.Bool
}

func (ww *warnWatch) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("Warning: ")) {
		ww.seen.Store(true)
	}
	return ww.w.Write(p)
}

// warned tells if a warning went to the output.
func (ww *warnWatch) warned() bool { return ww.seen.Load() }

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
