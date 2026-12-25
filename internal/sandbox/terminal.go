package sandbox

import (
	"context"
	"maps"
)

type terminalKey struct{}

// WithTerminal gives the variables of the terminal of the client (see package
// termenv) to Create, Start, Recreate and Exec. An empty map that is not nil
// tells that the terminal has none of them, and nil tells nothing.
func WithTerminal(ctx context.Context, env map[string]string) context.Context {
	if env == nil {
		return ctx
	}
	return context.WithValue(ctx, terminalKey{}, maps.Clone(env))
}

// TerminalOf returns the variables of WithTerminal, or nil.
func TerminalOf(ctx context.Context) map[string]string {
	env, _ := ctx.Value(terminalKey{}).(map[string]string)
	return env
}

// noteTerminal keeps the terminal of the client of ctx for the agent session
// of e: the guest starts the agent at boot, before a client attaches. A client
// that says nothing about its terminal changes nothing, so that a start by a
// script or by the daemon itself (template save) keeps the colours. A client
// whose terminal has no variables replaces those of an earlier terminal: a
// program would use functions that this terminal does not have.
func (m *manager) noteTerminal(ctx context.Context, e *entry) {
	env := TerminalOf(ctx)
	if env == nil {
		return
	}
	m.mu.Lock()
	e.terminal = env
	m.mu.Unlock()
}

// agentTerminal returns the terminal of the last client that gave one, or
// nil. It is not in the state file: after a restart of the daemon, the guest
// uses the terminal of its boot config.
func (m *manager) agentTerminal(e *entry) map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(e.terminal)
}
