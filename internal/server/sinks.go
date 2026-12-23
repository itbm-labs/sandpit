package server

import (
	"maps"
	"math"
	"net/http"
	"slices"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/sinks"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The event sinks (Options.Sinks, package sinks). GET /v1/system/sinks
// lists the sinks of the settings and of the organisation policy, with
// their state. PUT /v1/system/sinks/{name}/credential sets the credential
// headers of a sink of type otlp or http. The daemon keeps the header
// values in the secret store. An organisation sink and a sink of the
// settings with the same name have separate credentials, so a credential
// never goes from one owner to the endpoint of the other. No answer, log
// message or error holds a header value.

// SinkService gives the event sinks (Options.Sinks).
type SinkService interface {
	// SinkStatus returns the state of each event sink: the sinks of the
	// organisation policy first, then the sinks of the settings.
	SinkStatus() []sinks.Status
	// SetSinkCredential stores the credential headers of the sink that
	// has this name now: of the organisation sink when there is one,
	// else of the sink of the settings. No headers remove the credential.
	// The error never holds a header value.
	SetSinkCredential(name string, headers map[string]string) error
}

// Limits of the text of a sink in the list.
const (
	// maxSinkWord is the largest name, type, protocol, format or event
	// type, in bytes.
	maxSinkWord = 64
	// maxSinkError is the largest error text, in bytes.
	maxSinkError = 1024
)

// errNoSinks is the error of a credential change when the daemon has no
// event sinks.
func errNoSinks() *apiError {
	return unavailable("The event sinks of the daemon did not start, so the daemon cannot change a sink credential.").
		withHint("Read the daemon log, and restart the daemon.")
}

// ListEventSinks implements api.ServerInterface. With no Options.Sinks,
// the list is empty.
func (s *server) ListEventSinks(w http.ResponseWriter, _ *http.Request) {
	items := []api.EventSink{}
	if s.opts.Sinks != nil {
		for _, st := range s.opts.Sinks.SinkStatus() {
			items = append(items, apiEventSink(st))
		}
	}
	writeJSON(w, http.StatusOK, api.EventSinkList{Items: items})
}

// apiEventSink converts the state of a sink. The last error can hold text
// of a collector, so each text is clean and short. A state that is not
// known becomes failing.
func apiEventSink(st sinks.Status) api.EventSink {
	out := api.EventSink{
		Name:      pluginText(st.Name, maxSinkWord),
		Type:      api.EventSinkType(pluginText(st.Type, maxSinkWord)),
		Format:    api.EventSinkFormat(pluginText(st.Format, maxSinkWord)),
		State:     api.EventSinkState(st.State),
		Locked:    st.Locked,
		Delivered: ptr(clampInt64(st.Delivered)),
		Dropped:   ptr(clampInt64(st.Dropped)),
		Failed:    ptr(clampInt64(st.Failed)),
		Queued:    ptr(max(st.Queued, 0)),
		LastError: ptrIf(pluginText(st.LastError, maxSinkError)),
	}
	switch out.State {
	case api.EventSinkStateOk, api.EventSinkStateFailing, api.EventSinkStateDisabled:
	default:
		out.State = api.EventSinkStateFailing
	}
	if p := pluginText(st.Protocol, maxSinkWord); p != "" {
		out.Protocol = ptr(api.EventSinkProtocol(p))
	}
	if len(st.Types) > 0 {
		types := make([]string, 0, min(len(st.Types), config.MaxSinkTypes))
		for _, t := range st.Types {
			if len(types) == config.MaxSinkTypes {
				break
			}
			if t = pluginText(t, maxSinkWord); t != "" {
				types = append(types, t)
			}
		}
		out.Types = slicePtr(types)
	}
	if !st.LastSuccess.IsZero() {
		out.LastSuccess = timePtr(st.LastSuccess)
	}
	return out
}

// clampInt64 converts a counter for the API.
func clampInt64(n uint64) int64 {
	if n > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(n)
}

// validSinkName tells if s is the name of an event sink: 1 to 32 lower
// case letters, digits and "-", as config.EventSink.Validate requires.
func validSinkName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// PutEventSinkCredential implements api.ServerInterface. Headers go only
// to a sink of type otlp or http that the daemon has now. An empty
// headers object removes the credential of the name, also when no sink
// has the name.
func (s *server) PutEventSinkCredential(w http.ResponseWriter, r *http.Request, name string, _ api.PutEventSinkCredentialParams) {
	var body api.EventSinkCredential
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	if !validSinkName(name) {
		s.writeError(w, r, invalid("the sink name must be 1 to 32 lower case letters, digits and \"-\""))
		return
	}
	if body.Headers == nil {
		s.writeError(w, r, invalid("headers is required; an empty object removes the credential"))
		return
	}
	if s.opts.Sinks == nil {
		s.writeError(w, r, errNoSinks())
		return
	}
	if len(body.Headers) > 0 {
		if err := s.checkCredentialSink(name); err != nil {
			s.writeError(w, r, err)
			return
		}
		if err := sinks.ValidateCredentialHeaders(body.Headers); err != nil {
			// The error can name a header, but it holds no value.
			s.writeError(w, r, invalid("%s", err.Error()))
			return
		}
	}
	if err := s.opts.Sinks.SetSinkCredential(name, body.Headers); err != nil {
		s.writeError(w, r, err)
		return
	}
	if len(body.Headers) == 0 {
		s.log.Info("event sink credential removed", "sink", name)
	} else {
		// Log the header names only, never a value.
		names := slices.Sorted(maps.Keys(body.Headers))
		for i, n := range names {
			names[i] = http.CanonicalHeaderKey(n)
		}
		s.log.Info("event sink credential set", "sink", name, "headers", names)
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkCredentialSink checks that the sink with this name can send
// credential headers: the daemon has the sink, and its type is otlp or
// http.
func (s *server) checkCredentialSink(name string) error {
	for _, st := range s.opts.Sinks.SinkStatus() {
		if st.Name != name {
			continue
		}
		if st.Type != config.SinkOTLP && st.Type != config.SinkHTTP {
			return invalid("the sink %s has the type %s; only sinks of type otlp and http send credential headers", name, pluginText(st.Type, maxSinkWord))
		}
		return nil
	}
	return notFound("no event sink has the name %s", name).
		withHint("List the sinks with: sandpit system sinks ls")
}
