package clienttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The OAuth logins of MCP servers on the host. The fake runs the login
// endpoints with the rules of the daemon, and with no authorisation
// server:
//
//   - POST /v1/mcp/servers/{scope}/{name}/login takes the method browser
//     or manual. The definition must exist (404), be a remote server with
//     auth.oauth and an https URL (400), and be approved (409). The answer
//     is 202 with an operation of the kind mcp.login in the state running.
//     Its target is "<scope>/<name>". Its login field has the scope, the
//     server name as the service, a fake authorize URL with the state
//     value LoginState(id), and a loopback redirect URI. A repeated
//     request with the same Idempotency-Key gives the same operation. The
//     same key with another server or method gives 409.
//   - A browser login completes after OpPolls polls of GET
//     /v1/operations/{id}, as if the user completed it.
//   - A manual login waits for its answer. POST /v1/operations/{id}/code
//     takes the address that the browser shows after the login
//     (http://127.0.0.1:PORT/callback?code=CODE&state=STATE), its query,
//     or CODE#STATE. STATE must be LoginState(id). Then the login
//     completes after OpPolls polls.
//   - DELETE /v1/operations/{id} cancels a login that has not ended.
//   - DELETE /v1/mcp/servers/{scope}/{name}/login removes the login of
//     the server. A server with no login also gives 204.
//
// A login that completes gives the server the auth state oauth, until
// the URL, auth.client_id or auth.scopes of its definition changes, or
// the definition or the login is removed. A server with a login does not
// need a login in a sandbox. With FailLogin, the login fails with that
// error instead. As in the daemon, an MCP login publishes no oauth.login
// event. The fake never shows a code in an answer.

// fakeMCPRedirect is the redirect URI of a fake MCP login.
const fakeMCPRedirect = "http://127.0.0.1:54546/callback"

// mcpLoginBinding returns the fields of a definition that a login is for:
// the URL, the client ID and the scopes. A change of one of them makes the
// login not valid, as in the daemon.
func mcpLoginBinding(srv api.McpServer) string {
	b := deref(srv.Url)
	if a := srv.Auth; a != nil {
		b += "\x00" + deref(a.ClientId) + "\x00" + strings.Join(deref(a.Scopes), " ")
	}
	return b
}

// mcpLoggedIn tells if a server has a valid login. The caller holds s.mu.
func (s *Server) mcpLoggedIn(srv api.McpServer) bool {
	b, ok := s.mcpData().logins[deref(srv.Scope)+"/"+deref(srv.Name)]
	return ok && b == mcpLoginBinding(srv)
}

// StartMcpLogin implements api.ServerInterface.
func (s *Server) StartMcpLogin(w http.ResponseWriter, r *http.Request, scope api.McpScope, name api.McpName, params api.StartMcpLoginParams) {
	var req api.McpLoginRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "the body is not a valid login request", "")
		return
	}
	var method api.SecretLoginMethod
	switch req.Method {
	case api.McpLoginRequestMethodBrowser:
		method = api.SecretLoginMethodBrowser
	case api.McpLoginRequestMethodManual:
		method = api.SecretLoginMethodManual
	default:
		writeError(w, http.StatusBadRequest, "invalid_argument", "unknown login method: use browser or manual", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	norm, e := mcpKey(scope, name)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	s.logins.init()
	key := norm + "/" + name
	request := "mcp/" + key + "/" + string(req.Method)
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
	st := s.mcpData()
	srv, ok := st.defs[key]
	switch {
	case !ok:
		writeAPIError(w, mcpNotFound(norm, name))
		return
	case srv.Auth == nil || !deref(srv.Auth.Oauth):
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("the MCP server %s has no OAuth login: set auth.oauth in its definition", key), "")
		return
	case srv.Transport != api.McpTransportHTTP && srv.Transport != api.McpTransportSSE:
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("the MCP server %s is a local server; only a remote server has an OAuth login", key), "")
		return
	case !strings.HasPrefix(deref(srv.Url), "https://"):
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("the MCP server %s does not have an https URL; an OAuth login needs one", key), "")
		return
	case !deref(srv.Approved):
		writeError(w, http.StatusConflict, "conflict",
			fmt.Sprintf("the MCP server %s waits for approval; a login connects the host to the server, so approve the server first", key),
			"Approve the server first: "+mcpCommand("approve", norm, name))
		return
	}
	binding := mcpLoginBinding(srv)
	fail := s.FailLogin
	op := s.newOp(api.OperationKindMcpLogin, key, func(op *api.Operation) {
		delete(s.logins.coded, op.Id)
		if fail != nil {
			op.State = api.OperationStateFailed
			op.Error = fail
			return
		}
		s.mcpData().logins[key] = binding
	})
	op.State = api.OperationStateRunning
	op.Login = &api.SecretLogin{
		Method:       method,
		Scope:        norm,
		Service:      name,
		AuthorizeUrl: ptr("https://auth.example.test/authorize?state=" + LoginState(op.Id)),
		RedirectUri:  ptr(fakeMCPRedirect),
		ExpiresAt:    ptr(time.Now().UTC().Add(10 * time.Minute).Truncate(time.Second)),
	}
	if params.IdempotencyKey != nil {
		s.logins.keys[*params.IdempotencyKey] = loginKey{id: op.Id, request: request}
	}
	writeJSON(w, http.StatusAccepted, op)
}

// mcpCommand returns the CLI command of a server, as in the daemon.
func mcpCommand(verb, scope, name string) string {
	cmd := "sandpit mcp " + verb + " " + name
	if scope != "global" {
		cmd += " --sandbox " + scope
	}
	return cmd
}

// submitMCPLoginCode takes the answer of a manual MCP login. The caller
// holds s.mu and checked that the operation is a manual login that waits.
func (s *Server) submitMCPLoginCode(w http.ResponseWriter, op *api.Operation, answer string) {
	state, ok := mcpAnswerState(answer)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			"the answer is not valid: give the full address that the browser shows after the login "+
				"(http://127.0.0.1:PORT/callback?code=...&state=...), or its query", "")
		return
	}
	if state != LoginState(op.Id) {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			"the code is for another login: give the code of this login, or start the login again", "")
		return
	}
	s.logins.init()
	s.logins.coded[op.Id] = true
	writeJSON(w, http.StatusOK, op)
}

// mcpAnswerState reads the answer of a manual MCP login, as the daemon
// does, and returns its state value. The answer is the address of the
// redirect, its query (with or without "?"), or CODE#STATE. It must have
// a code and a state value.
func mcpAnswerState(s string) (string, bool) {
	s = strings.TrimSpace(s)
	var q string
	switch {
	case strings.Contains(s, "://"):
		u, err := url.Parse(s)
		if err != nil {
			return "", false
		}
		q = u.RawQuery
	case strings.Contains(s, "="):
		q = strings.TrimPrefix(s, "?")
	default:
		code, state, ok := strings.Cut(s, "#")
		if !ok || code == "" || state == "" || strings.Contains(state, "#") {
			return "", false
		}
		return state, true
	}
	vals, err := url.ParseQuery(q)
	if err != nil || len(vals["code"]) != 1 || len(vals["state"]) != 1 || vals.Get("code") == "" || vals.Get("state") == "" {
		return "", false
	}
	return vals.Get("state"), true
}

// DeleteMcpLogin implements api.ServerInterface.
func (s *Server) DeleteMcpLogin(w http.ResponseWriter, _ *http.Request, scope api.McpScope, name api.McpName) {
	s.mu.Lock()
	defer s.mu.Unlock()
	norm, e := mcpKey(scope, name)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	st := s.mcpData()
	key := norm + "/" + name
	if _, ok := st.defs[key]; !ok {
		writeAPIError(w, mcpNotFound(norm, name))
		return
	}
	delete(st.logins, key)
	w.WriteHeader(http.StatusNoContent)
}
