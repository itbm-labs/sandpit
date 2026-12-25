package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/itbm-labs/sandpit/internal/modelserver"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The model server of a sandbox (see internal/sandbox/model.go).
//
// Scopes: a create and checkModel need run. A model server that the user did
// not choose needs admin (authorizeModel), because the daemon connects to it
// and the sandbox gets a network rule for it.

// maxModelList is the largest number of models in an answer.
const maxModelList = 1000

// modelManager is the part of the sandbox manager that checks a model
// server. *sandbox.Manager implements it. A manager without it gives 501.
type modelManager interface {
	CheckModel(ctx context.Context, agent string, req *sandbox.ModelRequest, list bool) (*sandbox.ModelCheck, error)
}

var _ modelManager = (*sandbox.Manager)(nil)

// CheckModel implements api.ServerInterface.
func (s *server) CheckModel(w http.ResponseWriter, r *http.Request) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	mm, ok := m.(modelManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented, "this daemon has no check of model servers"))
		return
	}
	var body api.ModelCheck
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	agent := strings.TrimSpace(body.Agent)
	if agent == "" {
		s.writeError(w, r, invalid("agent is required").withHint(`Give an agent, for example {"agent": "claude"}.`))
		return
	}
	if e := authorizeModel(r, body.Model); e != nil {
		s.writeError(w, r, e)
		return
	}
	got, err := mm.CheckModel(r.Context(), agent, modelRequest(body.Model), deref(body.ListOnly))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := api.ModelCheckResult{Model: apiModel(got.Model), Warnings: slicePtr(got.Warnings)}
	if n := min(len(got.Models), maxModelList); n > 0 {
		list := make([]api.ModelInfo, 0, n)
		for _, x := range got.Models[:n] {
			list = append(list, api.ModelInfo{Name: x.Name, ContextWindow: ptrIf(x.Context)})
		}
		out.Models = &list
	}
	writeJSON(w, http.StatusOK, out)
}

// modelRequest converts the model server of a request. The manager checks
// it.
func modelRequest(m *api.ModelServer) *sandbox.ModelRequest {
	if m == nil {
		return nil
	}
	return &sandbox.ModelRequest{Provider: deref(m.Provider), Name: deref(m.Name), BaseURL: deref(m.BaseUrl), Context: deref(m.ContextWindow)}
}

// apiModel converts the model server of a sandbox.
func apiModel(m *sandbox.ModelConfig) *api.ModelServer {
	if m == nil {
		return nil
	}
	return &api.ModelServer{Provider: ptrIf(m.Provider), Name: ptrIf(m.Name), BaseUrl: ptrIf(m.BaseURL), ContextWindow: ptrIf(m.Context)}
}

// authorizeModel checks the model server of a request. Below the admin
// scope, a request can use the server of the settings, OpenRouter with its
// usual URL, and none: these are the choice of the user, or they open no
// place in the network of the daemon host.
func authorizeModel(r *http.Request, m *api.ModelServer) *apiError {
	have := tokens.Scope(scopeOf(r))
	if m == nil || have.Allows(tokens.ScopeAdmin) {
		return nil
	}
	switch deref(m.Provider) {
	case "", modelserver.None, modelserver.OpenRouter:
		if deref(m.BaseUrl) == "" {
			return nil
		}
	}
	return insufficientScope(tokens.ScopeAdmin, have).
		withHint("A model server is a program on the daemon host or on its network. Leave model.provider and model.base_url out to use the setting agent_models, or use a token with the admin scope.")
}
