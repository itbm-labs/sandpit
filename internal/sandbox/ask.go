package sandbox

import (
	"slices"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
)

// The permission prompts of an agent.
//
// An agent works with no question in a sandbox, because its start command has
// the permission flags of the agent. Sandbox.Ask keeps the questions of the
// agent in its agent session (agents.Agent.WithAsk). The request of a create
// or the setting agent_ask gives it. A create that uses a stopped sandbox can
// change it. A command with a prompt and no terminal does not ask, because
// nobody can answer.

// planAsk returns the value of Sandbox.Ask for a new sandbox. kit tells that
// the sandbox has kits: its command then comes from the workload kit.
func planAsk(ag agents.Agent, kit bool, req *bool, s config.Settings) (bool, *Error) {
	if req == nil {
		ask, _ := s.AskFor(ag.Name)
		return ask && !kit && ag.CanAsk(), nil
	}
	if !*req {
		return false, nil
	}
	return true, checkAsk(ag, kit)
}

// checkAsk refuses the permission prompts of an agent that has none.
func checkAsk(ag agents.Agent, kit bool) *Error {
	switch {
	case kit:
		return errInvalid("Remove --ask. Give the agent another command in the kit.", "the start command comes from the workload kit, so Sandpit cannot turn on the permission prompts of the agent")
	case !ag.CanAsk():
		return errInvalid("Remove --ask.", "the agent %s has no permission prompts that Sandpit can turn on", ag.Name)
	}
	return nil
}

// reuseAsk applies Ask of a create request to a sandbox that exists. The
// caller holds the operation lock of e.
func (m *manager) reuseAsk(e *entry, req *bool) *Error {
	sb, _ := m.snapshot(e)
	if req == nil || *req == sb.Ask {
		return nil
	}
	if *req {
		ag, ok := sb.adapter(nil)
		if !ok {
			return nil
		}
		if xerr := checkAsk(ag, sb.Kit != nil); xerr != nil {
			return xerr
		}
	}
	if sb.State == StateRunning {
		state := "asks for no permission"
		if sb.Ask {
			state = "asks for permissions"
		}
		return newError(CodeConflict, "Stop the sandbox with: sandpit stop "+sb.Name+". Then try again.",
			"the agent of sandbox %s runs and %s, and the change needs a new start", sb.Name, state)
	}
	m.update(e, func(s *Sandbox) { s.Ask = *req })
	return nil
}

// startCommand returns the command of the agent session with no arguments of
// the user.
func (sb *Sandbox) startCommand(ag agentState) []string {
	cmd := ag.Command
	if sb.Ask {
		if a, ok := sb.adapter(nil); ok {
			// The labels of the template can give another command.
			a.Command = cmd
			cmd = a.WithAsk().Command
		}
	}
	return slices.Clone(cmd)
}

// agentCommand returns the command of the agent session.
func (sb *Sandbox) agentCommand(ag agentState) []string {
	return append(sb.startCommand(ag), sb.AgentArgs...)
}
