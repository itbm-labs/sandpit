package ocsf

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/events"
)

// baseFields are the data fields of the event types that map to Base
// Event. A record keeps only these fields of the data, under
// unmapped.sandpit.data. A name "a.b" is the field b of the object a. A
// field keeps a string, a number or a boolean value. Other values are
// dropped.
//
// The fields leave out what can hold a secret: the URL of an oauth.browser
// event (the host and the path stay), and the login of an operation.
var baseFields = map[string][]string{
	events.TypeOperation: {"id", "kind", "target", "state", "progress", "created_at", "finished_at",
		"error.code", "error.message", "error.hint", "error.reason",
		"sandbox.id", "sandbox.name", "sandbox.agent", "sandbox.mode", "sandbox.backend", "sandbox.state",
		"template.id", "template.ref", "template.digest"},
	events.TypePortState:           {"sandbox", "host_ip", "host_port", "guest_port", "protocol", "state", "error"},
	events.TypePortListen:          {"sandbox", "guest_port", "state", "process", "agent"},
	events.TypeSSHSignature:        {"sandbox", "fingerprint", "comment", "purpose", "decision", "scope"},
	events.TypeReview:              {"sandbox", "action", "applied", "discarded", "refused", "conflicts"},
	events.TypeOAuthBrowser:        {"sandbox", "decision", "reason", "host", "path", "login", "redirect_port"},
	events.TypeOAuthLogin:          {"id", "origin", "scope", "service", "state", "error", "account_email"},
	events.TypeOAuthRefresh:        {"scope", "service", "ok", "error"},
	events.TypeKitPhase:            {"sandbox", "phase", "step", "state", "error"},
	events.TypeSSHSession:          {"sandbox", "session", "state", "bytes_in", "bytes_out", "duration_ms", "error"},
	events.TypeMCPServer:           {"sandbox", "server", "state", "error"},
	events.TypeDisplayConnected:    displayFields,
	events.TypeDisplayDisconnected: displayFields,
	// The message of both types is a text of the agent, for example the
	// first line of its answer, so a record does not have it.
	events.TypeAgentState:   {"sandbox", "agent", "state", "previous", "since", "source", "guess"},
	events.TypeNotification: {"sandbox", "task", "agent", "event", "title", "shown_by"},
}

// displayFields are the data fields of the display events.
var displayFields = []string{"sandbox", "viewer", "client", "viewers", "bytes_in", "bytes_out", "duration_ms", "error"}

// baseData holds the data of a Base Event record.
type baseData struct {
	Sandbox string         `json:"sandbox,omitempty"`
	Data    map[string]any `json:"data"`
}

// maxNumber is the longest number text that a Base Event record keeps.
const maxNumber = 32

func baseEvent(raw []byte, e events.Event, m Meta, src source) (Record, bool) {
	names, ok := baseFields[e.Type]
	if !ok {
		return Record{}, false
	}
	obj, ok := decodeObject(raw)
	if !ok {
		return Record{}, false
	}
	data := make(map[string]any, len(names))
	for _, name := range names {
		parent, field, nested := strings.Cut(name, ".")
		if !nested {
			if v, ok := scalar(obj[name]); ok {
				data[name] = v
			}
			continue
		}
		sub, ok := obj[parent].(map[string]any)
		if !ok {
			continue
		}
		v, ok := scalar(sub[field])
		if !ok {
			continue
		}
		dst, _ := data[parent].(map[string]any)
		if dst == nil {
			dst = map[string]any{}
			data[parent] = dst
		}
		dst[field] = v
	}
	rec := newRecord(ClassBaseEvent, activityOther, e.Type, e.Time, m, src)
	msg := e.Type
	for _, k := range []string{"state", "decision", "action", "event"} {
		if s, ok := data[k].(string); ok && s != "" {
			msg += ": " + s
			break
		}
	}
	rec.Message = cleanText(msg, maxText)
	if s, ok := data["error"].(string); ok && s != "" {
		rec.setStatus(statusFailure, s)
	} else if errObj, ok := data["error"].(map[string]any); ok {
		if s, ok := errObj["message"].(string); ok && s != "" {
			rec.setStatus(statusFailure, s)
		}
	}
	if ok, isBool := data["ok"].(bool); isBool && !ok {
		rec.setStatus(statusFailure, "")
	}
	rec.Unmapped = &Unmapped{Sandpit: baseData{Sandbox: cleanText(e.Sandbox, maxName), Data: data}}
	return rec, true
}

// decodeObject decodes a JSON object. Numbers stay as json.Number, so that
// a large integer keeps all its digits.
func decodeObject(raw []byte) (map[string]any, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var obj map[string]any
	if err := d.Decode(&obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

// scalar returns a clean copy of a decoded JSON value that is a string, a
// number or a boolean.
func scalar(v any) (any, bool) {
	switch v := v.(type) {
	case string:
		return cleanText(v, maxText), true
	case json.Number:
		// A number that a float64 cannot hold breaks many JSON readers.
		if len(v) > maxNumber {
			return nil, false
		}
		if _, err := strconv.ParseFloat(string(v), 64); err != nil {
			return nil, false
		}
		return v, true
	case bool:
		return v, true
	}
	return nil, false
}
