package sandbox

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/gateway"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

// setGoogleLogin puts an OAuth login of the google service into the scope.
func setGoogleLogin(t *testing.T, store secrets.Store, scope string) {
	t.Helper()
	raw, err := oauth.Token{Provider: "google", AccessToken: "ya29.REALREALREALREAL", RefreshToken: "1//REALREALREAL",
		ExpiresAt: time.Now().Add(time.Hour).UTC(), Origin: oauth.OriginSandbox}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(scope, "google", raw); err != nil {
		t.Fatal(err)
	}
}

func isKeyOnlyWarning(w string) bool {
	return strings.HasPrefix(w, "The google secret is an OAuth login.")
}

// googleKeyOnly returns the KeyOnly field of the google binding.
func googleKeyOnly(t *testing.T, sb *credentials.Sandbox) bool {
	t.Helper()
	i := slices.IndexFunc(sb.Bindings, func(b credentials.Binding) bool { return b.Service == "google" })
	if i < 0 {
		t.Fatalf("no google binding: %+v", sb.Bindings)
	}
	return sb.Bindings[i].KeyOnly
}

// TestKeyOnlyCreate checks that a sandbox of an agent with its own Google
// login takes only an API key of the google service, and that the create
// tells the user about an OAuth login that the agent cannot use.
func TestKeyOnlyCreate(t *testing.T) {
	te := newTestEnv(t)
	tpl := "oci-layout:" + te.layout + ":shell"

	sb := te.create(CreateRequest{Agent: "antigravity", Name: "agy1", Template: tpl})
	if !googleKeyOnly(t, sb.Creds) {
		t.Error("the google binding of antigravity takes an OAuth login")
	}
	if slices.ContainsFunc(sb.Warnings, isKeyOnlyWarning) {
		t.Errorf("no secret: warnings %q", sb.Warnings)
	}

	setGoogleLogin(t, te.sec, secrets.ScopeGlobal)
	sb = te.create(CreateRequest{Agent: "antigravity", Name: "agy2", Template: tpl})
	i := slices.IndexFunc(sb.Warnings, isKeyOnlyWarning)
	if i < 0 || !strings.Contains(sb.Warnings[i], "sandpit secret set google --sandbox agy2") || !strings.Contains(sb.Warnings[i], "The antigravity agent") {
		t.Errorf("OAuth login: warnings %q", sb.Warnings)
	}
	// The agent of the login has no such limit.
	sb = te.create(CreateRequest{Agent: "gemini", Name: "gem1", Template: tpl})
	if googleKeyOnly(t, sb.Creds) || slices.ContainsFunc(sb.Warnings, isKeyOnlyWarning) {
		t.Errorf("gemini: warnings %q, bindings %+v", sb.Warnings, sb.Creds.Bindings)
	}

	// The user opens the login page of the agent itself, so it is not a
	// login URL of the google service.
	services := func(name string) []string {
		rt := &runtime{gsb: &gateway.Sandbox{Creds: te.get(name).Creds}}
		return rt.loginServices()
	}
	if got := services("agy2"); !slices.Equal(got, []string{"github"}) {
		t.Errorf("login services of antigravity: %q", got)
	}
	if got := services("gem1"); !slices.Equal(got, []string{"google", "github"}) {
		t.Errorf("login services of gemini: %q", got)
	}
}

// TestKeyOnlyWarnings checks the warning for each kind of secret.
func TestKeyOnlyWarnings(t *testing.T) {
	ag, _ := agents.Lookup("antigravity")
	if w := keyOnlyWarnings(nil, "box", ag); w != nil {
		t.Errorf("nil store: %q", w)
	}
	store := secrets.NewMemory()
	if w := keyOnlyWarnings(store, "box", ag); w != nil {
		t.Errorf("no secret: %q", w)
	}
	setGoogleLogin(t, store, "other")
	if w := keyOnlyWarnings(store, "box", ag); w != nil {
		t.Errorf("login of another sandbox: %q", w)
	}
	setGoogleLogin(t, store, secrets.ScopeGlobal)
	if w := keyOnlyWarnings(store, "box", ag); len(w) != 1 || !isKeyOnlyWarning(w[0]) || strings.Contains(w[0], "REAL") {
		t.Errorf("OAuth login: %q", w)
	}
	// An API key of the sandbox wins over the global login.
	if err := store.Set("box", "google", []byte("AIzaREALREALREALREAL")); err != nil {
		t.Fatal(err)
	}
	if w := keyOnlyWarnings(store, "box", ag); w != nil {
		t.Errorf("API key: %q", w)
	}
	gemini, _ := agents.Lookup("gemini")
	if w := keyOnlyWarnings(store, "other", gemini); w != nil {
		t.Errorf("an agent with no key-only service: %q", w)
	}
}

// TestKeyOnlyStart checks that a sandbox whose state has no key-only field
// gets it at its next start, that the state file has it, and that the
// placeholders stay.
func TestKeyOnlyStart(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "antigravity", Name: "agy", Template: "oci-layout:" + te.layout + ":shell"})
	before := slices.Clone(te.get(sb.ID).Creds.Bindings)
	te.mi.mu.Lock()
	e := te.mi.byName["agy"]
	creds := &credentials.Sandbox{Name: e.sb.Creds.Name, Bindings: slices.Clone(e.sb.Creds.Bindings)}
	creds.SetKeyOnly(nil)
	e.sb.Creds = creds
	te.mi.mu.Unlock()
	if err := te.mi.save(e); err != nil {
		t.Fatal(err)
	}
	te.reopen()
	if googleKeyOnly(t, te.get(sb.ID).Creds) {
		t.Fatal("the state of the test has the field")
	}
	te.mustOp(te.m.Start(bg, sb.ID))
	te.mustOp(te.m.Stop(bg, sb.ID, 0))
	te.reopen()
	got := te.get(sb.ID).Creds
	if !googleKeyOnly(t, got) {
		t.Error("the start did not set the key-only field, or did not save it")
	}
	if !slices.EqualFunc(got.Bindings, before, func(a, b credentials.Binding) bool {
		return a.Service == b.Service && a.Placeholder == b.Placeholder
	}) {
		t.Error("the start changed the bindings")
	}
}
