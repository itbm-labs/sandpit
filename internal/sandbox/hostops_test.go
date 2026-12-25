package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/oauth"
)

// The authorize URL of the test logins. Its state value must never be in
// an event.
const hostOpAuthURL = "https://auth.example.test/authorize?state=STATE-SECRET-0001"

func testLogin() *oauth.HostLogin {
	return &oauth.HostLogin{
		ID:           "op-x",
		Scope:        "global",
		Service:      "anthropic",
		Method:       oauth.LoginManual,
		AuthorizeURL: hostOpAuthURL,
		RedirectURI:  "https://auth.example.test/callback",
		UserCode:     "USER-CODE-SECRET",
		ExpiresAt:    time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
	}
}

// waitEnd waits until an operation of te ends.
func waitEnd(t *testing.T, te *testEnv, id string) *Operation {
	t.Helper()
	return te.wait(&Operation{ID: id})
}

func TestRunHostOp(t *testing.T) {
	te := newTestEnv(t)
	evs, unsub := te.bus.Subscribe(events.Filter{Types: []string{events.TypeOperation}})
	defer unsub()

	// Only the host kinds run, and a function is needed.
	_, err := te.m.RunHostOp(OpCreate, "x", func(context.Context, *Operation) error { return nil })
	wantCode(t, err, CodeInvalid)
	_, err = te.m.RunHostOp(OpSecretLogin, "global/anthropic", nil)
	wantCode(t, err, CodeInvalid)

	// fn gets the operation in the state running.
	got := make(chan Operation, 1)
	op, err := te.m.RunHostOp(OpSecretLogin, "global/anthropic", func(ctx context.Context, op *Operation) error {
		got <- *op
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if op.Kind != OpSecretLogin || op.Target != "global/anthropic" || op.ID == "" {
		t.Errorf("first state %+v", op)
	}
	in := <-got
	if in.ID != op.ID || in.State != OpRunning || in.Kind != OpSecretLogin {
		t.Errorf("fn got %+v", in)
	}
	end := waitEnd(t, te, op.ID)
	if end.State != OpSucceeded || end.Err != nil || end.Sandbox != nil {
		t.Errorf("end %+v", end)
	}

	// An *Error keeps its code; another error gets CodeInternal.
	op, err = te.m.RunHostOp(OpTemplateSave, "box", func(context.Context, *Operation) error {
		return &Error{Code: CodeUnavailable, Message: "the provider is down"}
	})
	if err != nil {
		t.Fatal(err)
	}
	if end := waitEnd(t, te, op.ID); end.State != OpFailed || end.Err == nil || end.Err.Code != CodeUnavailable || end.Err.Message != "the provider is down" {
		t.Errorf("end %+v, error %+v", end, end.Err)
	}
	op, err = te.m.RunHostOp(OpSecretLogin, "global/openai", func(context.Context, *Operation) error {
		return errors.New("plain")
	})
	if err != nil {
		t.Fatal(err)
	}
	if end := waitEnd(t, te, op.ID); end.State != OpFailed || end.Err.Code != CodeInternal {
		t.Errorf("end %+v, error %+v", end, end.Err)
	}

	// Each change of state sends an operation event of the host (no
	// sandbox).
	states := map[OpState]bool{}
	deadline := time.After(5 * time.Second)
	for len(states) < 3 {
		select {
		case ev := <-evs:
			o, ok := ev.Data.(*Operation)
			if !ok {
				t.Fatalf("event data %T", ev.Data)
			}
			if ev.Sandbox != "" {
				t.Errorf("event of a host operation has the sandbox %q", ev.Sandbox)
			}
			states[o.State] = true
		case <-deadline:
			t.Fatalf("operation events %v", states)
		}
	}
}

func TestCancelOperation(t *testing.T) {
	te := newTestEnv(t)

	// A login that waits: the cancel ends its context, and the operation
	// fails with conflict.
	entered := make(chan struct{})
	op, err := te.m.RunHostOp(OpSecretLogin, "global/anthropic", func(ctx context.Context, op *Operation) error {
		close(entered)
		<-ctx.Done()
		return &Error{Code: CodeUnavailable, Message: "the login ended"}
	})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	c, err := te.m.CancelOperation(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c.ID != op.ID || !c.FinishedAt.IsZero() {
		t.Errorf("cancel answer %+v", c)
	}
	end := waitEnd(t, te, op.ID)
	if end.State != OpFailed || end.Err == nil || end.Err.Code != CodeConflict || end.Err.Message != "the operation was cancelled" {
		t.Errorf("end %+v, error %+v", end, end.Err)
	}

	// An ended operation cannot be cancelled.
	wantCode(t, cancelErr(te, op.ID), CodeConflict)
	// An unknown operation.
	wantCode(t, cancelErr(te, "op-nosuch"), CodeNotFound)

	// A template save can be cancelled too.
	save, err := te.m.RunHostOp(OpTemplateSave, "box", func(ctx context.Context, op *Operation) error {
		<-ctx.Done()
		return context.Cause(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := te.m.CancelOperation(save.ID); err != nil {
		t.Fatalf("cancel of a template save: %v", err)
	}
	if end := waitEnd(t, te, save.ID); end.State != OpFailed || end.Err == nil || end.Err.Message != "the operation was cancelled" {
		t.Errorf("the template.save operation %+v", end)
	}

	// A start cannot be cancelled. TestCancelCreate cancels a create.
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app")})
	start, err := te.m.Start(bg, sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	// The start can end first: then the error tells that.
	e := wantCode(t, cancelErr(te, start.ID), CodeConflict)
	if !strings.Contains(e.Message, "has ended") && (!strings.Contains(e.Hint, "secret.login") || !strings.Contains(e.Hint, "template.save") || !strings.Contains(e.Hint, "sandbox.create")) {
		t.Errorf("hint %q", e.Hint)
	}
	if end := waitEnd(t, te, start.ID); end.State != OpSucceeded {
		t.Errorf("the start operation %+v, error %+v", end, end.Err)
	}

	// A login that completes in spite of the cancel succeeds.
	gate := make(chan struct{})
	entered2 := make(chan struct{})
	op, err = te.m.RunHostOp(OpSecretLogin, "global/openai", func(ctx context.Context, op *Operation) error {
		close(entered2)
		<-gate
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-entered2
	if _, err := te.m.CancelOperation(op.ID); err != nil {
		t.Fatal(err)
	}
	close(gate)
	if end := waitEnd(t, te, op.ID); end.State != OpSucceeded {
		t.Errorf("end %+v, error %+v", end, end.Err)
	}
}

func cancelErr(te *testEnv, id string) error {
	_, err := te.m.CancelOperation(id)
	return err
}

func TestSetOperationLogin(t *testing.T) {
	te := newTestEnv(t)
	evs, unsub := te.bus.Subscribe(events.Filter{Types: []string{events.TypeOperation}})
	defer unsub()

	wantCode(t, te.m.SetOperationLogin("op-nosuch", testLogin()), CodeNotFound)

	gate := make(chan struct{})
	op, err := te.m.RunHostOp(OpSecretLogin, "global/anthropic", func(ctx context.Context, op *Operation) error {
		<-gate
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, te.m.SetOperationLogin(op.ID, nil), CodeInvalid)

	l := testLogin()
	if err := te.m.SetOperationLogin(op.ID, l); err != nil {
		t.Fatal(err)
	}
	// The operation keeps a copy.
	l.AuthorizeURL = "changed"
	cur, err := te.m.Operation(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Login == nil || cur.Login.AuthorizeURL != hostOpAuthURL || cur.Login.Method != oauth.LoginManual {
		t.Fatalf("login %+v", cur.Login)
	}
	// Operation returns a copy.
	cur.Login.AccountEmail = "changed@example.com"
	if again, _ := te.m.Operation(op.ID); again.Login.AccountEmail != "" {
		t.Errorf("Operation shares the login: %q", again.Login.AccountEmail)
	}
	done := *testLogin()
	done.AccountEmail = "user@example.com"
	if err := te.m.SetOperationLogin(op.ID, &done); err != nil {
		t.Fatal(err)
	}
	close(gate)
	end := waitEnd(t, te, op.ID)
	if end.Login == nil || end.Login.AccountEmail != "user@example.com" {
		t.Errorf("end login %+v", end.Login)
	}
	// An ended operation keeps its login.
	wantCode(t, te.m.SetOperationLogin(op.ID, testLogin()), CodeConflict)

	// Another kind has no login.
	gate2 := make(chan struct{})
	save, err := te.m.RunHostOp(OpTemplateSave, "box", func(ctx context.Context, op *Operation) error {
		<-gate2
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, te.m.SetOperationLogin(save.ID, testLogin()), CodeInvalid)
	close(gate2)
	waitEnd(t, te, save.ID)

	// No operation event has the login: its authorize URL has the state
	// value, and the user code is a secret.
	timeout := time.After(time.Second)
	for {
		select {
		case ev := <-evs:
			b, err := json.Marshal(ev.Data)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range []string{"STATE-SECRET", "USER-CODE-SECRET", `"login"`, "user@example.com"} {
				if strings.Contains(string(b), s) {
					t.Errorf("operation event %s has %q", b, s)
				}
			}
			continue
		case <-timeout:
		}
		break
	}
}

// RunHostOp runs each new host kind. CancelOperation cancels each of them
// except a recreate. SetOperationLogin works for an MCP login.
func TestNewHostKinds(t *testing.T) {
	te := newTestEnv(t)
	for _, kind := range []string{OpSandboxImport, OpTemplateImport, OpKitPull, OpRecreate, OpMCPLogin} {
		op, err := te.m.RunHostOp(kind, "target", func(context.Context, *Operation) error { return nil })
		if err != nil {
			t.Fatalf("RunHostOp(%s): %v", kind, err)
		}
		if op.Kind != kind {
			t.Errorf("kind %q, want %q", op.Kind, kind)
		}
		if end := waitEnd(t, te, op.ID); end.State != OpSucceeded {
			t.Errorf("%s: end %+v, error %+v", kind, end, end.Err)
		}
	}

	for _, kind := range []string{OpSandboxImport, OpTemplateImport, OpKitPull, OpMCPLogin} {
		entered := make(chan struct{})
		op, err := te.m.RunHostOp(kind, "target", func(ctx context.Context, op *Operation) error {
			close(entered)
			<-ctx.Done()
			return context.Cause(ctx)
		})
		if err != nil {
			t.Fatal(err)
		}
		<-entered
		if _, err := te.m.CancelOperation(op.ID); err != nil {
			t.Fatalf("cancel of %s: %v", kind, err)
		}
		if end := waitEnd(t, te, op.ID); end.State != OpFailed || end.Err == nil || end.Err.Code != CodeConflict || end.Err.Message != "the operation was cancelled" {
			t.Errorf("%s: end %+v, error %+v", kind, end, end.Err)
		}
	}

	// A recreate cannot be cancelled. The hint names the kinds that can.
	gate := make(chan struct{})
	rec, err := te.m.RunHostOp(OpRecreate, "box", func(ctx context.Context, op *Operation) error {
		<-gate
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	e := wantCode(t, cancelErr(te, rec.ID), CodeConflict)
	for _, k := range []string{OpSecretLogin, OpMCPLogin, OpTemplateSave, OpSandboxImport, OpTemplateImport, OpKitPull} {
		if !strings.Contains(e.Hint, k) {
			t.Errorf("the hint %q does not name %s", e.Hint, k)
		}
	}
	if strings.Contains(e.Hint, OpRecreate) {
		t.Errorf("the hint %q names %s", e.Hint, OpRecreate)
	}
	close(gate)
	if end := waitEnd(t, te, rec.ID); end.State != OpSucceeded {
		t.Errorf("the recreate %+v, error %+v", end, end.Err)
	}

	// An MCP login shows its login; a kit pull has none.
	gate2 := make(chan struct{})
	login, err := te.m.RunHostOp(OpMCPLogin, "global/github", func(ctx context.Context, op *Operation) error {
		<-gate2
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := te.m.SetOperationLogin(login.ID, testLogin()); err != nil {
		t.Fatalf("SetOperationLogin of an MCP login: %v", err)
	}
	if cur, err := te.m.Operation(login.ID); err != nil || cur.Login == nil || cur.Login.AuthorizeURL != hostOpAuthURL {
		t.Errorf("MCP login %+v, %v", cur, err)
	}
	pull, err := te.m.RunHostOp(OpKitPull, "kits/node:1", func(ctx context.Context, op *Operation) error {
		<-gate2
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, te.m.SetOperationLogin(pull.ID, testLogin()), CodeInvalid)
	close(gate2)
	waitEnd(t, te, login.ID)
	waitEnd(t, te, pull.ID)
}

// Close cancels the context of a host operation and waits for it.
func TestHostOpClose(t *testing.T) {
	te := newTestEnv(t)
	entered := make(chan struct{})
	ended := make(chan struct{})
	_, err := te.m.RunHostOp(OpSecretLogin, "global/anthropic", func(ctx context.Context, op *Operation) error {
		close(entered)
		<-ctx.Done()
		close(ended)
		return ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	default:
		t.Fatal("Close returned before the host operation ended")
	}
	_, err = te.m.RunHostOp(OpSecretLogin, "global/anthropic", func(context.Context, *Operation) error { return nil })
	if err == nil {
		t.Error("RunHostOp works after Close")
	}
}

// startAgent makes a sandbox of the agent for the workspace name, and
// starts it with a guest agent that can write agent files.
func startAgent(te *testEnv, agent, name string) *Sandbox {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: agent, Workspace: workspaceDir(te.t, name)})
	te.drv.guest(sb.ID).setForward([]string{guestproto.FeaturePortForward, guestproto.FeatureAgentFiles}, nil)
	te.mustOp(te.m.Start(bg, sb.Name))
	return te.get(sb.Name)
}

func TestPushOAuthFiles(t *testing.T) {
	f := newFakeOAuth()
	d := &filesDriver{}
	te := newTestEnv(t, withOAuth(f), withFilesDriver(d))
	a := startAgent(te, "claude", "a")
	b := startAgent(te, "claude", "b")
	cx := startAgent(te, "codex", "c")
	stopped := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "s")})
	for _, sb := range []*Sandbox{a, b, stopped} {
		f.set(sb.Name, "anthropic", claudeTokens)
	}
	f.set(cx.Name, "openai", codexTokens)

	pushed := func(t *testing.T, scope, service string, want int) {
		t.Helper()
		before := len(d.pushes())
		if err := te.m.PushOAuthFiles(bg, scope, service); err != nil {
			t.Fatalf("push %s/%s: %v", scope, service, err)
		}
		if n := len(d.pushes()) - before; n != want {
			t.Errorf("push %s/%s: %d sandboxes got files, want %d", scope, service, n, want)
		}
	}

	// The global scope: each running sandbox of the service.
	pushed(t, "global", "anthropic", 2)
	pushed(t, "global", "openai", 1)
	// The scope of a sandbox: that sandbox only.
	pushed(t, a.Name, "anthropic", 1)
	pushed(t, cx.Name, "anthropic", 0)
	pushed(t, "nosuch", "anthropic", 0)
	pushed(t, stopped.Name, "anthropic", 0)

	// A sandbox whose own scope has a secret for the service does not use
	// the global login.
	if err := te.sec.Set(b.Name, "anthropic", []byte("sk-own-key")); err != nil {
		t.Fatal(err)
	}
	pushed(t, "global", "anthropic", 1)
	pushed(t, b.Name, "anthropic", 1)

	// A login of an account goes only to the sandboxes of the account, and
	// a global login does not go to them.
	te.mi.mu.Lock()
	te.mi.byID[a.ID].sb.Accounts = map[string]string{"anthropic": "work"}
	te.mi.mu.Unlock()
	pushed(t, "global", "anthropic", 0)
	pushed(t, "account_work", "anthropic", 1)
	pushed(t, "account_home", "anthropic", 0)
	pushed(t, a.Name, "anthropic", 1)
	te.mi.mu.Lock()
	te.mi.byID[a.ID].sb.Accounts = nil
	te.mi.mu.Unlock()

	// A guest error names the sandbox.
	d.mu.Lock()
	d.fail = "cannot write"
	d.mu.Unlock()
	err := te.m.PushOAuthFiles(bg, "global", "anthropic")
	if err == nil || !strings.Contains(err.Error(), a.Name) {
		t.Errorf("error %v, want one that names %s", err, a.Name)
	}
	d.mu.Lock()
	d.fail = ""
	d.mu.Unlock()

	// An ended context: each error names its sandbox.
	ctx, cancel := context.WithCancel(bg)
	cancel()
	err = te.m.PushOAuthFiles(ctx, "global", "anthropic")
	if err == nil || !strings.Contains(err.Error(), a.Name) {
		t.Errorf("error %v, want one that names %s", err, a.Name)
	}

	// With no OAuth hooks, nothing happens.
	te2 := newTestEnv(t)
	if err := te2.m.PushOAuthFiles(bg, "global", "anthropic"); err != nil {
		t.Error(err)
	}
}
