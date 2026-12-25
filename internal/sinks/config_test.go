package sinks

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
)

func TestSpecs(t *testing.T) {
	user := []config.EventSink{
		{Name: "local", Type: config.SinkJSONL, Path: absPath("/tmp/a")},
		{Name: "siem", Type: config.SinkJSONL, Path: absPath("/tmp/b")},
	}
	org := []config.EventSink{
		{Name: "siem", Type: config.SinkSyslog, Network: config.SyslogTCP, Address: "siem.example.com:6514"},
		{Name: "siem", Type: config.SinkJSONL, Path: absPath("/tmp/dup")},
	}
	specs, replaced := Specs(user, org)
	if len(specs) != 2 {
		t.Fatalf("got %d specs, want 2: %+v", len(specs), specs)
	}
	if specs[0].Name != "siem" || !specs[0].Locked || specs[0].Type != config.SinkSyslog {
		t.Errorf("specs[0] = %+v, want the locked organisation sink", specs[0])
	}
	if specs[1].Name != "local" || specs[1].Locked {
		t.Errorf("specs[1] = %+v, want the user sink local", specs[1])
	}
	if !slices.Equal(replaced, []string{"siem"}) {
		t.Errorf("replaced = %v, want [siem]", replaced)
	}
	if specs, replaced := Specs(nil, nil); specs != nil || replaced != nil {
		t.Errorf("Specs(nil, nil) = %v, %v", specs, replaced)
	}
}

func TestSpecEqual(t *testing.T) {
	a := Spec{EventSink: config.EventSink{Name: "a", Type: config.SinkJSONL, Path: "/x", Types: []string{"alert"}}}
	b := a
	b.Types = []string{"alert"}
	if !a.equal(b) {
		t.Error("equal specs are not equal")
	}
	for _, change := range []func(*Spec){
		func(s *Spec) { s.Locked = true },
		func(s *Spec) { s.Path = "/y" },
		func(s *Spec) { s.Types = nil },
		func(s *Spec) { s.Queue = 100 },
		func(s *Spec) { s.Format = config.SinkFormatOCSF },
	} {
		c := a
		c.Types = slices.Clone(a.Types)
		change(&c)
		if a.equal(c) {
			t.Errorf("changed spec %+v is equal", c)
		}
	}
}

// Each event type of package events must be in eventTypes and have a
// shape, so that a new event type gets a decision: does it go to sinks,
// and with which fields?
func TestEventTypesCoverPackageEvents(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "../events/events.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, sp := range g.Specs {
			vs := sp.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "Type") || i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok {
					continue
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				found = append(found, v)
			}
		}
	}
	if len(found) < 17 {
		t.Fatalf("found only %d event types in events.go: %v", len(found), found)
	}
	for _, typ := range found {
		if !knownType(typ) {
			t.Errorf("event type %q is not in eventTypes", typ)
		}
	}
	for _, typ := range eventTypes {
		if _, ok := shapes[typ]; !ok {
			t.Errorf("event type %q has no shape", typ)
		}
		if !slices.Contains(found, typ) {
			t.Errorf("eventTypes has %q, which events.go does not have", typ)
		}
	}
	if len(shapes) != len(eventTypes) {
		t.Errorf("%d shapes for %d event types", len(shapes), len(eventTypes))
	}
	got := EventTypes()
	got[0] = "changed"
	if eventTypes[0] == "changed" {
		t.Error("EventTypes returns the internal slice")
	}
}

// decode decodes JSON into a map, for the tests.
func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not a JSON object: %v: %s", err, b)
	}
	return m
}

func TestCleanDataRemovesURLs(t *testing.T) {
	p := approvals.Pending{
		ID: "ap1", Kind: approvals.KindBrowser, Sandbox: "box", Host: "login.example.com", Port: 443,
		Browser: &approvals.BrowserRequest{URL: "https://login.example.com/auth?code=SECRET&state=S", Host: "login.example.com", Path: "/auth", Login: true},
		State:   "pending",
	}
	for _, data := range []any{p, &p} {
		b := cleanData(events.TypeApprovalRequested, data)
		if strings.Contains(string(b), "SECRET") || strings.Contains(string(b), "url") {
			t.Errorf("approval data has the URL: %s", b)
		}
		m := decode(t, b)
		br, _ := m["browser"].(map[string]any)
		if br["host"] != "login.example.com" || br["path"] != "/auth" || br["login"] != true {
			t.Errorf("browser = %v, want host, path and login", br)
		}
		if m["id"] != "ap1" || m["state"] != "pending" {
			t.Errorf("approval data = %v", m)
		}
	}
	ob := events.OAuthBrowser{Sandbox: "box", Decision: events.OAuthBrowserNotOpened, Host: "h", Path: "/p", Login: true,
		URL: "https://h/p?token=SECRET"}
	b := cleanData(events.TypeOAuthBrowser, ob)
	if strings.Contains(string(b), "SECRET") || strings.Contains(string(b), `"url"`) {
		t.Errorf("oauth.browser data has the URL: %s", b)
	}
	if m := decode(t, b); m["host"] != "h" || m["decision"] != events.OAuthBrowserNotOpened {
		t.Errorf("oauth.browser data = %v", m)
	}
}

func TestCleanDataShapes(t *testing.T) {
	for _, tc := range []struct {
		name string
		typ  string
		data any
		want string
	}{
		{
			name: "unknown fields go",
			typ:  events.TypeSandboxState,
			data: map[string]any{"id": "1", "name": "box", "state": "running", "error": "", "env": map[string]string{"TOKEN": "x"}},
			want: `{"error":"","id":"1","name":"box","state":"running"}`,
		},
		{
			name: "a field with an object in place of a scalar goes",
			typ:  events.TypeSandboxState,
			data: map[string]any{"id": map[string]any{"a": 1}, "name": []any{"x"}},
			want: `{}`,
		},
		{
			name: "operation keeps few sandbox fields",
			typ:  events.TypeOperation,
			data: map[string]any{
				"id": "op1", "kind": "sandbox.create", "state": "succeeded",
				"error":    map[string]any{"code": "invalid", "message": "m", "secret": "x"},
				"sandbox":  map[string]any{"id": "s1", "name": "box", "workspace": "/home/me/p", "env": map[string]any{"K": "V"}, "mounts": []any{}},
				"template": map[string]any{"id": "abc", "ref": "r", "digest": "sha256:1", "labels": map[string]any{}},
			},
			want: `{"error":{"code":"invalid","message":"m"},"id":"op1","kind":"sandbox.create","sandbox":{"id":"s1","name":"box"},"state":"succeeded","template":{"digest":"sha256:1","id":"abc","ref":"r"}}`,
		},
		{
			name: "alert details",
			typ:  events.TypeAlert,
			data: events.Alert{Kind: "disk-limit", Message: "full", Details: map[string]string{"used": "10"}},
			want: `{"details":{"used":"10"},"kind":"disk-limit","message":"full"}`,
		},
		{
			name: "alert details keep only scalars",
			typ:  events.TypeAlert,
			data: map[string]any{"kind": "k", "details": map[string]any{"a": "1", "b": map[string]any{"c": 1}}},
			want: `{"details":{"a":"1"},"kind":"k"}`,
		},
		{
			name: "large integers keep their digits",
			typ:  events.TypeOrgPolicy,
			data: events.OrgPolicyEvent{State: events.OrgPolicyActive, Serial: 9007199254740993},
			want: `{"serial":9007199254740993,"state":"active"}`,
		},
		{
			name: "kit approval lists",
			typ:  events.TypeApprovalResolved,
			data: approvals.Pending{ID: "k1", Kind: approvals.KindKit, Kit: &approvals.KitRequest{
				Identity: "id", Refs: []string{"r1", "r2"},
				Widenings: []approvals.KitWidening{{Kind: "network.runtime.allow", Type: "network-policy@2", Detail: "example.com"}},
				Optional:  []approvals.KitCapability{{Type: "port@1", Name: "web"}},
			}},
			want: `{"created_at":"0001-01-01T00:00:00Z","expires_at":"0001-01-01T00:00:00Z","host":"","id":"k1","kind":"kit","kit":{"identity":"id","optional":[{"name":"web","type":"port@1"}],"refs":["r1","r2"],"widenings":[{"detail":"example.com","kind":"network.runtime.allow","type":"network-policy@2"}]},"port":0,"sandbox":"","state":""}`,
		},
		{
			name: "lists drop values of the wrong kind",
			typ:  events.TypeApprovalResolved,
			data: map[string]any{"kit": map[string]any{"refs": []any{"a", map[string]any{}, 1}, "widenings": []any{"x", map[string]any{"kind": "k", "x": 1}}}},
			want: `{"kit":{"refs":["a",1],"widenings":[{"kind":"k"}]}}`,
		},
		{
			name: "process keeps only the program",
			typ:  events.TypeApprovalRequested,
			data: approvals.Pending{ID: "n1", Process: &approvals.ProcessInfo{PID: 7, Command: "/usr/bin/curl -H token=SECRET https://x", User: "agent"}},
			want: `{"created_at":"0001-01-01T00:00:00Z","expires_at":"0001-01-01T00:00:00Z","host":"","id":"n1","kind":"","port":0,"process":{"command":"/usr/bin/curl","pid":7,"user":"agent"},"sandbox":"","state":""}`,
		},
		{
			name: "process command of the wrong kind",
			typ:  events.TypeApprovalRequested,
			data: map[string]any{"process": map[string]any{"command": 1, "pid": 2}},
			want: `{"process":{"pid":2}}`,
		},
		{
			name: "empty process command",
			typ:  events.TypeApprovalRequested,
			data: map[string]any{"process": map[string]any{"command": "  "}},
			want: `{"process":{"command":""}}`,
		},
		{
			name: "data that is not an object",
			typ:  events.TypeAlert,
			data: "text",
			want: `{}`,
		},
		{
			name: "nil data",
			typ:  events.TypeAlert,
			data: nil,
			want: `{}`,
		},
		{
			name: "data that does not marshal",
			typ:  events.TypeAlert,
			data: map[string]any{"kind": make(chan int)},
			want: `{}`,
		},
		{
			name: "a type with no shape",
			typ:  "made.up",
			data: map[string]any{"a": 1},
			want: `{}`,
		},
		{
			name: "network decision",
			typ:  events.TypeNetworkDecision,
			data: audit.Record{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Sandbox: "box", Host: "example.com", Port: 443, Decision: "deny",
				RuleID: "builtin:default-deny", MCPTool: "t"},
			want: `{"bytes_received":0,"bytes_sent":0,"decision":"deny","duration_ms":0,"host":"example.com","mcp_tool":"t","path_type":"","port":443,"rule_id":"builtin:default-deny","sandbox":"box","time":"2026-01-02T03:04:05Z"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(cleanData(tc.typ, tc.data)); got != tc.want {
				t.Errorf("cleanData() =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

func TestFormatSandpit(t *testing.T) {
	e := events.Event{Seq: 42, Time: time.Date(2026, 3, 4, 5, 6, 7, 8, time.FixedZone("x", 3600)), Type: events.TypeAlert, Sandbox: "box",
		Data: events.Alert{Kind: "k", Message: "m"}}
	b, ok := FormatSandpit(e)
	if !ok {
		t.Fatal("FormatSandpit() = false")
	}
	want := `{"seq":42,"time":"2026-03-04T04:06:07.000000008Z","type":"alert","sandbox":"box","data":{"kind":"k","message":"m"}}`
	if string(b) != want {
		t.Errorf("FormatSandpit() =\n%s\nwant\n%s", b, want)
	}
	e.Sandbox = ""
	b, _ = FormatSandpit(e)
	if strings.Contains(string(b), "sandbox") {
		t.Errorf("an event with no sandbox has the field: %s", b)
	}
	if _, ok := FormatSandpit(events.Event{Type: "made.up"}); ok {
		t.Error("FormatSandpit() of an unknown type = true")
	}
}
