package sandbox

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// pushFeatures are the features of a guest agent that takes new
// credentials.
var pushFeatures = []string{
	guestproto.FeaturePortForward, guestproto.FeatureAgentFiles, guestproto.FeatureAgentFiles2, guestproto.FeatureAgentFiles3,
	guestproto.FeatureAgentEnv,
}

// startAgent makes a sandbox of the agent for the workspace name, and
// starts it with a guest agent that takes new credentials.
func startAgent(te *testEnv, agent, name string, features ...string) *Sandbox {
	te.t.Helper()
	if len(features) == 0 {
		features = pushFeatures
	}
	sb := te.create(CreateRequest{Agent: agent, Workspace: workspaceDir(te.t, name)})
	te.drv.guest(sb.ID).setForward(features, nil)
	te.drv.guest(sb.ID).keepAgent()
	te.mustOp(te.m.Start(bg, sb.Name))
	return te.get(sb.Name)
}

// runAgent starts the agent session of the sandbox.
func runAgent(te *testEnv, sb *Sandbox) {
	te.t.Helper()
	if _, err := te.m.Exec(bg, sb.Name, ExecRequest{Agent: true}); err != nil {
		te.t.Fatal(err)
	}
}

// oauthRecord is a login of the service in the secret store.
func oauthRecord(t *testing.T, provider string) []byte {
	t.Helper()
	b, err := oauth.Token{Provider: provider, AccessToken: "real-access-REALREAL", RefreshToken: "real-refresh-REALREAL",
		ExpiresAt: time.Now().Add(time.Hour), Origin: oauth.OriginHost}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// wantPush checks a result of PushCredential: "name:restart" parts.
func wantPush(t *testing.T, got []CredentialSandbox, want ...string) {
	t.Helper()
	var list []string
	for _, s := range got {
		list = append(list, s.Name+":"+string(s.Restart))
	}
	if !slices.Equal(list, want) {
		t.Errorf("the push gave %q, want %q", list, want)
	}
}

// TestPushCredentialKey checks an API key that the user sets while the
// sandbox runs: a new session has the placeholder, and the result tells if
// the agent runs since before.
func TestPushCredentialKey(t *testing.T) {
	var buf syncBuffer
	d := &filesDriver{}
	te := newTestEnv(t, withFilesDriver(d), func(_ *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	a := startAgent(te, "claude", "a")
	b := startAgent(te, "claude", "b")
	cx := startAgent(te, "codex", "c")
	runAgent(te, a)
	runAgent(te, cx)
	const key = "sk-ant-api03-REALREALREALREAL"
	global := CredentialChange{Scope: secrets.ScopeGlobal, Name: "anthropic"}
	set := func(scope, value string) {
		t.Helper()
		if err := te.sec.Set(scope, "anthropic", []byte(value)); err != nil {
			t.Fatal(err)
		}
	}

	// The agent of a runs, the one of b does not.
	set(secrets.ScopeGlobal, key)
	wantPush(t, te.m.PushCredential(bg, global), a.Name+":agent", b.Name+":none")
	for _, sb := range []*Sandbox{a, b} {
		ph := keyPlaceholder(sb, "anthropic")
		if got := te.drv.guest(sb.ID).sessionEnv()["ANTHROPIC_API_KEY"]; got != ph || ph == "" {
			t.Errorf("%s: ANTHROPIC_API_KEY=%q, want the placeholder %q", sb.Name, got, ph)
		}
	}
	// The setup files have the approval of the placeholder.
	files := setupOnly(d.pushes()[0])
	ph := keyPlaceholder(a, "anthropic")
	other := keyPlaceholder(b, "anthropic")
	if got := string(files[".claude.json"].Merge["customApiKeyResponses"]); !strings.Contains(got, ph[len(ph)-20:]) && !strings.Contains(got, other[len(other)-20:]) {
		t.Errorf("no approval of a placeholder: %s", got)
	}
	// The environment of the start and the new one are the same, except for
	// the key.
	before, after := te.drv.spec(a.ID).Guest.Env, te.drv.guest(a.ID).sessionEnv()
	delete(after, "ANTHROPIC_API_KEY")
	if !maps.Equal(before, after) {
		t.Errorf("the push changed other variables:\n%v\nwant\n%v", after, before)
	}

	// A new value of the key: the gateway uses it at once.
	set(secrets.ScopeGlobal, key+"2")
	wantPush(t, te.m.PushCredential(bg, global), a.Name+":none", b.Name+":none")

	// The scope of a sandbox. Its secret wins, so a global change does not
	// concern it.
	set(b.Name, key+"3")
	wantPush(t, te.m.PushCredential(bg, CredentialChange{Scope: b.Name, Name: "anthropic"}), b.Name+":none")
	wantPush(t, te.m.PushCredential(bg, global), a.Name+":none")

	// The removal: a new session has no variable.
	if err := te.sec.Delete(secrets.ScopeGlobal, "anthropic"); err != nil {
		t.Fatal(err)
	}
	wantPush(t, te.m.PushCredential(bg, global), a.Name+":agent")
	if v, ok := te.drv.guest(a.ID).sessionEnv()["ANTHROPIC_API_KEY"]; ok {
		t.Errorf("ANTHROPIC_API_KEY=%q after the removal", v)
	}

	// A service that the sandboxes do not bind.
	wantPush(t, te.m.PushCredential(bg, CredentialChange{Scope: secrets.ScopeGlobal, Name: "kiro"}))

	for _, bad := range []string{key, ph} {
		if strings.Contains(buf.String(), bad) {
			t.Error("the log has a value or a placeholder")
		}
	}
}

// failingStore fails to read one secret.
type failingStore struct {
	secrets.Store
	name string
}

func (s *failingStore) Get(scope, name string) ([]byte, error) {
	if name == s.name {
		return nil, context.DeadlineExceeded
	}
	return s.Store.Get(scope, name)
}

// A variable of the user wins over the placeholder, and a store that cannot
// tell the value does not take a variable away.
func TestPushCredentialKeeps(t *testing.T) {
	store := &failingStore{}
	te := newTestEnv(t, withFilesDriver(&filesDriver{}), func(te *testEnv, o *Options) {
		store.Store = o.Secrets
		o.Secrets = store
	})
	for _, s := range []string{"anthropic", "github"} {
		if err := te.sec.Set(secrets.ScopeGlobal, s, []byte("real-value-REALREAL")); err != nil {
			t.Fatal(err)
		}
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "app"), Env: map[string]string{"ANTHROPIC_API_KEY": "sk-of-the-user"}})
	g := te.drv.guest(sb.ID)
	g.setForward(pushFeatures, nil)
	te.mustOp(te.m.Start(bg, sb.Name))
	runAgent(te, sb)
	wantPush(t, te.m.PushCredential(bg, CredentialChange{Scope: secrets.ScopeGlobal, Name: "anthropic"}), sb.Name+":none")
	if got := g.sessionEnv()["ANTHROPIC_API_KEY"]; got != "sk-of-the-user" {
		t.Errorf("ANTHROPIC_API_KEY=%q", got)
	}
	token := g.sessionEnv()["GH_TOKEN"]
	store.name = "github"
	wantPush(t, te.m.PushCredential(bg, CredentialChange{Scope: secrets.ScopeGlobal, Name: "github"}), sb.Name+":none")
	if got := g.sessionEnv()["GH_TOKEN"]; got != token || token == "" {
		t.Errorf("GH_TOKEN=%q after a failed read, want %q", got, token)
	}
}

// TestPushCredentialLogin checks an OAuth login on the host: the running
// sandboxes of the service get the agent files. An agent that has the
// placeholders of an earlier login needs nothing.
func TestPushCredentialLogin(t *testing.T) {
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
	runAgent(te, a)

	pushed := func(t *testing.T, scope, service string, want ...string) {
		t.Helper()
		before := len(d.pushes())
		wantPush(t, te.m.PushCredential(bg, CredentialChange{Scope: scope, Name: service}), want...)
		if n := len(d.pushes()) - before; n != len(want) {
			t.Errorf("push %s/%s: %d sandboxes got files, want %d", scope, service, n, len(want))
		}
	}

	// The global scope: each running sandbox of the service.
	pushed(t, "global", "anthropic", a.Name+":agent", b.Name+":none")
	if got := oauthOnly(d.pushes()[0]); len(got) != 2 {
		t.Errorf("the files of the login: %+v", got)
	}
	pushed(t, "global", "openai", cx.Name+":none")
	// A new login: the placeholders stay the same.
	pushed(t, "global", "anthropic", a.Name+":none", b.Name+":none")
	// The scope of a sandbox: that sandbox only.
	pushed(t, a.Name, "anthropic", a.Name+":none")
	pushed(t, cx.Name, "anthropic")
	pushed(t, "nosuch", "anthropic")
	pushed(t, stopped.Name, "anthropic")

	// A sandbox whose own scope has a secret for the service does not use
	// the global login.
	if err := te.sec.Set(b.Name, "anthropic", []byte("sk-own-key")); err != nil {
		t.Fatal(err)
	}
	pushed(t, "global", "anthropic", a.Name+":none")
	// A login of an account goes only to the sandboxes of the account, and
	// a global login does not go to them.
	te.mi.mu.Lock()
	te.mi.byID[a.ID].sb.Accounts = map[string]string{"anthropic": "work"}
	te.mi.mu.Unlock()
	pushed(t, "global", "anthropic")
	pushed(t, "account_work", "anthropic", a.Name+":none")
	pushed(t, "account_home", "anthropic")
	pushed(t, a.Name, "anthropic", a.Name+":none")
	te.mi.mu.Lock()
	te.mi.byID[a.ID].sb.Accounts = nil
	te.mi.mu.Unlock()
	// The new session of b gets the key.
	pushed(t, b.Name, "anthropic", b.Name+":none")
	if te.drv.guest(b.ID).sessionEnv()["ANTHROPIC_API_KEY"] == "" {
		t.Error("the sandbox did not get the variable of its key")
	}
	// A login in place of the key takes the variable away.
	if err := te.sec.Set(b.Name, "anthropic", oauthRecord(t, "anthropic")); err != nil {
		t.Fatal(err)
	}
	runAgent(te, b)
	pushed(t, b.Name, "anthropic", b.Name+":agent")
	if v, ok := te.drv.guest(b.ID).sessionEnv()["ANTHROPIC_API_KEY"]; ok {
		t.Errorf("ANTHROPIC_API_KEY=%q after the login", v)
	}

	// A guest error: the next start has the files.
	d.mu.Lock()
	d.fail = "cannot write"
	d.mu.Unlock()
	pushed(t, "global", "anthropic", a.Name+":sandbox")
	d.mu.Lock()
	d.fail = ""
	d.mu.Unlock()

	// With no OAuth hooks, no sandbox gets files.
	te2 := newTestEnv(t, withFilesDriver(&filesDriver{}))
	sb := startAgent(te2, "claude", "app")
	wantPush(t, te2.m.PushCredential(bg, CredentialChange{Scope: "global", Name: "anthropic"}), sb.Name+":none")
}

// A guest agent of an earlier version gets the files, but no variable. A
// guest that refuses the variables also needs a restart of the sandbox.
func TestPushCredentialOldGuest(t *testing.T) {
	d := &filesDriver{}
	f := newFakeOAuth()
	te := newTestEnv(t, withOAuth(f), withFilesDriver(d))
	old := startAgent(te, "claude", "old", guestproto.FeaturePortForward, guestproto.FeatureAgentFiles)
	f.set(old.Name, "anthropic", claudeTokens)
	change := CredentialChange{Scope: secrets.ScopeGlobal, Name: "anthropic"}
	wantPush(t, te.m.PushCredential(bg, change), old.Name+":sandbox")
	if len(d.pushes()) != 1 || len(te.drv.guest(old.ID).ops(guestproto.OpAgentEnv)) != 0 {
		t.Errorf("%d pushes of files and %d calls for the variables", len(d.pushes()), len(te.drv.guest(old.ID).ops(guestproto.OpAgentEnv)))
	}
	te.mustOp(te.m.Stop(bg, old.Name, 0))
	wantPush(t, te.m.PushCredential(bg, change))

	bad := startAgent(te, "claude", "bad")
	te.drv.guest(bad.ID).envFail = "no\x1b[2J"
	wantPush(t, te.m.PushCredential(bg, change), bad.Name+":sandbox")
}

// The wait for another operation of the sandbox ends with the context, and
// the work goes on in the background.
func TestPushCredentialWait(t *testing.T) {
	te := newTestEnv(t)
	sb := startAgent(te, "claude", "app")
	if err := te.sec.Set(secrets.ScopeGlobal, "anthropic", []byte("sk-ant-REALREALREAL")); err != nil {
		t.Fatal(err)
	}
	e, xerr := te.mi.lookup(sb.Name)
	if xerr != nil {
		t.Fatal(xerr)
	}
	if err := lockEntry(bg, e); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(bg, 50*time.Millisecond)
	defer cancel()
	change := CredentialChange{Scope: secrets.ScopeGlobal, Name: "anthropic"}
	wantPush(t, te.m.PushCredential(ctx, change), sb.Name+":sandbox")
	// A sandbox that starts gets the credential from its start, so the
	// result does not ask for a restart.
	te.mi.setState(e, StateStarting, "")
	wantPush(t, te.m.PushCredential(ctx, change))
	te.mi.setState(e, StateRunning, "")
	unlockEntry(e)
	eventually(t, "the sandbox has the key", func() bool {
		return te.drv.guest(sb.ID).sessionEnv()["ANTHROPIC_API_KEY"] != ""
	})
}

// TestPushCredentialCustom checks a custom secret that the user makes,
// changes and removes while the sandbox runs: the gateway and the new
// sessions have it with no restart of the sandbox.
func TestPushCredentialCustom(t *testing.T) {
	store, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	te := newTestEnv(t, func(_ *testEnv, o *Options) { o.CustomSecrets = store })
	sb := startAgent(te, "claude", "app")
	own := startAgent(te, "claude", "own")
	runAgent(te, sb)
	put := func(scope string, env ...string) {
		t.Helper()
		if _, err := store.Put(credentials.Custom{Scope: scope, Name: "stripe", Hosts: []string{"api.stripe.com"}, Env: env, Prefix: "sk_test_"}); err != nil {
			t.Fatal(err)
		}
		if err := te.sec.Set(scope, "stripe", []byte("sk_test_REALREALREALREAL")); err != nil {
			t.Fatal(err)
		}
	}
	put(own.Name, "STRIPE_KEY")
	wantPush(t, te.m.PushCredential(bg, CredentialChange{Scope: own.Name, Name: "stripe", Custom: true}), own.Name+":none")

	put(secrets.ScopeGlobal, "STRIPE_KEY", "STRIPE_API_KEY")
	change := CredentialChange{Scope: secrets.ScopeGlobal, Name: "stripe", Custom: true}
	wantPush(t, te.m.PushCredential(bg, change), sb.Name+":agent")
	ph := customBindings(te.get(sb.Name))["stripe"]
	g := te.drv.guest(sb.ID)
	if env := g.sessionEnv(); ph == "" || env["STRIPE_KEY"] != ph || env["STRIPE_API_KEY"] != ph {
		t.Errorf("the variables %q and %q, want %q", env["STRIPE_KEY"], env["STRIPE_API_KEY"], ph)
	}
	eventually(t, "the gateway has the new binding", func() bool {
		te.gw.mu.Lock()
		gsb := te.gw.sbs[sb.ID]
		te.gw.mu.Unlock()
		return gsb != nil && customBindings(&Sandbox{Creds: gsb.CurrentCreds()})["stripe"] == ph
	})

	// Another variable: the old one goes away.
	put(secrets.ScopeGlobal, "STRIPE_API_KEY")
	change.OldVars = []string{"STRIPE_KEY", "STRIPE_API_KEY"}
	wantPush(t, te.m.PushCredential(bg, change), sb.Name+":agent")
	if env := g.sessionEnv(); env["STRIPE_KEY"] != "" || env["STRIPE_API_KEY"] != ph {
		t.Errorf("the variables %q and %q after the change", env["STRIPE_KEY"], env["STRIPE_API_KEY"])
	}

	// The removal.
	if _, err := store.Delete(secrets.ScopeGlobal, "stripe"); err != nil {
		t.Fatal(err)
	}
	change.OldVars = []string{"STRIPE_API_KEY"}
	wantPush(t, te.m.PushCredential(bg, change), sb.Name+":agent")
	if v, ok := g.sessionEnv()["STRIPE_API_KEY"]; ok {
		t.Errorf("STRIPE_API_KEY=%q after the removal", v)
	}
	if te.drv.guest(own.ID).sessionEnv()["STRIPE_KEY"] == "" {
		t.Error("the sandbox with its own secret lost its variable")
	}
}

// TestSetOperationSandboxes checks the sandboxes of a login operation.
func TestSetOperationSandboxes(t *testing.T) {
	te := newTestEnv(t)
	list := []CredentialSandbox{{Name: "claude-app", Restart: CredentialRestartAgent}}
	wantCode(t, te.m.SetOperationSandboxes("op-nosuch", list), CodeNotFound)
	op, err := te.m.RunHostOp(OpSecretLogin, "global/anthropic", func(_ context.Context, op *Operation) error {
		return te.m.SetOperationSandboxes(op.ID, list)
	})
	if err != nil {
		t.Fatal(err)
	}
	done := waitEnd(t, te, op.ID)
	list[0].Name = "changed"
	if len(done.Sandboxes) != 1 || done.Sandboxes[0].Name != "claude-app" {
		t.Errorf("sandboxes %+v", done.Sandboxes)
	}
	wantCode(t, te.m.SetOperationSandboxes(op.ID, list), CodeConflict)
}
