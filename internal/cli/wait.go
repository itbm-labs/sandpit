package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agentstate"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// exitWaitTimeout is the exit code of sandpit wait when the time of
// --timeout is over, as in timeout(1).
const exitWaitTimeout = 124

// The conditions of sandpit wait --for.
const (
	waitFinished = "finished"
	waitInput    = "input"
)

// waitTimes are the times of sandpit wait. The tests make them shorter.
var waitTimes = struct {
	// poll is the time between two reads of the sandbox. The events are
	// the normal way. The reads help when an event is lost.
	poll time.Duration
	// noEvents replaces poll when there is no event stream.
	noEvents time.Duration
	// idle is how long an agent that did no work in this wait must be idle
	// before the wait ends. An agent is idle for a moment before it starts
	// the prompt of its arguments.
	idle time.Duration
	// unknown is how long the state of the agent can be missing.
	unknown time.Duration
	// lost is how long the daemon can be away, for example for a restart.
	lost time.Duration
}{poll: 10 * time.Second, noEvents: time.Second, idle: 3 * time.Second, unknown: 10 * time.Second, lost: 30 * time.Second}

func (a *app) waitCmd() *cobra.Command {
	conds := []string{waitFinished}
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "wait NAME",
		Short: "Wait until the agent of a sandbox finishes or needs you",
		Long: `Wait blocks until the agent of a sandbox gets to a state. It does not attach
to the agent, and it changes nothing. If the agent has the state already,
the command returns immediately.

--for tells what to wait for:

  finished   the agent completed its task (the default)
  input      the agent waits for your answer or for your permission

Give the two values with a comma to wait for the first one of them.

The command writes the state on stdout: finished, idle, waiting-input,
waiting-permission or failed. With --format json, it writes the agent_status
object of the API. While the command waits for finished, it writes a line on
stderr each time the agent waits for you.

Some agents do not tell Sandpit when they finish. Sandpit then uses the
silence of the terminal output as a guess, and the state is idle.

The exit code is 0 when the agent got to the state, 1 when the agent failed,
ended or did not start, or when the sandbox does not run or stopped, 124 when
the time of --timeout is over, and 125 for a Sandpit error.`,
		Example: `  sandpit run --detach claude ~/src/api -- "Fix the failing tests"
  sandpit wait claude-api && git -C ~/src/api diff
  sandpit wait claude-api --for input,finished --timeout 30m`,
		Args:              exactArgs(1, "one sandbox NAME"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			w := &agentWait{a: a}
			for _, v := range conds {
				switch strings.TrimSpace(v) {
				case waitFinished:
					w.finished = true
				case waitInput:
					w.input = true
				default:
					return &usageError{msg: fmt.Sprintf("invalid argument %q for --for: use finished, input, or finished,input", v), cmd: cmd.CommandPath()}
				}
			}
			if !w.finished && !w.input {
				return &usageError{msg: "--for needs a value: finished, input, or finished,input", cmd: cmd.CommandPath()}
			}
			if timeout < 0 {
				return &usageError{msg: "--timeout must not be negative", cmd: cmd.CommandPath()}
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			w.c = c
			ctx, cancel := a.signalContext(cmd.Context())
			defer cancel()
			if timeout > 0 {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, timeout)
				defer stop()
			}
			st, err := w.run(ctx, args[0])
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded) && err != nil:
				return w.timeoutError(args[0], timeout)
			case errors.Is(ctx.Err(), context.Canceled) && err != nil:
				return &exitError{code: signalExit(os.Interrupt)}
			}
			if st != nil {
				if a.jsonOut() {
					if perr := a.printJSON(st); perr != nil {
						return perr
					}
				} else if !a.quiet {
					fmt.Fprintln(a.out, clean(string(st.State)))
				}
			}
			return err
		},
	}
	cmd.Flags().StringSliceVar(&conds, "for", conds, "what to wait for: finished, input, or finished,input")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "the longest time to wait, for example 30m (default: no limit)")
	_ = cmd.RegisterFlagCompletionFunc("for", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return []string{waitFinished, waitInput, waitFinished + "," + waitInput}, cobra.ShellCompDirectiveNoFileComp
	})
	return cmd
}

// agentWait is one run of sandpit wait.
type agentWait struct {
	a *app
	c *client.Client
	// finished and input tell what ends the wait.
	finished, input bool

	name string
	// st is the last known state, or nil.
	st *api.AgentStatus
	// busy tells that the agent worked or waited for the user during this
	// wait, so that an idle agent is one that ended its work.
	busy bool
	// changed is when st got its present value, on the clock of this host.
	// The clock of a remote daemon can be different.
	changed time.Time
	// unknown is the start of the time with no state, or zero.
	unknown time.Time
	// lost is the start of the time with no answer of the daemon, or zero.
	lost time.Time
	// told is the start of the last state that the command told the user.
	told time.Time
}

// run waits. It returns the state that ended the wait. With an error, the
// state is nil or the state of an agent that failed.
func (w *agentWait) run(ctx context.Context, key string) (*api.AgentStatus, error) {
	sb, err := w.c.GetSandbox(ctx, key)
	if err != nil {
		return nil, err
	}
	w.name = sb.Name
	if sb.Helper != nil {
		return nil, &cmdError{msg: fmt.Sprintf("the sandbox %s is a helper of a local MCP server and has no agent", sb.Name)}
	}
	if !sandboxUp(sb.State) {
		return nil, w.notRunning(sb, false)
	}

	// Open the event stream before the first use of the state, so that no
	// change is lost.
	events := make(chan api.Event)
	poll := waitTimes.poll
	stream, err := w.c.Events(ctx, client.EventFilter{Types: []string{"agent.state", "sandbox.state"}, Sandbox: sb.Name})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		poll = waitTimes.noEvents
	} else {
		defer stream.Close()
		go func() {
			defer close(events)
			for {
				ev, err := stream.Next()
				if err != nil {
					return
				}
				select {
				case events <- ev:
				case <-ctx.Done():
					return
				}
			}
		}()
	}

	next := time.NewTimer(poll)
	defer next.Stop()
	// Read the sandbox again first: it can have changed before the start of
	// the stream.
	read := true
	for {
		if read {
			if err := w.read(ctx); err != nil {
				return nil, err
			}
		}
		done, err := w.check()
		if done || err != nil {
			return w.st, err
		}
		next.Reset(w.pause(poll))
		read = false
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case ev, ok := <-events:
			if !ok {
				// The stream is gone for good. Read more often.
				events, poll = nil, waitTimes.noEvents
			}
			// An event of the agent has its state. After another event,
			// read the sandbox.
			var st api.AgentStatus
			if ev.Type != "agent.state" || remarshal(ev.Data, &st) != nil || st.State == "" {
				read = true
			} else if w.st == nil || !st.Since.Before(w.st.Since) {
				w.set(&st)
			}
		case <-next.C:
			read = true
		}
	}
}

// pause returns the time to the next read: poll, or less when a time limit
// ends earlier.
func (w *agentWait) pause(poll time.Duration) time.Duration {
	d := poll
	if w.st != nil && w.st.State == api.AgentStateIdle {
		d = min(d, max(waitTimes.idle-time.Since(w.changed), 0)+10*time.Millisecond)
	}
	if !w.unknown.IsZero() || !w.lost.IsZero() {
		d = min(d, waitTimes.noEvents)
	}
	return d
}

// read gets the sandbox and its agent status from the daemon.
func (w *agentWait) read(ctx context.Context) error {
	sb, err := w.c.GetSandbox(ctx, w.name)
	if err != nil {
		var un *client.UnreachableError
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case client.IsNotFound(err):
			return &stopError{code: exitFailed, msg: fmt.Sprintf("the sandbox %s was removed before its agent %s", w.name, w.verb())}
		case !errors.As(err, &un):
			return err
		}
		if w.lost.IsZero() {
			w.lost = time.Now()
		}
		if time.Since(w.lost) > waitTimes.lost {
			return err
		}
		return nil
	}
	w.lost = time.Time{}
	if !sandboxUp(sb.State) {
		return w.notRunning(sb, true)
	}
	if sb.AgentStatus != nil {
		w.set(sb.AgentStatus)
		return nil
	}
	if sb.State != api.SandboxStateRunning {
		// The sandbox starts.
		w.unknown = time.Time{}
		return nil
	}
	if w.unknown.IsZero() {
		w.unknown = time.Now()
	}
	if time.Since(w.unknown) < waitTimes.unknown {
		return nil
	}
	if s := sb.AgentSession; s == nil || !s.Running && s.ExitCode == nil {
		return &stopError{
			code: exitFailed,
			msg:  fmt.Sprintf("the agent of the sandbox %s did not start", w.name),
			hint: "Start it with: sandpit attach " + w.name,
		}
	}
	return &cmdError{
		msg:  fmt.Sprintf("the daemon does not know what the agent of the sandbox %s does", w.name),
		hint: fmt.Sprintf("An older version of Sandpit started the daemon or the sandbox. Run %s, sandpit stop %s and sandpit start %s.", restartCommand, w.name, w.name),
	}
}

// set records a state of the agent.
func (w *agentWait) set(st *api.AgentStatus) {
	w.unknown = time.Time{}
	if w.st == nil || w.st.State != st.State || !w.st.Since.Equal(st.Since) {
		w.changed = time.Now()
	}
	w.st = st
	switch st.State {
	case api.AgentStateWorking, api.AgentStateWaitingInput, api.AgentStateWaitingPermission:
		w.busy = true
	}
}

// check tells if the state of the agent ends the wait.
func (w *agentWait) check() (done bool, err error) {
	st := w.st
	if st == nil {
		return false, nil
	}
	// The program of the agent ended, so it cannot get to another state.
	ended := st.Source == api.AgentStatusSourceProcess
	switch st.State {
	case api.AgentStateWaitingInput, api.AgentStateWaitingPermission:
		if st.State == api.AgentStateWaitingPermission && st.Guess {
			// A hook of the user can still allow the tool call. The state
			// changes, or it becomes sure, after some seconds.
			return false, nil
		}
		if w.input {
			return true, nil
		}
		w.tell()
	case api.AgentStateFinished:
		if w.finished {
			return true, nil
		}
		if ended {
			return false, &stopError{code: exitFailed, msg: fmt.Sprintf("the agent of the sandbox %s ended before it waited for you", w.name), hint: "Start it again with: sandpit attach " + w.name}
		}
	case api.AgentStateFailed:
		if !w.finished && !ended {
			return false, nil
		}
		msg := fmt.Sprintf("the agent of the sandbox %s failed", w.name)
		if m := str(st.Message); m != "" {
			msg += ": " + oneLine(m)
		}
		return false, &stopError{code: exitFailed, msg: msg, hint: "See the session with: sandpit attach " + w.name}
	case api.AgentStateIdle:
		return w.finished && (w.busy || time.Since(w.changed) >= waitTimes.idle), nil
	}
	return false, nil
}

// tell writes one line for each time that the agent waits for the user.
func (w *agentWait) tell() {
	if w.st.Since.Equal(w.told) {
		return
	}
	w.told = w.st.Since
	text := agentstate.State(w.st.State).Label()
	if m := str(w.st.Message); m != "" {
		text += ": " + oneLine(m)
	}
	w.a.infof("The agent of %s %s. Attach with: sandpit attach %s", clean(w.name), text, clean(w.name))
}

// verb tells what the user waits for.
func (w *agentWait) verb() string {
	if w.finished {
		return "finished"
	}
	return "waited for you"
}

// notRunning is the error for a sandbox that does not run. during tells
// that the sandbox ran at the start of the wait.
func (w *agentWait) notRunning(sb *api.Sandbox, during bool) error {
	e := &stopError{code: exitFailed, msg: fmt.Sprintf("the sandbox %s does not run (state %s)", sb.Name, sb.State), hint: "Start it with: sandpit start " + sb.Name}
	if during {
		e.msg = fmt.Sprintf("the sandbox %s stopped before its agent %s", sb.Name, w.verb())
	}
	if m := str(sb.Error); m != "" {
		e.msg += ": " + oneLine(m)
	}
	return e
}

// timeoutError is the error at the end of --timeout.
func (w *agentWait) timeoutError(key string, d time.Duration) error {
	name := w.name
	if name == "" {
		name = key
	}
	e := &stopError{code: exitWaitTimeout, msg: fmt.Sprintf("the agent of the sandbox %s did not get to the state in %s", name, d)}
	if w.st != nil {
		if text := agentstate.State(w.st.State).Label(); text != "" {
			e.msg += "; it is now: " + text
		}
		if agentstate.State(w.st.State).Waiting() {
			e.hint = "Attach with: sandpit attach " + name
		}
	}
	return e
}

// sandboxUp tells if a sandbox runs, or will run soon.
func sandboxUp(s api.SandboxState) bool {
	return slices.Contains([]api.SandboxState{api.SandboxStateCreating, api.SandboxStateStarting, api.SandboxStateRunning}, s)
}

// activityText is the text of the agent status for a table, or "" when the
// daemon does not know the state.
func activityText(st *api.AgentStatus) string {
	if st == nil {
		return ""
	}
	return agentstate.Activity(agentstate.State(st.State), st.Guess, st.Since, time.Now())
}

// activityRows adds the state of the agent to the table of sandpit
// inspect.
func activityRows(t *table, st *api.AgentStatus) {
	text := activityText(st)
	if text == "" {
		return
	}
	switch {
	case st.Guess && st.Source == api.AgentStatusSourceHook:
		text += ", not sure yet"
	case st.Guess:
		text += ", a guess from the terminal output"
	}
	t.row("Activity:", text)
	if m := str(st.Message); m != "" {
		t.row("Agent message:", oneLine(m))
	}
}
