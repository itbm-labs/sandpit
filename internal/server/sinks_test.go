package server

import (
	"errors"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/sinks"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeSinks is a SinkService with a fixed list. It keeps the credentials
// that the server sets.
type fakeSinks struct {
	status []sinks.Status
	err    error

	mu    sync.Mutex
	creds map[string]map[string]string
	calls int
}

func (f *fakeSinks) SinkStatus() []sinks.Status { return f.status }

func (f *fakeSinks) SetSinkCredential(name string, headers map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return f.err
	}
	if f.creds == nil {
		f.creds = map[string]map[string]string{}
	}
	if len(headers) == 0 {
		delete(f.creds, name)
		return nil
	}
	f.creds[name] = headers
	return nil
}

func (f *fakeSinks) credential(name string) map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.creds[name]
}

func (f *fakeSinks) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestListEventSinksEmpty(t *testing.T) {
	h := newHarness(t)
	var out api.EventSinkList
	h.expect(http.StatusOK, "GET", "/v1/system/sinks", nil, &out)
	if out.Items == nil || len(out.Items) != 0 {
		t.Errorf("items = %#v, want an empty list", out.Items)
	}
}

func TestListEventSinks(t *testing.T) {
	success := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	types := []string{"network.decision", "bad\x1btype", ""}
	for range 70 {
		types = append(types, "alert")
	}
	f := &fakeSinks{status: []sinks.Status{
		{Name: "siem", Type: "otlp", Protocol: "grpc", Format: "ocsf", State: sinks.StateOK, Locked: true,
			Delivered: 12, Dropped: 3, Failed: 1, Queued: 7, LastSuccess: success},
		{Name: "file", Type: "jsonl", Format: "sandpit", Types: types, State: sinks.StateFailing,
			Delivered: math.MaxUint64, LastError: "write failed\n\u202e" + strings.Repeat("e", 2000)},
		{Name: "odd", Type: "http", Format: "sandpit", State: "restarting", Queued: -1},
		{Name: "off", Type: "syslog", Format: "sandpit", State: sinks.StateDisabled, LastError: "Event sinks of type syslog are not available."},
	}}
	h := newHarness(t, func(o *Options) { o.Sinks = f })
	var out api.EventSinkList
	h.expect(http.StatusOK, "GET", "/v1/system/sinks", nil, &out)
	if len(out.Items) != 4 {
		t.Fatalf("items = %+v", out.Items)
	}
	siem := out.Items[0]
	if siem.Name != "siem" || siem.Type != api.EventSinkTypeOtlp || siem.Protocol == nil || *siem.Protocol != api.EventSinkProtocolGRPC ||
		siem.Format != api.EventSinkFormatOcsf || siem.State != api.EventSinkStateOk || !siem.Locked {
		t.Errorf("siem = %+v", siem)
	}
	if deref(siem.Delivered) != 12 || deref(siem.Dropped) != 3 || deref(siem.Failed) != 1 || deref(siem.Queued) != 7 {
		t.Errorf("siem counters = %d %d %d %d", deref(siem.Delivered), deref(siem.Dropped), deref(siem.Failed), deref(siem.Queued))
	}
	if siem.LastSuccess == nil || !siem.LastSuccess.Equal(success) || siem.LastError != nil || siem.Types != nil {
		t.Errorf("siem = %+v", siem)
	}
	file := out.Items[1]
	if file.Protocol != nil || file.Locked || file.State != api.EventSinkStateFailing || file.LastSuccess != nil {
		t.Errorf("file = %+v", file)
	}
	if deref(file.Delivered) != math.MaxInt64 {
		t.Errorf("delivered = %d, want the largest int64", deref(file.Delivered))
	}
	if file.LastError == nil || strings.ContainsAny(*file.LastError, "\n\u202e") || len(*file.LastError) > maxSinkError {
		t.Errorf("last error = %v", file.LastError)
	}
	if file.Types == nil || len(*file.Types) != 64 || (*file.Types)[0] != "network.decision" || (*file.Types)[1] != "bad type" {
		t.Errorf("types = %v", file.Types)
	}
	if odd := out.Items[2]; odd.State != api.EventSinkStateFailing || deref(odd.Queued) != 0 {
		t.Errorf("odd = %+v, want failing with 0 queued", odd)
	}
	if off := out.Items[3]; off.State != api.EventSinkStateDisabled || off.LastError == nil {
		t.Errorf("off = %+v", off)
	}
}

func TestPutEventSinkCredential(t *testing.T) {
	const secret = "Bearer sk-sink-very-secret-1234"
	f := &fakeSinks{status: []sinks.Status{
		{Name: "siem", Type: "otlp", Format: "sandpit", State: sinks.StateOK, Locked: true},
		{Name: "web", Type: "http", Format: "ocsf", State: sinks.StateOK},
		{Name: "file", Type: "jsonl", Format: "sandpit", State: sinks.StateOK},
	}}
	h := newHarness(t, func(o *Options) { o.Sinks = f })
	put := func(name string) string {
		return "/v1/system/sinks/" + name + "/credential"
	}
	h.expect(http.StatusNoContent, "PUT", put("web"), api.EventSinkCredential{Headers: map[string]string{"authorization": secret, "X-Scope-OrgID": "team-a"}}, nil)
	if got := f.credential("web"); got["authorization"] != secret || got["X-Scope-OrgID"] != "team-a" {
		t.Errorf("credential of web = %v", got)
	}
	// An organisation sink can get a credential: the bundle has no
	// secrets.
	h.expect(http.StatusNoContent, "PUT", put("siem"), api.EventSinkCredential{Headers: map[string]string{"Authorization": secret}}, nil)
	if f.credential("siem") == nil {
		t.Error("no credential for the organisation sink")
	}
	// An empty object removes the credential, also of a name with no sink.
	h.expect(http.StatusNoContent, "PUT", put("web"), api.EventSinkCredential{Headers: map[string]string{}}, nil)
	if got := f.credential("web"); got != nil {
		t.Errorf("credential of web after the remove = %v", got)
	}
	h.expect(http.StatusNoContent, "PUT", put("gone"), map[string]any{"headers": map[string]string{}}, nil)

	calls := f.callCount()
	for _, c := range []struct {
		name, path string
		body       any
		status     int
		code, want string
	}{
		{"unknown sink", put("nope"), api.EventSinkCredential{Headers: map[string]string{"Authorization": secret}}, http.StatusNotFound, "not_found", "no event sink has the name nope"},
		{"jsonl sink", put("file"), api.EventSinkCredential{Headers: map[string]string{"Authorization": secret}}, http.StatusBadRequest, "invalid_argument", "only sinks of type otlp and http"},
		{"bad name", put("Bad_Name"), api.EventSinkCredential{Headers: map[string]string{}}, http.StatusBadRequest, "invalid_argument", "sink name"},
		{"no headers", put("web"), map[string]any{}, http.StatusBadRequest, "invalid_argument", "headers is required"},
		{"reserved header", put("web"), api.EventSinkCredential{Headers: map[string]string{"Host": secret}}, http.StatusBadRequest, "invalid_argument", "Host is not allowed"},
		{"bad header name", put("web"), api.EventSinkCredential{Headers: map[string]string{"a b": secret}}, http.StatusBadRequest, "invalid_argument", "header name is not valid"},
		{"bad value", put("web"), api.EventSinkCredential{Headers: map[string]string{"Authorization": secret + "\n"}}, http.StatusBadRequest, "invalid_argument", "value of the header Authorization"},
		{"unknown field", put("web"), map[string]any{"headers": map[string]string{}, "value": secret}, http.StatusBadRequest, "invalid_argument", "unknown field"},
		{"not an object", put("web"), map[string]any{"headers": secret}, http.StatusBadRequest, "invalid_argument", "bad JSON body"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := h.expectError(c.status, c.code, "PUT", c.path, c.body)
			if !strings.Contains(e.Message, c.want) {
				t.Errorf("message %q, want %q", e.Message, c.want)
			}
		})
	}
	if f.callCount() != calls {
		t.Errorf("a refused request changed a credential: %d calls, want %d", f.callCount(), calls)
	}
	e := h.expectError(http.StatusNotFound, "not_found", "PUT", put("nope"), api.EventSinkCredential{Headers: map[string]string{"Authorization": secret}})
	if e.Hint == nil || !strings.Contains(*e.Hint, "sandpit system sinks ls") {
		t.Errorf("hint %v", e.Hint)
	}

	// No answer and no log line holds a value. The log names the
	// headers.
	if strings.Contains(string(h.allBodies()), "sk-sink-very-secret") {
		t.Error("an answer holds the header value")
	}
	logs := h.logs.String()
	if strings.Contains(logs, "sk-sink-very-secret") {
		t.Errorf("the log holds the header value:\n%s", logs)
	}
	if !strings.Contains(logs, "event sink credential set") || !strings.Contains(logs, "X-Scope-Orgid") || !strings.Contains(logs, "event sink credential removed") {
		t.Errorf("the log does not name the change:\n%s", logs)
	}
}

func TestPutEventSinkCredentialErrors(t *testing.T) {
	body := api.EventSinkCredential{Headers: map[string]string{"Authorization": "Bearer abcdef"}}
	t.Run("no service", func(t *testing.T) {
		h := newHarness(t)
		e := h.expectError(http.StatusServiceUnavailable, "unavailable", "PUT", "/v1/system/sinks/web/credential", body)
		if e.Hint == nil {
			t.Error("no hint")
		}
	})
	t.Run("store error", func(t *testing.T) {
		f := &fakeSinks{
			status: []sinks.Status{{Name: "web", Type: "http", Format: "sandpit", State: sinks.StateOK}},
			err:    errors.New("put the credential of the sink in the secret store: the keychain is locked"),
		}
		h := newHarness(t, func(o *Options) { o.Sinks = f })
		e := h.expectError(http.StatusInternalServerError, "internal", "PUT", "/v1/system/sinks/web/credential", body)
		if !strings.Contains(e.Message, "keychain is locked") {
			t.Errorf("message %q", e.Message)
		}
	})
}
