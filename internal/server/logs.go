package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// GetSandboxLogs answers with the logs of a sandbox as JSON lines, one
// api.SandboxLogEntry on each line. With follow, an empty line keeps the
// connection open: a reader skips empty lines.
func (s *server) GetSandboxLogs(w http.ResponseWriter, r *http.Request, id api.SandboxID, params api.GetSandboxLogsParams) {
	m, ok := s.manager(w, r)
	if !ok {
		return
	}
	req := sandbox.LogRequest{Tail: -1, Follow: deref(params.Follow), Source: sandbox.LogSource(deref(params.Source))}
	if n := params.Tail; n != nil {
		if *n < 0 {
			s.writeError(w, r, invalid("tail must not be negative"))
			return
		}
		req.Tail = *n
	}
	if req.Follow {
		s.streams.Add(1)
		defer s.streams.Add(-1)
	}
	rc := http.NewResponseController(w)
	open := false
	err := m.Logs(r.Context(), id, req, func(entries []sandbox.LogEntry) error {
		if !open {
			// The errors of the request come before the first call.
			open = true
			h := w.Header()
			h.Set("Content-Type", ndjson)
			h.Set("Cache-Control", "no-store")
			h.Set("X-Accel-Buffering", "no")
			w.WriteHeader(http.StatusOK)
		}
		var buf bytes.Buffer
		for _, e := range entries {
			v := api.SandboxLogEntry{Source: api.SandboxLogSource(e.Source), Message: e.Message}
			if !e.Time.IsZero() {
				t := e.Time.UTC()
				v.Time = &t
			}
			b, err := json.Marshal(v)
			if err != nil {
				return err
			}
			buf.Write(b)
			buf.WriteByte('\n')
		}
		if len(entries) == 0 {
			buf.WriteByte('\n')
		}
		_ = rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
		if _, err := w.Write(buf.Bytes()); err != nil {
			return err
		}
		return rc.Flush()
	})
	switch {
	case err == nil || r.Context().Err() != nil:
	case !open:
		s.writeError(w, r, err)
	default:
		var xerr *sandbox.Error
		if errors.As(err, &xerr) {
			s.log.Warn("cannot send the logs of a sandbox", "sandbox", id, "err", err)
		}
	}
}
