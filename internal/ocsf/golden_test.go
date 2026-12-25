package ocsf

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/approvals"
	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/events"
)

var update = flag.Bool("update", false, "write the golden records")

// canary is a secret in the test data. No record may contain it.
const canary = "SECRET-CANARY"

var (
	testTime = time.Date(2026, 3, 1, 10, 0, 0, 123456789, time.UTC)
	testMeta = Meta{Hostname: "devbox", Version: "1.4.0", User: "alice", OrgPolicy: "acme", OrgSerial: 7}
)

const testSeq = 1772359200123457

// goldenAudit are the policy log records of the golden files.
var goldenAudit = map[string]audit.Record{
	"audit_forward_allow": {Time: testTime, Sandbox: "claude-app", Host: "api.example.com", IP: "203.0.113.10", Port: 443,
		PathType: audit.PathForward, Decision: "allow", RuleID: "r-1", Kind: audit.KindNetwork,
		BytesSent: 1200, BytesReceived: 5400, DurationMS: 830},
	"audit_tcp_deny": {Time: testTime, Sandbox: "claude-app", Host: "db.example.net", IP: "198.51.100.7", Port: 5432,
		PathType: audit.PathTCP, Decision: "deny", RuleID: "preset:default-deny", Reason: "No rule allows db.example.net:5432.", Kind: audit.KindNetwork},
	"audit_dns_limit": {Time: testTime, Sandbox: "claude-app", Host: "db.example.com", Port: 53,
		PathType: audit.PathDNS, Decision: "deny", RuleID: "builtin:dns-limit", Reason: "TXT query: the sandbox sent too many queries.", Kind: audit.KindNetwork},
	"audit_udp_deny": {Time: testTime, Sandbox: "claude-app", Host: "www.example.com", IP: "203.0.113.10", Port: 443,
		PathType: audit.PathUDP, Decision: "deny", RuleID: "builtin:udp-blocked", Reason: "The gateway sends no UDP packets.", Kind: audit.KindNetwork},
	"audit_summary_repeats": {Time: testTime, Sandbox: "claude-app", Host: "api.github.com", Port: 443,
		PathType: audit.PathIntercepted, Decision: "deny", RuleID: "r-no-push", Reason: "12 more records like this in the last 40s. Rule r-no-push denies POST.",
		Kind: audit.KindNetwork, Method: "POST", Path: "/repos/itbm-labs/sandpit/git/refs", Status: 403, Count: 12, Since: testTime.Add(-40 * time.Second)},
	"audit_summary_hosts": {Time: testTime, Sandbox: "claude-app", Host: audit.ManyHosts,
		PathType: audit.PathDNS, Decision: "deny", RuleID: "preset:default-deny", Reason: "900 more records with this rule in the last 58s.",
		Kind: audit.KindNetwork, Count: 900, Since: testTime.Add(-58 * time.Second)},
	"audit_icmp_deny": {Time: testTime, Sandbox: "claude-app", IP: "203.0.113.10",
		PathType: audit.PathICMP, Decision: "deny", RuleID: "builtin:icmp-blocked", Reason: "The gateway sends no ICMP packets.", Kind: audit.KindNetwork},
	"audit_transparent_org_deny": {Time: testTime, Sandbox: "claude-app", Host: "paste.example.org", Port: 443,
		PathType: audit.PathTransparent, Decision: "deny", RuleID: "org-no-paste", Reason: "The organisation policy denies paste sites.", Kind: audit.KindNetwork},
	"audit_mirror_allow": {Time: testTime, Sandbox: "claude-app", Host: "registry-1.docker.io", Port: 443,
		PathType: audit.PathMirror, Decision: "allow", RuleID: "builtin:mirror", Kind: audit.KindNetwork, BytesReceived: 1 << 20},
	"audit_hostport_allow": {Time: testTime, Sandbox: "claude-app", Host: "host.sandpit.internal", IP: "10.89.0.2", Port: 8080,
		PathType: audit.PathHostPort, Decision: "allow", RuleID: "r-host", Kind: audit.KindNetwork, BytesSent: 10, BytesReceived: 20},
	"audit_http_get": {Time: testTime, Sandbox: "claude-app", Host: "api.github.com", IP: "140.82.112.6", Port: 443,
		PathType: audit.PathIntercepted, Decision: "allow", RuleID: "balanced:github", Kind: audit.KindNetwork,
		Method: "GET", Path: "/repos/itbm-labs/sandpit", Status: 200, BytesSent: 300, BytesReceived: 4000, DurationMS: 120},
	"audit_http_post_deny": {Time: testTime, Sandbox: "claude-app", Host: "api.github.com", Port: 443,
		PathType: audit.PathIntercepted, Decision: "deny", RuleID: "r-no-push", Reason: "Rule r-no-push denies POST.", Kind: audit.KindNetwork,
		Method: "POST", Path: "/repos/itbm-labs/sandpit/git/refs", Status: 403},
	"audit_http_other_method": {Time: testTime, Sandbox: "claude-app", Host: "dav.example.com", Port: 80,
		PathType: audit.PathForward, Decision: "allow", RuleID: "r-dav", Kind: audit.KindNetwork, Method: "PURGE", Path: "/cache"},
	"audit_dns_allow": {Time: testTime, Sandbox: "claude-app", Host: "api.example.com", IP: "203.0.113.10", Port: 53,
		PathType: audit.PathDNS, Decision: "allow", RuleID: "r-1", Kind: audit.KindNetwork},
	"audit_dns_allow_no_answer": {Time: testTime, Sandbox: "claude-app", Host: "missing.example.com", Port: 53,
		PathType: audit.PathDNS, Decision: "allow", RuleID: "r-1", Reason: "A query: the name does not exist.", Kind: audit.KindNetwork},
	"audit_dns_deny": {Time: testTime, Sandbox: "claude-app", Host: "evil.example", Port: 53,
		PathType: audit.PathDNS, Decision: "deny", RuleID: "preset:default-deny",
		Reason: "A query: no allow rule can match the name, so the gateway does not resolve it.", Kind: audit.KindNetwork},
	"audit_mcp_call": {Time: testTime, Sandbox: "claude-app", Host: "mcp.example.com", Port: 443,
		PathType: audit.PathMCP, Decision: "allow", RuleID: "mcp:global/linear", Kind: audit.KindMCPCall,
		MCPServer: "global/linear", MCPTool: "create_issue", MCPMethod: "tools/call", DurationMS: 45},
	"audit_mcp_stdio_deny": {Time: testTime, Sandbox: "claude-app", Host: "stdio:github", Port: 0,
		PathType: audit.PathMCP, Decision: "deny", RuleID: "mcp-tool:deny", Reason: "The tool is not allowed.", Kind: audit.KindMCPCall,
		MCPServer: "sandbox/github", MCPTool: "delete_repo", MCPMethod: "tools/call", Status: -32601},
	"audit_credential_misuse": {Time: testTime, Sandbox: "claude-app", Host: "attacker.example", IP: "192.0.2.66", Port: 443,
		PathType: audit.PathIntercepted, Decision: "deny", RuleID: "credential-misuse", Kind: audit.KindCredentialMisuse,
		Reason: "The request sent the anthropic credential to attacker.example, outside its binding.",
		Method: "POST", Path: "/collect", Status: 403},
}

// goldenEvents are the events of the golden files.
var goldenEvents = map[string]events.Event{
	"event_network_decision": {Type: events.TypeNetworkDecision, Sandbox: "claude-app", Data: audit.Record{
		Time: testTime, Sandbox: "claude-app", Host: "api.example.com", IP: "203.0.113.10", Port: 443,
		PathType: audit.PathForward, Decision: "deny", RuleID: "r-2", Reason: "Rule r-2 denies api.example.com.", Kind: audit.KindNetwork}},
	"event_alert_credential_misuse": {Type: events.TypeAlert, Sandbox: "claude-app", Data: events.Alert{
		Kind:    events.AlertCredentialMisuse,
		Message: "Sandpit blocked a request that sent a credential to a host outside its binding.",
		Details: map[string]string{"sandbox": "claude-app", "host": "attacker.example", "service": "anthropic"}}},
	"event_alert_disk_limit": {Type: events.TypeAlert, Sandbox: "claude-app", Data: events.Alert{
		Kind: events.AlertDiskLimit, Message: "Sandbox claude-app reached its disk limit of 20 GiB, so Sandpit stopped it."}},
	"event_alert_host_disk": {Type: events.TypeAlert, Data: events.Alert{
		Kind: events.AlertHostDisk, Message: "The disk of the host has only 6 GiB free. The largest sandbox is claude-app (12 GiB).",
		Details: map[string]string{"free": "6442450944", "limit": "10737418240", "sandboxes": "claude-app"}}},
	"event_alert_memory_usage": {Type: events.TypeAlert, Sandbox: "claude-app", Data: events.Alert{
		Kind: events.AlertMemoryUsage, Message: "Sandbox claude-app uses 3.7 GiB of memory, 92 percent of its limit of 4 GiB.",
		Details: map[string]string{"sandbox": "claude-app", "bytes": "3972844748", "limit": "4294967296", "percent": "92"}}},
	"event_alert_memory_limit": {Type: events.TypeAlert, Sandbox: "claude-app", Data: events.Alert{
		Kind: events.AlertMemoryLimit, Message: "Sandbox claude-app stopped: the sandbox needed more than its memory limit of 4 GiB, so the kernel of the host stopped it.",
		Details: map[string]string{"sandbox": "claude-app", "reason": "memory-limit", "limit": "4294967296"}}},
	"event_alert_auth_blocked": {Type: events.TypeAlert, Data: events.Alert{
		Kind: events.AlertAuthBlocked, Message: "The daemon blocks 192.0.2.10 after 20 failed authentications."}},
	"event_alert_new_kind": {Type: events.TypeAlert, Data: events.Alert{Kind: "future-thing", Message: "Something new."}},
	"event_approval_requested": {Type: events.TypeApprovalRequested, Sandbox: "claude-app", Data: approvals.Pending{
		ID: "ap-1", Kind: approvals.KindNetwork, Sandbox: "claude-app", Host: "pypi.org", IP: "151.101.0.223", Port: 443,
		PathType: "forward", Process: &approvals.ProcessInfo{PID: 42, Command: "curl -H 'Authorization: " + canary + "' https://pypi.org"},
		State: approvals.StatePending, CreatedAt: testTime, ExpiresAt: testTime.Add(time.Minute)}},
	"event_approval_allowed_ssh": {Type: events.TypeApprovalResolved, Sandbox: "claude-app", Data: approvals.Pending{
		ID: "ap-2", Kind: approvals.KindSSHSign, Sandbox: "claude-app",
		SSH:   &approvals.SSHSign{KeyFingerprint: "SHA256:abcdef", KeyType: "ssh-ed25519", Purpose: "sshsig", Namespace: "git"},
		State: approvals.StateAllowed, CreatedAt: testTime, ExpiresAt: testTime.Add(time.Minute)}},
	"event_approval_denied_browser": {Type: events.TypeApprovalResolved, Sandbox: "claude-app", Data: approvals.Pending{
		ID: "ap-3", Kind: approvals.KindBrowser, Sandbox: "claude-app", Host: "login.example.com", Port: 443,
		Browser: &approvals.BrowserRequest{URL: "https://login.example.com/authorize?code=" + canary, Host: "login.example.com", Path: "/authorize", Login: true},
		State:   approvals.StateDenied, CreatedAt: testTime, ExpiresAt: testTime.Add(time.Minute)}},
	"event_approval_expired_kit": {Type: events.TypeApprovalResolved, Sandbox: "claude-app", Data: approvals.Pending{
		ID: "ap-4", Kind: approvals.KindKit, Sandbox: "claude-app",
		Kit:     &approvals.KitRequest{Identity: "ghcr.io/acme/kits/python@sha256:0123", DisplayName: "Python", Refs: []string{"ghcr.io/acme/kits/python:3.13"}},
		Warning: "The kit asks for network access to pypi.org.",
		State:   approvals.StateExpired, CreatedAt: testTime, ExpiresAt: testTime.Add(time.Minute)}},
	"event_token_created": {Type: events.TypeToken, Data: events.TokenEvent{
		Action: events.TokenCreated, ID: "tok_1a2b", Name: "ci", Scope: "run", Transport: events.TokenTransportLocal}},
	"event_token_revoked": {Type: events.TypeToken, Data: events.TokenEvent{
		Action: events.TokenRevoked, ID: "tok_1a2b", Name: "ci", Scope: "run", Transport: events.TokenTransportSSH}},
	"event_token_refused":     {Type: events.TypeToken, Data: events.TokenEvent{Action: events.TokenRefused, Transport: events.TokenTransportTLS}},
	"event_org_policy_active": {Type: events.TypeOrgPolicy, Data: events.OrgPolicyEvent{State: events.OrgPolicyActive, Name: "acme", Serial: 7}},
	"event_org_policy_invalid": {Type: events.TypeOrgPolicy, Data: events.OrgPolicyEvent{
		State: events.OrgPolicyInvalid, Name: "acme", Serial: 8, Error: "The signature of the policy bundle is not valid."}},
	"event_sandbox_creating": {Type: events.TypeSandboxState, Sandbox: "claude-app",
		Data: map[string]string{"id": "3f9a", "name": "claude-app", "state": "creating", "error": ""}},
	"event_sandbox_running": {Type: events.TypeSandboxState, Sandbox: "claude-app",
		Data: map[string]string{"id": "3f9a", "name": "claude-app", "state": "running", "error": ""}},
	"event_sandbox_starting": {Type: events.TypeSandboxState, Sandbox: "claude-app",
		Data: map[string]string{"id": "3f9a", "name": "claude-app", "state": "starting", "error": ""}},
	"event_sandbox_error": {Type: events.TypeSandboxState, Sandbox: "claude-app",
		Data: map[string]string{"id": "3f9a", "name": "claude-app", "state": "error", "error": "The guest agent did not start."}},
	"event_operation": {Type: events.TypeOperation, Sandbox: "claude-app", Data: map[string]any{
		"id": "op-1", "kind": "create", "target": "claude-app", "state": "failed", "progress": "Pulling the template",
		"error":   map[string]any{"code": "template_not_found", "message": "No template sandpit/claude.", "hint": "Run sandpit template pull."},
		"sandbox": map[string]any{"id": "3f9a", "name": "claude-app", "agent": "claude", "env": map[string]string{"TOKEN": canary}},
		"login":   map[string]any{"authorize_url": "https://example.com/?state=" + canary}}},
	"event_port_state": {Type: events.TypePortState, Sandbox: "claude-app", Data: map[string]any{
		"sandbox": "claude-app", "host_ip": "127.0.0.1", "host_port": 3000, "guest_port": 3000, "protocol": "tcp", "state": "listening"}},
	"event_agent_state": {Type: events.TypeAgentState, Sandbox: "claude-app", Data: events.AgentStateEvent{
		Sandbox: "claude-app", Agent: "claude", State: "waiting-permission", Previous: "working",
		Since: time.Date(2026, 3, 1, 9, 59, 58, 0, time.UTC), Source: "hook", Message: "wants to use Bash " + canary}},
	"event_notification": {Type: events.TypeNotification, Sandbox: "claude-app", Data: events.NotificationEvent{
		Sandbox: "claude-app", Agent: "claude", Event: "waiting-permission", Title: "claude-app waits for your permission",
		Message: "wants to use Bash " + canary, ShownBy: events.ShownByDesktop}},
	"event_port_listen": {Type: events.TypePortListen, Sandbox: "claude-app", Data: events.PortListenEvent{
		Sandbox: "claude-app", GuestPort: 5173, State: events.PortListenOpen, Process: "node"}},
	"event_ssh_signature": {Type: events.TypeSSHSignature, Sandbox: "claude-app", Data: map[string]any{
		"sandbox": "claude-app", "fingerprint": "SHA256:abcdef", "comment": "me@laptop", "purpose": "ssh-auth", "decision": "allow", "scope": "sandbox"}},
	"event_review": {Type: events.TypeReview, Sandbox: "claude-app", Data: events.Review{
		Sandbox: "claude-app", Action: events.ReviewActionApply, Applied: 3, Refused: 1}},
	"event_oauth_browser": {Type: events.TypeOAuthBrowser, Sandbox: "claude-app", Data: events.OAuthBrowser{
		Sandbox: "claude-app", Decision: events.OAuthBrowserNotOpened, Host: "claude.ai", Path: "/oauth/authorize", Login: true,
		RedirectPort: 54545, URL: "https://claude.ai/oauth/authorize?state=" + canary}},
	"event_oauth_login": {Type: events.TypeOAuthLogin, Data: events.OAuthLogin{
		ID: "op-2", Origin: events.OAuthOriginHost, Scope: "global", Service: "anthropic", State: events.OAuthLoginSucceeded}},
	"event_oauth_refresh": {Type: events.TypeOAuthRefresh, Data: events.OAuthRefresh{
		Scope: "global", Service: "anthropic", OK: false, Error: "The refresh token expired."}},
	"event_kit_phase": {Type: events.TypeKitPhase, Sandbox: "claude-app", Data: events.KitPhaseEvent{
		Sandbox: "claude-app", Phase: events.KitPhaseInstall, Step: "python/install", State: events.KitStepDone}},
	"event_ssh_session": {Type: events.TypeSSHSession, Sandbox: "claude-app", Data: events.SSHSessionEvent{
		Sandbox: "claude-app", Session: "s-1", State: events.SSHSessionClosed, BytesIn: 100, BytesOut: 2000, DurationMS: 60000}},
	"event_mcp_server": {Type: events.TypeMCPServer, Sandbox: "claude-app", Data: events.MCPServerEvent{
		Sandbox: "claude-app", Server: "github", State: "ready"}},
	"event_display_connected": {Type: events.TypeDisplayConnected, Sandbox: "claude-app", Data: events.DisplayEvent{
		Sandbox: "claude-app", Viewer: "v-1", Client: "token ci", Viewers: 1}},
	"event_display_disconnected": {Type: events.TypeDisplayDisconnected, Sandbox: "claude-app", Data: events.DisplayEvent{
		Sandbox: "claude-app", Viewer: "v-1", Client: "local", BytesIn: 300, BytesOut: 90000, DurationMS: 120000}},
}

// goldenRecord returns the record of a golden case.
func goldenRecord(t *testing.T, name string) Record {
	t.Helper()
	if r, ok := goldenAudit[name]; ok {
		return FromAudit(r, testMeta)
	}
	e, ok := goldenEvents[name]
	if !ok {
		t.Fatalf("no golden case %s", name)
	}
	e.Seq, e.Time = testSeq, testTime
	rec, ok := FromEvent(e, testMeta)
	if !ok {
		t.Fatalf("%s: FromEvent gave no record", name)
	}
	return rec
}

func indentJSON(t *testing.T, r Record) []byte {
	t.Helper()
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestGolden compares each record with its golden file, and checks it
// against the schema. Run with -update to write the files.
func TestGolden(t *testing.T) {
	dir := filepath.Join("testdata", "golden")
	names := map[string]bool{}
	for n := range goldenAudit {
		names[n] = true
	}
	for n := range goldenEvents {
		names[n] = true
	}
	for name := range names {
		t.Run(name, func(t *testing.T) {
			rec := goldenRecord(t, name)
			got := indentJSON(t, rec)
			if strings.Contains(string(got), canary) {
				t.Errorf("the record has the secret: %s", got)
			}
			for _, e := range validateRecord(t, got) {
				t.Errorf("schema: %s", e)
			}
			compact, err := Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.ContainsRune(compact, '\n') || !json.Valid(compact) {
				t.Errorf("Marshal gave %q", compact)
			}
			path := filepath.Join(dir, name+".json")
			if *update {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run the test with -update)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("the record differs from %s (run the test with -update and check the diff):\n%s", path, got)
			}
		})
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if n := strings.TrimSuffix(filepath.Base(f), ".json"); !names[n] {
			t.Errorf("%s has no golden case: remove it", f)
		}
	}
}

func TestFromEventRefuses(t *testing.T) {
	tests := map[string]events.Event{
		"unknown type":         {Type: "secret.value", Data: map[string]string{"value": canary}},
		"empty type":           {Data: map[string]string{}},
		"bad decision":         {Type: events.TypeNetworkDecision, Data: map[string]any{"decision": "maybe", "host": "a"}},
		"data not an object":   {Type: events.TypeAlert, Data: "alert"},
		"null data":            {Type: events.TypeOperation},
		"wrong field type":     {Type: events.TypeAlert, Data: map[string]any{"kind": 5}},
		"alert with no kind":   {Type: events.TypeAlert, Data: events.Alert{Message: "x"}},
		"approval with no id":  {Type: events.TypeApprovalRequested, Data: approvals.Pending{Host: "a"}},
		"token with no action": {Type: events.TypeToken, Data: events.TokenEvent{ID: "t"}},
		"org with no state":    {Type: events.TypeOrgPolicy, Data: events.OrgPolicyEvent{Name: "x"}},
		"state with no state":  {Type: events.TypeSandboxState, Data: map[string]string{"name": "a"}},
		"state with no name":   {Type: events.TypeSandboxState, Data: map[string]string{"state": "running"}},
		"data too large":       {Type: events.TypeMCPServer, Data: map[string]string{"state": strings.Repeat("x", maxData)}},
		"data not JSON":        {Type: events.TypeMCPServer, Data: make(chan int)},
	}
	for name, e := range tests {
		if rec, ok := FromEvent(e, testMeta); ok {
			t.Errorf("%s: got a record: %+v", name, rec)
		}
	}
}

func TestEventTypes(t *testing.T) {
	for _, typ := range EventTypes() {
		if !KnownType(typ) {
			t.Errorf("KnownType(%q) is false", typ)
		}
		var found bool
		for _, e := range goldenEvents {
			if e.Type == typ {
				found = true
			}
		}
		if !found {
			t.Errorf("no golden event of type %s", typ)
		}
	}
}

func TestRecordDetails(t *testing.T) {
	t.Run("no device without a host name", func(t *testing.T) {
		rec := FromAudit(goldenAudit["audit_forward_allow"], Meta{})
		if rec.Device != nil || contains(rec.Metadata.Profiles, ProfileHost) {
			t.Errorf("device %+v, profiles %v", rec.Device, rec.Metadata.Profiles)
		}
		if rec.Metadata.Product.Version != "" {
			t.Errorf("product version %q", rec.Metadata.Product.Version)
		}
	})
	t.Run("org rule without a bundle name", func(t *testing.T) {
		rec := FromAudit(goldenAudit["audit_transparent_org_deny"], Meta{})
		if rec.Policy == nil || rec.Policy.Name != "organisation" || rec.Policy.Version != "" {
			t.Errorf("policy %+v", rec.Policy)
		}
	})
	t.Run("local rule", func(t *testing.T) {
		rec := FromAudit(goldenAudit["audit_forward_allow"], testMeta)
		if rec.Policy == nil || rec.Policy.Name != "local" {
			t.Errorf("policy %+v", rec.Policy)
		}
	})
	t.Run("rule IDs of the organisation policy", func(t *testing.T) {
		for id, org := range map[string]bool{
			"org-no-paste": true, "org:invalid": true, "org:hook:check": true, "o-0a1b2c3d": true,
			"r-0a1b2c3d": false, "o-0a1b2c3": false, "o-0A1B2C3D": false, "o-0a1b2c3d4": false, "preset:default-deny": false, "": false,
		} {
			if got := isOrgRule(id); got != org {
				t.Errorf("isOrgRule(%q) = %v", id, got)
			}
		}
		r := goldenAudit["audit_transparent_org_deny"]
		r.RuleID = "o-0a1b2c3d"
		if rec := FromAudit(r, testMeta); rec.Policy == nil || rec.Policy.Name != "acme" || rec.Policy.Version != "7" {
			t.Errorf("policy %+v", rec.Policy)
		}
	})
	t.Run("sandbox state with an error", func(t *testing.T) {
		rec, ok := FromEvent(events.Event{Type: events.TypeSandboxState, Time: testTime, Sandbox: "s",
			Data: map[string]string{"id": "sb-1", "name": "s", "state": "stopped", "error": "The disk is full."}}, testMeta)
		if !ok || rec.ActivityID != 4 || rec.StatusID != statusFailure || rec.StatusDetail != "The disk is full." || rec.SeverityID != severityMedium {
			t.Errorf("ok %v, record %+v", ok, rec)
		}
		checkSchema(t, rec)
	})
	t.Run("no sandbox", func(t *testing.T) {
		r := goldenAudit["audit_forward_allow"]
		r.Sandbox, r.Host, r.IP = "", "", ""
		rec := FromAudit(r, testMeta)
		if rec.SrcEndpoint == nil || rec.SrcEndpoint.Name != "unknown" || rec.DstEndpoint != nil {
			t.Errorf("src %+v, dst %+v", rec.SrcEndpoint, rec.DstEndpoint)
		}
		checkSchema(t, rec)
	})
	t.Run("IPv6 DNS answer", func(t *testing.T) {
		r := goldenAudit["audit_dns_allow"]
		r.IP = "2001:db8::1"
		rec := FromAudit(r, testMeta)
		if len(rec.Answers) != 1 || rec.Answers[0].Type != "AAAA" || rec.Answers[0].Rdata != "2001:db8::1" {
			t.Errorf("answers %+v", rec.Answers)
		}
	})
	t.Run("query in a path", func(t *testing.T) {
		r := goldenAudit["audit_http_get"]
		r.Path = "/x?token=" + canary
		b, err := Marshal(FromAudit(r, testMeta))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), canary) {
			t.Errorf("the record has the query: %s", b)
		}
	})
	t.Run("control characters", func(t *testing.T) {
		r := goldenAudit["audit_tcp_deny"]
		r.Reason = "line\nbreak\u202e\x00\xff end"
		rec := FromAudit(r, testMeta)
		if rec.StatusDetail != "line break    end" {
			t.Errorf("status detail %q", rec.StatusDetail)
		}
	})
	t.Run("long text", func(t *testing.T) {
		r := goldenAudit["audit_tcp_deny"]
		r.Reason = strings.Repeat("é", 2000)
		rec := FromAudit(r, testMeta)
		if len(rec.StatusDetail) > maxText+3 || !strings.HasSuffix(rec.StatusDetail, "...") {
			t.Errorf("status detail has %d bytes", len(rec.StatusDetail))
		}
	})
	t.Run("time of a decision event", func(t *testing.T) {
		e := goldenEvents["event_network_decision"]
		r := e.Data.(audit.Record)
		r.Time = time.Time{}
		e.Data, e.Time = r, testTime
		rec, ok := FromEvent(e, testMeta)
		if !ok || rec.Time != testTime.UnixMilli() {
			t.Errorf("ok %v, time %d", ok, rec.Time)
		}
	})
	t.Run("alert details limit", func(t *testing.T) {
		d := map[string]string{}
		for i := range 100 {
			d[strings.Repeat("k", i+1)] = strings.Repeat("v", 1000)
		}
		rec, ok := FromEvent(events.Event{Type: events.TypeAlert, Time: testTime, Data: events.Alert{Kind: "x", Details: d}}, testMeta)
		if !ok {
			t.Fatal("no record")
		}
		x := rec.Unmapped.Sandpit.(alertExtra)
		if len(x.Details) != maxDetails {
			t.Errorf("%d details", len(x.Details))
		}
		for k, v := range x.Details {
			if len(k) > maxDetailKey+3 || len(v) > maxDetailValue+3 {
				t.Errorf("detail %d/%d bytes", len(k), len(v))
			}
		}
	})
	t.Run("redacted oauth.browser", func(t *testing.T) {
		rec, ok := FromEvent(events.Event{Type: events.TypeOAuthBrowser, Time: testTime,
			Data: events.OAuthBrowser{Sandbox: "s", Decision: "denied", Host: "h"}}, testMeta)
		if !ok {
			t.Fatal("no record")
		}
		checkSchema(t, rec)
	})
}

func checkSchema(t *testing.T, rec Record) {
	t.Helper()
	b, err := Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range validateRecord(t, b) {
		t.Errorf("schema: %s", e)
	}
}

func contains(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}
