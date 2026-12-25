package server

import (
	"net/http"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// ConnectionLister gives the open connections of the sandboxes.
// *gateway.Gateway implements it.
type ConnectionLister interface {
	// Connections returns the open connections of a sandbox, or of all
	// sandboxes when sandbox is empty, oldest first. The time of a record
	// is the start of the connection.
	Connections(sandbox string) []audit.Record
}

// ListPolicyConnections implements api.ServerInterface.
func (s *server) ListPolicyConnections(w http.ResponseWriter, r *http.Request, params api.ListPolicyConnectionsParams) {
	if s.opts.Connections == nil {
		s.writeError(w, r, unavailable("the gateway is not available"))
		return
	}
	recs := s.opts.Connections.Connections(s.sandboxName(r.Context(), deref(params.Sandbox)))
	out := make([]api.NetworkConnection, 0, len(recs))
	for _, rec := range recs {
		c := api.NetworkConnection{
			StartedAt:     rec.Time,
			Sandbox:       rec.Sandbox,
			Host:          rec.Host,
			Ip:            ptrIf(rec.IP),
			Port:          int(rec.Port),
			PathType:      api.PathType(rec.PathType),
			RuleId:        rec.RuleID,
			BytesSent:     rec.BytesSent,
			BytesReceived: rec.BytesReceived,
			DurationMs:    rec.DurationMS,
			Method:        ptrIf(rec.Method),
			Path:          ptrIf(rec.Path),
		}
		if c.Host == "" {
			c.Host = rec.IP
		}
		out = append(out, c)
	}
	writeJSON(w, http.StatusOK, out)
}
