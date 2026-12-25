package server

import (
	"net/http"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agentdef/agentapi"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The agents that a create can name: the built-in agents and the agent
// files of the user (see internal/sandbox/useragents.go).
//
// Scopes: listAgents and getAgent need read. addAgent and removeAgent need
// admin, because an agent file gives sandboxes hosts and credentials, and
// its image can be a file of the host.

// maxAgentOrigin is the longest origin of an agent file in bytes.
const maxAgentOrigin = 2 << 10

// agentManager is the part of the sandbox manager that the agent endpoints
// use. *sandbox.Manager implements it. A manager without it gives 501.
type agentManager interface {
	Agents() ([]sandbox.AgentInfo, error)
	Agent(name string) (sandbox.AgentInfo, error)
	PutAgent(text, origin string, replace bool) (sandbox.AgentInfo, error)
	RemoveAgent(name string) error
}

var _ agentManager = (*sandbox.Manager)(nil)

// agentManager returns the manager of the agent endpoints, or writes an
// error.
func (s *server) agentManager(w http.ResponseWriter, r *http.Request) (agentManager, bool) {
	m, ok := s.manager(w, r)
	if !ok {
		return nil, false
	}
	am, ok := m.(agentManager)
	if !ok {
		s.writeError(w, r, newError(http.StatusNotImplemented, sandbox.CodeNotImplemented,
			"this daemon has no list of agents"))
		return nil, false
	}
	return am, true
}

// ListAgents implements api.ServerInterface.
func (s *server) ListAgents(w http.ResponseWriter, r *http.Request) {
	m, ok := s.agentManager(w, r)
	if !ok {
		return
	}
	list, err := m.Agents()
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	out := make([]api.AgentInfo, 0, len(list))
	for _, a := range list {
		out = append(out, apiAgent(a, false))
	}
	writeJSON(w, http.StatusOK, out)
}

// GetAgent implements api.ServerInterface.
func (s *server) GetAgent(w http.ResponseWriter, r *http.Request, name string) {
	m, ok := s.agentManager(w, r)
	if !ok {
		return
	}
	a, err := m.Agent(name)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiAgent(a, true))
}

// AddAgent implements api.ServerInterface.
func (s *server) AddAgent(w http.ResponseWriter, r *http.Request, _ api.AddAgentParams) {
	m, ok := s.agentManager(w, r)
	if !ok {
		return
	}
	var body api.AgentAdd
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	origin := deref(body.Origin)
	switch {
	case strings.TrimSpace(body.Definition) == "":
		s.writeError(w, r, invalid("definition is required").withHint("Give the text of an agent file. The keys are in docs/agents.md."))
		return
	case len(body.Definition) > agentdef.MaxFileSize:
		s.writeError(w, r, invalid("definition is longer than %d KiB", agentdef.MaxFileSize>>10))
		return
	case len(origin) > maxAgentOrigin:
		s.writeError(w, r, invalid("origin is longer than %d KiB", maxAgentOrigin>>10))
		return
	}
	a, err := m.PutAgent(body.Definition, origin, deref(body.Replace))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, apiAgent(a, true))
}

// RemoveAgent implements api.ServerInterface.
func (s *server) RemoveAgent(w http.ResponseWriter, r *http.Request, name string) {
	m, ok := s.agentManager(w, r)
	if !ok {
		return
	}
	if err := m.RemoveAgent(name); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apiAgent converts an agent to the API model. text adds the text of its
// agent file.
func apiAgent(a sandbox.AgentInfo, text bool) api.AgentInfo {
	out := api.AgentInfo{
		Name:             a.Name,
		Source:           api.AgentSourceBuiltin,
		Template:         ptrIf(a.Template),
		CustomTemplate:   a.CustomTemplate,
		TemplateReady:    a.TemplateReady,
		TemplateId:       ptrIf(a.TemplateID),
		OfficialTemplate: ptrIf(a.Official),
	}
	if a.Err != nil {
		out.Error = ptrIf(a.Err.Message)
	}
	var def *agentdef.Definition
	if a.File != nil {
		out.Source = api.AgentSourceUser
		out.Overrides = ptrIf(a.Builtin)
		out.File = ptrIf(a.File.Path)
		if text {
			// The text of a file that is not valid can have each byte.
			out.Definition = ptrIf(strings.ToValidUTF8(a.File.Text, "\uFFFD"))
		}
		if def = a.File.Def; def == nil {
			return out
		}
	}
	agentapi.Fill(&out, a.Agent, def)
	return out
}
