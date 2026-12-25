package mcpserve

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tool agent_run: it runs the agent of a sandbox with one prompt.
//
// The command is the prompt command that the daemon has for the agent (see
// agents.Agent.Prompt and the key prompt of an agent file), for example
// "claude --dangerously-skip-permissions -p PROMPT". It runs with no shell and with no terminal, so the prompt is
// one argument. It runs like a command of sandbox_exec: in the sandbox,
// as the agent user, in the working folder of the sandbox, with the same
// limits. By default it runs in the background.
//
// A sandbox with kits whose agent has no prompt command runs the prompt
// verb of the kits instead: "sandpit-session prompt PROMPT" (the session
// capabilities agent-sessions@1 and @2, internal/sandbox/kit_sessions.go).
// The guest agent refuses it when the kits declare no prompt verb.

// Limits of agent_run.
const (
	maxPrompt           = 64 << 10
	defaultAgentTimeout = 1800 * time.Second
)

func init() {
	register("agent_run", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "agent_run",
			Description: "Run the agent of a running sandbox, for example Claude Code or Codex, with one prompt and with no terminal. " +
				"The agent works in the sandbox with all its tools, in the workspace of the sandbox, and the network policy of the sandbox applies. " +
				"By default the call returns an exec_id at once: use exec_output to read the output of the agent and exec_kill to stop it. " +
				"With background false, the call waits for the end and returns the output as sandbox_exec does. " +
				"For a sandbox with kits, the call runs the prompt verb of the kits when the agent has no prompt command. " +
				"The prompt must not start with \"-\". The shell agent has no prompt mode: use sandbox_exec for it.",
			Annotations: changes("Run the agent", true, false),
		}, s.agentRun)
	})
}

type agentRunIn struct {
	Name       string `json:"name" jsonschema:"The name or the ID of a running sandbox."`
	Prompt     string `json:"prompt" jsonschema:"The task for the agent, at most 64 KiB. It must not start with \"-\"."`
	TimeoutS   int    `json:"timeout_s,omitempty" jsonschema:"The time limit in seconds, from 1 to 3600. The default is 1800."`
	MaxOutput  int    `json:"max_output,omitempty" jsonschema:"The largest number of bytes kept of each output stream, from 1024 to 1048576. The default is 65536."`
	Background *bool  `json:"background,omitempty" jsonschema:"Return an exec_id at once and run the agent in the background. The default is true. At most 16 background commands are kept."`
}

func (s *Server) agentRun(ctx context.Context, in agentRunIn) (execOut, error) {
	spec, err := agentSpecOf(in)
	if err != nil {
		return execOut{}, err
	}
	sb, err := s.c.GetSandbox(ctx, in.Name)
	if err != nil {
		return execOut{}, err
	}
	agent := cleanText(sb.Agent, 64)
	a, known, err := s.agentOf(ctx, sb.Agent)
	if err != nil {
		return execOut{}, err
	}
	argv, ok := a.PromptArgv(in.Prompt)
	switch {
	case ok:
	case sb.Kit != nil:
		// The prompt verb of the session capabilities of the kits. The
		// guest agent puts the prompt in the command of the kits.
		argv = []string{guestproto.KitSessionCommand, guestproto.KitVerbPrompt, in.Prompt}
	case !known:
		return execOut{}, toolError("the sandbox runs the agent %q, and Sandpit has no prompt command for it: use sandbox_exec", agent)
	default:
		return execOut{}, toolError("the agent %s has no prompt mode: use sandbox_exec to run a command in the sandbox", agent)
	}
	// Use the ID, so that the command runs in this sandbox also when a
	// new sandbox gets its name.
	if sb.Id != "" {
		spec.sandbox = sb.Id
	}
	spec.argv = argv
	return s.runExec(ctx, spec)
}

// agentOf returns the agent of a sandbox, with its command for one prompt.
// The daemon knows the agent files of the user, which can also change a
// built-in agent. For an older daemon, and for an agent file that is gone,
// the built-in agent gives the command. known is false when there is none.
func (s *Server) agentOf(ctx context.Context, name string) (a agents.Agent, known bool, err error) {
	info, err := s.c.Agent(ctx, name)
	var e *client.Error
	switch {
	case err == nil && info.Error != nil:
		return a, false, toolError("%s", cleanText(*info.Error, maxErrorText))
	case err == nil:
		return agents.Agent{Name: name, Prompt: deref(info.Prompt)}, true, nil
	case errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented):
		a, known = agents.Lookup(name)
		return a, known, nil
	}
	return a, false, err
}

// agentSpecOf checks the arguments of agent_run. The caller sets the
// command.
func agentSpecOf(in agentRunIn) (execSpec, error) {
	spec := execSpec{
		sandbox:    in.Name,
		timeout:    defaultAgentTimeout,
		maxOutput:  defaultMaxOutput,
		background: in.Background == nil || *in.Background,
	}
	if err := checkName(in.Name); err != nil {
		return spec, err
	}
	if err := checkPrompt(in.Prompt); err != nil {
		return spec, err
	}
	switch {
	case in.TimeoutS < 0 || in.TimeoutS > int(maxTimeout/time.Second):
		return spec, toolError("timeout_s must be from 1 to %d", int(maxTimeout/time.Second))
	case in.TimeoutS > 0:
		spec.timeout = time.Duration(in.TimeoutS) * time.Second
	}
	switch {
	case in.MaxOutput == 0:
	case in.MaxOutput < 1024 || in.MaxOutput > maxMaxOutput:
		return spec, toolError("max_output must be from 1024 to %d", maxMaxOutput)
	default:
		spec.maxOutput = in.MaxOutput
	}
	return spec, nil
}

// checkPrompt checks the prompt of agent_run. The error never has the
// prompt.
func checkPrompt(p string) error {
	switch {
	case strings.TrimSpace(p) == "":
		return toolError("prompt is required: give the task for the agent")
	case len(p) > maxPrompt:
		return toolError("prompt is longer than %d bytes", maxPrompt)
	case !utf8.ValidString(p):
		return toolError("prompt is not valid UTF-8 text")
	case strings.IndexByte(p, 0) >= 0:
		return toolError("prompt has a NUL character")
	case strings.HasPrefix(p, "-"):
		// The agent can read an argument that starts with "-" as an
		// option.
		return toolError("prompt must not start with \"-\": start it with another character")
	}
	return nil
}
