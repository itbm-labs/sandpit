package cli

import (
	"cmp"
	"encoding/json"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestPolicyRuleBodies(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "policy", "allow", "network", "api.stripe.com,pypi.org", "files.pythonhosted.org", "--sandbox", "box")
	var got api.PolicyRuleCreate
	h.body("POST", "/v1/policy/rules", &got)
	if got.Decision != api.RuleDecisionAllow || got.Kind != api.Network || strings.Join(got.Hosts, " ") != "api.stripe.com pypi.org files.pythonhosted.org" ||
		got.Sandbox == nil || *got.Sandbox != "box" || got.Methods != nil || got.Paths != nil {
		t.Fatalf("allow body = %+v", got)
	}
	if !strings.Contains(h.out(), "Added rule r-0001: allow network api.stripe.com, pypi.org, files.pythonhosted.org (box).") {
		t.Errorf("output = %q", h.out())
	}

	h.mustRun(0, "policy", "deny", "http", "api.github.com", "--method", "post", "--method", "delete,put", "--path", "/repos/**")
	got = api.PolicyRuleCreate{}
	h.body("POST", "/v1/policy/rules", &got)
	if got.Decision != api.RuleDecisionDeny || got.Kind != api.Http || got.Sandbox != nil ||
		got.Methods == nil || strings.Join(*got.Methods, ",") != "POST,DELETE,PUT" ||
		got.Paths == nil || strings.Join(*got.Paths, ",") != "/repos/**" {
		t.Fatalf("deny body = %+v", got)
	}
	if !strings.Contains(h.out(), "methods POST,DELETE,PUT paths /repos/** (global)") {
		t.Errorf("output = %q", h.out())
	}

	h.mustRun(0, "-q", "policy", "allow", "network", "10.1.2.3:22")
	if h.out() != "r-0003\n" {
		t.Errorf("-q output = %q", h.out())
	}
	h.mustRun(0, "--format", "json", "policy", "allow", "network", "example.com")
	var r api.PolicyRule
	if err := json.Unmarshal([]byte(h.out()), &r); err != nil || r.Id != "r-0004" || r.Source != api.PolicyRuleSourceUser {
		t.Errorf("json output = %q (%v)", h.out(), err)
	}

	before := len(h.srv.RequestsTo("POST", "/v1/policy/rules"))
	for _, args := range [][]string{
		{"policy", "allow", "network", "a.com", "--method", "GET"},
		{"policy", "allow", "network", "a.com", "--path", "/x"},
		{"policy", "allow", "http", "a.com", "--path", "repos"},
		{"policy", "allow", "dns", "a.com"},
		{"policy", "allow", "network"},
		{"policy", "deny", "network", ","},
	} {
		if code := h.run(args...); code != 125 || !strings.Contains(h.errs(), "Error: ") {
			t.Errorf("%v: exit %d, stderr %q", args, code, h.errs())
		}
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/policy/rules")); n != before {
		t.Errorf("bad rules made %d requests", n-before)
	}
}

func TestPolicyCheck(t *testing.T) {
	h := newHarness(t)
	tests := []struct {
		args []string
		want api.PolicyCheckRequest
	}{
		{[]string{"https://api.github.com/user", "--method", "post"}, api.PolicyCheckRequest{Url: ptr("https://api.github.com/user"), Method: ptr("POST")}},
		{[]string{"registry.npmjs.org:8443", "--sandbox", "box"}, api.PolicyCheckRequest{Host: ptr("registry.npmjs.org"), Port: ptr(8443), Sandbox: ptr("box")}},
		{[]string{"[::1]:22"}, api.PolicyCheckRequest{Host: ptr("::1"), Port: ptr(22)}},
		{[]string{"[fe80::1]"}, api.PolicyCheckRequest{Host: ptr("fe80::1")}},
		{[]string{"example.com", "--path", "/a/b"}, api.PolicyCheckRequest{Host: ptr("example.com"), Path: ptr("/a/b")}},
	}
	for _, tt := range tests {
		h.mustRun(0, append([]string{"policy", "check"}, tt.args...)...)
		var got api.PolicyCheckRequest
		h.body("POST", "/v1/policy/check", &got)
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(tt.want)
		if string(gb) != string(wb) {
			t.Errorf("%v: body %s, want %s", tt.args, gb, wb)
		}
	}
	for _, bad := range []string{"host:99999", "host:x", ":443"} {
		if code := h.run("policy", "check", bad); code != 125 {
			t.Errorf("check %s: exit %d", bad, code)
		}
	}

	h.mustRun(0, "policy", "allow", "network", "pypi.org")
	h.mustRun(0, "policy", "check", "pypi.org")
	for _, want := range []string{"ALLOW pypi.org:443\n", "Rule:      r-0001 (allow network pypi.org, global, user)\n", "Reason:    a rule matches\n", "Intercept: no"} {
		if !strings.Contains(h.out(), want) {
			t.Errorf("check output %q has no %q", h.out(), want)
		}
	}
	h.mustRun(0, "policy", "check", "evil.example")
	if !strings.HasPrefix(h.out(), "DENY evil.example:443\n") || !strings.Contains(h.out(), "preset:default-deny") {
		t.Errorf("deny output = %q", h.out())
	}
	// The answer for a name with a typing error is not the answer for the
	// sandbox that the user means.
	const warning = "Warning: no sandbox has the name bxo. List the sandboxes: sandpit ls"
	h.mustRun(0, "policy", "check", "evil.example", "--sandbox", "bxo")
	if !strings.HasPrefix(h.out(), "DENY evil.example:443\n") || !strings.Contains(h.errs(), warning) {
		t.Errorf("a sandbox that does not exist: stdout %q, stderr %q", h.out(), h.errs())
	}
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude"})
	h.mustRun(0, "policy", "check", "evil.example", "--sandbox", "box")
	if strings.Contains(h.errs(), "Warning") {
		t.Errorf("a sandbox that exists: stderr %q", h.errs())
	}
	h.mustRun(0, "--format", "json", "policy", "check", "evil.example")
	var res api.PolicyCheckResult
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || res.Decision != api.PolicyCheckResultDecisionDeny {
		t.Errorf("json = %q (%v)", h.out(), err)
	}
	if h.errs() != "" {
		t.Errorf("stderr of json = %q", h.errs())
	}

	// A denied destination gives the command that allows it.
	for _, tt := range []struct {
		rule string
		org  bool
		args []string
		want string
	}{
		{"preset:default-deny", false, []string{"evil.example:8443", "--sandbox", "box"}, "To allow it, run: sandpit policy allow network evil.example:8443 --sandbox box\n"},
		{"builtin:http-not-allowed", false, []string{"https://evil.example/a/b", "--method", "post"}, "To allow it, run: sandpit policy allow http evil.example:443 --method POST --path /a/b\n"},
		{"builtin:http-not-allowed", false, []string{"https://evil.example/a/b"}, "To allow it, run: sandpit policy allow http evil.example:443 --method GET --path /a/b\n"},
		{"r-7", false, []string{"evil.example"}, "To remove the rule that denies it, run: sandpit policy rm r-7\n"},
		{"builtin:private-address", false, []string{"10.0.0.5:22"}, "To allow it, run: sandpit policy allow network 10.0.0.5:22\n"},
		{"builtin:private-address", false, []string{"localhost:22"}, "The address is the sandbox itself. For a service on the host, use host.sandpit.internal.\n"},
		{"org:no-evil", true, []string{"evil.example"}, "Hint: " + orgAdminHint + "\n"},
	} {
		host, port, _ := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(tt.args[0], "https://"), "/a/b"), ":")
		n, _ := strconv.Atoi(cmp.Or(port, "443"))
		h.srv.CheckResult = &api.PolicyCheckResult{Decision: api.PolicyCheckResultDecisionDeny, Host: host, Port: n, RuleId: tt.rule, Org: &tt.org}
		h.mustRun(0, append([]string{"policy", "check"}, tt.args...)...)
		if h.errs() != tt.want {
			t.Errorf("%v with %s: stderr %q, want %q", tt.args, tt.rule, h.errs(), tt.want)
		}
	}
}

func TestPolicyLsRmReset(t *testing.T) {
	h := newHarness(t)
	h.srv.Lock()
	h.srv.Policy.Default = api.DenyAll
	h.srv.Rules = []api.PolicyRule{
		{Id: "p-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"pypi.org"}, Source: api.PolicyRuleSourcePreset},
		{Id: "r-1", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"a.com"}, Source: api.PolicyRuleSourceUser},
		{Id: "r-2", Decision: api.RuleDecisionDeny, Kind: api.Network, Hosts: []string{"b.com"}, Sandbox: ptr("box"), Source: api.PolicyRuleSourceUser},
		{Id: "r-3", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"c.com"}, Sandbox: ptr("other"), Source: api.PolicyRuleSourceApproval},
		{Id: "r-4", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"d.com"}, Source: api.PolicyRuleSourceUser},
	}
	h.srv.Unlock()

	h.mustRun(0, "policy", "ls")
	if !strings.HasPrefix(h.out(), "Preset: deny-all (version 2026.11). Approvals: off.\n") || !strings.Contains(h.out(), "r-2") || strings.Contains(h.out(), "p-1") {
		t.Errorf("ls output = %q", h.out())
	}
	h.mustRun(0, "policy", "ls", "--preset-rules", "-q")
	if h.out() != "p-1\nr-1\nr-2\nr-3\nr-4\n" {
		t.Errorf("ls -q output = %q", h.out())
	}

	h.mustRun(0, "policy", "rm", "r-1")
	reqs := h.srv.RequestsTo("DELETE", "/v1/policy/rules")
	if len(reqs) != 1 || reqs[0].Query != "id=r-1" || h.out() != "r-1\n" {
		t.Fatalf("rm request %+v, output %q", reqs, h.out())
	}
	if code := h.run("policy", "rm", "r-404"); code != 125 || !strings.Contains(h.errs(), "not found") {
		t.Errorf("rm of a missing rule: exit %d, %q", code, h.errs())
	}
	if code := h.run("policy", "rm"); code != 125 {
		t.Errorf("rm with nothing: exit %d", code)
	}

	// No terminal: the command stops and names the -f form.
	if code := h.run("policy", "rm", "--sandbox", "box"); code != 125 || !strings.Contains(h.errs(), "Hint: Run: sandpit policy rm --sandbox box -f") {
		t.Errorf("rm --sandbox with no terminal: exit %d, %q", code, h.errs())
	}
	// A terminal and a "y" answer.
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "policy", "rm", "--sandbox", "box")
	if !strings.Contains(h.errs(), "Remove all user rules of the sandbox box? [y/N]") {
		t.Errorf("question = %q", h.errs())
	}
	reqs = h.srv.RequestsTo("DELETE", "/v1/policy/rules")
	if q := reqs[len(reqs)-1].Query; q != "sandbox=box" {
		t.Errorf("rm --sandbox query = %q", q)
	}
	h.stdin = strings.NewReader("n\n")
	if code := h.run("policy", "reset"); code != 1 || !strings.Contains(h.errs(), "cancelled") {
		t.Errorf("reset answered no: exit %d, %q", code, h.errs())
	}
	h.term.isTerm = false

	if code := h.run("--no-input", "policy", "reset"); code != 125 || !strings.Contains(h.errs(), "Run: sandpit policy reset -f") {
		t.Errorf("reset --no-input: exit %d, %q", code, h.errs())
	}
	// reset also removes the env rules of a scope that has no other rules.
	h.srv.Lock()
	h.srv.Rules = append(h.srv.Rules, api.PolicyRule{Id: "r-5", Decision: api.RuleDecisionAllow, Kind: api.Network, Hosts: []string{"e.com"}, Sandbox: ptr("envbox"), Source: api.PolicyRuleSourceEnv})
	h.srv.Unlock()
	h.mustRun(0, "policy", "reset", "-f")
	h.srv.Lock()
	defer h.srv.Unlock()
	if len(h.srv.Rules) != 1 || h.srv.Rules[0].Id != "p-1" || h.srv.Policy.Default != api.Balanced {
		t.Errorf("after reset: rules %+v, preset %s", h.srv.Rules, h.srv.Policy.Default)
	}
}

func TestPolicyInit(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "policy", "init", "--preset", "deny-all")
	var got api.PolicyUpdate
	h.body("PUT", "/v1/policy", &got)
	if got.Default == nil || *got.Default != api.DenyAll || got.Approvals != nil {
		t.Fatalf("body = %+v", got)
	}
	if !strings.HasPrefix(h.out(), "Policy preset: deny-all") {
		t.Errorf("output = %q", h.out())
	}

	h.term.isTerm = true
	h.stdin = strings.NewReader("3\n")
	h.mustRun(0, "policy", "init")
	got = api.PolicyUpdate{}
	h.body("PUT", "/v1/policy", &got)
	if *got.Default != api.AllowAll || !strings.Contains(h.errs(), "1) balanced") {
		t.Errorf("menu answer 3: %s, stderr %q", *got.Default, h.errs())
	}
	h.stdin = strings.NewReader("\n")
	h.mustRun(0, "policy", "init")
	h.body("PUT", "/v1/policy", &got)
	if *got.Default != api.Balanced {
		t.Errorf("empty answer: %s", *got.Default)
	}
	h.stdin = strings.NewReader("9\n")
	if code := h.run("policy", "init"); code != 125 {
		t.Errorf("bad answer: exit %d", code)
	}

	if code := h.run("--no-input", "policy", "init"); code != 125 || !strings.Contains(h.errs(), "Hint: Run: sandpit policy init --preset balanced") {
		t.Errorf("--no-input: exit %d, %q", code, h.errs())
	}
	if code := h.run("policy", "init", "--preset", "open"); code != 125 {
		t.Errorf("bad preset: exit %d", code)
	}
}

func eventData(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPolicyLog(t *testing.T) {
	h := newHarness(t)
	t0 := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	r1 := api.NetworkRecord{Time: t0, Sandbox: "box", Decision: api.NetworkRecordDecisionAllow, Host: "pypi.org", Port: 443, PathType: api.PathTypeTransparent, RuleId: "preset:pypi"}
	r2 := api.NetworkRecord{Time: t0.Add(time.Second), Sandbox: "box", Decision: api.NetworkRecordDecisionDeny, Host: "evil.example\x1b[2J", Port: 443, PathType: api.PathTypeIntercepted,
		RuleId: "r-9", Method: ptr("POST"), Path: ptr("/upload"), Reason: ptr("a deny rule matches")}
	h.srv.Lock()
	h.srv.LogRecords = []api.NetworkRecord{r1, r2}
	h.srv.Unlock()

	h.mustRun(0, "policy", "log")
	out := h.out()
	if !strings.Contains(out, "pypi.org") || !strings.Contains(out, `evil.example\x1b[2J`) || !strings.Contains(out, "POST /upload; a deny rule matches") {
		t.Errorf("log output = %q", out)
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("log output has a raw escape: %q", out)
	}

	h.mustRun(0, "--format", "json", "policy", "log", "--decision", "deny", "--since", "10m", "--limit", "5", "--sandbox", "box")
	var list []api.NetworkRecord
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list) != 1 || list[0].RuleId != "r-9" {
		t.Fatalf("json = %q (%v)", h.out(), err)
	}
	reqs := h.srv.RequestsTo("GET", "/v1/policy/log")
	q, _ := url.ParseQuery(reqs[len(reqs)-1].Query)
	if q.Get("decision") != "deny" || q.Get("limit") != "5" || q.Get("sandbox") != "box" || q.Get("since") == "" {
		t.Errorf("query = %v", q)
	}
	for _, args := range [][]string{{"--decision", "maybe"}, {"--since", "yesterday"}, {"--limit", "-1"}} {
		if code := h.run(append([]string{"policy", "log"}, args...)...); code != 125 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

// TestPolicyLogFailureNote checks that the table tells why an allowed
// request failed, when the gateway knows it.
func TestPolicyLogFailureNote(t *testing.T) {
	h := newHarness(t)
	rec := func(host string, status int, reason string) api.NetworkRecord {
		return api.NetworkRecord{Time: time.Now(), Sandbox: "box", Decision: api.NetworkRecordDecisionAllow, Host: host, Port: 443, PathType: api.PathTypeIntercepted,
			RuleId: "balanced:x", Method: ptr("GET"), Path: ptr("/v1"), Status: &status, Reason: &reason}
	}
	h.srv.Lock()
	h.srv.LogRecords = []api.NetworkRecord{
		rec("api.anthropic.com", 401, "The balanced preset allows api.anthropic.com:443 (rule balanced:x). The server refused the secret anthropic."),
		rec("api.openai.com", 404, "The balanced preset allows api.openai.com:443 (rule balanced:x)."),
		rec("github.com", 200, "The balanced preset allows github.com:443 (rule balanced:x). The gateway sent the Git request again."),
		// A tunnel of the HTTP proxy whose dial failed has no request.
		{Time: time.Now(), Sandbox: "box", Decision: api.NetworkRecordDecisionAllow, Host: "down.example", Port: 443, PathType: api.PathTypeForward, RuleId: "r-1",
			Reason: ptr("The gateway allowed the connection, but the upstream dial failed: lookup down.example: no such host")},
		{Time: time.Now(), Sandbox: "box", Decision: api.NetworkRecordDecisionAllow, Host: "up.example", Port: 443, PathType: api.PathTypeForward, RuleId: "r-1",
			Reason: ptr("Rule r-1 allows up.example:443.")},
	}
	h.srv.Unlock()
	h.mustRun(0, "policy", "log")
	out := h.out()
	if !strings.Contains(out, "the upstream dial failed: lookup down.example: no such host") || strings.Contains(out, "Rule r-1 allows") {
		t.Errorf("no cause of the failed dial, or the text of the rule:\n%s", out)
	}
	if !strings.Contains(out, "GET /v1 401; The server refused the secret anthropic.") {
		t.Errorf("no cause of the failure:\n%s", out)
	}
	if strings.Contains(out, "preset allows") || strings.Contains(out, "sent the Git request again") {
		t.Errorf("a text for a request that did not fail, or the text of the rule:\n%s", out)
	}
}

func TestPolicyLogFollow(t *testing.T) {
	h := newHarness(t)
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	old := api.NetworkRecord{Time: t0, Sandbox: "box", Decision: api.NetworkRecordDecisionAllow, Host: "old.example", Port: 443, PathType: api.PathTypeTransparent, RuleId: "r-1"}
	h.srv.Lock()
	h.srv.LogRecords = []api.NetworkRecord{old}
	// The stream breaks after the first event, so the CLI must connect
	// again with Last-Event-ID.
	h.srv.DropEventsAfter = 1
	h.srv.Unlock()
	// The record of the history comes again as an event: the CLI must not
	// show it two times.
	h.srv.Publish("network.decision", "box", eventData(t, old))
	h.srv.Publish("sandbox.started", "box", map[string]any{"name": "box"})

	done := make(chan int, 1)
	go func() { done <- h.run("--format", "json", "policy", "log", "-f") }()
	waitUntil(t, "the CLI connects again", func() bool {
		h.srv.Lock()
		defer h.srv.Unlock()
		return len(h.srv.LastEventIDs) >= 2
	})
	newRec := old
	newRec.Time, newRec.Host = t0.Add(time.Second), "new.example"
	h.srv.Publish("network.decision", "box", eventData(t, newRec))
	waitUntil(t, "the new record", func() bool { return strings.Contains(h.out(), "new.example") })
	if !h.signal(os.Interrupt) {
		t.Fatal("policy log -f does not handle SIGINT")
	}
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit %d, stderr %q", code, h.errs())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("policy log -f does not stop at SIGINT")
	}
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "old.example") || !strings.Contains(lines[1], "new.example") {
		t.Errorf("lines = %q", lines)
	}
	for _, l := range lines {
		var r api.NetworkRecord
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Errorf("line %q: %v", l, err)
		}
	}
	h.srv.Lock()
	ids := append([]string(nil), h.srv.LastEventIDs...)
	h.srv.Unlock()
	if ids[0] != "" || ids[1] != "1" {
		t.Errorf("Last-Event-IDs = %q", ids)
	}
	evReqs := h.srv.RequestsTo("GET", "/v1/events")
	if q, _ := url.ParseQuery(evReqs[0].Query); q.Get("types") != "network.decision" {
		t.Errorf("events query = %q", evReqs[0].Query)
	}
	if !strings.Contains(h.errs(), "Connecting again") {
		t.Errorf("stderr = %q", h.errs())
	}
}
