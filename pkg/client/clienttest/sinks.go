package clienttest

import (
	"fmt"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"sync"
	"weak"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The event sinks. The fake keeps the list and the credentials in memory.
// With no SetEventSinks, the list is empty, as on a daemon with no
// event_sinks. PUT /v1/system/sinks/{name}/credential checks the request
// as the daemon does: headers go only to a sink of the list of type otlp
// or http, and the header names and values follow the rules of the
// daemon. An empty headers object removes the credential. No endpoint
// returns a value: a test reads it with EventSinkCredential.

// Limits of a sink credential, as in the daemon.
const (
	fakeMaxCredHeaders   = 16
	fakeMaxCredName      = 64
	fakeMaxCredValue     = 8 << 10
	fakeMaxCredTotal     = 32 << 10
	fakeSinkNotFoundHint = "List the sinks with: sandpit system sinks ls"
)

// fakeReservedHeaders are the headers that a credential cannot have, in
// lower case, as in the daemon.
var fakeReservedHeaders = []string{
	"accept-encoding", "connection", "content-encoding", "content-length",
	"content-type", "expect", "host", "keep-alive", "proxy-authenticate",
	"proxy-authorization", "proxy-connection", "te", "trailer",
	"transfer-encoding", "upgrade", "user-agent",
}

// sinkFakeState is the event sinks of one fake daemon. s.mu guards it.
type sinkFakeState struct {
	sinks []api.EventSink
	creds map[string]map[string]string
}

// sinkFakeStates holds the event sinks of each fake daemon. Server has no
// field for them, so the fake keeps them here. A weak pointer is the key,
// so the data goes away with the server.
var sinkFakeStates struct {
	mu sync.Mutex
	m  map[weak.Pointer[Server]]*sinkFakeState
}

// sinkState returns the event sinks of s. It makes the data on the first
// call. The caller holds s.mu.
func (s *Server) sinkState() *sinkFakeState {
	wp := weak.Make(s)
	sinkFakeStates.mu.Lock()
	defer sinkFakeStates.mu.Unlock()
	if st := sinkFakeStates.m[wp]; st != nil {
		return st
	}
	if sinkFakeStates.m == nil {
		sinkFakeStates.m = map[weak.Pointer[Server]]*sinkFakeState{}
	}
	st := &sinkFakeState{creds: map[string]map[string]string{}}
	sinkFakeStates.m[wp] = st
	runtime.AddCleanup(s, func(wp weak.Pointer[Server]) {
		sinkFakeStates.mu.Lock()
		delete(sinkFakeStates.m, wp)
		sinkFakeStates.mu.Unlock()
	}, wp)
	return st
}

// SetEventSinks sets the event sinks that GET /v1/system/sinks lists, in
// this order. The credentials stay. Do not call it between Lock and
// Unlock.
func (s *Server) SetEventSinks(items []api.EventSink) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]api.EventSink, len(items))
	for i, e := range items {
		cp[i] = cloneEventSink(e)
	}
	s.sinkState().sinks = cp
}

// EventSinkCredential returns a copy of the credential headers of the
// sink with this name, or nil when it has none. Do not call it between
// Lock and Unlock.
func (s *Server) EventSinkCredential(name string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if h := s.sinkState().creds[name]; h != nil {
		return maps.Clone(h)
	}
	return nil
}

// cloneEventSink returns a deep copy of e.
func cloneEventSink(e api.EventSink) api.EventSink {
	clonePtr := func(p *int64) *int64 {
		if p == nil {
			return nil
		}
		v := *p
		return &v
	}
	e.Delivered, e.Dropped, e.Failed = clonePtr(e.Delivered), clonePtr(e.Dropped), clonePtr(e.Failed)
	if e.Protocol != nil {
		v := *e.Protocol
		e.Protocol = &v
	}
	if e.Types != nil {
		v := slices.Clone(*e.Types)
		e.Types = &v
	}
	if e.Queued != nil {
		v := *e.Queued
		e.Queued = &v
	}
	if e.LastError != nil {
		v := *e.LastError
		e.LastError = &v
	}
	if e.LastSuccess != nil {
		v := *e.LastSuccess
		e.LastSuccess = &v
	}
	return e
}

// ListEventSinks implements api.ServerInterface.
func (s *Server) ListEventSinks(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	st := s.sinkState()
	items := make([]api.EventSink, len(st.sinks))
	for i, e := range st.sinks {
		items[i] = cloneEventSink(e)
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, api.EventSinkList{Items: items})
}

// PutEventSinkCredential implements api.ServerInterface.
func (s *Server) PutEventSinkCredential(w http.ResponseWriter, r *http.Request, name string, _ api.PutEventSinkCredentialParams) {
	var body api.EventSinkCredential
	if !decodeKitBody(w, r, &body) {
		return
	}
	if !fakeSinkName(name) {
		writeError(w, http.StatusBadRequest, "invalid_argument", `the sink name must be 1 to 32 lower case letters, digits and "-"`, "")
		return
	}
	if body.Headers == nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "headers is required; an empty object removes the credential", "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.sinkState()
	if len(body.Headers) == 0 {
		delete(st.creds, name)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	i := slices.IndexFunc(st.sinks, func(e api.EventSink) bool { return e.Name == name })
	if i < 0 {
		writeError(w, http.StatusNotFound, "not_found", "no event sink has the name "+name, fakeSinkNotFoundHint)
		return
	}
	if t := st.sinks[i].Type; t != api.EventSinkTypeOtlp && t != api.EventSinkTypeHTTP {
		writeError(w, http.StatusBadRequest, "invalid_argument",
			fmt.Sprintf("the sink %s has the type %s; only sinks of type otlp and http send credential headers", name, t), "")
		return
	}
	if msg := fakeCredentialHeaders(body.Headers); msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
		return
	}
	st.creds[name] = maps.Clone(body.Headers)
	w.WriteHeader(http.StatusNoContent)
}

// fakeSinkName tells if s is the name of an event sink: 1 to 32 lower
// case letters, digits and "-".
func fakeSinkName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	return strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789-") == ""
}

// fakeCredentialHeaders checks the headers of a credential with the rules
// of the daemon. It returns the error text, which never holds a value,
// or "".
func fakeCredentialHeaders(h map[string]string) string {
	if len(h) > fakeMaxCredHeaders {
		return fmt.Sprintf("the credential has %d headers; the limit is %d", len(h), fakeMaxCredHeaders)
	}
	seen := map[string]bool{}
	total := 0
	for _, name := range slices.Sorted(maps.Keys(h)) {
		if !fakeHeaderName(name) {
			return fmt.Sprintf(`a header name is not valid; use 1 to %d letters, digits, "-", "_" and ".", which start with a letter or a digit`, fakeMaxCredName)
		}
		lower := strings.ToLower(name)
		if slices.Contains(fakeReservedHeaders, lower) || strings.HasPrefix(lower, "grpc-") || strings.HasSuffix(lower, "-bin") {
			return fmt.Sprintf("the header %s is not allowed in a credential; the sink sets it itself, or gRPC does not allow it", name)
		}
		if seen[lower] {
			return fmt.Sprintf("the header %s is in the credential more than once; header names do not use case", name)
		}
		seen[lower] = true
		if !fakeHeaderValue(h[name]) {
			return fmt.Sprintf("the value of the header %s is not valid; use 1 to %d printable ASCII characters, with no space at the start or at the end", name, fakeMaxCredValue)
		}
		total += len(name) + len(h[name])
	}
	if total > fakeMaxCredTotal {
		return fmt.Sprintf("the credential headers have more than %d bytes", fakeMaxCredTotal)
	}
	return ""
}

// fakeHeaderName tells if name can be the name of a credential header.
func fakeHeaderName(name string) bool {
	if name == "" || len(name) > fakeMaxCredName {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case (c == '-' || c == '_' || c == '.') && i > 0:
		default:
			return false
		}
	}
	return true
}

// fakeHeaderValue tells if v can be the value of a credential header.
func fakeHeaderValue(v string) bool {
	if v == "" || len(v) > fakeMaxCredValue || v[0] == ' ' || v[len(v)-1] == ' ' {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] > 0x7e {
			return false
		}
	}
	return true
}
