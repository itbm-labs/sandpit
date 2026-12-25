package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

func TestRuleForRecord(t *testing.T) {
	good := []struct {
		in   RecordRule
		host string
	}{
		{RecordRule{Host: "API.Example.com.", Port: 443, Decision: "allow", Scope: "global"}, "api.example.com:443"},
		{RecordRule{Host: "example.com", IP: "1.2.3.4", Port: 22, Decision: "deny", Scope: "global"}, "example.com:22"},
		{RecordRule{IP: "1.2.3.4", Port: 22, Decision: "allow", Scope: "global"}, "1.2.3.4:22"},
		{RecordRule{IP: "::ffff:1.2.3.4", Port: 80, Decision: "allow", Scope: "global"}, "1.2.3.4:80"},
		{RecordRule{IP: "2001:db8::1", Port: 22, Decision: "allow", Scope: "global"}, "[2001:db8::1]:22"},
		{RecordRule{Host: "[2001:db8::1]", Port: 22, Decision: "allow", Scope: "global"}, "[2001:db8::1]:22"},
		{RecordRule{Host: "my_host.internal", Port: 8080, Decision: "allow", Scope: "global"}, "my_host.internal:8080"},
	}
	for _, c := range good {
		r, err := ruleForRecord(c.in)
		if err != nil {
			t.Errorf("ruleForRecord(%+v): %v", c.in, err)
			continue
		}
		if len(r.Hosts) != 1 || r.Hosts[0] != c.host || r.Kind != api.Network || r.Sandbox != nil {
			t.Errorf("ruleForRecord(%+v) = %+v, want host %s", c.in, r, c.host)
		}
		if strings.ContainsAny(r.Hosts[0], "*?") {
			t.Errorf("rule %q has a wildcard", r.Hosts[0])
		}
	}

	r, err := ruleForRecord(RecordRule{Sandbox: "demo", Host: "example.com", Port: 443, Decision: "allow", Scope: "sandbox"})
	if err != nil || r.Sandbox == nil || *r.Sandbox != "demo" || r.Decision != api.RuleDecisionAllow {
		t.Fatalf("sandbox rule = %+v, %v", r, err)
	}

	bad := []RecordRule{
		{Host: "*.example.com", Port: 443, Decision: "allow", Scope: "global"},
		{Host: "*", Port: 443, Decision: "allow", Scope: "global"},
		{Host: "example.com:443", Port: 443, Decision: "allow", Scope: "global"},
		{Host: "example.com/path", Port: 443, Decision: "allow", Scope: "global"},
		{Host: "exa mple.com", Port: 443, Decision: "allow", Scope: "global"},
		{Host: "-bad.com", Port: 443, Decision: "allow", Scope: "global"},
		{Host: "a..b", Port: 443, Decision: "allow", Scope: "global"},
		{Host: "example.com", Port: 0, Decision: "allow", Scope: "global"},
		{Host: "example.com", Port: 65536, Decision: "allow", Scope: "global"},
		{Host: "example.com", Port: 443, Decision: "ask", Scope: "global"},
		{Host: "example.com", Port: 443, Decision: "allow", Scope: "always"},
		{Host: "example.com", Port: 443, Decision: "allow", Scope: "sandbox"},
		{IP: "fe80::1%eth0", Port: 22, Decision: "allow", Scope: "global"},
		{IP: "1.2.3.0/24", Port: 22, Decision: "allow", Scope: "global"},
		{Port: 22, Decision: "allow", Scope: "global"},
	}
	for _, in := range bad {
		if r, err := ruleForRecord(in); errCode(err) != CodeInvalid {
			t.Errorf("ruleForRecord(%+v) = %+v, %v; want invalid_argument", in, r, err)
		}
	}
}

func TestNetworkService(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	p, err := e.set.Network.SetPreset(ctx, "deny-all")
	if err != nil || p.Default != api.DenyAll {
		t.Fatalf("SetPreset = %+v, %v", p, err)
	}
	if _, err := e.set.Network.SetPreset(ctx, "open"); errCode(err) != CodeInvalid {
		t.Fatalf("SetPreset(open) = %v", err)
	}
	p, err = e.set.Network.SetApprovals(ctx, true, 60)
	if err != nil || !p.Approvals.Enabled || p.Approvals.TimeoutSeconds != 60 {
		t.Fatalf("SetApprovals = %+v, %v", p, err)
	}
	for _, s := range []int{-1, 86401} {
		if _, err := e.set.Network.SetApprovals(ctx, true, s); errCode(err) != CodeInvalid {
			t.Errorf("SetApprovals(%d) = %v", s, err)
		}
	}
	if p, err := e.set.Network.Policy(ctx); err != nil || p.Default != api.DenyAll {
		t.Fatalf("Policy = %+v, %v", p, err)
	}

	rule, err := e.set.Network.RuleForRecord(ctx, RecordRule{Host: "example.com", Port: 443, Decision: "allow", Scope: "global"})
	if err != nil {
		t.Fatal(err)
	}
	rules, err := e.set.Network.Rules(ctx, "", false)
	if err != nil || len(rules) != 1 || rules[0].Hosts[0] != "example.com:443" {
		t.Fatalf("Rules = %+v, %v", rules, err)
	}
	if err := e.set.Network.RemoveRule(ctx, rule.Id); err != nil {
		t.Fatal(err)
	}
	if rules, _ := e.set.Network.Rules(ctx, "", false); len(rules) != 0 {
		t.Fatalf("Rules after RemoveRule = %+v", rules)
	}
	if err := e.set.Network.RemoveRule(ctx, ""); errCode(err) != CodeInvalid {
		t.Fatalf("RemoveRule('') = %v", err)
	}
	if _, err := e.set.Network.Rules(ctx, "bad\x00", false); errCode(err) != CodeInvalid {
		t.Fatalf("Rules with a bad sandbox = %v", err)
	}
	if _, err := e.set.Network.Log(ctx, api.GetPolicyLogParams{}); err != nil {
		t.Fatal(err)
	}
}

func TestApprovalAnswer(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.Lock()
	for i := range 4 {
		e.srv.Approvals = append(e.srv.Approvals, api.Approval{Id: fmt.Sprintf("ap%d", i), Host: "example.com", Port: 443, Sandbox: "demo", State: api.ApprovalStatePending})
	}
	e.srv.Unlock()

	list, err := e.set.Approval.List(ctx)
	if err != nil || len(list) != 4 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	// A deny blocks only this request.
	for _, scope := range []string{"sandbox", "always"} {
		if _, err := e.set.Approval.Answer(ctx, "ap0", "deny", scope); errCode(err) != CodeInvalid {
			t.Errorf("deny with scope %s = %v", scope, err)
		}
	}
	for _, c := range [][2]string{{"maybe", ""}, {"allow", "forever"}, {"", ""}} {
		if _, err := e.set.Approval.Answer(ctx, "ap0", c[0], c[1]); errCode(err) != CodeInvalid {
			t.Errorf("Answer(%q, %q) = %v", c[0], c[1], err)
		}
	}
	cases := []struct {
		id, decision, scope string
		want                api.ApprovalAnswerScope
	}{
		{"ap0", "deny", "", api.ApprovalAnswerScopeOnce},
		{"ap1", "allow", "once", api.ApprovalAnswerScopeOnce},
		{"ap2", "allow", "sandbox", api.ApprovalAnswerScopeSandbox},
		{"ap3", "allow", "always", api.ApprovalAnswerScopeAlways},
	}
	for _, c := range cases {
		if _, err := e.set.Approval.Answer(ctx, c.id, c.decision, c.scope); err != nil {
			t.Fatalf("Answer(%s): %v", c.id, err)
		}
	}
	e.srv.Lock()
	defer e.srv.Unlock()
	for _, c := range cases {
		a := e.srv.Answers[c.id]
		if string(a.Decision) != c.decision || a.Scope == nil || *a.Scope != c.want {
			t.Errorf("answer of %s = %+v", c.id, a)
		}
	}
}

func TestSecretService(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.Lock()
	e.srv.Services = []api.Service{{Name: "anthropic", Hosts: []string{"api.anthropic.com"}, Env: []string{"ANTHROPIC_API_KEY"},
		LoginMethods: &[]api.SecretLoginMethod{api.SecretLoginMethodBrowser, api.SecretLoginMethodManual}}}
	e.srv.Unlock()

	const value = "sk-test-0123456789"
	if _, err := e.set.Secret.Set(ctx, "global", "anthropic", value); err != nil {
		t.Fatal(err)
	}
	e.srv.Lock()
	got := e.srv.SecretValues["global/anthropic"]
	e.srv.Unlock()
	if got != value {
		t.Fatalf("the daemon got %q", got)
	}
	list, err := e.set.Secret.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	if svcs, err := e.set.Secret.Services(ctx); err != nil || len(svcs) != 1 {
		t.Fatalf("Services = %+v, %v", svcs, err)
	}
	for _, c := range [][3]string{{"", "anthropic", value}, {"global", "", value}, {"global", "anthropic", ""}, {"glo\nbal", "anthropic", value}} {
		_, err := e.set.Secret.Set(ctx, c[0], c[1], c[2])
		if errCode(err) != CodeInvalid {
			t.Errorf("Set(%q, %q) = %v", c[0], c[1], err)
		}
		if err != nil && strings.Contains(err.Error(), value) {
			t.Errorf("the error holds the value: %v", err)
		}
	}
	if _, err := e.set.Secret.Set(ctx, "global", "anthropic", strings.Repeat("x", maxSecretValue+1)); errCode(err) != CodeInvalid {
		t.Errorf("Set with a big value = %v", err)
	}
	if err := e.set.Secret.Remove(ctx, "global", "anthropic"); err != nil {
		t.Fatal(err)
	}

	// OAuth logins on the host.
	op, err := e.set.Secret.Login(ctx, "global", "anthropic", "browser")
	if err != nil || op.Kind != api.OperationKindSecretLogin || op.Login == nil || op.Login.AuthorizeUrl == nil {
		t.Errorf("Login = %+v, %v", op, err)
	}
	if _, err := e.set.Secret.Login(ctx, "global", "anthropic", "magic"); errCode(err) != CodeInvalid {
		t.Errorf("Login with a bad method = %v", err)
	}
	_, err = e.set.Secret.SubmitLoginCode(ctx, "op1", "code-123456#x")
	if errCode(err) != CodeNotFound || strings.Contains(err.Error(), "code-123456") {
		t.Errorf("SubmitLoginCode of an unknown operation = %v", err)
	}
	if _, err := e.set.Secret.SubmitLoginCode(ctx, "op1", ""); errCode(err) != CodeInvalid {
		t.Errorf("SubmitLoginCode with no code = %v", err)
	}
	manual, err := e.set.Secret.Login(ctx, "global", "anthropic", "manual")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.set.Secret.SubmitLoginCode(ctx, manual.Id, "code-123456#other-state")
	if errCode(err) != CodeInvalid || strings.Contains(err.Error(), "code-123456") {
		t.Errorf("SubmitLoginCode with the state of another login = %v", err)
	}
	if _, err := e.set.Secret.CancelLogin(ctx, manual.Id); err != nil {
		t.Errorf("CancelLogin = %v", err)
	}
	if _, err := e.set.Secret.CancelLogin(ctx, manual.Id); errCode(err) != CodeConflict {
		t.Errorf("CancelLogin of an ended login = %v", err)
	}
	_, err = e.set.Secret.SubmitLoginCode(ctx, manual.Id, "code-123456#"+clienttest.LoginState(manual.Id))
	if errCode(err) != CodeConflict || strings.Contains(err.Error(), "code-123456") {
		t.Errorf("SubmitLoginCode of a cancelled login = %v", err)
	}
}

func TestScrub(t *testing.T) {
	const secret = "s3cr3t-value"
	for _, err := range []error{
		&client.Error{Status: http.StatusBadRequest, Code: CodeInvalid, Message: "bad value " + secret},
		&client.Error{Status: http.StatusBadRequest, Code: CodeInvalid, Message: "bad", Hint: "try " + secret},
		fmt.Errorf("wrapped: %w", errors.New("x"+secret)),
	} {
		got := scrub(err, secret)
		if strings.Contains(AsError(got).Message, "s3cr3t") || strings.Contains(AsError(got).Hint, "s3cr3t") {
			t.Errorf("scrub(%v) = %v", err, got)
		}
	}
	// A secret with a control character is found in the cleaned text.
	if got := scrub(errors.New("bad s3cr3t\x1bvalue"), "s3cr3t\x1bvalue"); strings.Contains(AsError(got).Message, "s3cr3t") {
		t.Errorf("scrub of a secret with a control character = %v", got)
	}
	// A short secret is also removed.
	if got := scrub(errors.New("bad abc"), "abc"); strings.Contains(got.Error(), "abc") {
		t.Errorf("scrub of a short secret = %v", got)
	}
	// A long secret that the cleaned text cuts is found in the full text.
	long := strings.Repeat("k", 3*maxErrorText)
	if got := scrub(errors.New("bad value "+long), long); strings.Contains(got.Error(), "kkkk") {
		t.Errorf("scrub of a long secret = %.80q", got.Error())
	}
	plain := &client.Error{Status: http.StatusNotFound, Code: CodeNotFound, Message: "the scope does not\x1b exist"}
	got := scrub(plain, secret)
	var ge *Error
	if !errors.As(got, &ge) || ge.Code != CodeNotFound || ge.Message != "the scope does not  exist" {
		t.Errorf("scrub of an error with no secret = %#v, want the cleaned *Error", got)
	}
	if scrub(nil, secret) != nil {
		t.Error("scrub(nil) is not nil")
	}
}

func TestTerminal(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Id: "t1", Name: "term", Agent: "claude-code"})
	e.srv.AddSandbox(api.Sandbox{Id: "t2", Name: "off", Agent: "claude-code", State: api.SandboxStateStopped})

	var closed []string
	e.set.Execs.OnClose(func(id string) { closed = append(closed, id) })

	agent, err := e.set.Terminal.Open(ctx, "term", "agent", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if agent.Stream != StreamAttach || agent.Kind != "agent" {
		t.Fatalf("Open = %+v", agent)
	}
	shell, err := e.set.Terminal.Open(ctx, "term", "shell", 120, 40)
	if err != nil {
		t.Fatal(err)
	}
	x, ok := e.srv.Exec(shell.ExecID)
	if !ok {
		t.Fatal("the daemon has no exec")
	}
	if !x.Exec.Tty || x.Request.Cols == nil || *x.Request.Cols != 120 || *x.Request.Rows != 40 {
		t.Errorf("exec = %+v", x)
	}
	if strings.Join(x.Exec.Cmd, " ") != strings.Join(shellCommand, " ") {
		t.Errorf("shell command = %q", x.Exec.Cmd)
	}
	if a, _ := e.srv.Exec(agent.ExecID); a.Request.Agent == nil || !*a.Request.Agent {
		t.Errorf("agent exec = %+v", a)
	}
	if _, ok := e.set.Execs.Lookup(shell.ExecID); !ok || e.set.Execs.Len() != 2 {
		t.Fatal("the registry does not have the sessions")
	}

	for _, c := range []struct {
		sb, kind   string
		cols, rows int
		code       string
	}{
		{"term", "bash -c id", 80, 24, CodeInvalid},
		{"term", "shell", 0, 24, CodeInvalid},
		{"term", "shell", 1001, 24, CodeInvalid},
		{"term", "shell", 80, -1, CodeInvalid},
		{"", "shell", 80, 24, CodeInvalid},
		{"off", "shell", 80, 24, CodeConflict},
		{"nope", "shell", 80, 24, CodeNotFound},
	} {
		if _, err := e.set.Terminal.Open(ctx, c.sb, c.kind, c.cols, c.rows); errCode(err) != c.code {
			t.Errorf("Open(%q, %q, %d, %d) = %v, want %s", c.sb, c.kind, c.cols, c.rows, err, c.code)
		}
	}

	if err := e.set.Terminal.Close(ctx, shell.ExecID); err != nil {
		t.Fatal(err)
	}
	if err := e.set.Terminal.Close(ctx, shell.ExecID); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.set.Execs.Lookup(shell.ExecID); ok || len(closed) != 1 || closed[0] != shell.ExecID {
		t.Fatalf("after Close: closed = %v", closed)
	}
	if err := e.set.Terminal.Close(ctx, ""); errCode(err) != CodeInvalid {
		t.Fatalf("Close('') = %v", err)
	}
}

// TestContinue checks the start with no agent session and the session that
// goes on with the last conversation.
func TestContinue(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Id: "t1", Name: "off", Agent: "claude", State: api.SandboxStateStopped})
	e.srv.Conversation = true
	op, err := e.set.Sandbox.StartToContinue(ctx, "off")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Sandbox.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	if r := e.srv.RequestsTo("POST", "/v1/sandboxes/off/start"); len(r) != 1 || !strings.Contains(r[0].Query, "start_agent=false") {
		t.Errorf("start requests %+v", r)
	}
	info, err := e.set.Terminal.Continue(ctx, "off", 100, 30)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Started || !info.Resumed || info.Kind != TerminalAgent || info.Stream != StreamAttach {
		t.Errorf("Continue = %+v, want the last conversation", info)
	}
	if x, _ := e.srv.Exec(info.ExecID); x.Request.Resume == nil || !*x.Request.Resume || *x.Request.Cols != 100 {
		t.Errorf("exec request %+v", x.Request)
	}
	// An agent that runs keeps its conversation.
	if info, err = e.set.Terminal.Continue(ctx, "off", 0, 0); err != nil || info.Started || info.Resumed {
		t.Errorf("Continue with an agent that runs = %+v, %v", info, err)
	}
	if e.set.Execs.pending != 0 {
		t.Errorf("%d slots are not free", e.set.Execs.pending)
	}

	e.srv.Lock()
	e.srv.Info.Features = nil
	e.srv.Unlock()
	if _, err := e.set.Terminal.Continue(ctx, "off", 0, 0); errCode(err) != CodeNotImplemented {
		t.Errorf("Continue with an old daemon = %v", err)
	}
	if _, err := e.set.Sandbox.StartToContinue(ctx, "off"); errCode(err) != CodeNotImplemented {
		t.Errorf("StartToContinue with an old daemon = %v", err)
	}
	for _, id := range []string{"", "a\nb"} {
		if _, err := e.set.Terminal.Continue(ctx, id, 0, 0); errCode(err) != CodeInvalid {
			t.Errorf("Continue(%q) = %v", id, err)
		}
		if _, err := e.set.Sandbox.StartToContinue(ctx, id); errCode(err) != CodeInvalid {
			t.Errorf("StartToContinue(%q) = %v", id, err)
		}
	}
}

func TestExecsLimit(t *testing.T) {
	x := NewExecs()
	for i := range MaxTerminals {
		if err := x.add(ExecInfo{ID: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := x.add(ExecInfo{ID: "over"}); errCode(err) != CodeConflict {
		t.Fatalf("add over the limit = %v", err)
	}
	if !x.Remove("0") || x.Remove("0") {
		t.Fatal("Remove")
	}
	if err := x.add(ExecInfo{ID: "over"}); err != nil {
		t.Fatal(err)
	}

	// A slot that Open takes before it asks the daemon counts too.
	y := NewExecs()
	for range MaxTerminals {
		if err := y.reserve(); err != nil {
			t.Fatal(err)
		}
	}
	if err := y.add(ExecInfo{ID: "over"}); errCode(err) != CodeConflict {
		t.Fatalf("add with all slots taken = %v", err)
	}
	y.release()
	if err := y.add(ExecInfo{ID: "one"}); err != nil {
		t.Fatal(err)
	}
}

func TestAsError(t *testing.T) {
	cases := []struct {
		err  error
		code string
		hint bool
	}{
		{&client.Error{Status: 404, Code: "not_found", Message: "no sandbox x"}, CodeNotFound, false},
		{&client.Error{Status: 409, Message: "busy"}, CodeConflict, false},
		{&client.Error{Status: 501, Message: "later"}, CodeNotImplemented, false},
		{&client.Error{Status: 403, Message: "no"}, CodeForbidden, false},
		{&client.Error{Status: 503, Message: "down"}, CodeUnavailable, false},
		{&client.Error{Status: 400, Message: "bad"}, CodeInvalid, false},
		{&client.Error{Status: 500, Message: "boom"}, CodeInternal, false},
		{&client.UnreachableError{Socket: "/run/s.sock", Err: errors.New("refused")}, CodeUnavailable, true},
		{&client.ForeignDaemonError{UID: 1, PID: 2}, CodeForbidden, false},
		{context.Canceled, CodeConflict, false},
		{context.DeadlineExceeded, CodeUnavailable, false},
		{errors.New("other"), CodeInternal, false},
		{invalidf("x"), CodeInvalid, false},
		{fmt.Errorf("wrap: %w", invalidf("x")), CodeInvalid, false},
	}
	for _, c := range cases {
		e := AsError(c.err)
		if e.Code != c.code || (e.Hint != "") != c.hint || e.Message == "" {
			t.Errorf("AsError(%v) = %+v, want code %s", c.err, e, c.code)
		}
	}
	if AsError(nil) != nil {
		t.Error("AsError(nil) is not nil")
	}
	got := string(MarshalError(&client.Error{Status: 400, Code: "invalid_argument", Message: "bad\x1b[2Jname\u202e", Hint: "fix it"}))
	if got != `{"code":"invalid_argument","message":"bad [2Jname","hint":"fix it"}` {
		t.Errorf("MarshalError = %s", got)
	}
	long := AsError(errors.New(strings.Repeat("a", 5000)))
	if len(long.Message) > maxErrorText+3 {
		t.Errorf("message has %d bytes", len(long.Message))
	}
}
