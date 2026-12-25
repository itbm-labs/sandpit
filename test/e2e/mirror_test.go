//go:build e2e

package e2e

import (
	"archive/tar"
	"bytes"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"

	"github.com/itbm-labs/sandpit/pkg/api"
)

const (
	// mirrorRepo is the repository of the private test image on the fake
	// registries.
	mirrorRepo = "sandpit-e2e/mirror"
	// mirrorUser is the user name of the fake registries.
	mirrorUser = "sandpit-e2e"
	// mirrorURL is the address of the registry mirror in the guest.
	mirrorURL = "http://registry.sandpit.internal:5000"
	// mirrorUA is the start of the User-Agent of the registry mirror.
	mirrorUA = "sandpit-mirror"
	// mirrorTagTTL is a little more than the time for which the mirror
	// serves the tags and the cache of a sandbox from its memory, with no
	// request to the registry (mirror.TagTTL).
	mirrorTagTTL = 35 * time.Second
)

// fakeRegistry is a private registry for the mirror tests: an in-memory
// registry behind HTTP basic authentication.
type fakeRegistry struct {
	pass string
	reg  http.Handler
	// img is the test image. Its only file, /mirror-ok.txt, holds the
	// token of the FakeNet.
	img v1.Image
	// digest is the manifest digest of img, and layer the digest of its
	// layer.
	digest, layer string
}

// newFakeRegistry makes a fakeRegistry with the test image as
// mirrorRepo:1. The image is small, because a FakeNet handler gets at most
// 16 MiB of a request body.
func newFakeRegistry(t *testing.T, f *FakeNet) *fakeRegistry {
	t.Helper()
	r := &fakeRegistry{
		pass: f.Token + "-pass",
		reg:  registry.New(registry.Logger(log.New(io.Discard, "", 0))),
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	data := []byte("mirror-ok " + f.Token + "\n")
	if err := tw.WriteHeader(&tar.Header{Name: "mirror-ok.txt", Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	layer, err := tarball.LayerFromOpener(func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(buf.Bytes())), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	img, err := mutate.AppendLayers(empty.Image, layer)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	cfg = cfg.DeepCopy()
	cfg.OS, cfg.Architecture = "linux", runtime.GOARCH
	if img, err = mutate.ConfigFile(img, cfg); err != nil {
		t.Fatal(err)
	}
	r.img = img
	d, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	ld, err := layer.Digest()
	if err != nil {
		t.Fatal(err)
	}
	r.digest, r.layer = d.String(), ld.String()

	// Push the image straight to the registry, with no authentication.
	srv := httptest.NewServer(r.reg)
	defer srv.Close()
	ref, err := name.ParseReference(strings.TrimPrefix(srv.URL, "http://")+"/"+mirrorRepo+":1", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, img); err != nil {
		t.Fatalf("push the test image: %v", err)
	}
	return r
}

// ServeHTTP serves the registry API to a client with the user name and the
// password of the registry. Other clients get 401 and a Basic challenge.
func (r *fakeRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	u, p, ok := req.BasicAuth()
	if !ok || u != mirrorUser || subtle.ConstantTimeCompare([]byte(p), []byte(r.pass)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="sandpit-e2e"`)
		w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`)
		return
	}
	r.reg.ServeHTTP(w, req)
}

// authHeader is the Authorization header of a client with the credentials
// of the registry.
func (r *fakeRegistry) authHeader() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(mirrorUser+":"+r.pass))
}

// writeDockerConfig writes a Docker config.json to dir with the
// credentials of the fake registry for each key of keys. The daemon gets
// dir in DOCKER_CONFIG.
func (r *fakeRegistry) writeDockerConfig(t *testing.T, dir string, keys ...string) {
	t.Helper()
	auth := base64.StdEncoding.EncodeToString([]byte(mirrorUser + ":" + r.pass))
	auths := map[string]any{}
	for _, k := range keys {
		auths[k] = map[string]string{"auth": auth}
	}
	data, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// registryRequests returns the requests of the FakeNet to the hosts.
func registryRequests(f *FakeNet, hosts ...string) []SeenRequest {
	var out []SeenRequest
	for _, h := range hosts {
		out = append(out, f.RequestsTo(h)...)
	}
	return out
}

// blobGets returns the GET requests for blobs of reqs.
func blobGets(reqs []SeenRequest) []SeenRequest {
	var out []SeenRequest
	for _, r := range reqs {
		if r.Method == http.MethodGet && strings.Contains(r.Path, "/blobs/") {
			out = append(out, r)
		}
	}
	return out
}

// describeRequests describes requests for a failure message, with no
// header values.
func describeRequests(reqs []SeenRequest) string {
	var b strings.Builder
	for _, r := range reqs {
		ua, _, _ := strings.Cut(r.Header.Get("User-Agent"), " ")
		b.WriteString(r.Method + " " + r.Host + r.Path + " (User-Agent " + ua)
		if r.Header.Get("Authorization") != "" {
			b.WriteString(", with Authorization")
		}
		b.WriteString(")\n")
	}
	return b.String()
}

// waitMirrorRecord waits until the policy log of the sandbox has a mirror
// record for which match returns true.
func (d *Daemon) waitMirrorRecord(t testing.TB, sandbox, what string, match func(api.NetworkRecord) bool) api.NetworkRecord {
	t.Helper()
	var found api.NetworkRecord
	var recs []api.NetworkRecord
	err := PollErr(recordTimeout, func() error {
		recs = d.policyLog(t, "--sandbox", sandbox)
		for _, r := range recs {
			if r.PathType == "mirror" && match(r) {
				found = r
				return nil
			}
		}
		return errors.New("no record yet")
	})
	if err != nil {
		t.Fatalf("the policy log of %s has no mirror record for %s after %v; records:\n%s", sandbox, what, recordTimeout, formatRecords(recs))
	}
	return found
}

// mirrorDiskUsage returns mirror_bytes of sandpit df.
func (d *Daemon) mirrorDiskUsage(t testing.TB) int64 {
	t.Helper()
	r := d.MustRun(t, "--format", "json", "df")
	var du api.DiskUsage
	if err := json.Unmarshal([]byte(r.Stdout), &du); err != nil {
		t.Fatalf("read the output of df: %v\n%s", err, r)
	}
	if du.MirrorBytes == nil {
		t.Fatalf("df has no mirror_bytes; is the mirror off?\n%s", r)
	}
	return *du.MirrorBytes
}

// imageStore returns the image store of the Docker Engine of a sandbox:
// "containerd" or "classic".
func (d *Daemon) imageStore(t testing.TB, sandbox string) string {
	t.Helper()
	out := d.Sh(t, sandbox, "docker info --format '{{json .DriverStatus}}'")
	if strings.Contains(out, "io.containerd.snapshotter") {
		return "containerd"
	}
	return "classic"
}

// TestMirror checks the registry mirror of the gateway with the Docker
// Engine of a sandbox. A FakeNet serves a private registry as Docker Hub,
// with HTTP basic authentication. Only the daemon has the credentials, in
// its Docker config.json. The test checks:
//
//   - the guest set-up: the hosts.toml file of sandpit-init,
//   - a docker pull through the mirror, with the credentials of the host,
//   - a pull in a second sandbox that gets the blobs from the cache,
//   - a pull with the deny-all preset, which fails with a mirror deny
//     record,
//   - the mirror in df and system info, and sandpit reset, which empties
//     the cache,
//   - mirror.host_credentials: false: the pull fails, and the registry gets
//     no Authorization header.
func TestMirror(t *testing.T) {
	f := NewFakeNet(t)
	reg := newFakeRegistry(t, f)
	hub := []string{"index.docker.io", "registry-1.docker.io"}
	// The daemon pulls the Docker template from Docker Hub with the same
	// proxy and keychain, so the fake registry and its credentials come only
	// after the pull.
	cfgDir := t.TempDir()
	d := NewDaemon(t, WithSettings(f.Settings()), WithEnv("DOCKER_CONFIG="+cfgDir))
	tpl := DockerTemplate()
	d.PullTemplateRef(t, tpl)
	for _, h := range hub {
		f.Handle(h, reg)
	}
	reg.writeDockerConfig(t, cfgDir, "https://index.docker.io/v1/")
	image := mirrorRepo + ":1"

	sb1 := d.Create(t, "shell", "--template", tpl, "--name", UniqueName("mr"), NewWorkspace(t))
	hosts := d.Sh(t, sb1.Name, "cat /etc/docker/certs.d/_default/hosts.toml")
	if !strings.HasPrefix(hosts, "# written by sandpit-init\n") || !strings.Contains(hosts, `[host."`+mirrorURL+`"]`) {
		t.Errorf("the guest hosts.toml is not the one of the mirror:\n%s", hosts)
	}
	store := d.imageStore(t, sb1.Name)
	t.Logf("the Docker Engine of the sandbox uses the %s image store", store)

	// The pull goes through the mirror, which adds the credentials of the
	// host.
	d.Sh(t, sb1.Name, "docker pull "+image)
	pulled1 := time.Now()
	if out := d.Sh(t, sb1.Name, "docker image inspect --format '{{json .RepoDigests}}' "+image); !strings.Contains(out, reg.digest) {
		t.Errorf("the pulled image has the digests %s, want %s", strings.TrimSpace(out), reg.digest)
	}
	reqs := registryRequests(f, hub...)
	var layerGet bool
	for _, r := range reqs {
		if !strings.HasPrefix(r.Header.Get("User-Agent"), mirrorUA) {
			t.Errorf("Docker Engine sent a request to the registry itself, not through the mirror:\n%s", describeRequests([]SeenRequest{r}))
		}
		if r.Method == http.MethodGet && strings.HasSuffix(r.Path, "/"+mirrorRepo+"/blobs/"+reg.layer) {
			layerGet = true
			if r.Header.Get("Authorization") != reg.authHeader() {
				t.Error("the mirror did not send the credentials of the host for the layer")
			}
		}
	}
	if !layerGet {
		t.Errorf("the registry got no GET for the layer %s; requests:\n%s", reg.layer, describeRequests(reqs))
	}
	d.waitMirrorRecord(t, sb1.Name, "the allowed manifest", func(r api.NetworkRecord) bool {
		return r.Host == "index.docker.io" && r.Decision == "allow" && strings.Contains(str(r.Path), "/"+mirrorRepo+"/manifests/")
	})

	// df and system info show the mirror and its cache.
	cached := d.mirrorDiskUsage(t)
	if cached <= 0 {
		t.Errorf("df shows %d bytes in the mirror after a pull", cached)
	}
	if out := d.MustRun(t, "df").Stdout; !strings.Contains(out, "mirror") {
		t.Errorf("df has no mirror row:\n%s", out)
	}
	if out := d.MustRun(t, "system", "info").Stdout; !strings.Contains(out, "on at "+mirrorURL) {
		t.Errorf("system info has no mirror line:\n%s", out)
	}

	// A second sandbox gets the blobs from the cache. The mirror asks the
	// registry only for the manifest, which checks the policy and the
	// credentials.
	sb2 := d.Create(t, "shell", "--template", tpl, "--name", UniqueName("mr"), NewWorkspace(t))
	before := len(registryRequests(f, hub...))
	d.Sh(t, sb2.Name, "docker pull "+image)
	after := registryRequests(f, hub...)[before:]
	if gets := blobGets(after); len(gets) > 0 {
		t.Errorf("the second pull got blobs from the registry, not from the cache:\n%s", describeRequests(gets))
	}
	if len(after) == 0 {
		t.Error("the second pull sent no request to the registry; the mirror must check the manifest")
	}
	d.waitMirrorRecord(t, sb2.Name, "a layer from the cache", func(r api.NetworkRecord) bool {
		return strings.HasSuffix(str(r.Path), "/blobs/"+reg.layer) && strings.Contains(str(r.Reason), "cache")
	})
	if got := d.mirrorDiskUsage(t); got != cached {
		t.Errorf("the cache has %d bytes after the second pull, want %d", got, cached)
	}

	// With the deny-all preset, the mirror cannot reach the registry. The
	// tags and the cache that the sandbox used in the last TagTTL do not
	// need the registry, so the test waits for them to expire.
	time.Sleep(time.Until(pulled1.Add(mirrorTagTTL)))
	d.MustRun(t, "policy", "init", "--preset", "deny-all")
	d.Sh(t, sb1.Name, "docker rmi "+image)
	before = len(registryRequests(f, hub...))
	if r := d.Exec(t, sb1.Name, "docker", "pull", image); r.Code == 0 {
		t.Errorf("docker pull worked with the deny-all preset: %s", r)
	}
	if n := registryRequests(f, hub...)[before:]; len(n) > 0 {
		t.Errorf("the registry got requests with the deny-all preset:\n%s", describeRequests(n))
	}
	deny := d.waitMirrorRecord(t, sb1.Name, "the deny of Docker Hub", func(r api.NetworkRecord) bool {
		return r.Host == "index.docker.io" && r.Decision == "deny"
	})
	if !strings.Contains(str(deny.Reason), "registry mirror") {
		t.Errorf("the deny record does not name the registry mirror: %q", str(deny.Reason))
	}

	// Reset removes the sandboxes, resets the policy and empties the
	// cache.
	r := d.MustRun(t, "reset", "-f")
	if !strings.Contains(r.Stderr, "The cache of the registry mirror is empty") {
		t.Errorf("reset does not tell about the mirror:\n%s", r)
	}
	if got := d.mirrorDiskUsage(t); got != 0 {
		t.Errorf("the cache has %d bytes after reset, want 0", got)
	}
	if ents, err := os.ReadDir(filepath.Join(d.Paths.MirrorDir(), "blobs", "sha256")); err == nil && len(ents) > 0 {
		t.Errorf("the cache folder has %d blobs after reset", len(ents))
	}

	// With mirror.host_credentials: false, the mirror sends no
	// credentials, and the guest has none. The pull of the private image
	// fails. The setting applies at once.
	d.WriteSettings(t, mergeMaps(f.Settings(), map[string]any{"mirror": map[string]any{"host_credentials": false}}))
	d.Reload(t)
	if out := d.MustRun(t, "system", "info").Stdout; !strings.Contains(out, "host credentials off") {
		t.Errorf("system info does not show host credentials off:\n%s", out)
	}
	sb3 := d.Create(t, "shell", "--template", tpl, "--name", UniqueName("mr"), NewWorkspace(t))
	before = len(registryRequests(f, hub...))
	if r := d.Exec(t, sb3.Name, "docker", "pull", image); r.Code == 0 {
		t.Errorf("docker pull of the private image worked with mirror.host_credentials false: %s", r)
	}
	after = registryRequests(f, hub...)[before:]
	var fromMirror bool
	for _, r := range after {
		if r.Header.Get("Authorization") != "" {
			t.Errorf("the registry got an Authorization header with mirror.host_credentials false:\n%s", describeRequests([]SeenRequest{r}))
		}
		if strings.HasPrefix(r.Header.Get("User-Agent"), mirrorUA) {
			fromMirror = true
		}
	}
	if !fromMirror {
		t.Errorf("the mirror sent no request to the registry; requests:\n%s", describeRequests(after))
	}
}

// TestMirrorAllRegistries checks that the Docker Engine of a sandbox sends
// the pulls of other registries than Docker Hub to the mirror. Only the
// containerd image store reads the hosts.toml file of sandpit-init, and
// it adds ?ns=REGISTRY to each request. The classic image store sends only
// the pulls of Docker Hub to the mirror (--registry-mirror), so the test
// skips with it.
func TestMirrorAllRegistries(t *testing.T) {
	f := NewFakeNet(t)
	reg := newFakeRegistry(t, f)
	f.Handle("ghcr.io", reg)
	cfgDir := t.TempDir()
	reg.writeDockerConfig(t, cfgDir, "ghcr.io")
	d := NewDaemon(t, WithSettings(f.Settings()), WithEnv("DOCKER_CONFIG="+cfgDir))
	tpl := DockerTemplate()
	d.PullTemplateRef(t, tpl)
	sb := d.Create(t, "shell", "--template", tpl, "--name", UniqueName("mr"), NewWorkspace(t))
	if store := d.imageStore(t, sb.Name); store != "containerd" {
		t.Skipf("the Docker Engine of the sandbox uses the %s image store, which does not read hosts.toml", store)
	}

	image := "ghcr.io/" + mirrorRepo + ":1"
	d.Sh(t, sb.Name, "docker pull "+image)
	reqs := f.RequestsTo("ghcr.io")
	for _, r := range reqs {
		if !strings.HasPrefix(r.Header.Get("User-Agent"), mirrorUA) {
			t.Errorf("Docker Engine sent a request to ghcr.io itself, not through the mirror:\n%s", describeRequests([]SeenRequest{r}))
		}
	}
	if len(blobGets(reqs)) == 0 {
		t.Errorf("the registry got no blob request from the mirror; requests:\n%s", describeRequests(reqs))
	}
	// The mirror knows the registry only from the ns value of the request.
	d.waitMirrorRecord(t, sb.Name, "ghcr.io", func(r api.NetworkRecord) bool {
		return r.Host == "ghcr.io" && r.Decision == "allow"
	})
}
