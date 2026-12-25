package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/devcontainer"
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
	// endStateTimeout is the time to get the state of the sandbox after
	// the end of an agent session.
	endStateTimeout = 5 * time.Second
)

// agentRun is what one run gives to the agent.
type agentRun struct {
	// args are the arguments after "--", or nil with no "--".
	args *[]string
	// prompt is the task of --prompt, or nil.
	prompt *string
	// promptInput tells that the prompt came from the input.
	promptInput bool
	// resume goes on with the last conversation (--continue). In a new
	// sandbox, it comes from the history (continueFromHistory).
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
	if r.resume && r.prompt != nil && len(ag.Resume.Prompt) == 0 {
		return usagef(cmd, "the agent %s cannot continue a conversation with --prompt: use --continue with no --prompt", agent)
	}
	return nil
}

// checkUserAgentRun is checkRun for an agent that only an agent file gives.
// The daemon answers the same, but after the CLI made a sandbox. For an agent
// with a base (extends), only the daemon knows the result.
func (a *app) checkUserAgentRun(ctx context.Context, c *client.Client, cmd *cobra.Command, r agentRun, agent string, kits bool) error {
	if _, ok := agents.Lookup(agent); ok || kits || r.prompt == nil && !r.resume {
		return nil
	}
	ag := a.agentInfo(ctx, c, agent)
	if ag == nil || ag.Source != api.AgentSourceUser || str(ag.Error) != "" || str(ag.Extends) != "" || ag.Kits != nil {
		return nil
	}
	name := clean(agent)
	const file = "its agent file has no key "
	switch {
	case r.prompt != nil && len(strs(ag.Prompt)) == 0:
		return usagef(cmd, "the agent %s cannot run a prompt: %sprompt", name, file)
	case r.resume && len(strs(ag.Resume)) == 0:
		return usagef(cmd, "the agent %s cannot continue a conversation: %sresume", name, file)
	case r.resume && r.prompt != nil:
		return usagef(cmd, "the agent %s cannot continue a conversation with --prompt: use --continue with no --prompt", name)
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
	req, err := a.parseCreate(cmd, f, agent, paths, nil)
	if err != nil {
		return err
	}
	r, err := a.readRun(cmd, f, post)
	if err != nil {
		return err
	}
	var dev *devcontainer.Config
	if f.devcontainer != "" {
		if dev, err = a.readDevcontainer(cmd, f, &req); err != nil {
			return err
		}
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
	if req.Accounts, err = a.accountsRequest(cmd, c, f.accounts); err != nil {
		return err
	}
	if agent == "" && slices.ContainsFunc(deref(req.Kits), func(k api.KitRefArgs) bool { return needsKitBuild(k.Ref) }) {
		// Without a sandbox, run stops. Tell it before the build of a kit
		// folder. The search after the build compares the kits.
		noKits := req
		noKits.Kits = nil
		if sb, err := a.findSandbox(ctx, c, noKits); err == nil && sb == nil {
			return noRunSandbox(req)
		}
	}
	if err := a.checkBeforeKitBuild(ctx, c, &req, func() error {
		return a.checkCopiedEnv(ctx, c, f.envSet, f.name)
	}); err != nil {
		return err
	}
	if err := a.buildKitFolders(cmd, deref(req.Kits)); err != nil {
		return err
	}
	sb, err := a.findSandbox(ctx, c, req)
	if err != nil {
		return err
	}
	if err := sameAccounts(sb, req.Accounts); err != nil {
		return err
	}
	if sb == nil && agent == "" {
		return noRunSandbox(req)
	}
	// The kits of a sandbox that exists count, not those of the command.
	kits := req.Kits != nil
	if sb != nil {
		agent, kits = sb.Agent, sb.Kit != nil
	}
	if err := checkRun(cmd, r, agent, kits); err != nil {
		// An agent file can give a built-in agent these modes.
		if ag := a.agentInfo(ctx, c, agent); ag == nil || ag.Source != api.AgentSourceUser {
			return err
		}
	}
	if err := a.checkUserAgentRun(ctx, c, cmd, r, agent, kits); err != nil {
		return err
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
	exists := sb != nil
	if !exists {
		if err := a.checkCopiedEnv(ctx, c, f.envSet, f.name); err != nil {
			return err
		}
		if dev != nil {
			if err := a.applyDevcontainer(ctx, cmd, c, &req, dev); err != nil {
				return err
			}
			req.Start = ptr(false)
		}
		if sb, err = a.createSandbox(ctx, c, req); err != nil {
			return err
		}
		if dev != nil {
			if err := a.checkDevMounts(ctx, c, sb, dev); err != nil {
				return err
			}
		}
	} else {
		a.warnOtherOptions(sb, a.otherOptions(cmd, f, &req, sb, len(paths) > 0))
		// Before the start, so that the first connection obeys them.
		if err := a.addNetworkRules(ctx, c, sb, req); err != nil {
			return err
		}
		a.warnAgentChanged(ctx, c, sb)
		if sb, err = a.reuseModel(ctx, c, sb, req); err != nil {
			return err
		}
		a.warnModel(ctx, c, sb)
	}
	start := c.StartSandbox
	if oneRun {
		start = c.StartSandboxNoAgent
	}
	started := sb.State != api.SandboxStateRunning
	if sb, err = a.ensureRunningWith(ctx, c, sb, start); err != nil {
		return err
	}
	if !exists && r.resume {
		// Before the agent session, so that the session finds it.
		if err := a.continueFromHistory(ctx, c, sb, r.prompt != nil); err != nil {
			return err
		}
	}
	switch {
	case req.Ports == nil:
	case exists:
		if err := a.publishMissing(ctx, c, sb, *req.Ports); err != nil {
			return err
		}
	default:
		a.showPublished(c, sb.Name, sandboxPorts(sb))
	}
	if dev != nil {
		if !exists {
			a.devCreated(ctx, c, sb, dev)
		}
		if err := a.devCommands(ctx, c, sb, dev, started); err != nil {
			return err
		}
	}
	command := "sandpit run " + clean(sb.Agent)
	if len(paths) > 0 || f.name != "" || f.mode != "" || f.worktree != "" || req.Kits != nil {
		command += " --name " + clean(sb.Name)
	}
	if !oneRun {
		r = agentRun{}
	}
	switch {
	case f.detach:
		if sb, err = a.startAgent(ctx, c, sb, r, command); err != nil {
			return err
		}
		if a.jsonOut() || a.quiet {
			return a.printSandbox(sb, "runs")
		}
		_, err := fmt.Fprintf(a.out, "Sandbox %s runs in the background. Attach to the agent with: sandpit attach %s\n", clean(sb.Name), clean(sb.Name))
		return err
	case oneRun && (r.prompt != nil || !a.term.StdinIsTerminal() || !a.term.StdoutIsTerminal()):
		ended, err := a.runHeadless(ctx, c, sb, r)
		if ended && val(sb.AutoRemove) && !a.agentRuns(ctx, c, sb.Name) {
			a.removeEnded(ctx, c, sb.Name)
		}
		return err
	}
	ended, err := a.runSession(ctx, c, sb, r, command)
	if ended && val(sb.AutoRemove) {
		// The daemon also stops the sandbox some time after the agent
		// ended. With run, the user waits for it.
		a.removeEnded(ctx, c, sb.Name)
	}
	return err
}

// noRunSandbox is the error of run with no agent when it finds no sandbox.
func noRunSandbox(req api.SandboxCreate) error {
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

// agentRuns tells if the agent session of a sandbox runs. Without an answer
// of the daemon, it returns true.
func (a *app) agentRuns(ctx context.Context, c *client.Client, name string) bool {
	gctx, cancel := context.WithTimeout(ctx, endStateTimeout)
	defer cancel()
	sb, err := c.GetSandbox(gctx, name)
	return err != nil || sb.AgentSession != nil && sb.AgentSession.Running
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
// returns the sandbox again. command is the run command of the sandbox. The
// list of the sandboxes does not have the agent session, so startAgent reads
// a sandbox from the list again.
func (a *app) startAgent(ctx context.Context, c *client.Client, sb *api.Sandbox, r agentRun, command string) (*api.Sandbox, error) {
	if sb.AgentSession == nil && !r.own() {
		if nsb, err := c.GetSandbox(ctx, sb.Name); err == nil {
			sb = nsb
		}
	}
	if s := sb.AgentSession; s != nil && s.Running && !r.own() {
		return sb, nil
	}
	x, err := c.CreateExec(ctx, sb.Name, a.sessionRequest(r))
	if err != nil {
		return nil, err
	}
	a.tellRun(sb, x, r, "run: "+command+" --continue")
	if nsb, err := c.GetSandbox(ctx, sb.Name); err == nil {
		sb = nsb
	}
	return sb, nil
}

// attachAgent attaches to the agent session of a running sandbox, and starts
// the agent when it does not run.
func (a *app) attachAgent(ctx context.Context, c *client.Client, sb *api.Sandbox) error {
	ended, err := a.runSession(ctx, c, sb, agentRun{}, namedRun(sb))
	if ended && val(sb.AutoRemove) {
		a.infof("The agent ended. The daemon removes sandbox %s when nobody uses it, because it has the option --rm.", clean(sb.Name))
	}
	return err
}

// namedRun is the run command that finds the sandbox from each folder.
func namedRun(sb *api.Sandbox) string {
	return "sandpit run " + clean(sb.Agent) + " --name " + clean(sb.Name)
}

// canResume tells if the agent of a sandbox has a resume adapter, so that
// --continue can go on with its last conversation.
func canResume(sb *api.Sandbox) bool {
	ag, ok := agents.Lookup(sb.Agent)
	return ok && ag.Resume != nil
}

// runSession attaches the terminal to the agent session. When the session
// runs already, the run cannot give it arguments: the CLI says so, and
// offers to attach. command is the run command of the sandbox, for the
// messages. ended tells that the agent ended. It is false when the user
// detached.
func (a *app) runSession(ctx context.Context, c *client.Client, sb *api.Sandbox, r agentRun, command string) (ended bool, err error) {
	again := "run: " + command + " --continue"
	blocks := a.watchBlocks(ctx, c, sb)
	x, err := c.CreateExec(ctx, sb.Name, a.sessionRequest(r))
	var ae *client.Error
	if errors.As(err, &ae) && ae.Reason == client.ReasonAgentRunning {
		if r.args == nil {
			// The agent can have a new conversation, for example after
			// sandpit start.
			a.infof("The agent of sandbox %s runs already, so --continue has no effect. To continue an earlier conversation, end the agent and %s", clean(sb.Name), again)
		} else if err := a.offerAttach(sb, err); err != nil {
			return false, err
		}
		r = agentRun{}
		x, err = c.CreateExec(ctx, sb.Name, a.sessionRequest(r))
	}
	if err != nil {
		return false, err
	}
	last := a.tellRun(sb, x, r, again)
	isTerm := a.term.StdinIsTerminal()
	if isTerm {
		a.infof("Attached to %s.%s", clean(sb.Name), a.detachHint("to detach"))
	}
	release := func() {}
	if a.canAsk() {
		// portHint can ask a question after the session.
		release = a.relayStdin()
	}
	err = a.attachExec(ctx, c, x, attachOpts{name: sb.Name, agent: true, tty: true, stdin: true, detachKeys: true, closeStdin: !isTerm, ended: &ended})
	release()
	notes := a.sessionNotes(ctx, c, sb, err)
	var ex *exitError
	if ended || err != nil && !errors.As(err, &ex) {
		a.tellEnd(ctx, c, sb, ended, last, command)
	}
	if notes && (!ended || !val(sb.AutoRemove)) {
		// Else the daemon removes the sandbox now.
		a.portHint(ctx, c, sb.Name)
	}
	if err == nil || errors.As(err, &ex) {
		blocks.report()
	}
	return ended, err
}

// tellEnd tells the state of the sandbox after the end of the agent session.
// ended is false when the CLI lost the session. last is the line of tellRun
// for the end, or "", and command is the run command of the sandbox.
func (a *app) tellEnd(ctx context.Context, c *client.Client, sb *api.Sandbox, ended bool, last, command string) {
	gctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endStateTimeout)
	defer cancel()
	now, err := c.GetSandbox(gctx, sb.Name)
	if err != nil {
		return // The sandbox is gone, or the daemon does not answer.
	}
	name := clean(sb.Name)
	switch now.State {
	case api.SandboxStateStopping, api.SandboxStateStopped:
		if canResume(sb) {
			command += " --continue"
		}
		// The stop ended the agent, so the cursor can be in its last line.
		a.infof("\nSandbox %s was stopped. Start it again with: %s", name, command)
	case api.SandboxStateRunning:
		if !ended || val(sb.AutoRemove) {
			return // The caller tells about the removal.
		}
		// The user can think that the sandbox ended with its agent.
		a.infof("The agent ended. Sandbox %s still runs. Stop it with: sandpit stop %s", name, name)
		if last != "" {
			a.infof("%s", last)
		}
	}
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
	return &stopError{code: exitFailed, msg: "the agent did not get the arguments", hint: "End the agent, or stop the sandbox (sandpit stop " + clean(sb.Name) + "). Then try again."}
}

// runHeadless runs the agent with no terminal, and returns its exit code.
// ended tells that the agent ended.
func (a *app) runHeadless(ctx context.Context, c *client.Client, sb *api.Sandbox, r agentRun) (ended bool, err error) {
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
	blocks := a.watchBlocks(ctx, c, sb)
	x, err := c.CreateExec(ctx, sb.Name, req)
	if err != nil {
		return false, startErr(err)
	}
	a.tellRun(sb, x, r, "")
	err = startErr(a.attachExec(ctx, c, x, attachOpts{name: sb.Name, stdin: stdin, closeStdin: stdin, ended: &ended, signalCode: true}))
	if a.sessionNotes(ctx, c, sb, err) && !val(sb.AutoRemove) {
		a.portHint(ctx, c, sb.Name)
	}
	var ex *exitError
	if err == nil || errors.As(err, &ex) {
		blocks.report()
	}
	return ended, err
}

// sessionNotes tells what the agent left, when the attach ended: the agent
// exited, or the user detached. It tells how to see the changes of a sandbox
// in review mode or in clone mode, and shows the alerts of the guards. After
// a signal, the terminal can be gone. The alerts of the guards then stay new,
// and the stop shows them. sessionNotes returns false when it told nothing
// because of the end of the attach.
func (a *app) sessionNotes(ctx context.Context, c *client.Client, sb *api.Sandbox, err error) bool {
	var ex *exitError
	if err != nil && (!errors.As(err, &ex) || ex.signal) {
		return false
	}
	switch sb.Mode {
	case api.Review:
		a.reviewHint(ctx, c, sb.Name)
	case api.Clone:
		a.cloneHint(ctx, c, sb)
	}
	a.guardNotes(ctx, c, sb.Name)
	return true
}

// tellRun tells how the agent started, when that is not what the user can
// expect: with the arguments that the sandbox keeps, or with a new
// conversation. again tells how to continue the last conversation, for
// example "run: sandpit run claude --continue", or is "" for no hint. A daemon
// of an earlier version tells nothing.
//
// end is the line about a new conversation for the end of the session, or
// "": an agent with a full screen hides the first line.
func (a *app) tellRun(sb *api.Sandbox, x *api.Exec, r agentRun, again string) (end string) {
	if x.Started == nil || !*x.Started {
		return ""
	}
	const fresh = "This session was a new conversation"
	old := x.Conversation != nil && *x.Conversation
	resumed := x.Resumed != nil && *x.Resumed
	name := clean(sb.Name)
	switch {
	case r.resume && !resumed && sb.Kit != nil && !canResume(sb):
		a.infof("The kits of sandbox %s cannot continue a conversation, so the agent starts a new one.", name)
		end = fresh + ": the kits of the sandbox cannot continue one."
	case r.resume && !resumed && x.PromptConversation != nil && *x.PromptConversation:
		a.infof("The last conversation in sandbox %s is from --prompt, and the agent %s cannot open it in a terminal, so it starts a new one. To continue it, use --prompt TEXT --continue.", name, clean(sb.Agent))
		end = fresh + ". To continue the last conversation of --prompt, use --prompt TEXT --continue."
	case r.resume && !resumed && old:
		a.infof("The agent %s cannot continue its conversation in sandbox %s, so it starts a new one.", clean(sb.Agent), name)
		end = fresh + ": the agent cannot continue the earlier one."
	case r.resume && !resumed:
		a.infof("The agent %s has no earlier conversation in sandbox %s, so it starts a new one.", clean(sb.Agent), name)
		end = fresh + ": the sandbox had no earlier one."
	case !r.own() && r.prompt == nil && old && again != "":
		a.infof("The agent starts a new conversation. To continue the last one, end the agent and %s", again)
		end = fresh + ". To continue the last conversation, " + again
	}
	if kept := strs(sb.AgentArgs); len(kept) > 0 && r.args == nil && r.prompt == nil {
		a.infof("The agent gets the arguments that sandbox %s keeps: %s. To leave them out for one run, add -- at the end of the command.", name, shownArgs(kept))
	}
	return end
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
