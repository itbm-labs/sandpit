package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// OAuth logins on the host.
//
// POST /v1/secrets/{scope}/{name}/login starts an OAuth login of the
// oauth.Manager (Options.OAuth) in a host operation of the sandbox manager.
// The kind of the operation is secret.login, its target is
// "<scope>/<name>", and its ID is the ID of the login. The handler waits
// until the login is ready: the loopback listener of a browser login, or
// the user code of a device login. Then it answers 202 with the
// operation, whose login field tells the client what to do. A login that
// cannot start answers with its error, and its operation fails with the
// same error.
//
// The operation ends with the login:
//
//   - When the login completes, the operation succeeds, and its login
//     shows the account. The daemon then sends the new agent files to the
//     sandboxes that use the login (sandbox.Manager.PushOAuthFiles). A
//     push that fails goes to the log only: the sandbox gets the files at
//     its next start.
//   - When the login fails or its time ends, the operation fails.
//   - DELETE /v1/operations/{id} cancels the context of the operation,
//     and so the login. The operation then fails with the code conflict.
//
// POST /v1/operations/{id}/code gives the code of a manual login. Only a
// login with the method manual that waits for a code takes it. Any other
// operation gives 409 conflict. The code exchange runs after the answer,
// so the answer shows the operation while it still runs.
//
// Each login that starts publishes oauth.login events with the origin
// host: started, then succeeded, failed or cancelled. No answer, log line,
// event or error has a token, an authorisation code, a PKCE verifier or a
// state value. The authorize URL has the state value, because the user
// must open it: only the answers of the operation show it.
//
// DELETE /v1/secrets/{scope}/{name} of a service with an OAuth provider
// removes the secret with oauth.Manager.RemoveRecord. That also revokes an
// OAuth record at the provider (best effort, openai only).

// pushTimeout limits the push of the agent files after a login.
const pushTimeout = 2 * time.Minute

// errLoginsOff is the error of the login endpoints when the daemon has no
// OAuth manager.
func errLoginsOff() *apiError {
	return unavailable("OAuth logins are not available: the daemon has no OAuth manager")
}

// loginService checks that name is an available built-in service with an
// OAuth login.
func loginService(name string) error {
	svc, ok := credentials.LookupService(name)
	switch {
	case !ok:
		return invalid("%s is not a built-in credential service, so it has no OAuth login", name).
			withHint("List the services and their login methods with: sandpit services")
	case !svc.Available():
		return unavailableFeature("The " + name + " credential service")
	case svc.OAuth == "":
		return invalid("the service %s has no OAuth login", name).
			withHint("Set an API key with: sandpit secret set " + name)
	}
	return nil
}

// StartSecretLogin implements api.ServerInterface.
func (s *server) StartSecretLogin(w http.ResponseWriter, r *http.Request, scope, name string, _ api.StartSecretLoginParams) {
	mgr, ok := s.manager(w, r)
	if !ok {
		return
	}
	if s.logins == nil {
		s.writeError(w, r, errLoginsOff())
		return
	}
	var body api.SecretLoginRequest
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	method, err := oauth.ParseLoginMethod(string(body.Method))
	if err != nil {
		s.writeError(w, r, invalid("%s", err.Error()))
		return
	}
	if err := loginService(name); err != nil {
		s.writeError(w, r, err)
		return
	}
	sc, err := s.secretScope(r, scope, true)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// The ID of the sandbox of the scope: a new sandbox with the same name
	// must not get the record of the login.
	var sandboxID string
	if sc != secrets.ScopeGlobal {
		sb, err := mgr.Lookup(sc)
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		sandboxID = sb.ID
	}
	ready := make(chan error, 1)
	op, err := mgr.RunHostOp(sandbox.OpSecretLogin, sc+"/"+name, func(ctx context.Context, op *sandbox.Operation) error {
		return s.runLogin(ctx, mgr, op.ID, sc, sandboxID, name, method, ready)
	})
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	// The wait is short: the work of the operation always sends one value
	// on ready, when the listener or the device code is ready or when the
	// start fails. The handler waits also when the client goes away, and
	// writes the answer. Then the idempotency cache keeps the answer, and
	// a repeated request with the same Idempotency-Key gets this
	// operation. It does not start a new login, which would replace this
	// one.
	if err := <-ready; err != nil {
		s.writeError(w, r, err)
		return
	}
	if cur, err := mgr.Operation(op.ID); err == nil {
		op = cur
	}
	writeJSON(w, http.StatusAccepted, s.apiOperation(op))
}

// runLogin is the work of the operation of a login. It starts the login,
// tells the handler on ready when the login is ready or cannot start, and
// waits for the end of the login. sandboxID is the ID of the sandbox of
// the scope, or "" for the global scope.
func (s *server) runLogin(ctx context.Context, mgr sandboxManager, id, scope, sandboxID, service string, method oauth.LoginMethod, ready chan<- error) error {
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	info, results, err := s.logins.StartHostLoginWith(lctx, scope, service, method, oauth.HostLoginOptions{ID: id})
	if err != nil {
		var xerr *sandbox.Error
		if ctx.Err() != nil {
			// A cancel, or the end of the daemon.
			xerr = &sandbox.Error{Code: sandbox.CodeConflict, Message: "the operation was cancelled"}
		} else {
			xerr = loginStartError(err, service)
		}
		ready <- xerr
		return xerr
	}
	// A remove of the sandbox while the login got ready did not see the
	// login, so it did not cancel it. Look again now that the remove can
	// see the login.
	if sandboxID != "" {
		if sb, lerr := mgr.Lookup(sandboxID); lerr != nil || sb.Name != scope || sb.State == sandbox.StateRemoving {
			stop()
			<-results
			xerr := &sandbox.Error{Code: sandbox.CodeNotFound, Message: "sandbox " + scope + " was removed while the login started"}
			ready <- xerr
			return xerr
		}
	}
	if err := mgr.SetOperationLogin(id, info); err != nil {
		stop()
		<-results
		ready <- err
		return err
	}
	s.publishLogin(id, scope, service, events.OAuthLoginStarted, "", "")
	ready <- nil

	res := <-results
	if res.Err != nil {
		state := events.OAuthLoginFailed
		if errors.Is(res.Err, oauth.ErrLoginCancelled) {
			state = events.OAuthLoginCancelled
		}
		xerr := loginEndError(res.Err, service)
		s.publishLogin(id, scope, service, state, xerr.Message, "")
		return xerr
	}
	done := *info
	done.AccountEmail = res.Account.Email
	if err := mgr.SetOperationLogin(id, &done); err != nil {
		s.log.Warn("cannot show the account of a login on the host", "op", id, "error", err)
	}
	s.publishLogin(id, scope, service, events.OAuthLoginSucceeded, "", res.Account.Email)

	// The sandboxes that use the login get the new agent files. The login
	// is saved, so a cancel from now on does not stop the push.
	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pushTimeout)
	defer cancel()
	if err := mgr.PushOAuthFiles(pctx, scope, service); err != nil {
		s.log.Warn("some sandboxes did not get the agent files of the login; they get them at their next start",
			"op", id, "scope", scope, "service", service, "error", err)
	}
	return nil
}

// publishLogin publishes an oauth.login event of a login on the host.
func (s *server) publishLogin(id, scope, service, state, errText, email string) {
	sb := ""
	if scope != secrets.ScopeGlobal {
		sb = scope
	}
	s.opts.Bus.Publish(events.Event{
		Type:    events.TypeOAuthLogin,
		Sandbox: sb,
		Data: events.OAuthLogin{
			ID:           id,
			Origin:       events.OAuthOriginHost,
			Scope:        scope,
			Service:      service,
			State:        state,
			Error:        errText,
			AccountEmail: email,
		},
	})
}

// loginStartError maps an error of oauth.Manager.StartHostLoginWith to the
// error of the operation. The error texts of package oauth have no secret.
func loginStartError(err error, service string) *sandbox.Error {
	msg := err.Error()
	switch {
	case errors.Is(err, oauth.ErrNoOAuthLogin), errors.Is(err, oauth.ErrMethodNotSupported), errors.Is(err, oauth.ErrLoginMethod):
		return &sandbox.Error{Code: sandbox.CodeInvalid, Message: msg,
			Hint: "List the services and their login methods with: sandpit services"}
	case errors.Is(err, oauth.ErrPortInUse):
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: msg,
			Hint: "Stop the program that uses the port, or use another login method, for example: sandpit secret login " + service + " --method manual"}
	case errors.Is(err, oauth.ErrTooManyHostLogins):
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: msg}
	}
	return &sandbox.Error{Code: sandbox.CodeUnavailable, Message: msg, Hint: "Try again: sandpit secret login " + service}
}

// loginEndError maps the error of the result of a login to the error of
// the operation.
func loginEndError(err error, service string) *sandbox.Error {
	msg := err.Error()
	switch {
	case errors.Is(err, oauth.ErrLoginCancelled):
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: msg}
	case errors.Is(err, oauth.ErrLoginTimeout):
		return &sandbox.Error{Code: sandbox.CodeConflict, Message: msg, Hint: "Start the login again: sandpit secret login " + service}
	}
	return &sandbox.Error{Code: sandbox.CodeUnavailable, Message: msg, Hint: "Start the login again: sandpit secret login " + service}
}

// SubmitOperationCode implements api.ServerInterface. The code never goes
// to a log, an event or an answer.
func (s *server) SubmitOperationCode(w http.ResponseWriter, r *http.Request, id string, _ api.SubmitOperationCodeParams) {
	mgr, ok := s.manager(w, r)
	if !ok {
		return
	}
	if s.logins == nil && s.opts.MCPLogins == nil {
		s.writeError(w, r, errLoginsOff())
		return
	}
	var body api.LoginCode
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	if body.Code == "" || len(body.Code) > oauth.MaxManualCode {
		s.writeError(w, r, invalid("the code must have 1 to %d bytes", oauth.MaxManualCode))
		return
	}
	op, err := mgr.Operation(id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if op.Kind == sandbox.OpMCPLogin {
		s.submitMCPLoginCode(w, r, mgr, op, body.Code)
		return
	}
	if s.logins == nil {
		s.writeError(w, r, errLoginsOff())
		return
	}
	service := "SERVICE"
	if op.Login != nil {
		service = op.Login.Service
	}
	switch {
	case op.Kind != sandbox.OpSecretLogin:
		s.writeError(w, r, conflict("operation %s is not an OAuth login, so it does not take a code", op.ID))
		return
	case !op.FinishedAt.IsZero():
		s.writeError(w, r, conflict("the login of operation %s has ended", op.ID).
			withHint("Start the login again: sandpit secret login "+service))
		return
	case op.Login == nil:
		s.writeError(w, r, conflict("the login of operation %s is not ready", op.ID).withHint("Try again in a moment."))
		return
	case op.Login.Method != oauth.LoginManual:
		s.writeError(w, r, conflict("the login of operation %s uses the method %s, so it does not take a code", op.ID, op.Login.Method))
		return
	}
	switch err := s.logins.SubmitCode(op.ID, body.Code); {
	case err == nil:
	case errors.Is(err, oauth.ErrHostLoginNotFound), errors.Is(err, oauth.ErrNoCodeWanted):
		s.writeError(w, r, conflict("%s", err.Error()))
		return
	case errors.Is(err, oauth.ErrManualCode), errors.Is(err, oauth.ErrStateMismatch):
		s.writeError(w, r, invalid("%s", err.Error()))
		return
	default:
		s.writeError(w, r, err)
		return
	}
	if cur, err := mgr.Operation(op.ID); err == nil {
		op = cur
	}
	writeJSON(w, http.StatusOK, s.apiOperation(op))
}

// CancelOperation implements api.ServerInterface. Only an operation of the
// kind secret.login, mcp.login, template.save, template.import,
// sandbox.import, kit.pull or agent.update that has not ended can be
// cancelled. The cancel of an OAuth login (secret.login or mcp.login) and
// of an agent update needs the admin scope, as the start of the operation.
func (s *server) CancelOperation(w http.ResponseWriter, r *http.Request, id string) {
	mgr, ok := s.manager(w, r)
	if !ok {
		return
	}
	if cur, err := mgr.Operation(id); err == nil && cur != nil {
		hint := ""
		switch cur.Kind {
		case sandbox.OpSecretLogin, sandbox.OpMCPLogin:
			hint = "An OAuth login needs a token with the admin scope. Use the token that started the login."
		case sandbox.OpAgentUpdate:
			hint = "An agent update needs a token with the admin scope. Use the token that started the update."
		}
		if hint != "" {
			if e := needAdmin(r); e != nil {
				s.writeError(w, r, e.withHint(hint))
				return
			}
		}
	}
	op, err := mgr.CancelOperation(id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := s.apiOperation(op)
	s.redactOperation(r, &out)
	writeJSON(w, http.StatusAccepted, out)
}
