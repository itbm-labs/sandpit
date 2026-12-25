package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The run of an agent (sandpit run).
//
// The sandbox belongs to a folder and an agent, and it stays. The arguments
// after "--", --continue and --prompt belong to one run: the sandbox does not
// keep them. So run makes and starts the sandbox with no agent session, and
// then starts the agent with the arguments of this run.
//
// In a terminal, run attaches to the agent session. With --prompt, or when
// the input or the output is not a terminal, run gives the agent no terminal:
// the output is clean, the input of the CLI goes to the agent, and the exit
// code is that of the agent. Such a run is a command of its own beside the
// agent session.

const (
	// maxPrompt is the longest prompt in bytes, as in the API.
	maxPrompt = 64 << 10
	// maxShownArgs is the longest text of agent arguments in a message.
	maxShownArgs = 200
)

// agentRun is what one run gives to the agent.
type agentRun struct {
	// args are the arguments after "--", or nil with no "--".
	args *[]string
	// prompt is the task of --prompt, or nil.
	prompt *string
	// promptInput tells that the prompt came from the input.
	promptInput bool
	// resume goes on with the last conversation (--continue).
	resume bool
}

// own tells that the run changes how the agent session starts.
func (r agentRun) own() bool { return r.args != nil || r.resume }

// readRun reads the flags and the arguments of a run. It reads the input for
// --prompt -.
func (a *app) readRun(cmd *cobra.Command, f *createFlags, args []string) (agentRun, error) {
	r := agentRun{resume: f.resume}
	if cmd.ArgsLenAtDash() >= 0 {
		own := append([]string{}, args...)
		r.args = &own
	}
	if !flagChanged(cmd.Flags(), "prompt") {
		return r, nil
	}
	if f.detach {
		return r, usagef(cmd, "--prompt does not work with --detach: run waits for the end of the task and returns the exit code of the agent")
	}
	p := f.prompt
	if p == "-" {
		if a.term.StdinIsTerminal() {
			if a.noInput {
				return r, usagef(cmd, "--prompt - reads the task from the input, but --no-input is set: give the task as --prompt TEXT")
			}
			a.infof("Type the task for the agent. End it with Ctrl-D on a new line.")
		}
		b, err := io.ReadAll(io.LimitReader(a.stdin, maxPrompt+1))
		if err != nil {
			return r, &sandpitError{msg: "cannot read the prompt from the input: " + err.Error()}
		}
		p, r.promptInput = strings.TrimRight(string(b), "\r\n"), true
	}
	// The messages never have the prompt.
	switch {
	case strings.TrimSpace(p) == "":
		return r, usagef(cmd, "the prompt is empty: give the task for the agent, for example --prompt \"fix the failing test\"")
	case len(p) > maxPrompt:
		return r, usagef(cmd, "the prompt is longer than %d KiB: put the text into a file in the workspace, and give a prompt that names the file", maxPrompt>>10)
	case !utf8.ValidString(p):
		return r, usagef(cmd, "the prompt is not UTF-8 text")
	case strings.IndexByte(p, 0) >= 0:
		return r, usagef(cmd, "the prompt has a NUL character")
	}
	r.prompt = &p
	return r, nil
}

// checkRun refuses --prompt and --continue for an agent that has no such
// mode, before the CLI makes a sandbox. The kits of a sandbox can bring the
// commands, and only the daemon knows an agent that this CLI does not know.
func checkRun(cmd *cobra.Command, r agentRun, agent string, kits bool) error {
	ag, ok := agents.Lookup(agent)
	if !ok || kits {
		return nil
	}
	if r.prompt != nil && len(ag.Prompt) == 0 {
		return usagef(cmd, "the agent %s cannot run a prompt: to run a command in the sandbox, use sandpit exec NAME -- COMMAND", agent)
	}
	if r.resume && ag.Resume == nil {
		return usagef(cmd, "the agent %s has no conversation to continue", agent)
	}
	return nil
}

// runAgent is sandpit run.
func (a *app) runAgent(cmd *cobra.Command, f *createFlags, args []string) error {
	pre, post := splitDash(cmd, args)
	agent, paths := "", pre
	if len(pre) > 0 && !looksLikePath(pre[0]) {
		agent, paths = agentName(pre[0]), pre[1:]
	}
	req, err := a.buildCreate(cmd, f, agent, paths, nil)
	if err != nil {
		return err
	}
	if err := checkRun(cmd, agentRun{prompt: ptrIf(flagChanged(cmd.Flags(), "prompt"), f.prompt), resume: f.resume}, agent, req.Kits != nil); err != nil {
		return err
	}
	r, err := a.readRun(cmd, f, post)
	if err != nil {
		return err
	}
	c, err := a.client()
	if err != nil {
		return err
	}
	ctx := cmd.Context()
	if agent != "" {
		if err := a.checkAgent(ctx, c, cmd, agent); err != nil {
			return err
		}
	}
	sb, err := a.findSandbox(ctx, c, req)
	if err != nil {
		return err
	}
	if sb == nil && agent == "" {
		where := "this folder"
		if req.Workspace != nil {
			where = *req.Workspace
		}
		hint := "Name an agent, for example: sandpit run claude"
		if req.Kits != nil {
			hint = "Name an agent, for example: sandpit run shell --kit REF"
		}
		return &cmdError{msg: "no sandbox exists for " + where, hint: hint}
	}
	if sb != nil {
		if err := checkRun(cmd, r, sb.Agent, sb.Kit != nil); err != nil {
			return err
		}
	}
	oneRun, err := a.hasFeature(ctx, c, api.FeatureAgentRun)
	if err != nil {
		return err
	}
	if !oneRun {
		if r.prompt != nil || r.resume || r.args != nil && sb != nil {
			return a.oldDaemon("give an agent the prompt, the conversation or the arguments of one run")
		}
		if r.args != nil && len(*r.args) > 0 {
			// An old daemon keeps the arguments in the new sandbox.
			req.AgentArgs = r.args
		}
	} else {
		req.StartAgent = ptr(false)
	}
	if sb == nil {
		if sb, err = a.createSandbox(ctx, c, req); err != nil {
			return err
		}
	} else {
		a.warnSpecFlags(cmd, sb, req)
	}
	start := c.StartSandbox
	if oneRun {
		start = c.StartSandboxNoAgent
	}
	if sb, err = a.ensureRunningWith(ctx, c, sb, start); err != nil {
		return err
	}
	again := "run: sandpit run " + clean(sb.Agent)
	if len(paths) > 0 || f.name != "" || f.mode != "" || f.worktree != "" || req.Kits != nil {
		again += " --name " + clean(sb.Name)
	}
	again += " --continue"
	if !oneRun {
		r = agentRun{}
	}
	switch {
	case f.detach:
		if sb, err = a.startAgent(ctx, c, sb, r, again); err != nil {
			return err
		}
		return a.printSandbox(sb, "runs")
	case oneRun && (r.prompt != nil || !a.term.StdinIsTerminal() || !a.term.StdoutIsTerminal()):
		return a.runHeadless(ctx, c, sb, r)
	}
	return a.runSession(ctx, c, sb, r, again)
}

// warnSpecFlags warns about the flags of run that only change a new sandbox.
func (a *app) warnSpecFlags(cmd *cobra.Command, sb *api.Sandbox, req api.SandboxCreate) {
	changed := false
	for _, n := range specFlags {
		changed = changed || flagChanged(cmd.Flags(), n)
	}
	// The same kits with no arguments are no change.
	kitsChanged := req.Kits != nil && (!sameKits(sb, *req.Kits) || kitArgsGiven(*req.Kits))
	switch {
	case !changed && !kitsChanged:
	case sb.Kit != nil:
		a.warnf("sandbox %s exists, so the create flags have no effect. To change its kits, run: sandpit recreate %s --kit REF", clean(sb.Name), clean(sb.Name))
	default:
		a.warnf("sandbox %s exists, so the create flags have no effect. Remove it first to change them: sandpit rm -f %s", clean(sb.Name), clean(sb.Name))
	}
}

// oldDaemon is the error for a function that the daemon does not have,
// because it is of an earlier version.
func (a *app) oldDaemon(what string) error {
	hint := "Restart the daemon: sandpit daemon stop, then sandpit daemon start. The sandboxes keep running."
	if a.remote() {
		hint = "Update Sandpit on the server, then restart its daemon."
	}
	return &sandpitError{msg: "the daemon is of an earlier version and cannot " + what, hint: hint}
}

// sessionRequest is the request for the agent session of a run.
func (a *app) sessionRequest(r agentRun) api.ExecCreate {
	req := api.ExecCreate{Agent: ptr(true), Tty: ptr(true), Stdin: ptr(true), AgentArgs: r.args}
	if r.resume {
		req.Resume = ptr(true)
	}
	if cols, rows, err := a.term.Size(); err == nil {
		req.Cols, req.Rows = &cols, &rows
	}
	return req
}

// startAgent starts the agent of a running sandbox when it does not run, and
// does not attach. The guest starts the agent session at the exec call. It
// returns the sandbox again.
func (a *app) startAgent(ctx context.Context, c *client.Client, sb *api.Sandbox, r agentRun, again string) (*api.Sandbox, error) {
	if s := sb.AgentSession; s != nil && s.Running && !r.own() {
		return sb, nil
	}
	x, err := c.CreateExec(ctx, sb.Name, a.sessionRequest(r))
	if err != nil {
		return nil, err
	}
	a.tellRun(sb, x, r, again)
	if nsb, err := c.GetSandbox(ctx, sb.Name); err == nil {
		sb = nsb
	}
	return sb, nil
}

// attachAgent attaches to the agent session of a running sandbox, and starts
// the agent when it does not run.
func (a *app) attachAgent(ctx context.Context, c *client.Client, sb *api.Sandbox) error {
	return a.runSession(ctx, c, sb, agentRun{}, "run: sandpit run "+clean(sb.Agent)+" --name "+clean(sb.Name)+" --continue")
}

// runSession attaches the terminal to the agent session. When the session
// runs already, the run cannot give it arguments: the CLI says so, and
// offers to attach.
func (a *app) runSession(ctx context.Context, c *client.Client, sb *api.Sandbox, r agentRun, again string) error {
	x, err := c.CreateExec(ctx, sb.Name, a.sessionRequest(r))
	var ae *client.Error
	if errors.As(err, &ae) && ae.Reason == client.ReasonAgentRunning {
		if r.args == nil {
			// The agent can have a new conversation, for example after
			// sandpit start.
			a.infof("The agent of sandbox %s runs already, so --continue has no effect. To continue an earlier conversation, end the agent and %s", clean(sb.Name), again)
		} else if err := a.offerAttach(sb, err); err != nil {
			return err
		}
		r = agentRun{}
		x, err = c.CreateExec(ctx, sb.Name, a.sessionRequest(r))
	}
	if err != nil {
		return err
	}
	a.tellRun(sb, x, r, again)
	isTerm := a.term.StdinIsTerminal()
	if isTerm {
		a.infof("Attached to %s. Press Ctrl-P Ctrl-Q to detach.", clean(sb.Name))
	}
	ended := false
	err = a.attachExec(ctx, c, x, attachOpts{name: sb.Name, agent: true, tty: true, stdin: true, detachKeys: true, closeStdin: !isTerm, ended: &ended})
	a.reviewAfter(ctx, c, sb, err)
	if ended {
		// The user can think that the sandbox ended with its agent.
		a.infof("The agent ended. Sandbox %s still runs. Stop it with: sandpit stop %s", clean(sb.Name), clean(sb.Name))
	}
	return err
}

// offerAttach asks if run attaches to the agent that runs, with no
// arguments. The answer yes is the default: an attach changes nothing. err is
// the error of the daemon, for a CLI that cannot ask.
func (a *app) offerAttach(sb *api.Sandbox, err error) error {
	if !a.canAsk() {
		return err
	}
	fmt.Fprintf(a.errOut, "The agent of sandbox %s runs already, so it cannot get the arguments of this run.\nAttach to it with no arguments? [Y/n] ", clean(sb.Name))
	ans, rerr := a.readLine()
	if rerr != nil {
		return &cmdError{msg: "no answer: " + rerr.Error()}
	}
	switch strings.ToLower(ans) {
	case "", "y", "yes":
		return nil
	}
	return &cmdError{msg: "the agent did not get the arguments", hint: "End the agent, or stop the sandbox (sandpit stop " + clean(sb.Name) + "). Then try again."}
}

// runHeadless runs the agent with no terminal, and returns its exit code.
func (a *app) runHeadless(ctx context.Context, c *client.Client, sb *api.Sandbox, r agentRun) error {
	req := api.ExecCreate{Agent: ptr(true), AgentArgs: r.args, Prompt: r.prompt}
	if r.prompt == nil {
		req.Headless = ptr(true)
		if ag, ok := agents.Lookup(sb.Agent); ok && len(ag.Prompt) > 0 && r.args == nil && len(strs(sb.AgentArgs)) == 0 {
			a.infof("The input or the output is not a terminal, so the agent runs with no terminal. To give it a task, use --prompt.")
		}
	}
	if r.resume {
		req.Resume = ptr(true)
	}
	// The input of a terminal belongs to the user: Ctrl-C stops the agent.
	stdin := !a.term.StdinIsTerminal() && !r.promptInput
	if stdin {
		req.Stdin = ptr(true)
	}
	x, err := c.CreateExec(ctx, sb.Name, req)
	if err != nil {
		return startErr(err)
	}
	a.tellRun(sb, x, r, "")
	err = startErr(a.attachExec(ctx, c, x, attachOpts{name: sb.Name, stdin: stdin, closeStdin: stdin}))
	a.reviewAfter(ctx, c, sb, err)
	return err
}

// reviewAfter tells how to see the changes of a sandbox in review mode, when
// the attach ended: the agent exited, or the user detached.
func (a *app) reviewAfter(ctx context.Context, c *client.Client, sb *api.Sandbox, err error) {
	var ex *exitError
	if sb.Mode == api.Review && (err == nil || errors.As(err, &ex)) {
		a.reviewHint(ctx, c, sb.Name)
	}
}

// tellRun tells how the agent started, when that is not what the user can
// expect: with the arguments that the sandbox keeps, or with a new
// conversation. again tells how to continue the last conversation, for
// example "run: sandpit run claude --continue", or is "" for no hint. A daemon
// of an earlier version tells nothing.
func (a *app) tellRun(sb *api.Sandbox, x *api.Exec, r agentRun, again string) {
	if x.Started == nil || !*x.Started {
		return
	}
	old := x.Conversation != nil && *x.Conversation
	resumed := x.Resumed != nil && *x.Resumed
	name := clean(sb.Name)
	switch {
	case r.resume && !resumed && old:
		a.infof("The agent %s cannot continue its conversation in sandbox %s, so it starts a new one.", clean(sb.Agent), name)
	case r.resume && !resumed:
		a.infof("The agent %s has no earlier conversation in sandbox %s, so it starts a new one.", clean(sb.Agent), name)
	case !r.own() && r.prompt == nil && old && again != "":
		a.infof("The agent starts a new conversation. To continue the last one, end the agent and %s", again)
	}
	if kept := strs(sb.AgentArgs); len(kept) > 0 && r.args == nil && r.prompt == nil {
		a.infof("The agent gets the arguments that sandbox %s keeps: %s. To leave them out for one run, add -- at the end of the command.", name, shownArgs(kept))
	}
}

// warnKeptArgs warns when create returned a sandbox that exists and that
// keeps other agent arguments than args.
func (a *app) warnKeptArgs(ctx context.Context, c *client.Client, sb *api.Sandbox, args []string) {
	if len(args) == 0 {
		return
	}
	if ok, err := a.hasFeature(ctx, c, api.FeatureAgentRun); err != nil || !ok {
		return // An old daemon does not tell the arguments.
	}
	// The sandbox of the create operation does not tell them either.
	sb, err := c.GetSandbox(ctx, sb.Name)
	if err != nil || slices.Equal(strs(sb.AgentArgs), args) {
		return
	}
	a.warnf("sandbox %s exists and keeps its own agent arguments. For the arguments of one run, use: sandpit run %s -- ARGS", clean(sb.Name), clean(sb.Agent))
}

// shownArgs returns the arguments for a message, cut to maxShownArgs.
func shownArgs(args []string) string {
	s := oneLine(strings.Join(args, " "))
	if len(s) <= maxShownArgs {
		return s
	}
	cut := s[:maxShownArgs]
	for !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut + "..."
}

func ptrIf[T any](ok bool, v T) *T {
	if !ok {
		return nil
	}
	return &v
}
