package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"

	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
)

// docker-auth@1: registry logins with placeholders.
//
// The kits name registries (kits.Translation.DockerAuth). The daemon reads
// the login of each registry on the host: from the Docker configuration
// file of kit_options.docker_auth_config (credentials.ParseDockerConfig),
// else from the Docker configuration and the credential helpers of the
// daemon user (kitDockerKeychain). The guest never gets a real login. It
// gets a Docker configuration file with placeholder logins at
// guestproto.KitDockerConfig, and DOCKER_CONFIG names its folder for the
// workload, each exec and each hook that declares the variable. The
// guest agent writes the file before the install hooks and before the
// startup hooks. The gateway changes the placeholders to the real values
// only in the requests that credentials/dockerauth.go allows, and keeps
// the tokens of the token services on the host.
//
// The steps of the handler:
//
//   - Prepare and Recreate check that each registry of a required entry
//     has a login, so that a create fails early with the reason
//     kit_credential_missing.
//   - Phase: the first policy step of each start reads the logins again,
//     makes new placeholders for the run (credentials.NewDockerAuth),
//     keeps them in the data folder of the sandbox (kitDockerAuthFile),
//     and puts the file and DOCKER_CONFIG in the guest config. A registry
//     of a required entry with no login stops the start. A registry of
//     an optional entry with no login is skipped, and the daemon log
//     records it.
//   - GuestReady refuses a guest agent that cannot write the file.
//   - Stopped and Removed withdraw the placeholders: each later request
//     with one fails closed.
//   - Recovered: a new daemon loads a running sandbox. It reads the logins
//     again and uses the placeholders of the run, so the file in the guest
//     still works. The tokens of the old daemon are gone, so a client
//     logs in again.
//
// docker-auth@1 gives no network access, installs no Docker and starts no
// daemon. The registry mirror does not use these logins: it answers 404
// for a private image, and the Docker Engine of the guest then pulls
// from the registry itself, through the gateway.
//
// No log, event or error of the handler holds a login, a placeholder or a
// path of the host.

func init() { registerKitHandler(kitDockerAuthHandler{}) }

const (
	// kitDockerAuthFile keeps the placeholders of the run in the data
	// folder of the sandbox, with the mode 0600.
	kitDockerAuthFile = "kit-docker-auth.json"
	// maxKitDockerAuthFile is the largest kitDockerAuthFile, in bytes.
	maxKitDockerAuthFile = 64 << 10
	// kitDockerConfigEnv is the variable that names the folder of the
	// Docker configuration.
	kitDockerConfigEnv = "DOCKER_CONFIG"
)

// kitDockerKeychain gives the registry logins of the daemon user when the
// kit options name no Docker configuration file. Tests change it.
var kitDockerKeychain authn.Keychain = authn.DefaultKeychain

// kitDockerAuthHandler is the kit handler of docker-auth@1.
type kitDockerAuthHandler struct{}

func (kitDockerAuthHandler) Types() []string { return []string{spec.CapabilityDockerAuth} }

// Prepare checks that each registry of a required entry has a login.
func (kitDockerAuthHandler) Prepare(ctx context.Context, kc *kitCreate) error {
	if len(kc.tr.DockerAuth) == 0 {
		return nil
	}
	_, err := kitDockerLogins(ctx, kc.sb.Name, &kc.opts, kc.comp, kc.tr)
	return err
}

func (h kitDockerAuthHandler) Recreate(ctx context.Context, kc *kitCreate, _ *kits.KitState) error {
	return h.Prepare(ctx, kc)
}

// Phase makes the placeholders of the run at the first policy step of a
// start, and puts the Docker configuration in the guest config before
// buildSpec copies it.
func (kitDockerAuthHandler) Phase(ctx context.Context, kr *kitRun, phase string) error {
	if len(kr.tr.DockerAuth) == 0 || phase != kitStartPhase(kr) {
		return nil
	}
	m := kr.m
	logins, err := kitDockerLogins(ctx, kr.sb.Name, &kr.opts, kr.comp, kr.tr)
	if err != nil {
		return err
	}
	if skipped := kitDockerSkipped(kr.tr.DockerAuth, logins); len(skipped) > 0 {
		m.log.Info("the optional registries of docker-auth have no login and are skipped", "sandbox", kr.sb.Name, "registries", skipped)
	}
	d, err := credentials.NewDockerAuth(logins, nil)
	if err != nil {
		return newError(CodeInternal, "", "cannot make the registry logins of sandbox %s: %s", kr.sb.Name, cleanText(err.Error(), maxErrText))
	}
	if err := m.writeKitDockerAuth(kr.sb.ID, d.Placeholders()); err != nil {
		return newError(CodeInternal, "", "cannot keep the registry placeholders of sandbox %s: %s", kr.sb.Name, cleanText(err.Error(), maxErrText))
	}
	credentials.SetDockerAuth(kr.sb.ID, d)
	cfg := &kr.tr.Config
	cfg.DockerAuth = d.GuestConfig()
	kitServiceEnv(kr, kitDockerConfigEnv, guestproto.KitDockerConfigDir)
	if err := cfg.Validate(); err != nil {
		return &Error{Code: CodeConflict, Reason: ReasonKitInvalid, Hint: kitRecreateHint(kr.sb.Name),
			Message: "the registry logins of the kits of sandbox " + kr.sb.Name + " do not fit in the kit configuration"}
	}
	return nil
}

// GuestReady refuses a guest agent that cannot write the Docker
// configuration.
func (kitDockerAuthHandler) GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	if len(kr.tr.DockerAuth) == 0 {
		return nil
	}
	return kitGuestFeature(ctx, rt, kr.sb, guestproto.FeatureKitDockerAuth, kits.ShortType(spec.CapabilityDockerAuth))
}

func (kitDockerAuthHandler) Started(context.Context, *entry) error { return nil }

func (kitDockerAuthHandler) Stopped(e *entry) { endKitDockerAuth(kitEntryID(e)) }

func (kitDockerAuthHandler) Removed(e *entry) { endKitDockerAuth(kitEntryID(e)) }

// Recovered uses the logins again with the placeholders of the run when a
// new daemon loads a running sandbox.
func (kitDockerAuthHandler) Recovered(ctx context.Context, e *entry) error {
	kr := e.kitRun
	if kr == nil || len(kr.tr.DockerAuth) == 0 {
		return nil
	}
	m := kr.m
	keep, ok := m.readKitDockerAuth(kr.sb.ID)
	if !ok {
		// The run has no placeholders: the guest file holds none that
		// work, and a new start makes new ones.
		m.log.Warn("the registry placeholders of the run are gone; the registry logins of the kits work again after a restart of the sandbox", "sandbox", kr.sb.Name)
		return nil
	}
	logins, err := kitDockerLogins(ctx, kr.sb.Name, &kr.opts, kr.comp, kr.tr)
	if err != nil {
		return err
	}
	d, err := credentials.NewDockerAuth(logins, keep)
	if err != nil {
		return newError(CodeInternal, "", "cannot make the registry logins of sandbox %s: %s", kr.sb.Name, cleanText(err.Error(), maxErrText))
	}
	credentials.SetDockerAuth(kr.sb.ID, d)
	return nil
}

// kitDockerFiles are the files of kitDockerAuthFile of the sandboxes
// that run, by sandbox ID.
var kitDockerFiles = struct {
	mu sync.Mutex
	m  map[string]string
}{m: map[string]string{}}

// endKitDockerAuth withdraws the placeholders of the sandbox with the ID
// id, and removes the file that keeps them.
func endKitDockerAuth(id string) {
	if id == "" {
		return
	}
	credentials.EndDockerAuth(id)
	kitDockerFiles.mu.Lock()
	p, ok := kitDockerFiles.m[id]
	delete(kitDockerFiles.m, id)
	kitDockerFiles.mu.Unlock()
	if ok {
		_ = os.Remove(p)
	}
}

// kitDockerRequired returns the registries of the required docker-auth@1
// entries of the composition.
func kitDockerRequired(comp *kits.Composition) map[string]bool {
	req := map[string]bool{}
	if comp == nil || comp.Descriptor == nil {
		return req
	}
	for _, c := range spec.DeclaredCapabilities(comp.Descriptor.Capabilities) {
		if c.Type != spec.CapabilityDockerAuth || c.Optional {
			continue
		}
		var a spec.DockerAuth
		if spec.DecodeCapabilityConfig(c, &a) != nil {
			continue
		}
		for _, r := range a.Registries {
			req[kitDockerName(r)] = true
		}
	}
	return req
}

// kitDockerName returns the registry name of a registry of a kit, as
// credentials.DockerRegistryName gives it: for example docker.io for
// registry-1.docker.io.
func kitDockerName(reg string) string {
	if n, ok := credentials.DockerRegistryName(reg); ok {
		return n
	}
	return reg
}

// kitDockerLogins reads the login of each registry of tr. A registry of a
// required entry with no login is an error with the reason
// kit_credential_missing. The result has only the registries with a
// login, by registry name (kitDockerName).
func kitDockerLogins(ctx context.Context, sandbox string, opts *KitOptions, comp *kits.Composition, tr *kits.Translation) (map[string]credentials.DockerLogin, error) {
	source := ""
	if opts != nil {
		source = opts.DockerAuthConfig
	}
	var all map[string]credentials.DockerLogin
	if source != "" {
		data, err := readKitDockerConfig(source)
		if err == nil {
			all, err = credentials.ParseDockerConfig(data)
		}
		if err != nil {
			return nil, &Error{Code: CodeInvalid, Reason: ReasonKitCredentialMissing,
				Message: "the Docker configuration file of docker_auth_config of sandbox " + sandbox + " cannot be used: " + cleanText(err.Error(), maxErrText),
				Hint:    "Give a Docker configuration file with an auths entry for each registry of the kits."}
		}
	}
	required := kitDockerRequired(comp)
	logins := map[string]credentials.DockerLogin{}
	var missing []string
	for _, raw := range tr.DockerAuth {
		reg := kitDockerName(raw)
		if _, done := logins[reg]; done || slices.Contains(missing, reg) {
			continue
		}
		var l credentials.DockerLogin
		var ok bool
		if source != "" {
			l, ok = all[reg]
		} else {
			l, ok = kitDockerKeychainLogin(ctx, reg)
		}
		switch {
		case ok:
			logins[reg] = l
		case required[reg]:
			missing = append(missing, reg)
		}
	}
	if len(missing) > 0 {
		hint := "Log in to the registry on the daemon host (docker login " + missing[0] + "), then start the sandbox again."
		if source != "" {
			hint = "Add a login for each registry to the Docker configuration file of docker_auth_config, then start the sandbox again."
		}
		return nil, &Error{Code: CodeConflict, Reason: ReasonKitCredentialMissing, Hint: hint,
			Message: "docker-auth of sandbox " + sandbox + " has no login for the registries " + strings.Join(missing, ", ")}
	}
	return logins, nil
}

// kitDockerSkipped returns the registries with no login.
func kitDockerSkipped(registries []string, logins map[string]credentials.DockerLogin) []string {
	var out []string
	for _, r := range registries {
		n := kitDockerName(r)
		if _, ok := logins[n]; !ok && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// kitDockerKeychainLogin reads the login of a registry from
// kitDockerKeychain. It gives a user name and a password only: an
// identity token or a registry token does not work with placeholders.
func kitDockerKeychainLogin(ctx context.Context, registry string) (credentials.DockerLogin, bool) {
	reg, err := name.NewRegistry(registry, name.StrictValidation)
	if err != nil {
		return credentials.DockerLogin{}, false
	}
	a, err := authn.Resolve(ctx, kitDockerKeychain, reg)
	if err != nil || a == nil || a == authn.Anonymous {
		return credentials.DockerLogin{}, false
	}
	cfg, err := authn.Authorization(ctx, a)
	if err != nil || cfg == nil || cfg.IdentityToken != "" || cfg.RegistryToken != "" {
		return credentials.DockerLogin{}, false
	}
	l := credentials.DockerLogin{Username: cfg.Username, Password: cfg.Password}
	if l.Username == "" && cfg.Auth != "" {
		// The Docker configuration form: base64 of "user:password".
		data, err := json.Marshal(map[string]any{"auths": map[string]any{registry: map[string]string{"auth": cfg.Auth}}})
		if err == nil {
			if all, err := credentials.ParseDockerConfig(data); err == nil {
				l = all[registry]
			}
		}
	}
	if l.Username == "" || l.Password == "" {
		return credentials.DockerLogin{}, false
	}
	return l, true
}

// readKitDockerConfig reads a Docker configuration file of the host: a
// regular file of at most credentials.MaxDockerConfig bytes. The error
// names no path.
func readKitDockerConfig(p string) ([]byte, error) {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("it is not a regular file")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, errors.New("cannot open the file")
	}
	defer f.Close()
	if fi2, err := f.Stat(); err != nil || !os.SameFile(fi, fi2) {
		return nil, errors.New("the file changed")
	}
	data, err := io.ReadAll(io.LimitReader(f, credentials.MaxDockerConfig+1))
	if err != nil || len(data) > credentials.MaxDockerConfig {
		return nil, fmt.Errorf("cannot read the file, or it is larger than %d bytes", credentials.MaxDockerConfig)
	}
	return data, nil
}

// writeKitDockerAuth keeps the placeholders of the run of the sandbox
// with the ID id.
func (m *manager) writeKitDockerAuth(id string, ph map[string]credentials.DockerPlaceholder) error {
	data, err := json.Marshal(ph)
	if err != nil {
		return err
	}
	dir := m.paths.SandboxDataDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	p := filepath.Join(dir, kitDockerAuthFile)
	kitDockerFiles.mu.Lock()
	kitDockerFiles.m[id] = p
	kitDockerFiles.mu.Unlock()
	return writeFileAtomic(p, data)
}

// readKitDockerAuth reads the placeholders of the run of the sandbox with
// the ID id.
func (m *manager) readKitDockerAuth(id string) (map[string]credentials.DockerPlaceholder, bool) {
	f, err := os.Open(filepath.Join(m.paths.SandboxDataDir(id), kitDockerAuthFile))
	if err != nil {
		return nil, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxKitDockerAuthFile+1))
	if err != nil || len(data) > maxKitDockerAuthFile {
		return nil, false
	}
	var ph map[string]credentials.DockerPlaceholder
	if json.Unmarshal(data, &ph) != nil || len(ph) > credentials.MaxDockerLogins {
		return nil, false
	}
	kitDockerFiles.mu.Lock()
	kitDockerFiles.m[id] = f.Name()
	kitDockerFiles.mu.Unlock()
	return ph, true
}
