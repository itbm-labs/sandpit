package server

import (
	"context"
	"net/http"

	"github.com/itbm/sandpit/internal/events"
	"github.com/itbm/sandpit/pkg/api"
)

// The API tokens, the principal of a request and its scope. Remote host
// access is not available yet: each token endpoint answers 501
// not_implemented. Each request has the admin scope, and the
// authorisation and redaction hooks change nothing.

// TokenStore holds the API tokens (Options.Tokens).
type TokenStore interface{}

// principalKey is the context key of the principal of a request.
type principalKey struct{}

// principal is the caller of a request.
type principal struct {
	// scope is read, run or admin.
	scope string
}

// scopeOf returns the scope of the principal of r: read, run or admin. A
// request with no principal in its context has the admin scope, as a
// local request with no token.
func scopeOf(r *http.Request) string {
	if p, ok := r.Context().Value(principalKey{}).(principal); ok && p.scope != "" {
		return p.scope
	}
	return string(api.TokenScopeAdmin)
}

// withPrincipalScope returns a copy of ctx with a principal that has
// scope. Tests use it to make a request with a token scope.
func withPrincipalScope(ctx context.Context, scope string) context.Context {
	return context.WithValue(ctx, principalKey{}, principal{scope: scope})
}

// rootsAllow tells if the principal of r can use the host path. A token
// can limit the host folders of a request. With no token limit, it
// returns true.
func rootsAllow(_ *http.Request, _ string) bool {
	return true
}

// ListTokens implements api.ServerInterface.
func (s *server) ListTokens(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Remote host access", 4))
}

// CreateToken implements api.ServerInterface.
func (s *server) CreateToken(w http.ResponseWriter, r *http.Request, _ api.CreateTokenParams) {
	s.writeError(w, r, phaseError("Remote host access", 4))
}

// DeleteToken implements api.ServerInterface.
func (s *server) DeleteToken(w http.ResponseWriter, r *http.Request, _ string) {
	s.writeError(w, r, phaseError("Remote host access", 4))
}

// authorizeCreate checks the parts of a create request that need more
// than the scope of the operation, for example host folders. CreateSandbox
// calls it before the kits. It returns nil when the request can go on.
func (s *server) authorizeCreate(_ *http.Request, _ *api.SandboxCreate) *apiError {
	traceHook("authorizeCreate")
	return nil
}

// authorizePublish checks the host address of a port publish.
// PublishPort calls it. It returns nil when the request can go on.
func (s *server) authorizePublish(_ *http.Request, _ *api.Port) *apiError {
	traceHook("authorizePublish")
	return nil
}

// authorizePull checks the reference of a template pull. PullTemplate
// calls it. It returns nil when the request can go on.
func (s *server) authorizePull(_ *http.Request, _ string) *apiError {
	traceHook("authorizePull")
	return nil
}

// redactEvent removes the parts of an event that the principal of r must
// not see. It returns false when the event must not be sent. GetEvents
// calls it for each event. The event is a copy, but its data is shared
// with the other streams and the replay buffer of the bus: replace
// e.Data with a new value, and do not change the value that it points
// to.
func (s *server) redactEvent(_ *http.Request, _ *events.Event) bool {
	traceHook("redactEvent")
	return true
}

// redactApproval removes the parts of an approval that the principal of
// r must not see. ListApprovals calls it for each approval.
func (s *server) redactApproval(_ *http.Request, _ *api.Approval) {
	traceHook("redactApproval")
}

// redactOperation removes the parts of an operation that the principal
// of r must not see. GetOperation calls it.
func (s *server) redactOperation(_ *http.Request, _ *api.Operation) {
	traceHook("redactOperation")
}

// fillSystemInfoRemote sets the daemon ID and the client access of the
// system information. GetSystemInfo calls it. It changes nothing yet.
func (s *server) fillSystemInfoRemote(_ *api.SystemInfo, _ *http.Request) {
	traceHook("fillSystemInfoRemote")
}
