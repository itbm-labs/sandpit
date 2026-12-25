package clienttest

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/modelserver"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The model servers of the agents.
//
// Server.Models has the models of each provider. A provider with no entry is
// a server that does not run. The fake checks the model server of a create
// and of POST /v1/models/check as the daemon does, with the same error codes
// and with shorter messages. It has no settings for the agents. After
// Server.NoModels, the fake answers as an older daemon: the check does not
// exist, and a create with model or ask is not valid.

// checkModel finds the model server of a request, as the daemon does. It
// returns nil for no server. The caller holds s.mu.
func (s *Server) checkModel(agent string, m *api.ModelServer, list bool) (*api.ModelCheckResult, *api.Error) {
	invalid := func(hint, format string, args ...any) *api.Error {
		return &api.Error{Code: "invalid_argument", Message: fmt.Sprintf(format, args...), Hint: hintOf(hint)}
	}
	if m == nil || *m == (api.ModelServer{}) {
		return &api.ModelCheckResult{}, nil
	}
	name := deref(m.Provider)
	switch name {
	case modelserver.None:
		return &api.ModelCheckResult{}, nil
	case "":
		return nil, invalid("Give the server with --provider.", "a model needs a model provider")
	}
	p, ok := modelserver.Lookup(name)
	if !ok {
		return nil, invalid("", "the model provider %q is not known", name)
	}
	ag, _ := agents.Lookup(agent)
	if f, ok := s.agentFilesOf().files[agent]; ok {
		if def, err := agentdef.Parse("agent.yaml", []byte(f.Definition)); err == nil {
			ag = def.Adapter(nil)
		}
	}
	if !ag.CanUse(p) {
		return nil, invalid("", "the agent %s cannot use %s", agent, p.Title)
	}
	e, err := modelserver.Parse(name, deref(m.BaseUrl))
	if err != nil {
		return nil, invalid("", "%v", err)
	}
	models, runs := s.Models[name]
	if !runs {
		return nil, &api.Error{Code: "unavailable", Message: fmt.Sprintf("%s does not answer at %s: the connection was refused", p.Title, e), Hint: hintOf(p.Start)}
	}
	out := api.ModelServer{Provider: &name, Name: m.Name, BaseUrl: ptr(e.String()), ContextWindow: m.ContextWindow}
	if out.Name == nil && len(models) == 1 {
		out.Name = &models[0].Name
	}
	found := false
	for _, x := range models {
		if x.Name == deref(out.Name) {
			found = true
			if out.ContextWindow == nil {
				out.ContextWindow = x.ContextWindow
			}
		}
	}
	if !found && !list {
		return nil, invalid("", "%s at %s does not have the model %s", p.Title, e, deref(out.Name))
	}
	return &api.ModelCheckResult{Model: &out, Models: &models}, nil
}

// hintOf returns the hint of an error, or nil for an empty one.
func hintOf(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// createModelOptions sets the model server and the permission prompts of a
// new sandbox. The caller holds s.mu.
func (s *Server) createModelOptions(req *api.SandboxCreate, sb *api.Sandbox) *api.Error {
	if s.NoModels && (req.Model != nil || req.Ask != nil) {
		field := "model"
		if req.Model == nil {
			field = "ask"
		}
		return &api.Error{Code: "invalid_argument", Message: fmt.Sprintf("bad JSON body: unknown field %q", field)}
	}
	got, e := s.checkModel(req.Agent, req.Model, false)
	if e != nil {
		return e
	}
	sb.Model = got.Model
	if req.Ask != nil && *req.Ask {
		sb.Ask = ptr(true)
	}
	return nil
}

// reuseModel answers a create with a model server or with ask for a sandbox
// that exists, as the daemon does: another model server is a conflict, and
// ask changes only while the sandbox does not run. It returns false for each
// other create. The caller holds s.mu.
func (s *Server) reuseModel(w http.ResponseWriter, req *api.SandboxCreate) bool {
	if s.NoModels || req.Name == nil || req.Model == nil && req.Ask == nil {
		return false
	}
	sb := s.find(*req.Name)
	if sb == nil {
		return false
	}
	conflict := func(msg, hint string) bool {
		writeAPIError(w, &api.Error{Code: "conflict", Message: msg, Hint: &hint})
		return true
	}
	if m := req.Model; m != nil {
		have := api.ModelServer{Provider: ptr(modelserver.None)}
		if sb.Model != nil {
			have = *sb.Model
		}
		if deref(m.Provider) != deref(have.Provider) || m.Name != nil && *m.Name != deref(have.Name) {
			return conflict("sandbox "+sb.Name+" exists with another model", "Give another name with --name.")
		}
	}
	if req.Ask != nil && *req.Ask != deref(sb.Ask) {
		if sb.State == api.SandboxStateRunning {
			return conflict("the agent of sandbox "+sb.Name+" runs, and the change needs a new start", "Stop the sandbox with: sandpit stop "+sb.Name)
		}
		sb.Ask = ptr(*req.Ask)
	}
	op := s.newOp(api.OperationKindSandboxCreate, sb.Id, func(op *api.Operation) {
		if req.Start == nil || *req.Start {
			sb.State = api.SandboxStateRunning
		}
		c := *sb
		op.Sandbox = &c
	})
	writeJSON(w, http.StatusAccepted, op)
	return true
}

// CheckModel implements api.ServerInterface.
func (s *Server) CheckModel(w http.ResponseWriter, r *http.Request) {
	var req api.ModelCheck
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad body: "+err.Error(), "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.NoModels {
		writeError(w, http.StatusNotFound, "not_found", fmt.Sprintf("no API endpoint %s %s", r.Method, r.URL.Path), "")
		return
	}
	got, e := s.checkModel(req.Agent, req.Model, req.ListOnly != nil && *req.ListOnly)
	if e != nil {
		writeAPIError(w, e)
		return
	}
	writeJSON(w, http.StatusOK, got)
}
