package sandbox

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The runs of an agent.
//
// The agent session is the one session that the sandbox keeps for its agent:
// each start of the sandbox starts it, with the start command and the
// arguments that the sandbox keeps (Sandbox.AgentArgs). An ExecRequest with
// Agent gives the session, and starts it when it does not run. For that one
// run, the request can give other arguments (AgentArgs) and can ask to go on
// with the last conversation (Resume). The sandbox does not keep them: the
// next start uses the arguments of the sandbox again.
//
// A start with WithoutAgent leaves the session out, so that a client can
// start the agent with the arguments of its run. The session then also gets
// the terminal size of the client from its first moment.
//
// A headless run (Headless or Prompt) is a command of its own beside the
// agent session: with no terminal, so that its output has no control
// sequences and its input is the input of the client.

// MaxAgentPrompt is the longest ExecRequest.Prompt in bytes.
const MaxAgentPrompt = 64 << 10

// conversationTimeout is the time for the search for a conversation in the
// guest. The guest has a shorter limit.
const conversationTimeout = 5 * time.Second

type withoutAgentKey struct{}

// WithoutAgent makes Create and Start leave out the agent session. Exec with
// ExecRequest.Agent starts it later.
func WithoutAgent(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutAgentKey{}, true)
}

// IsWithoutAgent tells if ctx comes from WithoutAgent.
func IsWithoutAgent(ctx context.Context) bool {
	v, _ := ctx.Value(withoutAgentKey{}).(bool)
	return v
}

// keepWithoutAgent gives the choice of the request context from to the
// context ctx of an operation.
func keepWithoutAgent(from, ctx context.Context) context.Context {
	if IsWithoutAgent(from) {
		return WithoutAgent(ctx)
	}
	return ctx
}

// agentRunning is the error for a request that gives arguments to an agent
// session that runs.
func agentRunning(name string) *Error {
	return &Error{Code: CodeConflict, Reason: ReasonAgentRunning,
		Message: "the agent of sandbox " + name + " runs already, so this run cannot give it arguments",
		Hint:    "Attach to the agent: sandpit attach " + name + ". Or end the agent, then try again."}
}

// checkAgentRequest checks the fields of a request with Agent.
func checkAgentRequest(req ExecRequest) *Error {
	if !req.Agent {
		if req.AgentArgs != nil || req.Resume || req.Headless || req.Prompt != "" {
			return errInvalid("", "agent_args, resume, headless and prompt need agent")
		}
		return nil
	}
	if req.AgentArgs != nil {
		if _, xerr := checkArgs(*req.AgentArgs); xerr != nil {
			return xerr
		}
	}
	if (req.Headless || req.Prompt != "") && req.TTY {
		return errInvalid("", "a headless run has no terminal")
	}
	if req.Prompt == "" {
		return nil
	}
	// The errors never have the prompt.
	switch {
	case strings.TrimSpace(req.Prompt) == "":
		return errInvalid("Give the task for the agent.", "the prompt is empty")
	case len(req.Prompt) > MaxAgentPrompt:
		return errInvalid("Put the text into a file in the workspace, and give a prompt that names the file.",
			"the prompt is longer than %d KiB", MaxAgentPrompt>>10)
	case !utf8.ValidString(req.Prompt):
		return errInvalid("", "the prompt is not UTF-8 text")
	case strings.IndexByte(req.Prompt, 0) >= 0:
		return errInvalid("", "the prompt has a NUL character")
	}
	return nil
}

// agentPlan is how a run of the agent starts.
type agentPlan struct {
	// argv is the complete command.
	argv []string
	// resumed tells that argv goes on with the last conversation.
	resumed bool
	// conversation tells that the agent has an earlier conversation.
	conversation bool
	// promptConversation tells that the only earlier conversation is one
	// that the agent opens only with a prompt.
	promptConversation bool
}

// agentSession returns the agent session of a running sandbox, and starts it
// when it does not run.
func (m *manager) agentSession(ctx context.Context, e *entry, rt *runtime, req ExecRequest) (*Exec, *Error) {
	m.noteTerminal(ctx, e)
	sb, ag := m.snapshot(e)
	own := req.AgentArgs != nil || req.Resume
	st, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
	if err != nil {
		return nil, guestCallError(sb.Name, st, err)
	}
	if st.Running && own {
		return nil, agentRunning(sb.Name)
	}
	out := &Exec{
		ID:        sb.ID + "." + guestproto.AgentExecID,
		SandboxID: sb.ID,
		TTY:       true,
		CreatedAt: sb.StartedAt,
		Agent:     true,
	}
	start := guestproto.Request{
		Op: guestproto.OpExecStart, ExecID: guestproto.AgentExecID,
		TTY: true, Stdin: true, Rows: req.Rows, Cols: req.Cols,
		Terminal: m.agentTerminal(e),
	}
	if !st.Running {
		plan, xerr := m.planAgent(ctx, e, rt, sb, ag, req)
		if xerr != nil {
			return nil, xerr
		}
		out.Started, out.Resumed, out.Conversation = true, plan.resumed, plan.conversation
		out.PromptConversation = plan.promptConversation
		if own {
			// Without its own command, the guest uses the command of its
			// boot config, as at a start of the sandbox.
			start.New, start.Argv = true, plan.argv
		}
	}
	resp, err := rt.call(ctx, start)
	if err != nil {
		if resp.Error == guestproto.ErrAgentRunning {
			return nil, agentRunning(sb.Name)
		}
		return nil, guestCallError(sb.Name, resp, err)
	}
	if out.Started {
		m.mu.Lock()
		e.agentCmd = slices.Clone(start.Argv)
		m.mu.Unlock()
	}
	m.logBook(e).resize(req.Cols, req.Rows)
	rt.wakeLog()
	out.Cmd = m.agentCommand(e)
	out.Running, out.ExitCode = resp.Running, resp.ExitCode
	return out, nil
}

// agentCommand returns the command of the agent session: the command of the
// last run with its own arguments, else the start command with the arguments
// of the sandbox.
func (m *manager) agentCommand(e *entry) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(e.agentCmd) > 0 {
		return slices.Clone(e.agentCmd)
	}
	return e.sb.agentCommand(e.ag)
}

// planAgent makes the command of a new agent session or, with
// ExecRequest.Headless or Prompt, of a headless run.
func (m *manager) planAgent(ctx context.Context, e *entry, rt *runtime, sb *Sandbox, ag agentState, req ExecRequest) (agentPlan, *Error) {
	adapter, known := sb.adapter(nil)
	headless := req.Headless || req.Prompt != ""
	command, kc := slices.Clone(ag.Command), (*guestproto.KitConfig)(nil)
	if !headless {
		// Nobody can answer the permission prompts of a headless run.
		command = sb.startCommand(ag)
	}
	if sb.Kit != nil {
		var xerr *Error
		if command, kc, xerr = m.kitCommand(e, sb, !headless); xerr != nil {
			return agentPlan{}, xerr
		}
	}
	args, given := sb.AgentArgs, []string{}
	if req.AgentArgs != nil {
		args, given = *req.AgentArgs, *req.AgentArgs
	}
	plan := agentPlan{}
	found, sure := m.findConversation(ctx, rt, sb, adapter, req.Prompt != "")
	plan.conversation = found
	if req.Resume && req.Prompt == "" && sure && !found {
		plan.promptConversation, _ = m.findConversation(ctx, rt, sb, adapter, true)
	}
	// resume tells that the agent can have a conversation to go on with.
	resume := req.Resume && (found || !sure)
	wrap := func(argv []string) []string { return kc.WorkloadCommand(argv) }

	if req.Prompt != "" {
		// Some agents read an argument that starts with "-" as an option.
		prompt := req.Prompt
		if strings.HasPrefix(prompt, "-") {
			prompt = " " + prompt
		}
		if known {
			if resume {
				if argv, ok := adapter.ResumePromptArgv(prompt); ok {
					plan.argv, plan.resumed = wrap(append(argv, given...)), true
					return plan, nil
				}
			}
			if argv, ok := adapter.PromptArgv(prompt); ok {
				plan.argv = wrap(append(argv, given...))
				return plan, nil
			}
		}
		if kc == nil {
			return plan, errInvalid("Run a command in the sandbox instead: sandpit exec "+sb.Name+" -- COMMAND",
				"the agent %s cannot run a prompt", sb.Agent)
		}
		// The guest agent runs the prompt verb of the kits, and tells when
		// the kits have none.
		if len(given) > 0 {
			return plan, errInvalid("Leave the arguments out.", "the kits of sandbox %s run a prompt with no other arguments", sb.Name)
		}
		verb := guestproto.KitVerbPrompt
		if req.Resume && kc.Sessions != nil && len(kc.Sessions.Continue) > 0 {
			verb, plan.resumed = guestproto.KitVerbContinue, true
		}
		plan.argv = []string{guestproto.KitSessionCommand, verb, prompt}
		return plan, nil
	}

	if len(command) == 0 {
		return plan, newError(CodeConflict, "", "sandbox %s has no agent command", sb.Name)
	}
	if resume && known {
		if tail, ok := adapter.ResumeArgs(ag.Command, args); ok {
			plan.argv, plan.resumed = wrap(append(command, tail...)), true
			return plan, nil
		}
	}
	if req.Resume && !headless && kc != nil && kc.Sessions != nil && kc.Sessions.Interactive != nil && kc.Sessions.Interactive.Continue != nil {
		if len(given) > 0 {
			return plan, errInvalid("Leave the arguments out.", "the kits of sandbox %s continue a conversation with no other arguments", sb.Name)
		}
		// A guest agent of an earlier version runs a verb only outside the
		// agent session.
		features, err := rt.guestFeatures(ctx)
		if err != nil {
			return plan, guestError(sb.Name, err)
		}
		if !slices.Contains(features, guestproto.FeatureAgentConversation) {
			return plan, newError(CodeUnavailable, "Stop and start the sandbox, then try again. Run: sandpit stop "+sb.Name+" && sandpit start "+sb.Name,
				"the guest agent of sandbox %s is of an earlier version and cannot continue a conversation of its kits", sb.Name)
		}
		plan.argv = []string{guestproto.KitSessionCommand, guestproto.KitSessionInteractive, guestproto.KitVerbContinue}
		plan.resumed = true
		return plan, nil
	}
	plan.argv = wrap(append(command, args...))
	return plan, nil
}

// kitCommand returns the workload command of a kit sandbox with no agent
// arguments, and the guest config of its kits. A session with a terminal
// runs the interactive launch of the kits (kit_lifecycle.go), and a run with
// no terminal runs the Entrypoint and the Cmd of the image.
func (m *manager) kitCommand(e *entry, sb *Sandbox, tty bool) ([]string, *guestproto.KitConfig, *Error) {
	m.mu.Lock()
	kr := e.kitRun
	m.mu.Unlock()
	if kr == nil {
		return nil, nil, newError(CodeConflict, "Start the sandbox again: sandpit stop "+sb.Name+", then sandpit start "+sb.Name,
			"the kits of sandbox %s do not run", sb.Name)
	}
	if kr.tr.Config.AgentBase {
		m.mu.Lock()
		defer m.mu.Unlock()
		if tty {
			return sb.startCommand(e.ag), &kr.tr.Config, nil
		}
		return slices.Clone(e.ag.Command), &kr.tr.Config, nil
	}
	tpl, err := kitTemplate(kr)
	if err != nil {
		return nil, nil, asError(err, CodeConflict)
	}
	var tail []string
	if tty {
		if tail, err = kitLifecycleTail(kr.comp); err != nil {
			return nil, nil, &Error{Code: CodeConflict, Reason: ReasonKitInvalid, Hint: kitRecreateHint(sb.Name),
				Message: "the interactive command of the kits of sandbox " + sb.Name + " is not valid"}
		}
	}
	if tail == nil {
		tail = tpl.Config.Cmd
	}
	return append(slices.Clone(tpl.Config.Entrypoint), tail...), &kr.tr.Config, nil
}

// findConversation asks the guest for an earlier conversation of the agent,
// for its session or, with prompt, for a run with a prompt.
// sure is false when nobody knows: an old guest agent, or an agent whose
// files Sandpit does not know.
func (m *manager) findConversation(ctx context.Context, rt *runtime, sb *Sandbox, adapter agents.Agent, prompt bool) (found, sure bool) {
	files := adapter.Conversations(sb.WorkFolder(), prompt)
	if sb.WorkFolder() == "" {
		// A mountless sandbox: the agent works in the home folder.
		_, home, _, _ := m.agentIdentity(sb)
		files = adapter.Conversations(home, prompt)
	}
	if len(files) == 0 {
		return false, false
	}
	cctx, cancel := context.WithTimeout(ctx, conversationTimeout)
	defer cancel()
	features, err := rt.guestFeatures(cctx)
	if err != nil || !slices.Contains(features, guestproto.FeatureAgentConversation) {
		return false, false
	}
	finds := make([]guestproto.ConversationFind, 0, len(files))
	for _, f := range files {
		finds = append(finds, guestproto.ConversationFind{
			Glob: f.Glob, Equal: f.Equal, Contains: f.Contains, Head: f.Head, After: f.After, With: f.With,
		})
	}
	resp, err := rt.call(cctx, guestproto.Request{Op: guestproto.OpAgentConversation, Find: finds})
	if err != nil {
		m.log.Info("cannot look for a conversation of the agent", "sandbox", sb.Name, "err", guestCallError(sb.Name, resp, err).Message)
		return false, false
	}
	return resp.Found, true
}
