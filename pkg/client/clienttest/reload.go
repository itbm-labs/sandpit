package clienttest

import (
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// ReloadDaemon implements api.ServerInterface. It answers with ReloadResult,
// or with a good result of each part. RequestsTo("POST",
// "/v1/system/reload") gives the calls.
func (s *Server) ReloadDaemon(w http.ResponseWriter, _ *http.Request, _ api.ReloadDaemonParams) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.reloadLocked())
}

// reloadLocked returns the result of a reload. The caller holds s.mu.
func (s *Server) reloadLocked() api.ReloadResult {
	if s.ReloadResult != nil {
		return *s.ReloadResult
	}
	return api.ReloadResult{
		Ok: true,
		Parts: []api.ReloadPart{
			{Name: "settings", Ok: true},
			{Name: "policy", Ok: true, Detail: ptr("preset balanced, 0 rules")},
			{Name: "org_policy", Ok: true, Detail: ptr("state none")},
			{Name: "event_sinks", Ok: true, Detail: ptr("0 sinks")},
			{Name: "mcp", Ok: true, Detail: ptr("0 servers")},
		},
		RestartKeys: []string{},
		Warnings:    []string{},
	}
}
