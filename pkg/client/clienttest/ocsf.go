package clienttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/ocsf"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The OCSF export of the audit log and of the event stream. As in the
// daemon, both answer JSON lines (application/x-ndjson) with one OCSF
// record on each line, from package ocsf.

// Limits of GET /v1/policy/log/ocsf, as in the daemon.
const (
	ocsfLogDefault = 1000
	ocsfLogMax     = 100000
)

// ocsfMeta returns the facts about the fake daemon that OCSF records
// need. The caller holds s.mu.
func (s *Server) ocsfMetaLocked() ocsf.Meta {
	return ocsf.Meta{Hostname: "clienttest", Version: s.Info.Version}
}

// auditRecord converts a record of LogRecords to the record of the audit
// log, through their JSON forms, which have the same fields.
func auditRecord(rec api.NetworkRecord) (audit.Record, bool) {
	b, err := json.Marshal(rec)
	if err != nil {
		return audit.Record{}, false
	}
	var r audit.Record
	if err := json.Unmarshal(b, &r); err != nil {
		return audit.Record{}, false
	}
	return r, true
}

// GetPolicyLogOCSF implements api.ServerInterface. It answers the records
// of LogRecords that match, oldest first, as in the daemon: the newest
// limit records (1000 by default, 100000 at most).
func (s *Server) GetPolicyLogOCSF(w http.ResponseWriter, _ *http.Request, params api.GetPolicyLogOCSFParams) {
	limit := ocsfLogDefault
	if params.Limit != nil {
		switch {
		case *params.Limit < 0:
			writeError(w, http.StatusBadRequest, "invalid_argument", "limit must not be negative", "")
			return
		case *params.Limit > ocsfLogMax:
			limit = ocsfLogMax
		case *params.Limit > 0:
			limit = *params.Limit
		}
	}
	if params.Decision != nil && *params.Decision != api.GetPolicyLogOCSFParamsDecisionAllow && *params.Decision != api.GetPolicyLogOCSFParamsDecisionDeny {
		writeError(w, http.StatusBadRequest, "invalid_argument", fmt.Sprintf("decision must be allow or deny, not %q", *params.Decision), "")
		return
	}
	if params.Since != nil && params.Until != nil && params.Until.Before(*params.Since) {
		writeError(w, http.StatusBadRequest, "invalid_argument", "until must not be before since", "")
		return
	}
	s.mu.Lock()
	var recs []audit.Record
	for _, rec := range s.LogRecords {
		if params.Sandbox != nil && rec.Sandbox != *params.Sandbox ||
			params.Decision != nil && string(rec.Decision) != string(*params.Decision) ||
			params.Since != nil && rec.Time.Before(*params.Since) ||
			params.Until != nil && rec.Time.After(*params.Until) {
			continue
		}
		if r, ok := auditRecord(rec); ok {
			recs = append(recs, r)
		}
	}
	m := s.ocsfMetaLocked()
	s.mu.Unlock()
	if len(recs) > limit {
		recs = recs[len(recs)-limit:]
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	for _, r := range recs {
		b, err := ocsf.Marshal(ocsf.FromAudit(r, m))
		if err != nil {
			continue
		}
		_, _ = w.Write(append(b, '\n'))
	}
}

// streamEventsOCSF writes the event stream as OCSF records, one on each
// line. GetEvents calls it for format=ocsf, with s.mu not held. As
// GetEvents, it replays the events after Last-Event-ID, records the
// Last-Event-ID header in LastEventIDs and honours DropEventsAfter. An
// event that gives no OCSF record is not sent.
func (s *Server) streamEventsOCSF(w http.ResponseWriter, r *http.Request, params api.GetEventsParams) {
	var after int64
	if params.LastEventID != nil {
		after, _ = strconv.ParseInt(*params.LastEventID, 10, 64)
	}
	var types []string
	if params.Types != nil && *params.Types != "" {
		types = strings.Split(*params.Types, ",")
	}
	match := func(ev api.Event) bool {
		if params.Sandbox != nil && (ev.Sandbox == nil || *ev.Sandbox != *params.Sandbox) {
			return false
		}
		if len(types) == 0 {
			return true
		}
		for _, t := range types {
			if t == ev.Type {
				return true
			}
		}
		return false
	}
	notify := make(chan struct{}, 1)
	s.mu.Lock()
	id := ""
	if params.LastEventID != nil {
		id = *params.LastEventID
	}
	s.LastEventIDs = append(s.LastEventIDs, id)
	drop := s.DropEventsAfter
	s.DropEventsAfter = 0
	s.eventSubs[notify] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.eventSubs, notify)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	if fl != nil {
		fl.Flush()
	}
	sent := 0
	for {
		s.mu.Lock()
		var batch []api.Event
		for _, ev := range s.events {
			if ev.Seq > after && match(ev) {
				batch = append(batch, ev)
			}
		}
		m := s.ocsfMetaLocked()
		s.mu.Unlock()
		for _, ev := range batch {
			after = ev.Seq
			e := events.Event{Seq: ev.Seq, Time: ev.Time, Type: ev.Type, Data: ev.Data}
			if ev.Sandbox != nil {
				e.Sandbox = *ev.Sandbox
			}
			rec, ok := ocsf.FromEvent(e, m)
			if !ok {
				continue
			}
			b, err := ocsf.Marshal(rec)
			if err != nil {
				continue
			}
			_, _ = w.Write(append(b, '\n'))
			sent++
			if fl != nil {
				fl.Flush()
			}
			if drop > 0 && sent >= drop {
				// Close the connection to test reconnects.
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						conn.Close()
					}
				}
				return
			}
		}
		select {
		case <-r.Context().Done():
			return
		case _, ok := <-notify:
			if !ok {
				return
			}
		}
	}
}
