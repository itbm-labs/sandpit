package sinks

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

// Spec is one event sink for the manager: an entry of the event_sinks
// setting or an event sink of the organisation policy.
type Spec struct {
	config.EventSink
	// Locked is true for a sink of the organisation policy. The user
	// cannot change or remove such a sink.
	Locked bool
	// Problem tells why the sink cannot run, or is empty. The manager
	// disables such a sink.
	Problem string
}

// equal tells if two specs give the same sink. It compares all fields, so
// a new field of config.EventSink also counts.
func (s Spec) equal(o Spec) bool { return reflect.DeepEqual(s, o) }

// Specs returns the sinks of the settings (user) and of the organisation
// policy (org), for Manager.Apply. The sinks of the organisation come
// first and are locked. A user sink with the name of an organisation sink
// is not in the result: the organisation sink replaces it. Specs returns
// the names of the user sinks that it removed. A user sink with an error
// (config.SinkProblems) has a Problem.
func Specs(user, org []config.EventSink) (specs []Spec, replaced []string) {
	names := make(map[string]bool, len(org))
	for _, e := range org {
		if names[e.Name] {
			continue
		}
		names[e.Name] = true
		specs = append(specs, Spec{EventSink: e, Locked: true})
	}
	problems := config.SinkProblems(user)
	for i, e := range user {
		sp := Spec{EventSink: e}
		if err := problems[i]; err != nil {
			sp.Problem = err.Error()
		} else if names[e.Name] {
			replaced = append(replaced, e.Name)
			continue
		}
		specs = append(specs, sp)
	}
	return specs, replaced
}

// eventTypes are the event types that a sink can get: an allow-list. An
// event of another type never goes to a sink, because the manager cannot
// know that its data is safe to send to another host.
var eventTypes = []string{
	events.TypeSandboxState,
	events.TypeNetworkDecision,
	events.TypeApprovalRequested,
	events.TypeApprovalResolved,
	events.TypeAlert,
	events.TypeOperation,
	events.TypePortState,
	events.TypePortListen,
	events.TypeSSHSignature,
	events.TypeReview,
	events.TypeOAuthBrowser,
	events.TypeOAuthLogin,
	events.TypeOAuthRefresh,
	events.TypeToken,
	events.TypeKitPhase,
	events.TypeSSHSession,
	events.TypeMCPServer,
	events.TypeOrgPolicy,
	events.TypeDisplayConnected,
	events.TypeDisplayDisconnected,
	events.TypeAgentState,
	events.TypeNotification,
}

// EventTypes returns the event types that a sink can get, in a fixed
// order. The types key of a sink selects from these types. A sink never
// gets an event of another type.
func EventTypes() []string { return slices.Clone(eventTypes) }

// knownType tells if a sink can get events of type t.
func knownType(t string) bool { return slices.Contains(eventTypes, t) }

// Data fields.
//
// The record of the sandpit format holds the data of the event. The
// manager does not copy the data as it is: it reads the JSON form of the
// data and keeps only the fields of the shape of the event type. So a new
// field of an event goes to a sink only when this file names it, and a
// field that can hold a secret or a full URL never goes. For example, the
// shapes do not have the URL of an oauth.browser event or of a browser
// approval: the host and the path stay. The process of an approval keeps
// only the program of its command line, not the arguments. An operation
// event keeps only a few fields of its sandbox and its template.

// fieldKind tells which values a data field can have.
type fieldKind int

const (
	// scalar is a string, a number, true, false or null.
	scalar fieldKind = iota
	// scalars is a list of scalars.
	scalars
	// dict is an object with any keys and scalar values.
	dict
	// object is an object with the fields of its shape.
	object
	// objects is a list of objects with the fields of their shape.
	objects
	// program is a command line, of which only the first word (the
	// program) stays. The arguments can hold a secret.
	program
)

// field is a data field of a shape.
type field struct {
	kind fieldKind
	// shape is the shape of an object or of the objects of a list.
	shape shape
}

// shape gives the fields of an object that a sink gets.
type shape map[string]field

// fields returns a shape with scalar fields of these names.
func fields(names ...string) shape {
	s := make(shape, len(names))
	for _, n := range names {
		s[n] = field{kind: scalar}
	}
	return s
}

// with adds a field to the shape, and returns the shape.
func (s shape) with(name string, f field) shape {
	s[name] = f
	return s
}

// approvalShape is the shape of an approvals.Pending. It has no URL of a
// browser approval.
var approvalShape = fields("id", "kind", "sandbox", "host", "ip", "port", "path_type", "warning", "state", "created_at", "expires_at").
	with("process", field{kind: object, shape: fields("pid", "user").with("command", field{kind: program})}).
	with("ssh", field{kind: object, shape: fields("key_fingerprint", "key_type", "key_comment", "purpose", "user", "namespace", "server_host_key")}).
	with("browser", field{kind: object, shape: fields("host", "path", "login")}).
	with("kit", field{kind: object, shape: fields("identity", "display_name", "more").
		with("refs", field{kind: scalars}).
		with("widenings", field{kind: objects, shape: fields("kind", "type", "detail", "warning")}).
		with("optional", field{kind: objects, shape: fields("type", "name", "kit", "group", "description")})})

// shapes gives the data fields of each event type of eventTypes.
var shapes = map[string]shape{
	events.TypeSandboxState: fields("id", "name", "state", "error"),
	events.TypeNetworkDecision: fields("time", "sandbox", "host", "ip", "port", "path_type", "decision", "rule_id", "reason", "kind",
		"bytes_sent", "bytes_received", "duration_ms", "method", "path", "status", "count", "since", "mcp_server", "mcp_tool", "mcp_method"),
	events.TypeApprovalRequested: approvalShape,
	events.TypeApprovalResolved:  approvalShape,
	events.TypeAlert:             fields("kind", "message").with("details", field{kind: dict}),
	events.TypeOperation: fields("id", "kind", "target", "state", "progress", "created_at", "finished_at").
		with("error", field{kind: object, shape: fields("code", "message", "hint", "reason")}).
		with("sandbox", field{kind: object, shape: fields("id", "name", "agent", "mode", "backend", "state", "error")}).
		with("template", field{kind: object, shape: fields("id", "ref", "digest")}),
	events.TypePortState:           fields("sandbox", "host_ip", "host_port", "guest_port", "protocol", "state", "error"),
	events.TypePortListen:          fields("sandbox", "guest_port", "state", "process", "agent"),
	events.TypeSSHSignature:        fields("sandbox", "fingerprint", "comment", "purpose", "decision", "scope"),
	events.TypeReview:              fields("sandbox", "action", "applied", "discarded", "refused", "conflicts"),
	events.TypeOAuthBrowser:        fields("sandbox", "decision", "reason", "host", "path", "login", "redirect_port"),
	events.TypeOAuthLogin:          fields("id", "origin", "scope", "service", "state", "error", "account_email"),
	events.TypeOAuthRefresh:        fields("scope", "service", "ok", "error"),
	events.TypeToken:               fields("action", "id", "name", "scope", "transport"),
	events.TypeKitPhase:            fields("sandbox", "phase", "step", "state", "error"),
	events.TypeSSHSession:          fields("sandbox", "session", "state", "bytes_in", "bytes_out", "duration_ms", "error"),
	events.TypeMCPServer:           fields("sandbox", "server", "state", "error"),
	events.TypeOrgPolicy:           fields("state", "name", "serial", "error"),
	events.TypeDisplayConnected:    displayShape,
	events.TypeDisplayDisconnected: displayShape,
	// The message of both types is a text of the agent, for example the
	// first line of its answer. It never goes to a sink.
	events.TypeAgentState:   fields("sandbox", "agent", "state", "previous", "since", "source", "guess"),
	events.TypeNotification: fields("sandbox", "task", "agent", "event", "title", "shown_by"),
}

// displayShape is the shape of the display events.
var displayShape = fields("sandbox", "viewer", "client", "viewers", "bytes_in", "bytes_out", "duration_ms", "error")

// cleanData returns the JSON form of the data of an event of type typ,
// with only the fields of the shape of typ. Data that is not a JSON
// object, and the data of a type with no shape, give an empty object.
func cleanData(typ string, data any) json.RawMessage {
	sh, ok := shapes[typ]
	if !ok {
		return json.RawMessage("{}")
	}
	b, err := json.Marshal(data)
	if err != nil {
		return json.RawMessage("{}")
	}
	m, ok := decodeObject(b)
	if !ok {
		return json.RawMessage("{}")
	}
	out, err := json.Marshal(sh.filter(m))
	if err != nil {
		return json.RawMessage("{}")
	}
	return out
}

// decodeObject decodes a JSON object. Numbers stay as json.Number, so that
// a large integer keeps all its digits.
func decodeObject(b []byte) (map[string]any, bool) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

// filter returns the fields of m that the shape has, with the values that
// their kind allows. It drops a field with another kind of value.
func (s shape) filter(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		f, ok := s[k]
		if !ok {
			continue
		}
		if v, ok := f.value(v); ok {
			out[k] = v
		}
	}
	return out
}

// value returns v when the field allows it, cut to the allowed parts.
func (f field) value(v any) (any, bool) {
	switch f.kind {
	case scalar:
		return v, isScalar(v)
	case scalars:
		l, ok := v.([]any)
		if !ok {
			return nil, false
		}
		out := make([]any, 0, len(l))
		for _, e := range l {
			if isScalar(e) {
				out = append(out, e)
			}
		}
		return out, true
	case dict:
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		out := make(map[string]any, len(m))
		for k, e := range m {
			if isScalar(e) {
				out[k] = e
			}
		}
		return out, true
	case object:
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		return f.shape.filter(m), true
	case objects:
		l, ok := v.([]any)
		if !ok {
			return nil, false
		}
		out := make([]any, 0, len(l))
		for _, e := range l {
			if m, ok := e.(map[string]any); ok {
				out = append(out, f.shape.filter(m))
			}
		}
		return out, true
	case program:
		s, ok := v.(string)
		if !ok {
			return nil, false
		}
		if words := strings.Fields(s); len(words) > 0 {
			return words[0], true
		}
		return "", true
	}
	return nil, false
}

// isScalar tells if a decoded JSON value is a string, a number, a boolean
// or null.
func isScalar(v any) bool {
	switch v.(type) {
	case nil, string, json.Number, bool:
		return true
	}
	return false
}
