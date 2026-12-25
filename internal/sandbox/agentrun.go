package sandbox

import "context"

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
