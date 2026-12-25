package clienttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// OAuth logins on the host.
//
// The fake runs the login endpoints with the rules of the daemon, and with
// no provider:
//
//   - POST /v1/secrets/{scope}/{name}/login takes a service of Services
//     that lists the method in its login_methods. The scope is global or a
//     sandbox. The answer is 202 with an operation of the kind
//     secret.login in the state running. Its login field has a fake
//     authorize URL, or a fake user code for the method device. A repeated
//     request with the same Idempotency-Key gives the same operation. The
//     same key with another scope, service or method gives 409.
//   - A browser or device login completes after OpPolls polls of GET
//     /v1/operations/{id}, as if the user completed it.
//   - A manual login waits for its code. POST /v1/operations/{id}/code
//     takes the text CODE#STATE, where STATE is LoginState(id). Then the
//     login completes after OpPolls polls. An MCP login takes its answer
//     as mcplogin.go says. Any other operation gives 409.
//   - DELETE /v1/operations/{id} cancels a login that has not ended: the
//     operation fails with the code conflict and the message "the
//     operation was cancelled". It cancels the other operations of
//     cancelKinds in the same way. Any other operation gives 409.
//
// A login that completes sets the secret entry of the scope and the
// service, with an oauth field of the origin host. With FailLogin, the
// login fails with that error instead. Each login publishes oauth.login
// events with the origin host: started, then succeeded, failed or
// cancelled. The fake never shows a code in an answer or an event.

// maxLoginCode is the longest code of a manual login, as in the daemon.
const maxLoginCode = 4096

// fakeLoginEmail is the account of a fake login.
const fakeLoginEmail = "user@example.com"

// loginState holds the OAuth logins of the fake. Guarded by Server.mu.
type loginState struct {
	// keys maps an Idempotency-Key to the login that it started.
	keys map[string]loginKey
	// coded holds the IDs of the manual logins that got their code.
	coded map[string]bool
}

// loginKey is the login that an Idempotency-Key started: the ID of its
// operation, and its scope, service and method as the request gave them.
type loginKey struct {
	id, request string
}

// init makes the maps of the logins.
func (l *loginState) init() {
	if l.keys == nil {
		l.keys = map[string]loginKey{}
	}
	if l.coded == nil {
		l.coded = map[string]bool{}
	}
}

// LoginState returns the state value of the login of the operation id.
// The code of a manual login must end with "#" and this value.
func LoginState(id string) string { return "fake-state-" + id }

// loginWaits tells if the operation is a manual login that waits for its
// code. GetOperation does not complete such an operation.
func (s *Server) loginWaits(op *api.Operation) bool {
	return (op.Kind == api.OperationKindSecretLogin || op.Kind == api.OperationKindMcpLogin) && op.Login != nil &&
		op.Login.Method == api.SecretLoginMethodManual && !s.logins.coded[op.Id]
}

// publishLogin publishes an oauth.login event of a login on the host.
func (s *Server) publishLogin(op *api.Operation, state, errText string) {
	l := op.Login
	data := map[string]any{"id": op.Id, "origin": "host", "scope": l.Scope, "service": l.Service, "state": state}
	if errText != "" {
		data["error"] = errText
	}
	if state == "succeeded" {
		data["account_email"] = fakeLoginEmail
	}
	sb := ""
	if l.Scope != "global" {
		sb = l.Scope
	}
	s.publish("oauth.login", sb, data)
}

// StartSecretLogin implements api.ServerInterface.
func (s *Server) StartSecretLogin(w http.ResponseWriter, r *http.Request, scope, name string, params api.StartSecretLoginParams) {
	var req api.SecretLoginRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the body is not a valid login request", "")
		return
	}
	switch req.Method {
	case api.SecretLoginMethodBrowser, api.SecretLoginMethodManual, api.SecretLoginMethodDevice:
	default:
		writeError(w, http.StatusBadRequest, "invalid_argument", "unknown login method: use browser, manual or device", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logins.init()
	request := scope + "/" + name + "/" + string(req.Method)
	if params.IdempotencyKey != nil {
		if k, ok := s.logins.keys[*params.IdempotencyKey]; ok {
			if k.request != request {
				writeError(w, http.StatusConflict, "conflict", "the Idempotency-Key was used for another request",
					"Use a new key for each new request.")
				return
			}
			w.Header().Set("Idempotent-Replayed", "true")
			writeJSON(w, http.StatusAccepted, s.Operations[k.id])
			return
		}
	}
	idx := slices.IndexFunc(s.Services, func(svc api.Service) bool { return svc.Name == name })
	if idx < 0 {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("%s is not a built-in credential service, so it has no OAuth login", name),
			"List the services and their login methods with: sandpit services")
		return
	}
	svc := s.Services[idx]
	if svc.LoginMethods == nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("the service %s has no OAuth login", name),
			"Set an API key with: sandpit secret set "+name)
		return
	}
	if !slices.Contains(*svc.LoginMethods, req.Method) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the OAuth provider of the service has no login with this method",
			"List the services and their login methods with: sandpit services")
		return
	}
	switch {
	case scope == "global":
	case scope == "system":
		writeError(w, http.StatusBadRequest, "invalid_argument", "the system scope holds daemon secrets; use global or a sandbox name", "")
		return
	default:
		sb := s.find(scope)
		if sb == nil {
			writeError(w, http.StatusNotFound, "not_found",
				fmt.Sprintf("no sandbox %q: the scope must be global or the name of a sandbox", scope), "List the sandboxes with: sandpit ls")
			return
		}
		scope = sb.Name
	}

	k := scope + "/" + name
	fail := s.FailLogin
	op := s.newOp(api.OperationKindSecretLogin, k, func(op *api.Operation) {
		delete(s.logins.coded, op.Id)
		if fail != nil {
			op.State = api.OperationStateFailed
			op.Error = fail
			s.publishLogin(op, "failed", fail.Message)
			return
		}
		op.Login.AccountEmail = ptr(fakeLoginEmail)
		op.Login.Sandboxes = s.credentialSandboxes()
		now := time.Now().UTC()
		s.Secrets[k] = api.Secret{
			Scope: scope, Name: name, Kind: api.SecretKindService,
			Hosts: ptr(slices.Clone(svc.Hosts)), Env: ptr(slices.Clone(svc.Env)),
			UpdatedAt: &now, Store: ptr("file"),
			Oauth: &api.SecretOAuth{Provider: name, Origin: api.SecretOAuthOriginHost, AccountEmail: ptr(fakeLoginEmail),
				ExpiresAt: ptr(now.Add(time.Hour))},
		}
		delete(s.SecretValues, k)
		s.publishLogin(op, "succeeded", "")
	})
	op.State = api.OperationStateRunning
	l := &api.SecretLogin{Method: req.Method, Scope: scope, Service: name, ExpiresAt: ptr(time.Now().UTC().Add(10 * time.Minute).Truncate(time.Second))}
	switch req.Method {
	case api.SecretLoginMethodDevice:
		l.UserCode = ptr("FAKE-1234")
		l.VerificationUri = ptr("https://auth.example.test/device")
	case api.SecretLoginMethodManual:
		l.AuthorizeUrl = ptr("https://auth.example.test/oauth/authorize?state=" + LoginState(op.Id))
		l.RedirectUri = ptr("https://auth.example.test/oauth/code/callback")
	default:
		l.AuthorizeUrl = ptr("https://auth.example.test/oauth/authorize?state=" + LoginState(op.Id))
		l.RedirectUri = ptr("http://localhost:54545/callback")
	}
	op.Login = l
	if params.IdempotencyKey != nil {
		s.logins.keys[*params.IdempotencyKey] = loginKey{id: op.Id, request: request}
	}
	s.publishLogin(op, "started", "")
	writeJSON(w, http.StatusAccepted, op)
}

// SubmitOperationCode implements api.ServerInterface. The code is never
// in an answer.
func (s *Server) SubmitOperationCode(w http.ResponseWriter, r *http.Request, id string, _ api.SubmitOperationCodeParams) {
	var body api.LoginCode
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the body is not a valid code", "")
		return
	}
	if body.Code == "" || len(body.Code) > maxLoginCode {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("the code must have 1 to %d bytes", maxLoginCode), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.Operations[id]
	switch {
	case !ok:
		notFound(w, "operation", id)
		return
	case op.Kind != api.OperationKindSecretLogin && op.Kind != api.OperationKindMcpLogin:
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("operation %s is not an OAuth login, so it does not take a code", id), "")
		return
	case op.FinishedAt != nil && op.Kind == api.OperationKindMcpLogin && op.Login != nil:
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("the login of operation %s has ended", id),
			"Start the login again: "+mcpCommand("login", op.Login.Scope, op.Login.Service))
		return
	case op.FinishedAt != nil:
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("the login of operation %s has ended", id), "Start the login again: sandpit secret login SERVICE")
		return
	case op.Login == nil || op.Login.Method != api.SecretLoginMethodManual:
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("the login of operation %s does not take a code", id), "")
		return
	case s.logins.coded[id]:
		writeError(w, http.StatusConflict, "conflict", "the login does not wait for a code", "")
		return
	case op.Kind == api.OperationKindMcpLogin:
		s.submitMCPLoginCode(w, op, body.Code)
		return
	}
	code, state, ok := strings.Cut(strings.TrimSpace(body.Code), "#")
	if !ok || code == "" || state == "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the code is not valid: give the full code that the page of the provider shows, in the form CODE#STATE", "")
		return
	}
	if state != LoginState(id) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the code is for another login: give the code of this login, or start the login again", "")
		return
	}
	s.logins.init()
	s.logins.coded[id] = true
	writeJSON(w, http.StatusOK, op)
}

// cancelKinds are the kinds of the operations that CancelOperation
// cancels, as in the daemon.
var cancelKinds = map[api.OperationKind]bool{
	api.OperationKindSandboxCreate:     true,
	api.OperationKindSecretLogin:       true,
	api.OperationKindTemplatePull:      true,
	api.OperationKindTemplateSave:      true,
	api.OperationKindTemplatePush:      true,
	api.OperationKindSandboxImport:     true,
	api.OperationKindTemplateImport:    true,
	api.OperationKindKitPull:           true,
	api.OperationKindMcpLogin:          true,
	api.OperationKindAgentUpdate:       true,
	api.OperationKindCheckpointCreate:  true,
	api.OperationKindCheckpointRestore: true,
	api.OperationKindSandboxFork:       true,
	api.OperationKindSandboxBranch:     true,
}

// CancelOperation implements api.ServerInterface. As in the daemon, only
// an operation of a kind of cancelKinds that has not ended can be
// cancelled: a create, an OAuth login, a template pull, a template save
// (templatesave.go), a push, an import, a kit pull, an agent update, a
// checkpoint, a restore or a fork (checkpoints.go), or a branch (tasks.go). The
// cancel of a create removes its sandbox, unless the sandbox existed before
// the create.
func (s *Server) CancelOperation(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.Operations[id]
	switch {
	case !ok:
		notFound(w, "operation", id)
		return
	case op.FinishedAt != nil || (op.State != api.OperationStatePending && op.State != api.OperationStateRunning):
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("operation %s has ended, so it cannot be cancelled", id), "")
		return
	case !cancelKinds[op.Kind], op.Kind == api.OperationKindSandboxCreate && s.NoCreateCancel,
		op.Kind == api.OperationKindTemplatePull && s.NoPullCancel:
		writeError(w, http.StatusConflict, "conflict", fmt.Sprintf("an operation of the kind %s cannot be cancelled", op.Kind),
			"Only a create (sandbox.create), an OAuth login (secret.login or mcp.login), a template pull (template.pull), "+
				"a template save (template.save), a template push (template.push), "+
				"an import (sandbox.import or template.import), a kit pull (kit.pull), an agent update (agent.update), "+
				"a checkpoint (checkpoint.create or checkpoint.restore), a fork (sandbox.fork) or a branch (sandbox.branch) can be cancelled.")
		return
	}
	answer := *op
	now := time.Now().UTC()
	op.State = api.OperationStateFailed
	op.Error = &api.Error{Code: "conflict", Message: "the operation was cancelled"}
	op.FinishedAt = &now
	op.Download = nil
	delete(s.logins.coded, id)
	if op.Kind == api.OperationKindSandboxCreate && !s.opReuses[id] {
		delete(s.Sandboxes, *op.Target)
	}
	if op.Login != nil && op.Kind == api.OperationKindSecretLogin {
		s.publishLogin(op, "cancelled", "the login was cancelled")
	}
	writeJSON(w, http.StatusAccepted, answer)
}
