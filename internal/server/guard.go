package server

import (
	"net/http"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// apiGuardAlert converts an alert of the workspace guards. The manager cleaned
// the texts.
func apiGuardAlert(a *sandbox.GuardAlert) api.GuardAlert {
	out := api.GuardAlert{
		Id: a.ID, SandboxId: a.SandboxID, Sandbox: a.Sandbox, Kind: a.Kind, Action: a.Action, Message: a.Message, State: a.State,
		Path: ptrIf(a.Path), Key: ptrIf(a.Key), Writer: ptrIf(a.Writer), Copy: ptrIf(a.Copy), MovedTo: ptrIf(a.Moved), Command: ptrIf(a.Command),
		Restorable: a.Restorable, FirstAt: a.FirstAt, LastAt: a.LastAt, Count: a.Count,
	}
	if len(a.Details) > 0 {
		out.Parts = &a.Details
	}
	return out
}

func apiGuardAlerts(list []sandbox.GuardAlert) []api.GuardAlert {
	out := make([]api.GuardAlert, 0, len(list))
	for i := range list {
		out = append(out, apiGuardAlert(&list[i]))
	}
	return out
}

// apiGuardInfo converts the open alerts of a sandbox, or returns nil when there
// is none.
func apiGuardInfo(g *sandbox.GuardInfo) *api.GuardInfo {
	if g == nil || g.Open == 0 {
		return nil
	}
	return &api.GuardInfo{Open: g.Open, Alerts: apiGuardAlerts(g.Alerts)}
}

// CheckSandboxGuards implements api.ServerInterface.
func (s *server) CheckSandboxGuards(w http.ResponseWriter, r *http.Request, id api.SandboxID) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	list, err := m.CheckGuards(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiGuardAlerts(list))
}

// ListGuardAlerts implements api.ServerInterface.
func (s *server) ListGuardAlerts(w http.ResponseWriter, r *http.Request, params api.ListGuardAlertsParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	list, err := m.GuardAlerts(deref(params.Sandbox), deref(params.Closed))
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiGuardAlerts(list))
}

// GetGuardAlert implements api.ServerInterface.
func (s *server) GetGuardAlert(w http.ResponseWriter, r *http.Request, id api.GuardAlertID) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	c, err := m.GuardChange(id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, api.GuardChange{Alert: apiGuardAlert(&c.GuardAlert), Diff: c.Diff})
}

// RestoreGuardAlert implements api.ServerInterface.
func (s *server) RestoreGuardAlert(w http.ResponseWriter, r *http.Request, id api.GuardAlertID) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	a, err := m.RestoreGuardAlert(r.Context(), id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiGuardAlert(a))
}

// AcceptGuardAlert implements api.ServerInterface.
func (s *server) AcceptGuardAlert(w http.ResponseWriter, r *http.Request, id api.GuardAlertID) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	a, err := m.AcceptGuardAlert(id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, apiGuardAlert(a))
}

// DeleteGuardAlert implements api.ServerInterface.
func (s *server) DeleteGuardAlert(w http.ResponseWriter, r *http.Request, id api.GuardAlertID) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	if err := m.RemoveGuardAlert(id); err != nil {
		s.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
