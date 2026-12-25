package agents

import (
	"slices"
)

// The permission prompts of the agents.
//
// The start command of an agent has the permission flags of the agent, so
// that the agent works with no question: the sandbox is the boundary. A user
// can still want the questions of the agent, for one sandbox or for each
// sandbox of an agent. WithAsk makes the start command for it.
//
// Only the start command changes, because its session has a terminal. A
// prompt command (Agent.Prompt) has none, so nobody can answer a question.

// AskAdapter tells how the start command keeps the permission prompts of an
// agent. An agent with PermissionFlags and no AskAdapter keeps them when the
// start command does not have the flags.
type AskAdapter struct {
	// None tells that the agent has no permission prompts.
	None bool
	// Flags go into the start command in the place of the permission flags.
	Flags []string
	// Env are variables of the start command, each as "NAME=value". Unset
	// are the names of variables that the start command does not get. They
	// win over the environment of the sandbox.
	Env, Unset []string
}

// clone returns a deep copy of a.
func (a *AskAdapter) clone() *AskAdapter {
	if a == nil {
		return nil
	}
	c := *a
	c.Flags, c.Env, c.Unset = slices.Clone(a.Flags), slices.Clone(a.Env), slices.Clone(a.Unset)
	return &c
}

// CanAsk tells if the agent has permission prompts that the start command
// can keep.
func (a Agent) CanAsk() bool {
	if a.Ask != nil {
		return !a.Ask.None
	}
	return len(a.PermissionFlags) > 0
}

// WithAsk returns a copy of a whose start command keeps the permission
// prompts of the agent. It returns a with no change when the agent has no
// such prompts (see CanAsk).
func (a Agent) WithAsk() Agent {
	a = a.clone()
	if !a.CanAsk() {
		return a
	}
	var ask AskAdapter
	if a.Ask != nil {
		ask = *a.Ask
	}
	if len(a.PermissionFlags) > 0 {
		a.Command = ReplaceFlags(a.Command, a.PermissionFlags, ask.Flags)
	}
	if len(ask.Env) > 0 || len(ask.Unset) > 0 {
		env := []string{"env"}
		for _, name := range ask.Unset {
			env = append(env, "-u", name)
		}
		a.Command = slices.Concat(env, ask.Env, a.Command)
	}
	return a
}

// opencodeAsk is the value of OPENCODE_PERMISSION: OpenCode reads and
// searches files with no question, and asks before each other tool. The
// variable wins over the managed configuration of the template, which allows
// all tools.
const opencodeAsk = `{"*":"ask","read":"allow","glob":"allow","grep":"allow","list":"allow","lsp":"allow","todowrite":"allow","question":"allow"}`
