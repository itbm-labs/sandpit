package server

import (
	"bufio"
	"net/http"
	"os"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/ocsf"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The OCSF export of the audit log and of the event stream (package
// ocsf). Both answer JSON lines (application/x-ndjson), one OCSF record on
// each line.

// Limits of GET /v1/policy/log/ocsf.
const (
	ocsfLogDefault = 1000
	ocsfLogMax     = 100000
)

// ndjson is the media type of the OCSF answers.
const ndjson = "application/x-ndjson"

// ocsfHostname and ocsfUser are the host name and the user name of the
// daemon in OCSF records. They are read one time.
var (
	ocsfHostname = sync.OnceValue(func() string {
		h, err := os.Hostname()
		if err != nil {
			return ""
		}
		return h
	})
	ocsfUser = sync.OnceValue(func() string {
		u, err := user.Current()
		if err != nil {
			return ""
		}
		return u.Username
	})
)

// ocsfMeta returns the facts about the daemon that OCSF records need. A
// verified organisation policy bundle gives its name and serial number.
func (s *server) ocsfMeta() ocsf.Meta {
	m := ocsf.Meta{Hostname: ocsfHostname(), Version: version.Version, User: ocsfUser()}
	if s.opts.Org != nil {
		if _, st := s.opts.Org.Current(); st.State == orgpolicy.StateActive || st.State == orgpolicy.StateExpired {
			m.OrgPolicy, m.OrgSerial = st.Name, st.Serial
		}
	}
	return m
}

// GetPolicyLogOCSF implements api.ServerInterface. It answers the records
// of GET /v1/policy/log as OCSF records, oldest first.
func (s *server) GetPolicyLogOCSF(w http.ResponseWriter, r *http.Request, params api.GetPolicyLogOCSFParams) {
	q := audit.Query{
		Sandbox: s.sandboxName(r.Context(), deref(params.Sandbox)),
		Limit:   ocsfLogDefault,
	}
	if params.Decision != nil {
		switch *params.Decision {
		case api.GetPolicyLogOCSFParamsDecisionAllow, api.GetPolicyLogOCSFParamsDecisionDeny:
			q.Decision = string(*params.Decision)
		default:
			s.writeError(w, r, invalid("decision must be allow or deny, not %q", *params.Decision))
			return
		}
	}
	if params.Since != nil {
		q.Since = *params.Since
	}
	if params.Until != nil {
		q.Until = *params.Until
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && q.Until.Before(q.Since) {
		s.writeError(w, r, invalid("until must not be before since"))
		return
	}
	match, err := logFilter(params.Host, params.Rule)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	q.Match = match
	if params.Limit != nil {
		switch {
		case *params.Limit < 0:
			s.writeError(w, r, invalid("limit must not be negative"))
			return
		case *params.Limit > ocsfLogMax:
			q.Limit = ocsfLogMax
		case *params.Limit > 0:
			q.Limit = *params.Limit
		}
	}
	recs, err := s.opts.Audit.Query(q)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	m := s.ocsfMeta()
	h := w.Header()
	h.Set("Content-Type", ndjson)
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	// The answer can be large. Each write gets its own deadline
	// (deadlineWriter in diff.go), so that a client that stops reading
	// does not hold the records for ever.
	bw := bufio.NewWriterSize(&deadlineWriter{w: w, rc: http.NewResponseController(w)}, 64<<10)
	for _, rec := range recs {
		b, err := ocsf.Marshal(ocsf.FromAudit(rec, m))
		if err != nil {
			continue
		}
		if _, err := bw.Write(append(b, '\n')); err != nil {
			return
		}
	}
	_ = bw.Flush()
}

// streamEventsOCSF writes the event stream as OCSF records, one on each
// line. GetEvents calls it for format=ocsf. It has the filters, the replay
// (Last-Event-ID) and the redaction of GetEvents. An event that gives no
// OCSF record is not sent. An empty line keeps the connection open: a
// reader skips empty lines.
func (s *server) streamEventsOCSF(w http.ResponseWriter, r *http.Request, params api.GetEventsParams) {
	traceHook("streamEventsOCSF")
	var after int64
	if v := strings.TrimSpace(deref(params.LastEventID)); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			s.writeError(w, r, invalid("Last-Event-ID must be a sequence number"))
			return
		}
		after = n
	}
	var types []string
	for _, t := range strings.Split(deref(params.Types), ",") {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(types, t) {
			types = append(types, t)
		}
	}
	ctx := r.Context()
	f := events.Filter{Types: types, Sandbox: s.sandboxName(ctx, deref(params.Sandbox)), AfterSeq: after}
	ch, unsubscribe := s.opts.Bus.Subscribe(f)
	defer func() { unsubscribe() }()
	s.streams.Add(1)
	defer s.streams.Add(-1)

	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", ndjson)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	write := func(b []byte) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
		if _, err := w.Write(b); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	// send writes the record of an event. It returns false when the
	// client is gone.
	send := func(e events.Event) bool {
		if !s.redactEvent(r, &e) {
			return true
		}
		rec, ok := ocsf.FromEvent(e, s.ocsfMeta())
		if !ok {
			return true
		}
		b, err := ocsf.Marshal(rec)
		if err != nil {
			return true
		}
		return write(append(b, '\n'))
	}
	// Send the headers now, so that the client knows that the stream is
	// open before the first event.
	_ = rc.SetWriteDeadline(time.Now().Add(streamWriteTimeout))
	if rc.Flush() != nil {
		return
	}
	// The bus copies the replay into the buffer of the channel and drops
	// what does not fit. When the buffer is full, send it, and subscribe
	// again after the last event sent, until the replay fits.
	for after > 0 && cap(ch) > 0 && len(ch) == cap(ch) {
		last := f.AfterSeq
		for n := len(ch); n > 0; n-- {
			e, ok := <-ch
			if !ok {
				return
			}
			last = e.Seq
			if !send(e) {
				return
			}
		}
		unsubscribe()
		f.AfterSeq = last
		ch, unsubscribe = s.opts.Bus.Subscribe(f)
	}
	tick := time.NewTicker(s.keepAlive)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !write([]byte("\n")) {
				return
			}
		case e, ok := <-ch:
			if !ok {
				return
			}
			if !send(e) {
				return
			}
		}
	}
}
