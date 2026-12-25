package server

import (
	"net/http"
	"strings"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/internal/tokens"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Agents.

// ListAgents implements api.ServerInterface. A check sends requests to the
// vendors, and the setting latest uses its answer, so it needs the run
// scope.
func (s *server) ListAgents(w http.ResponseWriter, r *http.Request, params api.ListAgentsParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	check := deref(params.Check)
	if check {
		if e := needScope(r, tokens.ScopeRun); e != nil {
			s.writeError(w, r, e)
			return
		}
	}
	list := m.Agents(r.Context(), check)
	out := make([]api.AgentInfo, 0, len(list))
	for _, a := range list {
		out = append(out, apiAgent(a))
	}
	writeJSON(w, http.StatusOK, out)
}

// UpdateAgent implements api.ServerInterface. It changes the settings of
// the daemon, so it needs the admin scope, as UpdateDaemonSettings.
func (s *server) UpdateAgent(w http.ResponseWriter, r *http.Request, name string, _ api.UpdateAgentParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	var body api.AgentUpdate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	version := strings.TrimSpace(deref(body.Version))
	if body.Version != nil && version == "" {
		s.writeError(w, r, invalid("version is empty").withHint(`Use "pinned", "latest" or a version number. For the newest version, leave the field out.`))
		return
	}
	op, err := m.UpdateAgent(background(r), name, version)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.log.Info("agent update started", "agent", op.Target, "version", version, "op", op.ID)
	s.writeOperation(w, op)
}

// apiAgent converts an agent to the API model.
func apiAgent(a sandbox.AgentInfo) api.AgentInfo {
	out := api.AgentInfo{
		Name:           a.Name,
		Description:    a.Description,
		VersionSetting: ptrIf(a.Setting),
		Version:        ptrIf(a.Version),
		PinnedVersion:  ptrIf(a.PinnedVersion),
		LatestVersion:  ptrIf(a.LatestVersion),
		CheckedAt:      timePtr(a.CheckedAt),
		Template:       ptrIf(a.Template),
		CustomTemplate: a.CustomTemplate,
		TemplateReady:  a.TemplateID != "",
		TemplateId:     ptrIf(a.TemplateID),
		TemplateBases:  slicePtr(a.Bases),
	}
	if a.CheckError != nil {
		out.CheckError = &a.CheckError.Message
	}
	return out
}
