package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/mcpgw"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The OAuth logins of remote MCP servers on the host.
//
// POST /v1/mcp/servers/{scope}/{name}/login starts the login of a remote
// server with auth.oauth (Options.MCPLogins) in a host operation of the
// sandbox manager. The kind of the operation is mcp.login, its target is
// "<scope>/<name>", and its ID is the ID of the login. The definition must
// be approved, because the login connects the host to the server. The
// handler waits until the login is ready: the discovery and the client
// registration are done, and a browser login listens on its loopback port.
// Then it answers 202 with the operation. Its login field has the
// authorize URL, which the client opens on the host. A login that cannot
// start answers with its error, and its operation fails with the same
// error.
//
// The operation ends with the login. It succeeds when the tokens are in
// the secret store. It fails when the login fails or its time ends.
// DELETE /v1/operations/{id} cancels it. POST /v1/operations/{id}/code
// gives the answer of a manual login: the address that the browser shows
// after the login (submitMCPLoginCode).
//
// DELETE /v1/mcp/servers/{scope}/{name}/login removes the tokens and the
// client registration of the server. A server with no login also gives
// 204.
//
// An MCP login publishes no oauth.login event, because these events are
// for the credential services. No answer, log line or error has a token,
// a code, a PKCE verifier or a state value. Only the answers of the
// operation show the authorize URL, which has the state value.

// MCPLoginService runs the OAuth logins of MCP servers
// (Options.MCPLogins). *mcpgw.Service satisfies it.
type MCPLoginService interface {
	// LoginServer returns the definition of a server, checked for a
	// login.
	LoginServer(scope, name string) (mcpdef.Server, error)
	// StartLogin starts the login of a server. The login runs until ctx
	// ends, and the channel gets its result.
	StartLogin(ctx context.Context, scope, name string, method oauth.LoginMethod, id string) (*oauth.HostLogin, <-chan oauth.LoginResult, error)
	// SubmitLoginCode gives the answer of a manual login.
	SubmitLoginCode(id, code string) error
	// DeleteLogin removes the tokens of a server.
	DeleteLogin(ctx context.Context, scope, name string) error
}

var _ MCPLoginService = (*mcpgw.Service)(nil)

// mcpLogins returns the MCP logins, or writes 503 when the daemon has no
// MCP gateway.
func (s *server) mcpLogins(w http.ResponseWriter, r *http.Request) (MCPLoginService, bool) {
	if s.opts.MCPLogins == nil {
		s.writeError(w, r, unavailable("the MCP gateway of the daemon is not available").
			withHint("Look for the cause in the daemon log (sandpit daemon logs). Correct or remove the MCP server file, then restart the daemon."))
		return nil, false
	}
	return s.opts.MCPLogins, true
}

// mcpCommand returns a CLI command for a server: "sandpit mcp VERB NAME",
// with --sandbox for a sandbox scope.
func mcpCommand(verb, scope, name string) string {
	cmd := "sandpit mcp " + verb + " " + name
	if norm, err := mcpdef.NormaliseScope(scope); err == nil {
		scope = norm
	}
	if scope != "" && scope != mcpdef.ScopeGlobal {
		cmd += " --sandbox " + scope
	}
	return cmd
}

// mcpLoginError maps an error of a login request to an API error.
func mcpLoginError(err error, scope, name string) error {
	var fe *mcpgw.FileError
	switch {
	case errors.Is(err, mcpgw.ErrOAuthUnavailable):
		return unavailable("%s", err.Error())
	case errors.Is(err, mcpgw.ErrNotApproved):
		return conflict("%s", err.Error()).withHint("Approve the server first: " + mcpCommand("approve", scope, name))
	case errors.Is(err, mcpdef.ErrNotFound), errors.Is(err, mcpdef.ErrInvalid), errors.Is(err, mcpdef.ErrLimit), errors.As(err, &fe):
		return mcpError(err)
	}
	return unavailable("%s", err.Error())
}

// StartMcpLogin implements api.ServerInterface.
func (s *server) StartMcpLogin(w http.ResponseWriter, r *http.Request, scope api.McpScope, name api.McpName, _ api.StartMcpLoginParams) {
	mgr, ok := s.manager(w, r)
	if !ok {
		return
	}
	svc, ok := s.mcpLogins(w, r)
	if !ok {
		return
	}
	var body api.McpLoginRequest
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	var method oauth.LoginMethod
	switch body.Method {
	case api.McpLoginRequestMethodBrowser:
		method = oauth.LoginBrowser
	case api.McpLoginRequestMethodManual:
		method = oauth.LoginManual
	default:
		s.writeError(w, r, invalid("unknown login method: use browser or manual"))
		return
	}
	srv, err := svc.LoginServer(scope, name)
	if err != nil {
		s.writeError(w, r, mcpLoginError(err, scope, name))
		return
	}
	ready := make(chan error, 1)
	op, err := mgr.RunHostOp(sandbox.OpMCPLogin, srv.Key(), func(ctx context.Context, op *sandbox.Operation) error {
		return s.runMCPLogin(ctx, mgr, svc, op.ID, srv.Scope, srv.Name, method, ready)
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// The work of the operation always sends one value on ready. The
	// handler waits also when the client goes away. Then the idempotency
	// cache keeps the answer, and a repeated request with the same
	// Idempotency-Key gets this operation: it does not start a new login,
	// which would replace this one.
	if err := <-ready; err != nil {
		s.writeError(w, r, err)
		return
	}
	if cur, err := mgr.Operation(op.ID); err == nil {
		op = cur
	}
	writeJSON(w, http.StatusAccepted, s.apiOperation(op))
}

// runMCPLogin is the work of the operation of an MCP login. It starts the
// login, tells the handler on ready when the login is ready or cannot
// start, and waits for the end of the login.
func (s *server) runMCPLogin(ctx context.Context, mgr sandboxManager, svc MCPLoginService, id, scope, name string, method oauth.LoginMethod, ready chan<- error) error {
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	info, results, err := svc.StartLogin(lctx, scope, name, method, id)
	if err != nil {
		var xerr *sandbox.Error
		if ctx.Err() != nil {
			// A cancel, or the end of the daemon.
			xerr = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the operation was cancelled"}
		} else {
			xerr = mcpLoginStartError(err, scope, name)
		}
		ready <- xerr
		return xerr
	}
	if err := mgr.SetOperationLogin(id, info); err != nil {
		stop()
		<-results
		ready <- err
		return err
	}
	ready <- nil
	if res := <-results; res.Err != nil {
		return mcpLoginEndError(res.Err, scope, name)
	}
	return nil
}

// mcpLoginStartError maps an error of MCPLoginService.StartLogin to the
// error of the operation. The error texts of the MCP logins have no
// secret.
func mcpLoginStartError(err error, scope, name string) *sandbox.Error {
	msg := err.Error()
	switch {
	case errors.Is(err, mcpgw.ErrOAuthUnavailable):
		return &sandbox.Error{Code: sandbox.CodeUnavailable, Message: msg}
	case errors.Is(err, mcpdef.ErrNotFound):
		return &sandbox.Error{Code: sandbox.CodeNotFound, Message: msg}
	case errors.Is(err, mcpgw.ErrNotApproved):
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: msg, Hint: "Approve the server first: " + mcpCommand("approve", scope, name)}
	case errors.Is(err, mcpdef.ErrInvalid), errors.Is(err, oauth.ErrMethodNotSupported):
		return &sandbox.Error{Code: sandbox.CodeInvalid, Message: msg}
	case errors.Is(err, oauth.ErrPortInUse):
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: msg,
			Hint: "Stop the program that uses the port, or use the manual login method."}
	case errors.Is(err, oauth.ErrTooManyHostLogins):
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: msg}
	}
	return &sandbox.Error{Code: sandbox.CodeUnavailable, Message: msg,
		Hint: "Check the URL of the server and the network settings of the daemon, then try again: " + mcpCommand("login", scope, name)}
}

// mcpLoginEndError maps the error of the result of an MCP login to the
// error of the operation.
func mcpLoginEndError(err error, scope, name string) *sandbox.Error {
	msg := err.Error()
	again := "Start the login again: " + mcpCommand("login", scope, name)
	switch {
	case errors.Is(err, oauth.ErrLoginCancelled):
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: msg}
	case errors.Is(err, oauth.ErrLoginTimeout):
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: msg, Hint: again}
	}
	return &sandbox.Error{Code: sandbox.CodeUnavailable, Message: msg, Hint: again}
}

// submitMCPLoginCode gives the answer of a manual MCP login.
// SubmitOperationCode calls it for an operation of the kind mcp.login. The
// code never goes to a log, an event or an answer.
func (s *server) submitMCPLoginCode(w http.ResponseWriter, r *http.Request, mgr sandboxManager, op *sandbox.Operation, code string) {
	svc, ok := s.mcpLogins(w, r)
	if !ok {
		return
	}
	scope, name := "", "NAME"
	if op.Login != nil {
		scope, name = op.Login.Scope, op.Login.Service
	}
	switch {
	case !op.FinishedAt.IsZero():
		s.writeError(w, r, conflict("the login of operation %s has ended", op.ID).
			withHint("Start the login again: "+mcpCommand("login", scope, name)))
		return
	case op.Login == nil:
		s.writeError(w, r, conflict("the login of operation %s is not ready", op.ID).withHint("Try again in a moment."))
		return
	case op.Login.Method != oauth.LoginManual:
		s.writeError(w, r, conflict("the login of operation %s uses the method %s, so it does not take a code", op.ID, op.Login.Method))
		return
	}
	switch err := svc.SubmitLoginCode(op.ID, code); {
	case err == nil:
	case errors.Is(err, oauth.ErrHostLoginNotFound), errors.Is(err, oauth.ErrNoCodeWanted):
		s.writeError(w, r, conflict("%s", err.Error()))
		return
	case errors.Is(err, oauth.ErrManualCode), errors.Is(err, oauth.ErrStateMismatch):
		s.writeError(w, r, invalid("%s", err.Error()))
		return
	default:
		s.writeError(w, r, mcpLoginError(err, scope, name))
		return
	}
	if cur, err := mgr.Operation(op.ID); err == nil {
		op = cur
	}
	writeJSON(w, http.StatusOK, s.apiOperation(op))
}

// DeleteMcpLogin implements api.ServerInterface.
func (s *server) DeleteMcpLogin(w http.ResponseWriter, r *http.Request, scope api.McpScope, name api.McpName) {
	svc, ok := s.mcpLogins(w, r)
	if !ok {
		return
	}
	if err := svc.DeleteLogin(r.Context(), scope, name); err != nil {
		s.writeError(w, r, mcpLoginError(err, scope, name))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
