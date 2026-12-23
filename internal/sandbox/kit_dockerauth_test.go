package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

const (
	kitDockerUser = "ghcr-REAL-user"
	kitDockerPass = "ghcr-REAL-password-0123"
)

// dockerAuthCap returns a docker-auth@1 request for the registries.
func dockerAuthCap(t *testing.T, optional bool, registries ...string) spec.Capability {
	t.Helper()
	c, err := spec.CapabilityWithConfig(kitCap(t, "docker-auth@1", optional), spec.DockerAuth{Registries: registries})
	if err != nil {
		t.Fatal(err)
	}
	return *c
}

// fakeKeychain gives the logins of a map, by registry (RegistryStr).
type fakeKeychain map[string]authn.AuthConfig

func (k fakeKeychain) Resolve(r authn.Resource) (authn.Authenticator, error) {
	if c, ok := k[r.RegistryStr()]; ok {
		return authn.FromConfig(c), nil
	}
	return authn.Anonymous, nil
}

// withDockerKeychain replaces kitDockerKeychain for the test.
func withDockerKeychain(t *testing.T, k authn.Keychain) {
	t.Helper()
	old := kitDockerKeychain
	kitDockerKeychain = k
	t.Cleanup(func() { kitDockerKeychain = old })
}

// writeDockerConfig writes a Docker configuration file with the logins,
// by registry.
func writeDockerConfig(t *testing.T, logins map[string][2]string) string {
	t.Helper()
	auths := map[string]any{}
	for reg, l := range logins {
		auths[reg] = map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(l[0] + ":" + l[1]))}
	}
	b, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// startDockerAuthBox makes and starts a sandbox whose guest can write the
// Docker configuration.
func startDockerAuthBox(te *testEnv, name, ref string, opts *KitOptions) (*Sandbox, *guestproto.KitConfig) {
	te.t.Helper()
	sb := te.create(CreateRequest{Agent: "shell", Name: name, Kits: []kits.RefArgs{{Ref: ref}}, KitOptions: opts})
	g := te.setKitGuest(sb.ID, nil)
	g.mu.Lock()
	g.features = append(g.features, guestproto.FeatureKitDockerAuth)
	g.mu.Unlock()
	te.mustOp(te.m.Start(bg, name))
	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil {
		te.t.Fatal("the guest config has no kit part")
	}
	return te.get(name), kc
}

// TestKitDockerAuthStart checks a start with docker-auth@1: the guest gets
// placeholder logins and DOCKER_CONFIG, the gateway gets the real logins,
// the daemon keeps the placeholders, and a stop withdraws them.
func TestKitDockerAuthStart(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	withDockerKeychain(t, fakeKeychain{})
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false),
		dockerAuthCap(t, false, "ghcr.io"), dockerAuthCap(t, true, "quay.io"),
		lifecycleCap(t, spec.Lifecycle{
			Install: []spec.InstallHook{{Command: spec.CommandLine{"/bin/true"}, Env: []string{kitDockerConfigEnv}}},
			Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/true"}}},
		}))
	grantKit(te, ref)
	cfg := writeDockerConfig(t, map[string][2]string{"https://ghcr.io/": {kitDockerUser, kitDockerPass}})
	sb, kc := startDockerAuthBox(te, "dauth", ref, &KitOptions{DockerAuthConfig: cfg})

	if strings.Contains(string(kc.DockerAuth), kitDockerPass) || strings.Contains(string(kc.DockerAuth), kitDockerUser) {
		t.Fatal("the guest config has a real login")
	}
	guest, err := credentials.ParseDockerConfig(kc.DockerAuth)
	if err != nil {
		t.Fatal(err)
	}
	ph := guest["ghcr.io"]
	if !strings.HasPrefix(ph.Username, credentials.DockerPlaceholderPrefix) || !strings.HasPrefix(ph.Password, credentials.DockerPlaceholderPrefix) {
		t.Fatalf("the guest login is not a placeholder")
	}
	if _, ok := guest["quay.io"]; ok {
		t.Fatal("an optional registry with no login has a placeholder")
	}
	if kc.RuntimeEnv[kitDockerConfigEnv] != guestproto.KitDockerConfigDir ||
		!slices.Contains(kc.Install[0].Env, kitDockerConfigEnv+"="+guestproto.KitDockerConfigDir) ||
		slices.ContainsFunc(kc.Startup[0].Env, func(s string) bool { return strings.HasPrefix(s, kitDockerConfigEnv+"=") }) {
		t.Fatalf("env %v %q %q", kc.RuntimeEnv, kc.Install[0].Env, kc.Startup[0].Env)
	}

	d := credentials.DockerAuthFor(sb.ID)
	if d == nil || !slices.Equal(d.Registries(), []string{"ghcr.io"}) || d.Placeholders()["ghcr.io"] != credentials.DockerPlaceholder(ph) {
		t.Fatal("the gateway state does not match the guest config")
	}
	file := filepath.Join(te.mi.paths.SandboxDataDir(sb.ID), kitDockerAuthFile)
	fi, err := os.Stat(file)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the placeholder file: %v %v", fi, err)
	}
	b, _ := os.ReadFile(file)
	if strings.Contains(string(b), kitDockerPass) {
		t.Fatal("the placeholder file has a real login")
	}

	// A restart of the sandbox makes new placeholders.
	te.mustOp(te.m.Stop(bg, "dauth", time.Second))
	if credentials.DockerAuthFor(sb.ID) != nil {
		t.Fatal("the placeholders work after the stop")
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the placeholder file stays after the stop: %v", err)
	}
	if d.Intercepts("ghcr.io", 443) {
		t.Fatal("the old state intercepts after the stop")
	}
	te.mustOp(te.m.Start(bg, "dauth"))
	d2 := credentials.DockerAuthFor(sb.ID)
	if d2 == nil || d2.Placeholders()["ghcr.io"] == d.Placeholders()["ghcr.io"] {
		t.Fatal("a new start kept the placeholders of the old run")
	}

	// A new daemon keeps the placeholders of the run.
	keep := d2.Placeholders()
	te.reopen()
	eventually(t, "the docker-auth state of the new daemon", func() bool {
		d3 := credentials.DockerAuthFor(sb.ID)
		return d3 != nil && d3 != d2 && d3.Placeholders()["ghcr.io"] == keep["ghcr.io"]
	})
	te.mustOp(te.m.Remove(bg, "dauth", true))
	if credentials.DockerAuthFor(sb.ID) != nil {
		t.Fatal("the placeholders work after the removal")
	}
}

// TestKitDockerAuthMissing checks a registry with no login: a required
// entry fails at the create, with no value of the host in the error.
func TestKitDockerAuthMissing(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	withDockerKeychain(t, fakeKeychain{})
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false), dockerAuthCap(t, false, "ghcr.io", "registry-1.docker.io"))
	grantKit(te, ref)

	// The keychain of the daemon user has no login.
	e := te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "nologin", Kits: []kits.RefArgs{{Ref: ref}}})),
		CodeConflict, ReasonKitCredentialMissing)
	if !strings.Contains(e.Message, "docker.io") || !strings.Contains(e.Message, "ghcr.io") || !strings.Contains(e.Hint, "docker login") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}

	// A configuration file with one login.
	cfg := writeDockerConfig(t, map[string][2]string{"ghcr.io": {kitDockerUser, kitDockerPass}})
	e = te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "nohub", Kits: []kits.RefArgs{{Ref: ref}},
		KitOptions: &KitOptions{DockerAuthConfig: cfg}})), CodeConflict, ReasonKitCredentialMissing)
	if !strings.Contains(e.Message, "docker.io") || strings.Contains(e.Message, "ghcr.io") || strings.Contains(e.Message, cfg) {
		t.Errorf("error %q", e.Message)
	}

	// A file that is not valid, or that is not there.
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte(`{"auths":{"ghcr.io":{"auth":"`+kitDockerPass+`"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{bad, filepath.Join(t.TempDir(), "none.json"), t.TempDir()} {
		e = te.wantFailed(opOf(te.m.Create(bg, CreateRequest{Agent: "shell", Name: "badfile", Kits: []kits.RefArgs{{Ref: ref}},
			KitOptions: &KitOptions{DockerAuthConfig: p}})), CodeInvalid, ReasonKitCredentialMissing)
		if strings.Contains(e.Message, p) || strings.Contains(e.Message, kitDockerPass) {
			t.Errorf("error %q has a value of the host", e.Message)
		}
	}
}

// TestKitDockerAuthKeychain checks the logins of the daemon user.
func TestKitDockerAuthKeychain(t *testing.T) {
	withDockerKeychain(t, fakeKeychain{
		"ghcr.io":         {Username: kitDockerUser, Password: kitDockerPass},
		"index.docker.io": {Auth: base64.StdEncoding.EncodeToString([]byte("hub:hubpass"))},
		"quay.io":         {IdentityToken: "an-identity-token"},
		"gcr.io":          {RegistryToken: "a-registry-token"},
	})
	ctx := context.Background()
	if l, ok := kitDockerKeychainLogin(ctx, "ghcr.io"); !ok || l.Username != kitDockerUser || l.Password != kitDockerPass {
		t.Error("the login of ghcr.io")
	}
	if l, ok := kitDockerKeychainLogin(ctx, "docker.io"); !ok || l.Username != "hub" || l.Password != "hubpass" {
		t.Error("the login of Docker Hub")
	}
	for _, reg := range []string{"quay.io", "gcr.io", "example.com", "Not A Name"} {
		if _, ok := kitDockerKeychainLogin(ctx, reg); ok {
			t.Errorf("%s has a login", reg)
		}
	}

	tr := &kits.Translation{DockerAuth: []string{"docker.io", "ghcr.io", "quay.io", "registry-1.docker.io"}}
	logins, err := kitDockerLogins(ctx, "box", nil, nil, tr)
	if err != nil {
		t.Fatal(err)
	}
	if len(logins) != 2 || logins["docker.io"].Username != "hub" || logins["ghcr.io"].Username != kitDockerUser {
		t.Fatalf("logins of %d registries", len(logins))
	}
	if got := kitDockerSkipped(tr.DockerAuth, logins); !slices.Equal(got, []string{"quay.io"}) {
		t.Errorf("skipped %v", got)
	}
}

func TestReadKitDockerConfig(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, make([]byte, credentials.MaxDockerConfig+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readKitDockerConfig(big); err == nil {
		t.Error("a large file was read")
	}
	if _, err := readKitDockerConfig(dir); err == nil || strings.Contains(err.Error(), dir) {
		t.Errorf("a folder: %v", err)
	}
	ok := filepath.Join(dir, "ok.json")
	if err := os.WriteFile(ok, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := readKitDockerConfig(ok); err != nil || string(b) != "{}" {
		t.Errorf("a good file: %q %v", b, err)
	}
}

func TestKitDockerAuthFile(t *testing.T) {
	m := &manager{paths: newTestEnv(t).paths}
	const id = "sb-dockerauth-file"
	if _, ok := m.readKitDockerAuth(id); ok {
		t.Fatal("a file before the write")
	}
	d, err := credentials.NewDockerAuth(map[string]credentials.DockerLogin{"ghcr.io": {Username: "u", Password: "p"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.writeKitDockerAuth(id, d.Placeholders()); err != nil {
		t.Fatal(err)
	}
	got, ok := m.readKitDockerAuth(id)
	if !ok || got["ghcr.io"] != d.Placeholders()["ghcr.io"] {
		t.Fatal("the placeholders do not read back")
	}
	p := filepath.Join(m.paths.SandboxDataDir(id), kitDockerAuthFile)
	if err := os.WriteFile(p, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.readKitDockerAuth(id); ok {
		t.Fatal("a bad file reads")
	}
	endKitDockerAuth(id)
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file stays after the end: %v", err)
	}
	endKitDockerAuth("")
}

// TestKitDockerAuthNeedsGuest checks that a start fails when the guest
// agent cannot write the Docker configuration.
func TestKitDockerAuthNeedsGuest(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	withDockerKeychain(t, fakeKeychain{"ghcr.io": {Username: kitDockerUser, Password: kitDockerPass}})
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, "long-running@1", false), dockerAuthCap(t, false, "ghcr.io"))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "oldguest", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setKitGuest(sb.ID, nil)
	op, err := te.m.Start(bg, "oldguest")
	xe := te.wantOpFailed(op, err, CodeUnavailable, "")
	if !strings.Contains(xe.Message, "docker-auth@1") {
		t.Errorf("message %q", xe.Message)
	}
	if credentials.DockerAuthFor(sb.ID) != nil {
		t.Error("the placeholders work after a failed start")
	}
}
