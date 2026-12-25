package sandbox

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// customBindings returns the placeholders of the custom bindings of a
// sandbox by name.
func customBindings(sb *Sandbox) map[string]string {
	out := map[string]string{}
	if sb.Creds == nil {
		return out
	}
	for _, b := range sb.Creds.Bindings {
		if b.Custom {
			out[b.Service] = b.Placeholder
		}
	}
	return out
}

// TestCustomSecretBindings checks the custom secrets in the sandbox
// manager: the bindings at create and at start, the guest variables, the
// bindings in the gateway, the state file, and the removal of the
// definitions of the sandbox scope with the sandbox.
func TestCustomSecretBindings(t *testing.T) {
	store, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	te := newTestEnv(t, func(_ *testEnv, o *Options) { o.CustomSecrets = store })
	const (
		stripeValue = "sk_test_REALREALREALREAL1234"
		ghValue     = "ghp_REALREALREALREALREALREAL"
		otherValue  = "other-REALREALREALREAL5678"
		jiraValue   = "jira-REALREALREALREAL9012"
	)
	set := func(scope, name, value string) {
		t.Helper()
		if err := te.sec.Set(scope, name, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	put := func(c credentials.Custom) {
		t.Helper()
		if _, err := store.Put(c); err != nil {
			t.Fatal(err)
		}
	}
	put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "stripe", Hosts: []string{"api.stripe.com"}, Env: []string{"STRIPE_API_KEY"}, Prefix: "sk_test_"})
	set(secrets.ScopeGlobal, "stripe", stripeValue)
	// A definition with no value gets a binding, but no guest variable.
	put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "novalue", Hosts: []string{"novalue.example.com"}, Prefix: credentials.DefaultCustomPrefix})
	// A custom variable wins over the variable of a built-in service.
	set(secrets.ScopeGlobal, "github", ghValue)
	put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: "other-git", Hosts: []string{"git.example.com"}, Env: []string{"GH_TOKEN"}, Prefix: credentials.DefaultCustomPrefix})
	set(secrets.ScopeGlobal, "other-git", otherValue)

	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "custom")})
	created := customBindings(sb)
	if !regexp.MustCompile(`^sk_test_[A-Za-z0-9]{32}$`).MatchString(created["stripe"]) {
		t.Fatalf("the stripe binding after create: %q", created["stripe"])
	}
	if !strings.HasPrefix(created["novalue"], credentials.DefaultCustomPrefix) || created["other-git"] == "" {
		t.Fatalf("custom bindings after create: %v", created)
	}

	start := func() map[string]string {
		t.Helper()
		te.mustOp(te.m.Start(context.Background(), sb.ID))
		env := te.drv.spec(sb.ID).Guest.Env
		// The helper session gives the sandbox to the gateway after the
		// start finishes, so the test waits for it.
		eventually(t, "the gateway has the custom bindings of the sandbox", func() bool {
			gsb := te.gw.sandbox(sb.ID)
			return gsb != nil && len(customBindings(&Sandbox{Creds: gsb.Creds})) == len(customBindings(te.get(sb.ID)))
		})
		te.mustOp(te.m.Stop(context.Background(), sb.ID, 0))
		return env
	}
	env := start()
	if env["STRIPE_API_KEY"] != created["stripe"] {
		t.Errorf("STRIPE_API_KEY in the guest: %q, want the placeholder of the binding", env["STRIPE_API_KEY"])
	}
	if _, ok := env["NOVALUE"]; ok {
		t.Error("the guest has the variable of a custom secret with no value")
	}
	if env["GH_TOKEN"] != created["other-git"] || env["GITHUB_TOKEN"] == "" || env["GITHUB_TOKEN"] == env["GH_TOKEN"] {
		t.Errorf("GH_TOKEN %q and GITHUB_TOKEN %q: want the custom placeholder in GH_TOKEN and the github placeholder in GITHUB_TOKEN", env["GH_TOKEN"], env["GITHUB_TOKEN"])
	}
	for k, v := range env {
		for _, real := range []string{stripeValue, ghValue, otherValue} {
			if strings.Contains(v, real) {
				t.Errorf("the guest variable %s has a real value", k)
			}
		}
	}

	// A definition of the sandbox scope after the create: the next start
	// adds its binding and keeps the other placeholders.
	put(credentials.Custom{Scope: sb.Name, Name: "jira", Hosts: []string{"jira.example.com:8443"}, Env: []string{"JIRA_TOKEN"}, Prefix: credentials.DefaultCustomPrefix})
	set(sb.Name, "jira", jiraValue)
	env = start()
	now := customBindings(te.get(sb.ID))
	if now["jira"] == "" || env["JIRA_TOKEN"] != now["jira"] {
		t.Fatalf("JIRA_TOKEN %q, binding %q", env["JIRA_TOKEN"], now["jira"])
	}
	for name, p := range created {
		if now[name] != p {
			t.Errorf("the start changed the placeholder of %s", name)
		}
	}
	// The state file has the new binding.
	st, _, err := readState(te.paths.SandboxDataDir(sb.ID), sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	if customBindings(st)["jira"] != now["jira"] {
		t.Error("the state file does not have the binding of the sandbox scope")
	}
	// A new start with no new definition changes nothing.
	if again := start(); again["JIRA_TOKEN"] != env["JIRA_TOKEN"] || again["STRIPE_API_KEY"] != env["STRIPE_API_KEY"] {
		t.Error("the placeholders changed at the next start")
	}

	// A new manager keeps the bindings, and it gets the same store.
	te.m.Close()
	o := te.options()
	o.CustomSecrets = store
	te.open(o)
	if again := start(); again["JIRA_TOKEN"] != env["JIRA_TOKEN"] {
		t.Error("the placeholder of the sandbox scope changed after a restart of the manager")
	}

	// Remove deletes the definitions and the values of the sandbox scope,
	// and keeps the global ones.
	te.mustOp(te.m.Remove(context.Background(), sb.ID, false))
	if _, ok := store.Get(sb.Name, "jira"); ok {
		t.Error("the definition of the sandbox scope is still there after rm")
	}
	if _, err := te.sec.Get(sb.Name, "jira"); err == nil {
		t.Error("the value of the sandbox scope is still there after rm")
	}
	if _, ok := store.Get(secrets.ScopeGlobal, "stripe"); !ok {
		t.Error("rm removed a global definition")
	}
}

// TestCustomSecretsNoStore checks that a manager with no store of custom
// secrets makes and starts sandboxes as before.
func TestCustomSecretsNoStore(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "nostore"), Start: true})
	if n := len(customBindings(te.get(sb.ID))); n != 0 {
		t.Errorf("%d custom bindings with no store", n)
	}
	te.mustOp(te.m.Remove(context.Background(), sb.ID, true))
}

// TestReuseNoCredentials checks a create with no credentials for a workspace
// whose sandbox has credentials: it must not give that sandbox.
func TestReuseNoCredentials(t *testing.T) {
	te := newTestEnv(t)
	ws, clean := workspaceDir(t, "with"), workspaceDir(t, "without")
	te.create(CreateRequest{Agent: "claude", Workspace: ws})
	_, err := te.m.Create(context.Background(), CreateRequest{Agent: "claude", Workspace: ws, NoCredentials: true})
	if e := wantCode(t, err, CodeConflict); !strings.Contains(e.Message, "exists with credentials") {
		t.Errorf("message %q", e.Message)
	}
	// A sandbox with no credentials is fine for the two requests.
	sb := te.create(CreateRequest{Agent: "claude", Workspace: clean, NoCredentials: true})
	for _, none := range []bool{true, false} {
		if again := te.create(CreateRequest{Agent: "claude", Workspace: clean, NoCredentials: none}); again.ID != sb.ID || !again.NoCredentials {
			t.Errorf("no credentials %v: got %s, NoCredentials %v", none, again.ID, again.NoCredentials)
		}
	}
}

// TestCreateNoCredentials checks a sandbox with no credentials, as the
// builder sandboxes of template build: no start gives it a binding for a
// service of its agent or for a custom secret.
func TestCreateNoCredentials(t *testing.T) {
	store, err := credentials.OpenCustomStore("")
	if err != nil {
		t.Fatal(err)
	}
	te := newTestEnv(t, func(_ *testEnv, o *Options) { o.CustomSecrets = store })
	put := func(name, env string) {
		t.Helper()
		if _, err := store.Put(credentials.Custom{Scope: secrets.ScopeGlobal, Name: name, Hosts: []string{name + ".example.com"}, Env: []string{env}, Prefix: credentials.DefaultCustomPrefix}); err != nil {
			t.Fatal(err)
		}
		if err := te.sec.Set(secrets.ScopeGlobal, name, []byte("REALREALREALREAL1234")); err != nil {
			t.Fatal(err)
		}
	}
	if err := te.sec.Set(secrets.ScopeGlobal, "github", []byte("ghp_REALREALREALREALREALREAL")); err != nil {
		t.Fatal(err)
	}
	put("jira", "JIRA_TOKEN")

	sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, "nocreds"), NoCredentials: true})
	check := func(when string) {
		t.Helper()
		te.mustOp(te.m.Start(context.Background(), sb.ID))
		if got := te.get(sb.ID); !got.NoCredentials || (got.Creds != nil && len(got.Creds.Bindings) != 0) {
			t.Errorf("%s: NoCredentials %v, credentials %+v", when, got.NoCredentials, got.Creds)
		}
		env := te.drv.spec(sb.ID).Guest.Env
		for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN", "JIRA_TOKEN", "STRIPE_API_KEY"} {
			if v, ok := env[name]; ok {
				t.Errorf("%s: the guest has %s=%s", when, name, v)
			}
		}
		te.mustOp(te.m.Stop(context.Background(), sb.ID, 0))
	}
	check("the first start")
	put("stripe", "STRIPE_API_KEY")
	check("a start after a new custom secret")
	te.m.Close()
	o := te.options()
	o.CustomSecrets = store
	te.open(o)
	check("a start after a restart of the manager")
	te.mustOp(te.m.Remove(context.Background(), sb.ID, true))
}
