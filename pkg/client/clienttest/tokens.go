package clienttest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"weak"

	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/api/spec"
)

// The API tokens. The fake keeps its tokens in memory only. It checks the
// scope of each request with the scope table of the API spec, as the
// daemon does, and it gives the same 401 and 403 answers.
//
// All requests come on the local socket. A request with no token gets the
// admin scope, as on the local socket of the daemon. A token that the fake
// did not make also gets the admin scope, so that a test can send any
// token of the right form. SetRequireToken stops both: then each request
// needs a token of the fake, as on the remote socket of the daemon.

// tokenFakeState is the token data of one fake daemon.
type tokenFakeState struct {
	mu sync.Mutex
	// store keeps the tokens in memory only.
	store *tokens.Store
	// issued holds the IDs of the tokens that the fake made. It keeps an
	// ID after a revoke, so that a revoked token gets 401.
	issued map[string]bool
	// require is true when each request must have a valid token.
	require bool
}

// tokenFakeStates holds the token data of each fake daemon. Server has no
// field for it, so the fake keeps it here. A weak pointer is the key, so
// the data goes away with the server.
var tokenFakeStates struct {
	mu sync.Mutex
	m  map[weak.Pointer[Server]]*tokenFakeState
}

// tokenState returns the token data of s. It makes the data on the first
// call. It does not lock s.mu, so GetSystemInfo can call it.
func (s *Server) tokenState() *tokenFakeState {
	wp := weak.Make(s)
	tokenFakeStates.mu.Lock()
	defer tokenFakeStates.mu.Unlock()
	if st := tokenFakeStates.m[wp]; st != nil {
		return st
	}
	if tokenFakeStates.m == nil {
		tokenFakeStates.m = map[weak.Pointer[Server]]*tokenFakeState{}
	}
	store, err := tokens.Open("", nil)
	if err != nil {
		// Open reads no file for an empty path, so it cannot fail.
		panic(fmt.Sprintf("clienttest: open the token store: %v", err))
	}
	st := &tokenFakeState{store: store, issued: map[string]bool{}}
	tokenFakeStates.m[wp] = st
	runtime.AddCleanup(s, func(wp weak.Pointer[Server]) {
		tokenFakeStates.mu.Lock()
		delete(tokenFakeStates.m, wp)
		tokenFakeStates.mu.Unlock()
	}, wp)
	return st
}

// SetRequireToken sets whether each request must have a valid token of
// the fake. With on, a request with no token, or with a token that the
// fake did not make, gets 401 unauthenticated, as on the remote socket of
// the daemon. The default is off.
func (s *Server) SetRequireToken(on bool) {
	st := s.tokenState()
	st.mu.Lock()
	st.require = on
	st.mu.Unlock()
}

// AddToken makes a token that never expires, with the scope and the roots.
// It returns the token and its value. Give the value to client.WithToken.
// Only a token with the run scope can have roots.
func (s *Server) AddToken(name string, scope api.TokenScope, roots ...string) (api.Token, string, error) {
	sc, err := tokens.ParseScope(string(scope))
	if err != nil {
		return api.Token{}, "", err
	}
	st := s.tokenState()
	st.mu.Lock()
	defer st.mu.Unlock()
	tok, value, err := st.store.Create(tokens.CreateOptions{Name: name, Scope: sc, ExpiresIn: tokens.NoExpiry, Roots: roots})
	if err != nil {
		return api.Token{}, "", err
	}
	st.issued[tok.ID] = true
	return fakeAPIToken(tok), value, nil
}

// fakeAPIToken converts a token of the store to the API schema. The result
// never has the token value.
func fakeAPIToken(t tokens.Token) api.Token {
	out := api.Token{CreatedAt: t.CreatedAt, Id: t.ID, Name: t.Name, Scope: api.TokenScope(t.Scope)}
	if t.Description != "" {
		out.Description = ptr(t.Description)
	}
	if !t.ExpiresAt.IsZero() {
		out.ExpiresAt = ptr(t.ExpiresAt)
	}
	if !t.LastUsedAt.IsZero() {
		out.LastUsedAt = ptr(t.LastUsedAt)
	}
	if len(t.Roots) > 0 {
		out.Roots = ptr(append([]string(nil), t.Roots...))
	}
	if t.Ephemeral {
		out.Ephemeral = ptr(true)
	}
	return out
}

// tokenAPIError maps an error of the token store to an API error, as the
// daemon does.
func tokenAPIError(err error) *api.Error {
	e := &api.Error{Code: "internal", Message: err.Error()}
	switch {
	case errors.Is(err, tokens.ErrInvalidOptions):
		e.Code = "invalid_argument"
	case errors.Is(err, tokens.ErrNameTaken):
		e.Code = "conflict"
		e.Hint = ptr("Use another name, or revoke the old token first: sandpit token rm NAME")
	case errors.Is(err, tokens.ErrLimit):
		e.Code = "conflict"
		e.Hint = ptr("Revoke the tokens that you do not use. Run: sandpit token ls")
	case errors.Is(err, tokens.ErrNotFound):
		e.Code = "not_found"
		e.Hint = ptr("Run: sandpit token ls")
	}
	return e
}

// ListTokens implements api.ServerInterface.
func (s *Server) ListTokens(w http.ResponseWriter, _ *http.Request) {
	st := s.tokenState()
	st.mu.Lock()
	list := st.store.List()
	st.mu.Unlock()
	out := api.TokenList{Items: make([]api.Token, 0, len(list))}
	for _, t := range list {
		out.Items = append(out.Items, fakeAPIToken(t))
	}
	writeJSON(w, http.StatusOK, out)
}

// CreateToken implements api.ServerInterface. It gives the token value
// only in this answer, as the daemon does.
func (s *Server) CreateToken(w http.ResponseWriter, r *http.Request, _ api.CreateTokenParams) {
	var body api.TokenCreate
	if !decodeKitBody(w, r, &body) {
		return
	}
	scope, err := tokens.ParseScope(string(body.Scope))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "scope must be read, run or admin",
			`For example {"name": "laptop", "scope": "run"}.`)
		return
	}
	expiresIn, err := tokens.ExpiryFromSeconds(body.ExpiresIn)
	if err != nil {
		writeAPIError(w, tokenAPIError(err))
		return
	}
	st := s.tokenState()
	st.mu.Lock()
	tok, value, err := st.store.Create(tokens.CreateOptions{
		Name:        body.Name,
		Scope:       scope,
		Description: deref(body.Description),
		ExpiresIn:   expiresIn,
		Roots:       deref(body.Roots),
		Ephemeral:   deref(body.Ephemeral),
	})
	if err == nil {
		st.issued[tok.ID] = true
	}
	st.mu.Unlock()
	if err != nil {
		writeAPIError(w, tokenAPIError(err))
		return
	}
	writeJSON(w, http.StatusCreated, api.TokenCreated{Token: fakeAPIToken(tok), Value: value})
}

// DeleteToken implements api.ServerInterface. The token stops at once.
func (s *Server) DeleteToken(w http.ResponseWriter, _ *http.Request, id string) {
	st := s.tokenState()
	st.mu.Lock()
	_, err := st.store.Revoke(id)
	st.mu.Unlock()
	if err != nil {
		writeAPIError(w, tokenAPIError(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// fakePrincipalKey is the context key of the principal of a request.
type fakePrincipalKey struct{}

// fakePrincipal is the client of a request: its scope, and the token when
// the request has a token of the fake.
type fakePrincipal struct {
	scope     tokens.Scope
	tokenID   string
	tokenName string
}

// fakeScopes is the scope that each route needs, from the x-sandpit-scope
// extension of the API spec. The key is the method and the path, as the
// generated router registers them.
var fakeScopes = sync.OnceValue(func() map[string]tokens.Scope {
	out := map[string]tokens.Scope{}
	doc, err := spec.GetSpec()
	if err != nil || doc.Paths == nil {
		return out
	}
	for path, item := range doc.Paths.Map() {
		if item == nil {
			continue
		}
		for method, op := range item.Operations() {
			if op == nil {
				continue
			}
			if v, ok := op.Extensions["x-sandpit-scope"].(string); ok {
				if sc, err := tokens.ParseScope(v); err == nil {
					out[strings.ToUpper(method)+" "+path] = sc
				}
			}
		}
	}
	return out
})

// fakeNeed returns the scope that the route pattern needs. A route that
// the table does not know needs the admin scope, as in the daemon.
func fakeNeed(pattern string) tokens.Scope {
	if sc, ok := fakeScopes()[pattern]; ok && sc.Valid() {
		return sc
	}
	return tokens.ScopeAdmin
}

// authenticate wraps the handler of the API, after the record of the
// request. It refuses a request with a token that is not valid (401
// unauthenticated) and a request with a scope that is too low (403
// forbidden, reason insufficient_scope). The texts are those of the
// daemon.
func (s *Server) authenticate(next http.Handler) http.Handler {
	mux, _ := next.(*http.ServeMux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, aerr := s.principalOf(r)
		if aerr != nil {
			writeAPIError(w, aerr)
			return
		}
		if mux != nil {
			if _, pattern := mux.Handler(r); pattern != "" {
				if need := fakeNeed(pattern); !p.scope.Allows(need) {
					writeAPIError(w, &api.Error{
						Code:    "forbidden",
						Message: fmt.Sprintf("this request needs the %s scope; the token has the %s scope", need, p.scope),
						Reason:  ptr("insufficient_scope"),
						Hint:    ptr(fmt.Sprintf("Use a token with the %s scope. An administrator makes one with: sandpit token create NAME --scope %s", need, need)),
					})
					return
				}
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), fakePrincipalKey{}, p)))
	})
}

// fakeUnauthenticated returns a 401 error with the message and the hint.
func fakeUnauthenticated(msg, hint string) *api.Error {
	e := &api.Error{Code: "unauthenticated", Message: msg}
	if hint != "" {
		e.Hint = ptr(hint)
	}
	return e
}

// fakeBearer returns the token of an Authorization header "Bearer TOKEN".
// TOKEN must have the form b64token of RFC 6750, as in the daemon.
func fakeBearer(h string) (string, bool) {
	if len(h) > 1024 {
		return "", false
	}
	scheme, token, found := strings.Cut(h, " ")
	token = strings.TrimLeft(token, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || token == "" || token[0] == '=' {
		return "", false
	}
	body := strings.TrimRight(token, "=")
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9',
			c == '-', c == '.', c == '_', c == '~', c == '+', c == '/':
		default:
			return "", false
		}
	}
	return token, true
}

// principalOf finds the client of r from its Authorization header.
func (s *Server) principalOf(r *http.Request) (fakePrincipal, *api.Error) {
	st := s.tokenState()
	st.mu.Lock()
	defer st.mu.Unlock()
	values := r.Header.Values("Authorization")
	switch {
	case len(values) == 0 && !st.require:
		return fakePrincipal{scope: tokens.ScopeAdmin}, nil
	case len(values) == 0:
		return fakePrincipal{}, fakeUnauthenticated("this connection needs an API token",
			"Send the header Authorization: Bearer TOKEN. An administrator makes a token on the server with: sandpit token create NAME --scope run")
	case len(values) > 1:
		return fakePrincipal{}, fakeUnauthenticated("the request has more than one Authorization header", "")
	}
	value, ok := fakeBearer(values[0])
	if !ok {
		return fakePrincipal{}, fakeUnauthenticated("the Authorization header must be Bearer and a Sandpit token",
			"Send the header Authorization: Bearer sandpit_ID_SECRET.")
	}
	tok, err := st.store.Verify(value)
	switch {
	case err == nil:
		return fakePrincipal{scope: tok.Scope, tokenID: tok.ID, tokenName: tok.Name}, nil
	case errors.Is(err, tokens.ErrExpired) && tok.ID != "":
		return fakePrincipal{}, fakeUnauthenticated(fmt.Sprintf("the token %s (%s) expired", tok.ID, tok.Name),
			"Ask an administrator for a new token: sandpit token create NAME")
	}
	id, _, perr := tokens.Parse(value)
	if st.require || perr == nil && st.issued[id] {
		return fakePrincipal{}, fakeUnauthenticated("the token is not valid or revoked",
			"Check the token, or ask an administrator for a new one.")
	}
	// The fake did not make this token. Accept it, so that a test can send
	// any token.
	return fakePrincipal{scope: tokens.ScopeAdmin}, nil
}

// fillSystemInfoRemote sets the client access of the system information:
// the scope of the request, the local transport, and the token when the
// request has a token of the fake. The daemon ID stays as in s.Info, and
// also the transport when s.Info has the access of a client.
// GetSystemInfo calls it with s.mu held.
func (s *Server) fillSystemInfoRemote(out *api.SystemInfo, r *http.Request) {
	p, ok := r.Context().Value(fakePrincipalKey{}).(fakePrincipal)
	if !ok {
		p = fakePrincipal{scope: tokens.ScopeAdmin}
	}
	c := &api.ClientAccess{Scope: api.TokenScope(p.scope), Transport: api.ClientAccessTransportLocal}
	if s.Info.Client != nil {
		c.Transport = s.Info.Client.Transport
	}
	if p.tokenID != "" {
		c.TokenId = ptr(p.tokenID)
		c.TokenName = ptr(p.tokenName)
	}
	out.Client = c
}
