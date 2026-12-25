//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The tests of docker-auth@1, clipboard@1 and kit-registry@1.

const (
	// The output files of the install hooks of the test kits.
	kitDockerInstallOut = "/var/tmp/docker-auth-install.out"
	kitClipInstallOut   = "/var/tmp/clipboard-install.out"
	kitRegInstallOut    = "/var/tmp/kit-registry-install.out"
	// kitDockerRepo is the private repository of TestKitDockerAuth on the
	// fake ghcr.io.
	kitDockerRepo = "sandpit-e2e/private"
	// kitDockerRealm is the token service of the fake ghcr.io.
	kitDockerRealm = "https://ghcr.io/token"
	// kitDockerAuthPattern finds the auth value of the only registry of
	// the Docker configuration file of the guest.
	kitDockerAuthPattern = `sed -n 's/.*"auth": *"\([^"]*\)".*/\1/p' "$DOCKER_CONFIG/config.json"`
)

// sha256Of returns the digest of data, as "sha256:HEX".
func sha256Of(data string) string {
	sum := sha256.Sum256([]byte(data))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// guestSHA256 returns the digest of the guest file p, as "sha256:HEX".
func guestSHA256(t *testing.T, d *Daemon, sandbox, p string) string {
	t.Helper()
	r := d.Exec(t, sandbox, "sha256sum", p)
	if r.Code != 0 {
		t.Fatalf("sha256sum %s: %s", p, r)
	}
	sum, _, _ := strings.Cut(r.Stdout, " ")
	return "sha256:" + sum
}

// dockerAuthServer is a private registry with a token service for
// TestKitDockerAuth, as the GitHub container registry has. The FakeNet
// serves it as ghcr.io, and its blob store as example.com:
//
//   - A request to /v2/ with no valid Bearer token gets 401 and a Bearer
//     challenge with the realm kitDockerRealm.
//   - The realm (/token) gives a token for the Basic login of the
//     registry and the service ghcr.io, and 401 for other requests. Its
//     answer also sets a cookie with the token.
//   - A blob request with a valid token gets a redirect to a signed URL of
//     example.com. example.com serves the blob only with the signature.
type dockerAuthServer struct {
	reg        http.Handler
	user, pass string
	token, sig string
}

func (s *dockerAuthServer) basic() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(s.user+":"+s.pass))
}

func (s *dockerAuthServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/token" {
		u, p, ok := r.BasicAuth()
		if !ok || u != s.user || subtle.ConstantTimeCompare([]byte(p), []byte(s.pass)) != 1 || r.URL.Query().Get("service") != "ghcr.io" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"errors":[{"code":"UNAUTHORIZED","message":"bad login"}]}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session="+s.token)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": s.token, "access_token": s.token, "expires_in": 300})
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+s.token)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="`+kitDockerRealm+`",service="ghcr.io",scope="repository:`+kitDockerRepo+`:pull"`)
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`)
		return
	}
	if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/") {
		// BusyBox wget follows 302, but not 307.
		http.Redirect(w, r, "https://example.com/cdn/"+path.Base(r.URL.Path)+"?sig="+s.sig, http.StatusFound)
		return
	}
	s.reg.ServeHTTP(w, r)
}

// serveCDN serves a blob of the registry to a request with the signature.
func (s *dockerAuthServer) serveCDN(w http.ResponseWriter, r *http.Request) {
	digest, ok := strings.CutPrefix(r.URL.Path, "/cdn/")
	if !ok || subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("sig")), []byte(s.sig)) != 1 {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path, r2.URL.RawQuery, r2.RequestURI = "/v2/"+kitDockerRepo+"/blobs/"+digest, "", ""
	r2.Header.Del("Authorization")
	s.reg.ServeHTTP(w, r2)
}

// writeKitDockerConfig writes a Docker configuration file with the login
// user:pass for each registry key, and returns its path.
func writeKitDockerConfig(t *testing.T, user, pass string, keys ...string) string {
	t.Helper()
	auths := map[string]any{}
	for _, k := range keys {
		auths[k] = map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))}
	}
	data, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// dockerGuestLogin returns the login of the registry in the Docker
// configuration file of the guest.
func dockerGuestLogin(t *testing.T, d *Daemon, sandbox string) (user, pass string) {
	t.Helper()
	auth := strings.TrimSpace(d.Sh(t, sandbox, kitDockerAuthPattern))
	raw, err := base64.StdEncoding.DecodeString(auth)
	if err != nil {
		t.Fatalf("the auth value of the guest config is not base64: %v", err)
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok {
		t.Fatal("the auth value of the guest config has no colon")
	}
	return user, pass
}

// guestWget runs BusyBox wget -S in the sandbox with the header
// "Authorization: VALUE" and the URL u. The script gives VALUE: its
// output is the value. out is "-" for the standard output, or a guest
// file.
func guestWget(t *testing.T, d *Daemon, sandbox, value, u, out string) guestHTTP {
	t.Helper()
	script := `v=$(` + value + `) || exit 99; exec wget -S -T 30 -O "$1" --header "Authorization: $v" "$2"`
	return parseWget(d.Exec(t, sandbox, "sh", "-c", script, "sh", out, u))
}

// TestKitDockerAuth checks docker-auth@1 with a private registry that has
// a token service, as the GitHub container registry has:
//
//   - The guest gets a Docker configuration file with placeholder logins,
//     and DOCKER_CONFIG names its folder for an exec and for an install
//     hook that declares the variable. An optional registry with no login
//     is skipped.
//   - A Docker client flow with wget: the challenge, the token request
//     with the placeholder login, the manifest with the token placeholder,
//     and a blob through a signed redirect. The registry gets the real
//     login and the real token. The guest never gets them, and never gets
//     the signature of the redirect.
//   - A placeholder that is not known, and a login of the guest, do not
//     reach the registry.
//   - The daemon log has no login, no token, no placeholder and no
//     signature.
//   - A create fails when the Docker configuration file has no login for a
//     required registry.
func TestKitDockerAuth(t *testing.T) {
	f := NewFakeNet(t)
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	img := e2eKitImage(t, "")
	pushKitImages(t, reg, map[string]v1.Image{"private:1": img})
	layers, err := img.Layers()
	if err != nil || len(layers) != 1 {
		t.Fatalf("the test image has %d layers: %v", len(layers), err)
	}
	layer, err := layers[0].Digest()
	if err != nil {
		t.Fatal(err)
	}
	srv := &dockerAuthServer{
		reg:   reg,
		user:  "sandpit-e2e-user",
		pass:  "docker-pass-" + f.Token,
		token: "docker-token-" + f.Token,
		sig:   "docker-sig-" + f.Token,
	}
	f.Handle("ghcr.io", srv)
	f.Handle("example.com", http.HandlerFunc(srv.serveCDN))

	d := NewDaemon(t, WithSettings(f.Settings()))
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	netCfg := map[string]any{"runtime": map[string]any{"allow": []any{"ghcr.io", "example.com"}}}
	required, err := spec.CapabilityWithConfig(e2eCap(t, "docker-auth@1", false), spec.DockerAuth{Registries: []string{"ghcr.io"}})
	if err != nil {
		t.Fatal(err)
	}
	optional, err := spec.CapabilityWithConfig(e2eCap(t, "docker-auth@1", true), spec.DockerAuth{Registries: []string{"quay.io"}})
	if err != nil {
		t.Fatal(err)
	}
	hook := spec.CommandLine{"/bin/sh", "-c", `{ echo "config=$DOCKER_CONFIG"; cat "$DOCKER_CONFIG/config.json"; } > ` + kitDockerInstallOut + ` 2>&1`}
	ref := newRuntimeKit(t, d, e2eKit{caps: []spec.Capability{
		*required, *optional,
		kitNetCap(t, "network-policy@2", netCfg),
		lifecycleRequest(t, spec.Lifecycle{Install: []spec.InstallHook{{Command: hook, Env: []string{"DOCKER_CONFIG"}}}}),
	}}, nil, nil)
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := d.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}

	// A create fails when the configuration file has no login for the
	// required registry.
	other := writeKitDockerConfig(t, srv.user, srv.pass, "quay.io")
	err = createContextSandbox(ctx, t, d, UniqueName("kitdockermiss"), &api.KitOptions{DockerAuthConfig: &other}, refs...)
	e := wantClientErr(t, err, client.CodeConflict, client.ReasonKitCredentialMissing)
	if !strings.Contains(e.Message, "ghcr.io") || !strings.Contains(e.Hint, "docker_auth_config") || strings.Contains(e.Message+e.Hint, other) {
		t.Errorf("the error of a missing login: %q, hint %q", e.Message, e.Hint)
	}

	cfg := writeKitDockerConfig(t, srv.user, srv.pass, "https://ghcr.io/")
	name := UniqueName("kitdocker")
	if err := createContextSandbox(ctx, t, d, name, &api.KitOptions{DockerAuthConfig: &cfg}, refs...); err != nil {
		t.Fatalf("create a sandbox with docker-auth@1: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)

	// The guest config and DOCKER_CONFIG.
	install := guestHas(t, d, name, kitDockerInstallOut, "config="+guestproto.KitDockerConfigDir+"\n", `"ghcr.io"`)
	if out := d.Sh(t, name, `echo "$DOCKER_CONFIG"`); out != guestproto.KitDockerConfigDir+"\n" {
		t.Errorf("DOCKER_CONFIG of an exec: %q", out)
	}
	conf := d.Sh(t, name, `cat "$DOCKER_CONFIG/config.json"`)
	if strings.Contains(conf, "quay.io") {
		t.Error("the guest config has the optional registry with no login")
	}
	phUser, phPass := dockerGuestLogin(t, d, name)
	if !strings.HasPrefix(phUser, "sandpit-docker-") || !strings.HasPrefix(phPass, "sandpit-docker-") {
		t.Error("the login of the guest config is not a placeholder")
	}
	realAuth := base64.StdEncoding.EncodeToString([]byte(srv.user + ":" + srv.pass))
	for _, s := range []string{install, conf} {
		if strings.Contains(s, srv.pass) || strings.Contains(s, srv.user) || strings.Contains(s, realAuth) {
			t.Fatal("the guest has the real login")
		}
	}

	// The challenge names the token service. BusyBox wget does not show
	// the headers of an error status; the token request below works only
	// when the gateway knows the token service from the challenge.
	g := d.Get(t, name, fetch{URL: "https://ghcr.io/v2/"})
	if g.Status != http.StatusUnauthorized {
		t.Fatalf("the challenge of /v2/: %s", g)
	}

	// The token request with the placeholder login.
	tokenURL := kitDockerRealm + "?service=ghcr.io&scope=repository:" + kitDockerRepo + ":pull"
	g = guestWget(t, d, name, `printf 'Basic %s' "$(`+kitDockerAuthPattern+`)"`, tokenURL, "-")
	if g.Status != http.StatusOK {
		t.Fatalf("the token request: %s", g)
	}
	if strings.Contains(g.Body+g.Res.Stderr, srv.token) {
		t.Fatal("the guest got the real token")
	}
	if strings.Contains(strings.ToLower(g.Res.Stderr), "set-cookie") {
		t.Error("the guest got the cookie of the token service")
	}
	var answer struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal([]byte(g.Body), &answer); err != nil {
		t.Fatalf("the token answer is not JSON: %v", err)
	}
	if !strings.HasPrefix(answer.Token, "sandpit-docker-token-") || answer.ExpiresIn != 300 {
		t.Fatalf("the token answer has no token placeholder (expires_in %d)", answer.ExpiresIn)
	}
	// The manifest with the token placeholder.
	manifest := guestWget(t, d, name, `printf 'Bearer `+answer.Token+`'`, "https://ghcr.io/v2/"+kitDockerRepo+"/manifests/1", "-")
	if manifest.Status != http.StatusOK || sha256Of(manifest.Body) != imageDigest(t, img) {
		t.Fatalf("the manifest: %s", manifest)
	}

	// A blob: the registry sends a signed redirect. The guest gets an
	// opaque location, and the gateway puts the signature back.
	blob := guestWget(t, d, name, `printf 'Bearer `+answer.Token+`'`, "https://ghcr.io/v2/"+kitDockerRepo+"/blobs/"+layer.String(), "/tmp/blob")
	if blob.Status != http.StatusOK {
		t.Fatalf("the blob: %s", blob)
	}
	if strings.Contains(blob.Res.Stderr, srv.sig) || !strings.Contains(blob.Res.Stderr, "_sandpit_loc=") {
		t.Error("the redirect of the blob is not an opaque location")
	}
	if got := guestSHA256(t, d, name, "/tmp/blob"); got != layer.String() {
		t.Errorf("the blob has the digest %s, want %s", got, layer)
	}

	// A placeholder that is not known, and a login of the guest, fail.
	if g := guestWget(t, d, name, `printf 'Bearer sandpit-docker-token-0123456789abcdef0123456789abcdef'`, "https://ghcr.io/v2/"+kitDockerRepo+"/manifests/1", "-"); g.Status != http.StatusUnauthorized {
		t.Errorf("a manifest with an unknown token placeholder: %s", g)
	}
	own := "Basic " + base64.StdEncoding.EncodeToString([]byte("guest:own"))
	if g := guestWget(t, d, name, `printf '`+own+`'`, tokenURL+"&e2e=own", "-"); g.Status != http.StatusUnauthorized {
		t.Errorf("a token request with a login of the guest: %s", g)
	}

	// What the servers got. The records hold secrets: no failure message
	// shows a header value.
	gotToken, gotBearer, gotOwn := false, false, false
	for _, r := range f.RequestsTo("ghcr.io") {
		a := r.Header.Get("Authorization")
		for _, vs := range r.Header {
			for _, v := range vs {
				if strings.Contains(v, "sandpit-docker-") {
					t.Errorf("the registry got a placeholder in %s %s", r.Method, r.Path)
				}
			}
		}
		switch {
		case r.Query.Get("e2e") == "own":
			gotOwn = true
			if a != "" {
				t.Error("the registry got the login of the guest")
			}
		case a == srv.basic():
			gotToken = strings.HasPrefix(r.Path, "/token?") || gotToken
		case a == "Bearer "+srv.token:
			gotBearer = true
		case a != "":
			t.Errorf("the registry got an Authorization header that is not the real login or the real token in %s %s", r.Method, r.Path)
		}
	}
	if !gotToken || !gotBearer || !gotOwn {
		t.Errorf("the registry did not get the token request with the real login (%v), the real token (%v) or the request of the guest login (%v)", gotToken, gotBearer, gotOwn)
	}
	cdn := f.RequestsTo("example.com")
	if len(cdn) != 1 || cdn[0].Query.Get("sig") != srv.sig || cdn[0].Header.Get("Authorization") != "" {
		t.Errorf("the blob store got %d requests, or a request with no signature or with an Authorization header", len(cdn))
	}

	daemonLog := d.Log()
	for _, s := range []string{srv.pass, realAuth, srv.token, srv.sig, phUser, phPass, answer.Token} {
		if strings.Contains(daemonLog, s) {
			t.Error("the daemon log has a login, a token, a placeholder or a signature")
		}
	}
}

// fakeHostClipboard writes wl-copy and wl-paste programs to a new folder,
// and also pbcopy and pbpaste, which the daemon uses on macOS. Thus the
// tests never change the real clipboard of the host. The programs keep the
// clipboard in the files data and type of the folder. It returns the folder.
func fakeHostClipboard(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	copyProg := `#!/bin/sh
dir=` + dir + `
typ=text/plain
while [ $# -gt 0 ]; do
	case "$1" in
	--type) typ=$2; shift ;;
	--clear) rm -f "$dir/data" "$dir/type"; exit 0 ;;
	esac
	shift
done
cat > "$dir/data.tmp" && mv "$dir/data.tmp" "$dir/data" && printf '%s\n' "$typ" > "$dir/type"
`
	pasteProg := `#!/bin/sh
dir=` + dir + `
typ=
list=
while [ $# -gt 0 ]; do
	case "$1" in
	--type) typ=$2; shift ;;
	--list-types) list=1 ;;
	esac
	shift
done
[ -f "$dir/data" ] || { echo "Nothing is copied" >&2; exit 1; }
if [ -n "$list" ]; then cat "$dir/type"; exit 0; fi
if [ -n "$typ" ] && [ "$typ" != "$(cat "$dir/type")" ]; then echo "No suitable type of content copied" >&2; exit 1; fi
cat "$dir/data"
`
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// pbpaste gets the arguments -Prefer txt, and pasteProg ignores them.
	for n, s := range map[string]string{"wl-copy": copyProg, "wl-paste": pasteProg, "pbcopy": copyProg, "pbpaste": pasteProg} {
		if err := os.WriteFile(filepath.Join(bin, n), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// readHostFile returns the content of a host file, or "(absent)".
func readHostFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return "(absent)"
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// guestFailsWith runs script in the sandbox, and checks that it fails
// with msg in the standard error.
func guestFailsWith(t *testing.T, d *Daemon, sandbox, script, msg string) {
	t.Helper()
	r := d.Exec(t, sandbox, "sh", "-c", script)
	if r.Code == 0 || !strings.Contains(r.Stderr, msg) {
		t.Errorf("%q: want a failure with %q: %s", script, msg, r)
	}
}

// TestKitClipboard checks clipboard@1 on a real sandbox:
//
//   - The helpers are first in the PATH of the install hooks and of each
//     exec, and they work in the install hooks.
//   - The helpers wl-copy, wl-paste, xclip, xsel, pbcopy, pbpaste and
//     clip.exe give the same clipboard.
//   - The default clipboard is the clipboard of the sandbox only: a folder
//     in the data folder of the sandbox. The clipboard of the host does
//     not change.
//   - The filters of the kit: the kit may write text and PNG images, but
//     may read only text.
//   - With clipboard_isolated false, the helpers use the clipboard of the
//     host (fake programs of fakeHostClipboard).
//   - The daemon log has no clipboard content.
func TestKitClipboard(t *testing.T) {
	host := fakeHostClipboard(t)
	d := NewDaemon(t, WithEnv("WAYLAND_DISPLAY=wayland-e2e", "PATH="+filepath.Join(host, "bin")+":"+os.Getenv("PATH")))
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()

	clip, err := spec.CapabilityWithConfig(e2eCap(t, "clipboard@1", false), spec.Clipboard{
		Read:  &[]string{"text/plain"},
		Write: &[]string{"text/plain", "image/png"},
	})
	if err != nil {
		t.Fatal(err)
	}
	hook := spec.CommandLine{"/bin/sh", "-c", `{ command -v wl-copy; printf 'clip-install' | wl-copy && wl-paste; } > ` + kitClipInstallOut + ` 2>&1`}
	ref := newRuntimeKit(t, d, e2eKit{caps: []spec.Capability{
		*clip,
		lifecycleRequest(t, spec.Lifecycle{Install: []spec.InstallHook{{Command: hook}}}),
	}}, nil, nil)
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := d.Client().PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		t.Fatal(err)
	}
	secret := "clip-secret-" + hex.EncodeToString(rnd[:])

	t.Run("isolated", func(t *testing.T) {
		name := UniqueName("kitclip")
		if err := createContextSandbox(ctx, t, d, name, nil, refs...); err != nil {
			t.Fatalf("create a sandbox with clipboard@1: %v", err)
		}
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		guestHas(t, d, name, kitClipInstallOut, guestproto.KitClipboardDir+"/wl-copy\nclip-install\n")
		store := filepath.Join(d.Paths.SandboxDataDir(d.Inspect(t, name).Id), "kit-clipboard")
		if got := readHostFile(t, filepath.Join(store, "text")); got != "clip-install" {
			t.Errorf("the clipboard of the sandbox after the install hook: %q", got)
		}
		for _, h := range guestproto.KitClipboardHelpers {
			if out := d.Sh(t, name, "command -v "+h); out != guestproto.KitClipboardDir+"/"+h+"\n" {
				t.Errorf("%s in the PATH of an exec: %q", h, out)
			}
		}

		// Each helper writes and reads the same clipboard.
		for i, c := range []struct{ write, read, want string }{
			{`printf '%s' "$1" | wl-copy`, `wl-paste`, "%s\n"},
			{`printf '%s' "$1" | wl-copy`, `wl-paste -n`, "%s"},
			{`printf '%s\n' "$1" | xclip -selection clipboard -i`, `xclip -selection clipboard -o`, "%s\n"},
			{`printf '%s' "$1" | xsel --clipboard --input`, `xsel --clipboard --output`, "%s"},
			{`printf '%s' "$1" | pbcopy`, `pbpaste`, "%s"},
			{`printf '%s' "$1" | clip.exe`, `wl-paste -n`, "%s"},
			{`wl-copy "$1"`, `pbpaste`, "%s"},
		} {
			text := secret + "-" + strconv.Itoa(i)
			r := d.Exec(t, name, "sh", "-c", c.write+" && "+c.read, "sh", text)
			if want := strings.ReplaceAll(c.want, "%s", text); r.Code != 0 || r.Stdout != want {
				t.Errorf("%s, then %s: %s", c.write, c.read, r)
			}
		}
		if got := readHostFile(t, filepath.Join(store, "text")); !strings.HasPrefix(got, secret) {
			t.Errorf("the clipboard of the sandbox: %q", got)
		}
		if out := d.Sh(t, name, "wl-paste --list-types; xclip -selection clipboard -t TARGETS -o"); out != "text/plain\ntext/plain\n" {
			t.Errorf("the types of the clipboard: %q", out)
		}

		// The filters: the kit may write a PNG image, but not read it.
		d.Sh(t, name, `printf '\211PNG\r\n\032\n' | wl-copy --type image/png`)
		if got := readHostFile(t, filepath.Join(store, "image.png")); got != "\x89PNG\r\n\x1a\n" {
			t.Errorf("the image of the clipboard of the sandbox: %q", got)
		}
		if got := readHostFile(t, filepath.Join(store, "text")); got != "(absent)" {
			t.Errorf("a write of an image keeps the text: %q", got)
		}
		guestFailsWith(t, d, name, "wl-paste --type image/png", "may not read")
		guestFailsWith(t, d, name, "wl-paste", "no content")
		if out := d.Sh(t, name, "wl-paste --list-types"); out != "" {
			t.Errorf("the types of the clipboard with an image: %q", out)
		}
		guestFailsWith(t, d, name, "printf '<b>x</b>' | wl-copy --type text/html", "may not write")
		d.Sh(t, name, "wl-copy --clear")
		if got := readHostFile(t, filepath.Join(store, "image.png")); got != "(absent)" {
			t.Errorf("a clear keeps the image: %q", got)
		}

		// The clipboard of the host did not change.
		if got := readHostFile(t, filepath.Join(host, "data")); got != "(absent)" {
			t.Errorf("an isolated sandbox changed the clipboard of the host: %q", got)
		}
	})

	t.Run("host", func(t *testing.T) {
		name := UniqueName("kitcliphost")
		isolated := false
		if err := createContextSandbox(ctx, t, d, name, &api.KitOptions{ClipboardIsolated: &isolated}, refs...); err != nil {
			t.Fatalf("create a sandbox with the clipboard of the host: %v", err)
		}
		d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
		guestHas(t, d, name, kitClipInstallOut, "clip-install\n")
		r := d.Exec(t, name, "sh", "-c", `printf '%s' "$1" | wl-copy`, "sh", secret+"-to-host")
		if r.Code != 0 {
			t.Fatalf("wl-copy: %s", r)
		}
		if got := readHostFile(t, filepath.Join(host, "data")); got != secret+"-to-host" {
			t.Errorf("the clipboard of the host: %q", got)
		}
		if got := readHostFile(t, filepath.Join(host, "type")); got != "text/plain\n" {
			t.Errorf("the type of the clipboard of the host: %q", got)
		}
		if err := os.WriteFile(filepath.Join(host, "data"), []byte(secret+"-from-host"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out := d.Sh(t, name, "wl-paste -n; echo; xsel --clipboard --output"); out != secret+"-from-host\n"+secret+"-from-host" {
			t.Errorf("a read of the clipboard of the host: %q", out)
		}
		store := filepath.Join(d.Paths.SandboxDataDir(d.Inspect(t, name).Id), "kit-clipboard")
		if _, err := os.Stat(store); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a sandbox with the clipboard of the host has a clipboard folder: %v", err)
		}
	})

	if strings.Contains(d.Log(), secret) {
		t.Error("the daemon log has clipboard content")
	}
}

// TestKitRegistry checks kit-registry@1: a sandbox reads the kits of the
// template store of the daemon at SANDPIT_KIT_REGISTRY.
//
//   - The workload and an install hook that declares the variable get
//     127.0.0.1:27411.
//   - /v2/, the tags, the manifest by tag and by digest, and the blobs of
//     a kit that the daemon pulled from a registry.
//   - The registry is read-only (405), and has no template and no unknown
//     tag (404).
//   - A sandbox with no clipboard@1 has no clipboard helpers.
func TestKitRegistry(t *testing.T) {
	d := NewDaemon(t)
	f := NewFakeNet(t)
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	f.Handle("ghcr.io", reg)
	kitImg := e2eKitImage(t, e2eKitDescriptor(t, "Registry kit", "registry-kit", "A kit for the kit registry"))
	pushKitImages(t, reg, map[string]v1.Image{"kit:1": kitImg})

	// The daemon pulls kits through the proxy of the FakeNet. The test
	// template came first, from the network of the test.
	d.extraEnv = append(d.extraEnv, "HTTPS_PROXY="+f.ProxyURL, "https_proxy="+f.ProxyURL, "NO_PROXY=", "no_proxy=", "SSL_CERT_FILE="+f.CAFile)
	d.Restart(t)
	c := d.Client()
	ctx, cancel := context.WithTimeout(context.Background(), kitTestTimeout)
	defer cancel()
	kitRef := kitRepo + "/kit:1"
	if err := waitKitPull(ctx, c, kitRef); err != nil {
		t.Fatalf("pull %s: %v", kitRef, err)
	}

	hook := spec.CommandLine{"/bin/sh", "-c", `{ echo "registry=$SANDPIT_KIT_REGISTRY"; wget -q -Y off -T 30 -O - "http://$SANDPIT_KIT_REGISTRY/v2/"; echo; } > ` + kitRegInstallOut + ` 2>&1`}
	ref := newRuntimeKit(t, d, e2eKit{caps: []spec.Capability{
		e2eCap(t, "kit-registry@1", false),
		lifecycleRequest(t, spec.Lifecycle{Install: []spec.InstallHook{{Command: hook, Env: []string{"SANDPIT_KIT_REGISTRY"}}}}),
	}}, nil, nil)
	refs := []api.KitRefArgs{{Ref: ref}}
	if _, err := c.PutKitGrant(ctx, api.KitGrantRequest{Kits: refs}); err != nil {
		t.Fatalf("PutKitGrant: %v", err)
	}
	box := UniqueName("kitreg")
	if err := createContextSandbox(ctx, t, d, box, nil, refs...); err != nil {
		t.Fatalf("create a sandbox with kit-registry@1: %v", err)
	}
	d.WaitState(t, box, api.SandboxStateRunning, stateTimeout)

	const addr = "127.0.0.1:27411"
	guestHas(t, d, box, kitRegInstallOut, "registry="+addr+"\n{}\n")
	if out := d.Sh(t, box, `echo "$SANDPIT_KIT_REGISTRY"`); out != addr+"\n" {
		t.Errorf("SANDPIT_KIT_REGISTRY of an exec: %q", out)
	}
	base := "http://" + addr + "/v2/"
	get := func(p string) guestHTTP {
		t.Helper()
		return d.Get(t, box, fetch{URL: base + p, Direct: true})
	}

	if g := get(""); g.Status != http.StatusOK || g.Body != "{}" || !strings.Contains(strings.ToLower(g.Res.Stderr), "docker-distribution-api-version: registry/2.0") {
		t.Errorf("/v2/: %s", g)
	}
	if g := get("ghcr.io/sandpit-e2e/kit/tags/list"); g.Status != http.StatusOK || g.Body != `{"name":"ghcr.io/sandpit-e2e/kit","tags":["1"]}` {
		t.Errorf("the tags: %s", g)
	}
	digest := imageDigest(t, kitImg)
	for _, tag := range []string{"1", digest} {
		g := get("ghcr.io/sandpit-e2e/kit/manifests/" + tag)
		if g.Status != http.StatusOK || sha256Of(g.Body) != digest || !strings.Contains(g.Res.Stderr, "Docker-Content-Digest: "+digest) {
			t.Errorf("the manifest by %s: %s", tag, g)
		}
	}
	cfgName, err := kitImg.ConfigName()
	if err != nil {
		t.Fatal(err)
	}
	layers, err := kitImg.Layers()
	if err != nil || len(layers) != 1 {
		t.Fatalf("the kit has %d layers: %v", len(layers), err)
	}
	layer, err := layers[0].Digest()
	if err != nil {
		t.Fatal(err)
	}
	for _, blob := range []string{cfgName.String(), layer.String()} {
		r := d.Exec(t, box, "sh", "-c", `wget -q -Y off -T 30 -O /tmp/blob "$1" && sha256sum /tmp/blob`, "sh", base+"ghcr.io/sandpit-e2e/kit/blobs/"+blob)
		if sum, _, _ := strings.Cut(r.Stdout, " "); r.Code != 0 || "sha256:"+sum != blob {
			t.Errorf("the blob %s: %s", blob, r)
		}
	}

	// Read-only, and only the kits.
	if g := d.Get(t, box, fetch{URL: base, Direct: true, PostData: "x"}); g.Status != http.StatusMethodNotAllowed {
		t.Errorf("a POST: %s", g)
	}
	tpls, err := c.ListTemplates(ctx)
	if err != nil || len(tpls) == 0 {
		t.Fatalf("ListTemplates = %d templates, %v", len(tpls), err)
	}
	tpl, err := name.ParseReference(tpls[0].Ref)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		tpl.Context().RepositoryStr() + "/manifests/" + tpl.Identifier(),
		"ghcr.io/sandpit-e2e/kit/manifests/2",
		"ghcr.io/sandpit-e2e/other/tags/list",
	} {
		if g := get(p); g.Status != http.StatusNotFound {
			t.Errorf("%s: %s", p, g)
		}
	}

	// The sandbox has no clipboard@1.
	if r := d.Exec(t, box, "sh", "-c", "command -v wl-copy"); r.Code == 0 {
		t.Errorf("a sandbox with no clipboard@1 has wl-copy: %s", r)
	}
}
