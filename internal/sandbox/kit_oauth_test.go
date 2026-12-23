package sandbox

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/oauth"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

const (
	// kitOAAccess and kitOARefresh are the real tokens of the test kit
	// login.
	kitOAAccess  = "kit-REAL-access-0123456789abcdef"
	kitOARefresh = "kit-REAL-refresh-0123456789abcdef"
	// kitOAFile is the credential file of the test kit, in the home
	// folder.
	kitOAFile = ".acme/credentials.json"
)

// oauthCred returns a runtime credential with the oauth form for the
// service. A token endpoint lets a login in the sandbox give it a value.
func oauthCred(service string, tokenEndpoint bool, apiKey *spec.APIKey) spec.Credential {
	o := &spec.OAuth{
		ResourceHosts: []string{"api.example.com"},
		CredentialFile: &spec.CredentialFile{Path: "~/" + kitOAFile, Structure: map[string]any{
			"token": "{{.AccessToken}}", "refresh": "{{.RefreshToken}}", "expiresAt": "{{.ExpiresAt}}",
		}},
	}
	if tokenEndpoint {
		o.TokenEndpoint = &spec.TokenEndpoint{Host: "auth.example.com", Path: "/oauth/token"}
	}
	return spec.Credential{Service: service, Phase: spec.Phases{"runtime"}, APIKey: apiKey, OAuth: o}
}

// setKitOAuthRecord puts an OAuth record of a kit login into the scope.
func setKitOAuthRecord(te *testEnv, scope, service string) {
	te.t.Helper()
	raw, err := oauth.Token{Provider: oauth.KitProviderName, AccessToken: kitOAAccess, RefreshToken: kitOARefresh,
		ExpiresAt: time.Now().Add(time.Hour).UTC(), Origin: oauth.OriginSandbox}.Encode()
	if err != nil {
		te.t.Fatal(err)
	}
	if err := te.sec.Set(scope, service, raw); err != nil {
		te.t.Fatal(err)
	}
}

// kitHasWarning tells if a warning has s in it.
func kitHasWarning(warnings []string, s string) bool {
	return slices.ContainsFunc(warnings, func(w string) bool { return strings.Contains(w, s) })
}

// kitFileAt returns the kit file of the guest config with the path p.
func kitFileAt(kc *guestproto.KitConfig, p string) (guestproto.KitFile, bool) {
	if kc == nil {
		return guestproto.KitFile{}, false
	}
	i := slices.IndexFunc(kc.Files, func(f guestproto.KitFile) bool { return f.Path == p })
	if i < 0 {
		return guestproto.KitFile{}, false
	}
	return kc.Files[i], true
}

// TestKitOAuthStart checks an optional credential with the oauth form
// through its create, a start with no login, a start with a login and a
// daemon restart.
func TestKitOAuthStart(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, credCap(t, true, oauthCred("acme-oauth", true, nil)))
	grantKit(te, ref)

	// The create works with no record, and tells how to log in.
	sb := te.create(CreateRequest{Agent: "shell", Name: "oauthbox", Kits: []kits.RefArgs{{Ref: ref}}})
	if !kitHasWarning(sb.Warnings, "acme-oauth has no secret. It is optional, so the kits start without it. To use it, log in from the sandbox.") {
		t.Errorf("create warnings %q", sb.Warnings)
	}
	if kitHasWarning(sb.Warnings, "sandpit secret") {
		t.Errorf("a create warning tells a command for a kit service with no built-in login: %q", sb.Warnings)
	}

	// A start with no record wires the credential, so that the proxy owns
	// the token endpoint. The guest gets no variable and no file.
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "oauthbox"))
	gsb := te.gw.sandbox(sb.ID)
	if gsb == nil || gsb.Creds == nil || !gsb.Creds.KitActive("acme-oauth") {
		t.Fatal("the oauth credential is not active with no record")
	}
	kp, ok := gsb.Creds.KitOAuthEndpoint("auth.example.com:443", "/oauth/token")
	if !ok || kp == nil || kp.Service != "acme-oauth" {
		t.Fatalf("the proxy does not own the token endpoint: %+v, %v", kp, ok)
	}
	if kp.AccessSentinel == "" || kp.RefreshSentinel == "" {
		t.Fatalf("sentinels %q %q", kp.AccessSentinel, kp.RefreshSentinel)
	}
	e := kitEntry(te, "oauthbox")
	_, home, _, _ := te.mi.agentIdentity(e.sb)
	want := path.Join(home, kitOAFile)
	kc := te.drv.spec(sb.ID).Guest.Kit
	if _, ok := kitFileAt(kc, want); ok {
		t.Error("the guest has a credential file with no record")
	}
	if kc != nil && len(kc.RuntimeEnv) != 0 {
		t.Errorf("runtime env %q", kc.RuntimeEnv)
	}
	if !kitHasWarning(te.get("oauthbox").Warnings, "To use it, log in from the sandbox.") {
		t.Errorf("start warnings %q", te.get("oauthbox").Warnings)
	}
	te.mustOp(te.m.Stop(bg, "oauthbox", time.Second))
	if gsb.Creds.KitActive("acme-oauth") {
		t.Error("the binding is active after the stop")
	}

	// A start with the record of a login writes the credential file with
	// the sentinels, and no real token goes to the guest.
	setKitOAuthRecord(te, "oauthbox", "acme-oauth")
	te.mustOp(te.m.Start(bg, "oauthbox"))
	gsb = te.gw.sandbox(sb.ID)
	if !gsb.Creds.KitActive("acme-oauth") {
		t.Error("the oauth credential is not active with a record")
	}
	kc = te.drv.spec(sb.ID).Guest.Kit
	f, ok := kitFileAt(kc, want)
	if !ok {
		t.Fatalf("no credential file at %s in %+v", want, kc)
	}
	if f.Mode != 0o600 || !f.Overwrite {
		t.Errorf("credential file mode %o, overwrite %v", f.Mode, f.Overwrite)
	}
	var got map[string]any
	if err := json.Unmarshal(f.Content, &got); err != nil {
		t.Fatalf("the credential file is not JSON: %v", err)
	}
	if got["token"] != kp.AccessSentinel || got["refresh"] != kp.RefreshSentinel {
		t.Errorf("the credential file does not have the sentinels: %v", got)
	}
	if _, ok := got["expiresAt"]; !ok {
		t.Error("the credential file has no expiry")
	}
	if len(kc.RuntimeEnv) != 0 {
		t.Errorf("runtime env with a record %q", kc.RuntimeEnv)
	}
	raw, _ := json.Marshal(te.drv.spec(sb.ID))
	for _, v := range []string{kitOAAccess, kitOARefresh} {
		if strings.Contains(string(raw), v) {
			t.Error("the backend spec has a real token")
		}
	}
	if kitHasWarning(te.get("oauthbox").Warnings, "acme-oauth") {
		t.Errorf("warnings with a record %q", te.get("oauthbox").Warnings)
	}

	// A new daemon makes the binding active again.
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	o := te.options()
	withKitGrants(te, &o)
	te.open(o)
	eventually(t, "the recovered sandbox runs", func() bool { return te.get("oauthbox").State == StateRunning })
	eventually(t, "the recovered binding is active", func() bool {
		c := kitCreds(te, "oauthbox")
		return c != nil && c.KitActive("acme-oauth")
	})
	te.mustOp(te.m.Stop(bg, "oauthbox", time.Second))

	// With no record, a new daemon keeps the binding of a login active.
	if err := te.sec.Delete("oauthbox", "acme-oauth"); err != nil {
		t.Fatal(err)
	}
	te.mustOp(te.m.Start(bg, "oauthbox"))
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	o = te.options()
	withKitGrants(te, &o)
	te.open(o)
	eventually(t, "the recovered sandbox runs", func() bool { return te.get("oauthbox").State == StateRunning })
	eventually(t, "the recovered login binding is active", func() bool {
		c := kitCreds(te, "oauthbox")
		return c != nil && c.KitActive("acme-oauth")
	})
	te.mustOp(te.m.Stop(bg, "oauthbox", time.Second))
}

// TestKitOAuthRequired checks a required credential with the oauth form
// and no value.
func TestKitOAuthRequired(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	tests := []struct {
		name    string
		service string
		login   bool
		hint    string
	}{
		{"oauthlogin", "acme-oauth", true, "Sandpit gets it only from a login in the sandbox, so use kits that make it optional."},
		{"oauthnone", "acme-oauth", false, "Sandpit cannot get a value for it, so use kits that make it optional."},
		{"oauthbuiltin", "anthropic", true, "To log in on the host then start the sandbox again, run: sandpit secret login anthropic"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref := writeRuntimeKitLayout(t, nil, credCap(t, false, oauthCred(tt.service, tt.login, nil)))
			grantKit(te, ref)
			sb := te.create(CreateRequest{Agent: "shell", Name: tt.name, Kits: []kits.RefArgs{{Ref: ref}}})
			if !kitHasWarning(sb.Warnings, tt.service+" has no secret. The sandbox cannot start without it.") {
				t.Errorf("create warnings %q", sb.Warnings)
			}
			te.setKitGuest(sb.ID, nil)
			op, err := te.m.Start(bg, tt.name)
			xerr := te.wantOpFailed(op, err, CodeConflict, ReasonKitCredentialMissing)
			if !strings.Contains(xerr.Message, tt.service) || !strings.Contains(xerr.Hint, tt.hint) {
				t.Errorf("start with no value: %+v", xerr)
			}
		})
	}
}

// TestKitOAuthTextValue checks a credential with the apiKey and the oauth
// form and a text value: the guest gets the variable of the apiKey form,
// and no credential file.
func TestKitOAuthTextValue(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, credNetCap(t), credCap(t, false, oauthCred("acme-both", true, &spec.APIKey{
		Name: "ACME_KEY", Inject: []spec.Inject{{Domain: "up.example.com", Header: "X-Key"}},
	})))
	grantKit(te, ref)
	if err := te.sec.Set(secrets.ScopeGlobal, "acme-both", []byte(realKitRun)); err != nil {
		t.Fatal(err)
	}
	sb := te.create(CreateRequest{Agent: "shell", Name: "bothbox", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "bothbox"))
	ph, ok := kitCreds(te, "bothbox").KitPlaceholder("acme-both")
	kc := te.drv.spec(sb.ID).Guest.Kit
	if !ok || kc == nil || kc.RuntimeEnv["ACME_KEY"] != ph {
		t.Fatalf("runtime env %+v", kc)
	}
	for _, f := range kc.Files {
		if strings.HasSuffix(f.Path, kitOAFile) {
			t.Error("the guest has a credential file with a text value")
		}
	}
}

// TestKitOAuthBadCredentialFile checks that a credential file that
// Sandpit cannot write stops the create.
func TestKitOAuthBadCredentialFile(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	c := oauthCred("acme-oauth", true, nil)
	c.OAuth.CredentialFile.Structure = map[string]any{"token": "{{.NotAField}}"}
	ref := writeRuntimeKitLayout(t, nil, credCap(t, true, c))
	grantKit(te, ref)
	op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Name: "badfile", Kits: []kits.RefArgs{{Ref: ref}}})
	xerr := te.wantOpFailed(op, err, CodeConflict, ReasonKitInvalid)
	if !strings.Contains(xerr.Message, "credential file") || strings.Contains(xerr.Message, "NotAField") {
		t.Errorf("create with a bad credential file: %+v", xerr)
	}
}

// TestKitOAuthBadRecord checks that a record that Sandpit cannot write as
// the credential file gives a warning, and the start works with no file.
func TestKitOAuthBadRecord(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, credCap(t, true, oauthCred("acme-oauth", true, nil)))
	grantKit(te, ref)
	// The record has the marker, but no access token.
	if err := te.sec.Set(secrets.ScopeGlobal, "acme-oauth", []byte(`{"sandpit_oauth":1,"provider":"kit","refresh_token":"`+kitOARefresh+`"}`)); err != nil {
		t.Fatal(err)
	}
	sb := te.create(CreateRequest{Agent: "shell", Name: "badrec", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setKitGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "badrec"))
	w := te.get("badrec").Warnings
	if !kitHasWarning(w, "acme-oauth has an OAuth record that Sandpit cannot write as the credential file of the kit.") {
		t.Errorf("warnings %q", w)
	}
	if kc := te.drv.spec(sb.ID).Guest.Kit; kc != nil {
		for _, f := range kc.Files {
			if strings.HasSuffix(f.Path, kitOAFile) {
				t.Error("the guest has a credential file from a bad record")
			}
		}
	}
	raw, _ := json.Marshal(te.drv.spec(sb.ID))
	if strings.Contains(string(raw), kitOARefresh) {
		t.Error("the backend spec has a real token")
	}
	for _, s := range w {
		if strings.Contains(s, kitOARefresh) {
			t.Error("a warning has a real token")
		}
	}
}

// TestKitCredHome checks the home folder of the kit credential files.
func TestKitCredHome(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	te.create(CreateRequest{Agent: "shell", Name: "homebox"})
	e := kitEntry(te, "homebox")
	_, agentHome, _, _ := te.mi.agentIdentity(e.sb)
	if agentHome == "" {
		t.Fatal("the agent has no home folder")
	}
	tests := []struct {
		imageUser bool
		user      string
		want      string
	}{
		{false, "", agentHome},
		{true, "", "/root"},
		{true, "root", "/root"},
		{true, "0:0", "/root"},
		{true, "node", "/home/node"},
		{true, "node:staff", "/home/node"},
		{true, "1000", ""},
		{true, "1000:1000", ""},
		{true, "../etc", ""},
		{true, "Node", ""},
	}
	for _, tt := range tests {
		kr := &kitRun{m: te.mi, e: e, sb: e.sb, tr: &kits.Translation{Config: guestproto.KitConfig{ImageUser: tt.imageUser, User: tt.user}}}
		if got := te.mi.kitCredHome(kr); got != tt.want {
			t.Errorf("kitCredHome(%v, %q) = %q, want %q", tt.imageUser, tt.user, got, tt.want)
		}
	}
}

// TestKitPutFile checks that a kit file replaces the file with the same
// path.
func TestKitPutFile(t *testing.T) {
	var files []guestproto.KitFile
	files = kitPutFile(files, guestproto.KitFile{Path: "/a", Content: []byte("1")})
	files = kitPutFile(files, guestproto.KitFile{Path: "/b", Content: []byte("2")})
	files = kitPutFile(files, guestproto.KitFile{Path: "/a", Content: []byte("3"), Overwrite: true})
	if len(files) != 2 || string(files[0].Content) != "3" || !files[0].Overwrite || string(files[1].Content) != "2" {
		t.Errorf("files %+v", files)
	}
}
