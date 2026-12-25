package ocsf

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/events"
)

// checkFuzzRecord checks a record of a fuzz input: it must marshal to
// valid JSON on one line, pass the schema check, and hold no control
// character.
func checkFuzzRecord(t *testing.T, rec Record) {
	b, err := Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !json.Valid(b) || !utf8.Valid(b) || strings.ContainsAny(string(b), "\n\r") {
		t.Fatalf("bad JSON: %q", b)
	}
	if errs := validateRecord(t, b); len(errs) > 0 {
		t.Fatalf("schema: %v\n%s", errs, b)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	walkStrings(v, func(s string) {
		for _, r := range s {
			if r < 0x20 || r == 0x7f || r == ' ' || r == ' ' || r == '‮' {
				t.Fatalf("control character %U in %q", r, s)
			}
		}
	})
}

func walkStrings(v any, fn func(string)) {
	switch v := v.(type) {
	case string:
		fn(v)
	case []any:
		for _, e := range v {
			walkStrings(e, fn)
		}
	case map[string]any:
		for k, e := range v {
			fn(k)
			walkStrings(e, fn)
		}
	}
}

func FuzzFromAudit(f *testing.F) {
	for _, r := range goldenAudit {
		f.Add(r.Sandbox, r.Host, r.IP, r.Port, string(r.PathType), r.Decision, r.RuleID, r.Reason, r.Kind,
			r.BytesSent, r.BytesReceived, r.DurationMS, r.Method, r.Path, r.Status, r.MCPServer, r.MCPTool, r.MCPMethod, r.Count, int64(r.Time.Sub(r.Since)))
	}
	f.Add("", "\xff\x00", "::ffff:1.2.3.4%eth0", uint16(65535), "dns", "allow", "org:x", "\u202e", "credential-misuse",
		int64(-1), int64(1<<62), int64(-5), "get", "/a?b#c", 99999, "", "", "", -1, int64(-1))
	f.Fuzz(func(t *testing.T, sandbox, host, ip string, port uint16, pathType, decision, ruleID, reason, kind string,
		sent, received, duration int64, method, path string, status int, server, tool, mcpMethod string, count int, age int64) {
		r := audit.Record{
			Time: time.Unix(1772359200, 5).UTC(), Sandbox: sandbox, Host: host, IP: ip, Port: port,
			PathType: audit.PathType(pathType), Decision: decision, RuleID: ruleID, Reason: reason, Kind: kind,
			BytesSent: sent, BytesReceived: received, DurationMS: duration, Method: method, Path: path, Status: status,
			MCPServer: server, MCPTool: tool, MCPMethod: mcpMethod, Count: count,
		}
		r.Since = r.Time.Add(-time.Duration(age))
		rec := FromAudit(r, testMeta)
		checkFuzzRecord(t, rec)
		if rec.HTTPRequest != nil && rec.HTTPRequest.URL != nil && strings.ContainsAny(rec.HTTPRequest.URL.Path, "?#") {
			t.Fatalf("the URL has a query: %q", rec.HTTPRequest.URL.Path)
		}
	})
}

func FuzzFromEvent(f *testing.F) {
	for _, e := range goldenEvents {
		b, err := json.Marshal(e.Data)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(e.Type, e.Sandbox, int64(testSeq), b)
	}
	f.Add(events.TypeAlert, "s", int64(1), []byte(`{"kind":"x","details":{"\u0000":"`+"\u202e"+`"}}`))
	f.Add(events.TypeOperation, "", int64(0), []byte(`{"error":{"message":12},"progress":1e400}`))
	f.Add(events.TypeToken, "", int64(-1), []byte(`[]`))
	f.Fuzz(func(t *testing.T, typ, sandbox string, seq int64, data []byte) {
		if !json.Valid(data) {
			return
		}
		e := events.Event{Seq: seq, Time: time.Unix(1772359200, 5).UTC(), Type: typ, Sandbox: sandbox, Data: json.RawMessage(data)}
		rec, ok := FromEvent(e, testMeta)
		if !ok {
			return
		}
		if !KnownType(typ) {
			t.Fatalf("a record for the unknown type %q", typ)
		}
		checkFuzzRecord(t, rec)
		if seq > 0 && rec.Metadata.Sequence != seq {
			t.Fatalf("sequence %d, want %d", rec.Metadata.Sequence, seq)
		}
	})
}
