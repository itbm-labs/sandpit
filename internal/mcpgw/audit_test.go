package mcpgw

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
)

// recordLog is an AuditWriter that keeps the records.
type recordLog struct {
	mu   sync.Mutex
	recs []audit.Record
}

func (l *recordLog) Write(r audit.Record) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, r)
}

func (l *recordLog) all() []audit.Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.recs)
}

// json returns the records as JSON, for the grep checks.
func (l *recordLog) json(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(l.all())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// sentAlert is an alert that an alertLog got.
type sentAlert struct {
	Sandbox string
	Alert   events.Alert
}

// alertLog is an Alerter that keeps the alerts.
type alertLog struct {
	mu     sync.Mutex
	alerts []sentAlert
}

func (l *alertLog) Alert(sandbox string, a events.Alert) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.alerts = append(l.alerts, sentAlert{Sandbox: sandbox, Alert: a})
}

func (l *alertLog) all() []sentAlert {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.alerts)
}

func (l *alertLog) json(t *testing.T) string {
	t.Helper()
	b, err := json.Marshal(l.all())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// syncBuffer is a bytes.Buffer that is safe for concurrent use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// debugLogger returns a JSON logger at the debug level that writes to buf.
func debugLogger(buf *syncBuffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// remoteServer returns a definition of a remote server with a port.
func remoteServer(name string) mcpdef.Server {
	d := def(name)
	d.URL = "https://" + name + ".example.test:8443/mcp"
	return d
}

func TestAuditorRecord(t *testing.T) {
	log := &recordLog{}
	a := NewAuditor(AuditOptions{Log: log})
	srv := remoteServer("search")
	a.Record(Call{Sandbox: "box", SandboxID: "id1", Server: srv, Method: "tools/call", Name: "find",
		Allowed: true, Bytes: 120, Duration: 1500 * time.Millisecond})
	a.Record(Call{Sandbox: "box", Server: srv, Method: "prompts/get", Name: "summary", Allowed: true, Status: CodeUnavailable})
	a.Record(Call{Sandbox: "box", Server: srv, Method: "resources/read", Name: "file:///a", Allowed: true, Status: codeCancelled})
	a.Record(Call{Sandbox: "box", Server: srv, Method: "tools/call", Name: "drop", Rule: policy.RuleMCPToolDenied, Status: jsonrpc.CodeInvalidParams})

	recs := log.all()
	if len(recs) != 4 {
		t.Fatalf("records = %d, want 4", len(recs))
	}
	want := audit.Record{
		Sandbox: "box", Host: "search.example.test", Port: 8443, PathType: audit.PathMCP,
		Decision: string(policy.Allow), RuleID: srv.RuleID(), Kind: audit.KindMCPCall,
		BytesReceived: 120, DurationMS: 1500, MCPServer: "global/search", MCPMethod: "tools/call", MCPTool: "find",
	}
	if recs[0] != want {
		t.Errorf("record = %+v\nwant     %+v", recs[0], want)
	}
	if r := recs[1]; r.MCPMethod != "prompts/get" || r.MCPTool != "" || r.Status != CodeUnavailable ||
		!strings.Contains(r.Reason, "not available") {
		t.Errorf("prompts/get record = %+v", r)
	}
	if r := recs[2]; r.MCPMethod != "resources/read" || r.MCPTool != "" || !strings.Contains(r.Reason, "cancelled") {
		t.Errorf("resources/read record = %+v", r)
	}
	if r := recs[3]; r.Decision != string(policy.Deny) || r.RuleID != policy.RuleMCPToolDenied || r.MCPTool != "drop" ||
		!strings.Contains(r.Reason, "tool filter") {
		t.Errorf("denied record = %+v", r)
	}
}

func TestAuditorRecordStdioAndTexts(t *testing.T) {
	log := &recordLog{}
	stdio := mcpdef.Server{Name: "files", Scope: "box", Transport: mcpdef.TransportStdio, Command: []string{"files"}}
	a := NewAuditor(AuditOptions{Log: log})
	a.Record(Call{Sandbox: "box", Server: stdio, Method: "tools/call", Name: "ls", Allowed: true})
	a = NewAuditor(AuditOptions{
		Log:        log,
		HelperName: func(sandbox, server string) string { return "helper-" + sandbox + "-" + server },
		Redact:     func(_, text string) string { return strings.ReplaceAll(text, "SECRETVALUE", credentials.Redacted) },
	})
	a.Record(Call{Sandbox: "box", Server: stdio, Method: "tools/call", Name: "a-SECRETVALUE", Allowed: true})
	long := strings.Repeat("m", 300)
	a.Record(Call{Sandbox: "box", Server: stdio, Method: long, Name: "x\x07" + long, Allowed: false})

	recs := log.all()
	if len(recs) != 3 {
		t.Fatalf("records = %d, want 3", len(recs))
	}
	if r := recs[0]; r.Host != "stdio:box-mcp-files" || r.Port != 0 || r.MCPServer != "box/files" || r.RuleID != "mcp:box/files" {
		t.Errorf("stdio record = %+v", r)
	}
	if r := recs[1]; r.Host != "stdio:helper-box-files" || r.MCPTool != "a-"+credentials.Redacted {
		t.Errorf("record with helper name and redact = %+v", r)
	}
	r := recs[2]
	if len(r.MCPMethod) > MaxNameLength || r.MCPTool != "" || r.Decision != string(policy.Deny) {
		t.Errorf("long record: method %d bytes, tool %q, decision %s", len(r.MCPMethod), r.MCPTool, r.Decision)
	}

	// A nil Auditor, and an Auditor with no log, write nothing.
	var none *Auditor
	none.Record(Call{Sandbox: "box", Server: stdio})
	none.Misuse(Sandbox{Name: "box"}, stdio, "tools/call", "ls", &credentials.Misuse{})
	none.Scrubbed(Sandbox{Name: "box"}, stdio)
	none.Forget("box")
	NewAuditor(AuditOptions{}).Record(Call{Sandbox: "box", Server: stdio})
}

// withAuditLimits sets the limits of the records of refused requests for one
// test.
func withAuditLimits(t *testing.T, l audit.Limits) {
	t.Helper()
	old := auditLimits
	auditLimits = l
	t.Cleanup(func() { auditLimits = old })
}

func TestAuditorRateLimit(t *testing.T) {
	withAuditLimits(t, audit.Limits{Repeats: 3, Window: time.Second, Rate: 1, Burst: 100})
	log := &recordLog{}
	a := NewAuditor(AuditOptions{Log: log})
	srv := remoteServer("search")
	denied := Call{Sandbox: "box", Server: srv, Method: "tools/call", Name: "drop", Rule: policy.RuleMCPToolDenied}
	for range 10 {
		a.Record(denied)
	}
	// The records of requests that went to a server are not limited.
	for range 10 {
		a.Record(Call{Sandbox: "box", Server: srv, Method: "tools/call", Name: "find", Allowed: true})
	}
	// Forget writes the count of another sandbox, and drops its limit.
	other := denied
	other.Sandbox = "other"
	for range 10 {
		a.Record(other)
	}
	a.Forget("other")

	count := func(sandbox, decision string) int {
		n := 0
		for _, r := range log.all() {
			if r.Sandbox == sandbox && r.Decision == decision && r.Reason != "" && r.Count == 0 {
				n++
			}
		}
		return n
	}
	if n := count("box", string(policy.Deny)); n != 3 {
		t.Errorf("denied records = %d, want 3", n)
	}
	if n := len(log.all()); n != 3+10+3+1 {
		t.Errorf("records = %d, want 17", n)
	}
	if r := log.all()[16]; r.Sandbox != "other" || r.Count != 7 || r.MCPTool != "drop" {
		t.Errorf("the record of Forget = %+v", r)
	}

	var summary *audit.Record
	deadline := time.Now().Add(10 * time.Second)
	for summary == nil && time.Now().Before(deadline) {
		for _, r := range log.all() {
			if r.Sandbox == "box" && r.Count > 0 {
				summary = &r
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if summary == nil {
		t.Fatal("no summary record")
	}
	if summary.Kind != audit.KindMCPCall || summary.PathType != audit.PathMCP || summary.Decision != string(policy.Deny) ||
		summary.RuleID != policy.RuleMCPToolDenied || summary.Host != "search.example.test" ||
		summary.MCPTool != "drop" || summary.Count != 7 || !strings.HasPrefix(summary.Reason, "7 more records like this in the last ") {
		t.Errorf("summary = %+v", summary)
	}
	time.Sleep(200 * time.Millisecond)
	if n := len(log.all()); n != 18 {
		t.Errorf("records = %d at the end, want 18", n)
	}
}

func TestAuditorMisuse(t *testing.T) {
	log := &recordLog{}
	alerts := &alertLog{}
	logs := &syncBuffer{}
	a := NewAuditor(AuditOptions{Log: log, Alerts: alerts, Logger: debugLogger(logs)})
	sb := Sandbox{ID: "id1", Name: "box"}
	srv := def("remote")
	m := &credentials.Misuse{Service: "github", Host: "remote.example.test", Where: "body"}
	a.Misuse(sb, srv, "tools/call", "echo", m)
	a.Misuse(sb, srv, "resources/read", "file:///a", m)

	recs := log.all()
	if len(recs) != 2 {
		t.Fatalf("records = %d, want 2", len(recs))
	}
	want := audit.Record{
		Sandbox: "box", Host: "remote.example.test", Port: 443, PathType: audit.PathMCP,
		Decision: string(policy.Deny), RuleID: ruleCredentialMisuse, Reason: m.Error(),
		Kind: audit.KindCredentialMisuse, Status: jsonrpc.CodeInvalidParams,
		MCPServer: "global/remote", MCPMethod: "tools/call", MCPTool: "echo",
	}
	if recs[0] != want {
		t.Errorf("record = %+v\nwant     %+v", recs[0], want)
	}
	if recs[1].MCPTool != "" || recs[1].MCPMethod != "resources/read" {
		t.Errorf("resources/read record = %+v", recs[1])
	}
	got := alerts.all()
	if len(got) != 2 {
		t.Fatalf("alerts = %d, want 2", len(got))
	}
	al := got[0]
	if al.Sandbox != "box" || al.Alert.Kind != events.AlertCredentialMisuse || al.Alert.Details["service"] != "github" ||
		al.Alert.Details["where"] != "body" || al.Alert.Details["mcp_server"] != "global/remote" ||
		al.Alert.Details["host"] != "remote.example.test" {
		t.Errorf("alert = %+v", al)
	}
	if !strings.Contains(logs.String(), "credential misuse blocked") {
		t.Errorf("log = %s", logs.String())
	}
}

// TestAuditorUnavailable checks that a program that calls a server that is down
// again and again does not flood the log, and that Flush writes the counts.
func TestAuditorUnavailable(t *testing.T) {
	withAuditLimits(t, audit.Limits{Repeats: 3, Window: time.Hour, Rate: 1, Burst: 100})
	log := &recordLog{}
	a := NewAuditor(AuditOptions{Log: log})
	for _, sb := range []string{"one", "two"} {
		for range 10 {
			a.Record(Call{Sandbox: sb, Server: remoteServer("search"), Method: "tools/call", Name: "find", Allowed: true, Status: CodeUnavailable})
		}
	}
	if n := len(log.all()); n != 6 {
		t.Fatalf("%d records, want 6", n)
	}
	a.Flush()
	recs := log.all()
	if len(recs) != 8 {
		t.Fatalf("%d records after Flush, want 8", len(recs))
	}
	for _, r := range recs[6:] {
		if r.Count != 7 || r.Decision != string(policy.Allow) || r.MCPTool != "find" || r.Status != CodeUnavailable {
			t.Errorf("summary %+v", r)
		}
	}
	var none *Auditor
	none.Flush()
}

// TestAuditorMisuseFlood checks that a flood of blocked credentials gives
// the first reports and one summary.
func TestAuditorMisuseFlood(t *testing.T) {
	log := &recordLog{}
	alerts := &alertLog{}
	logs := &syncBuffer{}
	a := NewAuditor(AuditOptions{Log: log, Alerts: alerts, Logger: debugLogger(logs)})
	sb := Sandbox{ID: "id1", Name: "box"}
	m := &credentials.Misuse{Service: "github", Host: "remote.example.test", Where: "body"}
	const total = 200
	for range total {
		a.Misuse(sb, def("remote"), "tools/call", "echo", m)
	}
	full := len(log.all())
	if full == 0 || full > 25 {
		t.Fatalf("%d records", full)
	}
	a.Forget("box")
	recs := log.all()
	if len(recs) != full+1 {
		t.Fatalf("%d records after the end of the sandbox, want %d", len(recs), full+1)
	}
	r := recs[full]
	if want := fmt.Sprintf("blocked %d more requests", total-full); !strings.Contains(r.Reason, want) ||
		r.Kind != audit.KindCredentialMisuse || r.PathType != audit.PathMCP || r.RuleID != ruleCredentialMisuse ||
		r.MCPServer != "global/remote" || r.MCPTool != "" || r.Count != total-full || r.Since.IsZero() || r.Host != "remote.example.test" {
		t.Fatalf("summary %+v, want %q", r, want)
	}
	if got := alerts.all(); len(got) != full+1 || got[full].Alert.Message != r.Reason || got[full].Alert.Details["mcp_server"] != "global/remote" {
		t.Fatalf("%d alerts, want %d", len(got), full+1)
	}
	if n := strings.Count(logs.String(), "credential misuse blocked"); n != full+1 {
		t.Fatalf("%d log lines, want %d", n, full+1)
	}
	// Another sandbox has its own limit.
	a.Misuse(Sandbox{ID: "id2", Name: "other"}, def("remote"), "tools/call", "echo", m)
	if recs = log.all(); recs[len(recs)-1].Sandbox != "other" {
		t.Fatalf("record %+v", recs[len(recs)-1])
	}
}

func TestAuditorScrubbed(t *testing.T) {
	alerts := &alertLog{}
	a := NewAuditor(AuditOptions{Alerts: alerts})
	sb := Sandbox{Name: "box"}
	a.Scrubbed(sb, def("one"))
	a.Scrubbed(sb, def("one"))
	a.Scrubbed(sb, def("two"))
	a.Scrubbed(Sandbox{Name: "other"}, def("one"))
	if n := len(alerts.all()); n != 3 {
		t.Fatalf("alerts = %d, want 3", n)
	}
	a.Forget("box")
	a.Scrubbed(sb, def("one"))
	got := alerts.all()
	if len(got) != 4 {
		t.Fatalf("alerts after Forget = %d, want 4", len(got))
	}
	al := got[3]
	if al.Sandbox != "box" || al.Alert.Kind != events.AlertCredentialMisuse || al.Alert.Details["mcp_server"] != "global/one" ||
		al.Alert.Details["host"] != "one.example.test" || !strings.Contains(al.Alert.Message, "removed the value") {
		t.Errorf("alert = %+v", al)
	}
}
