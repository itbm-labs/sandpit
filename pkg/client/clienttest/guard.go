package clienttest

import (
	"net/http"
	"slices"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// CheckSandboxGuards implements api.ServerInterface. It returns the alerts of
// NewGuardAlerts one time.
func (s *Server) CheckSandboxGuards(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sb := s.find(id)
	if sb == nil {
		notFound(w, "sandbox", id)
		return
	}
	out := []api.GuardAlert{}
	for _, a := range s.GuardAlerts {
		if i := slices.Index(s.NewGuardAlerts, a.Id); i >= 0 && a.SandboxId == sb.Id {
			out = append(out, a)
			s.NewGuardAlerts = slices.Delete(s.NewGuardAlerts, i, i+1)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ListGuardAlerts implements api.ServerInterface.
func (s *Server) ListGuardAlerts(w http.ResponseWriter, _ *http.Request, p api.ListGuardAlertsParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []api.GuardAlert{}
	for _, a := range s.GuardAlerts {
		if p.Sandbox != nil && a.Sandbox != *p.Sandbox && a.SandboxId != *p.Sandbox {
			continue
		}
		if a.State != "open" && (p.Closed == nil || !*p.Closed) {
			continue
		}
		out = append(out, a)
	}
	if p.Sandbox != nil && len(out) == 0 && s.find(*p.Sandbox) == nil {
		notFound(w, "sandbox", *p.Sandbox)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) guardAlert(w http.ResponseWriter, id string) *api.GuardAlert {
	i := slices.IndexFunc(s.GuardAlerts, func(a api.GuardAlert) bool { return a.Id == id })
	if i < 0 {
		notFound(w, "guard alert", id)
		return nil
	}
	return &s.GuardAlerts[i]
}

// GetGuardAlert implements api.ServerInterface.
func (s *Server) GetGuardAlert(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.guardAlert(w, id); a != nil {
		writeJSON(w, http.StatusOK, api.GuardChange{Alert: *a, Diff: s.GuardDiffs[id]})
	}
}

// RestoreGuardAlert implements api.ServerInterface.
func (s *Server) RestoreGuardAlert(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.guardAlert(w, id)
	if a == nil {
		return
	}
	if !a.Restorable {
		writeError(w, http.StatusConflict, "conflict", "Sandpit has no copy for the guard alert "+id, "")
		return
	}
	a.State, a.Restorable = "restored", false
	writeJSON(w, http.StatusOK, a)
}

// AcceptGuardAlert implements api.ServerInterface.
func (s *Server) AcceptGuardAlert(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.guardAlert(w, id); a != nil {
		a.State = "accepted"
		writeJSON(w, http.StatusOK, a)
	}
}

// DeleteGuardAlert implements api.ServerInterface.
func (s *Server) DeleteGuardAlert(w http.ResponseWriter, _ *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guardAlert(w, id) == nil {
		return
	}
	s.GuardAlerts = slices.DeleteFunc(s.GuardAlerts, func(a api.GuardAlert) bool { return a.Id == id })
	w.WriteHeader(http.StatusNoContent)
}
