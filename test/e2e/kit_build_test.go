//go:build e2e

package e2e

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// kitBuildTimeout is the longest time of one sandpit kit build: it makes a
// builder sandbox, starts Docker in it and pulls the kit frontend.
const kitBuildTimeout = 15 * time.Minute

// The kit folders of TestKitBuild. The workload kit builds on the image of
// the test template, which the test pushes to the fake ghcr.io.
const (
	builtWorkloadYAML = `# syntax=docker/sandbox-kit:3
schemaVersion: "3"
kind: workload
displayName: Built workload
version: "1.0.0"
provides: ["e2e-built@1.0.0"]
args:
  greeting:
    default: world
    pattern: "^[a-z]+$"
    buildArg: GREETING
`
	builtWorkloadRecipe = `FROM ` + kitRepo + `/kit-base:1
ARG GREETING=world
COPY payload.txt /opt/e2e/payload.txt
RUN mkdir -p /opt/e2e && echo "hello ${GREETING}" > /opt/e2e/greeting
`
	builtMixinYAML = `schemaVersion: "3"
kind: mixin
displayName: Built mixin
version: "1.0.0"
provides: ["e2e-built-mixin@1.0.0"]
`
	builtSetYAML = `schemaVersion: "3"
kind: set
displayName: Built set
version: "1.0.0"
kits:
  - ref: ` + kitRepo + `/built-wl:1
  - ref: ` + kitRepo + `/built-mx:1
`
)

// builtRef matches the default reference of a kit build.
var builtRef = regexp.MustCompile(`^sandpit\.invalid/kit/wl:[0-9a-f]{12}$`)

// stoppedBuilder matches the row of a stopped builder sandbox in sandpit ls.
var stoppedBuilder = regexp.MustCompile(`(?m)^sandpit-build-\S+ +builder +stopped `)

// TestKitBuild builds kit folders with sandpit kit build in a builder
// sandbox, with the pinned kit frontend from Docker Hub:
//
//   - a workload kit (a companion pair with a build argument) with
//     --layout: the kit goes to the kit store with the default reference,
//     and the layout has the kit descriptor;
//   - create --kit DIR,NAME=VALUE: the CLI uses the kit of the earlier
//     build, and the sandbox has the content of the build;
//   - a declaration-only mixin kit;
//   - a folder with kind: set that names the two kits in a registry: the
//     frontend makes one workload kit, and a sandbox runs on it.
//
// A FakeNet serves ghcr.io from a registry in the test, and Docker Hub
// from the real Docker Hub (for the frontend image).
func TestKitBuild(t *testing.T) {
	f := NewFakeNet(t)
	reg := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	f.Handle("ghcr.io", reg)
	hub := hubForwarder(t)
	for _, h := range []string{"registry-1.docker.io", "auth.docker.io", "index.docker.io"} {
		f.Handle(h, hub)
	}
	d := NewDaemon(t, WithSettings(f.Settings()))
	ctx, cancel := context.WithTimeout(context.Background(), 3*kitBuildTimeout)
	defer cancel()

	pushKitImages(t, reg, map[string]v1.Image{"kit-base:1": templateImage(t, d)})
	builder := DockerTemplate()
	d.PullTemplateRef(t, builder)

	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "wl", "wl.yaml"), builtWorkloadYAML)
	writeFile(t, filepath.Join(dir, "wl", "wl.dockerfile"), builtWorkloadRecipe)
	writeFile(t, filepath.Join(dir, "wl", "payload.txt"), "payload-from-the-folder\n")
	writeFile(t, filepath.Join(dir, "mx", "mx.yaml"), builtMixinYAML)
	writeFile(t, filepath.Join(dir, "team", "team.yaml"), builtSetYAML)
	build := func(args ...string) Result {
		t.Helper()
		full := append([]string{"--format", "json", "kit", "build", "--base", builder}, args...)
		r := d.RunWith(t, RunOptions{Timeout: kitBuildTimeout, Dir: dir}, full...)
		if r.Code != 0 {
			t.Fatalf("kit build: %s", r)
		}
		return r
	}

	// The workload kit, with a build argument and an OCI layout.
	wlLayout := filepath.Join(dir, "out", "wl")
	r := build("--arg", "greeting=there", "--layout", wlLayout, "./wl")
	var wl api.Kit
	if err := json.Unmarshal([]byte(r.Stdout), &wl); err != nil {
		t.Fatalf("kit build printed %q: %v", r.Stdout, err)
	}
	if !builtRef.MatchString(wl.Ref) || wl.Kind != api.KitKindWorkload || !strings.HasPrefix(wl.Digest, "sha256:") {
		t.Fatalf("the built kit is %+v", wl)
	}
	if !strings.Contains(r.Stderr, "Making the builder sandbox") || !strings.Contains(r.Stderr, "Wrote the OCI layout "+wlLayout) {
		t.Errorf("the build output has no builder or layout line:\n%s", r.Stderr)
	}
	wlImage := layoutKit(t, wlLayout, spec.KindWorkload)
	if got := imageDigest(t, wlImage); got != wl.Digest {
		t.Errorf("the layout has the image %s, the kit store %s", got, wl.Digest)
	}
	// The builder sandbox has the build cache for the next build. It stops
	// after the end of the command.
	Poll(t, 30*time.Second, "the builder sandbox stops", func() error {
		out := d.MustRun(t, "ls", "-a").Stdout
		if n := strings.Count(out, "sandpit-build-"); n > 1 || n != len(stoppedBuilder.FindAllString(out, -1)) {
			return fmt.Errorf("want one builder sandbox at most, and it must be stopped:\n%s", out)
		}
		return nil
	})

	// A create with the folder uses the kit of the build: the folder and
	// the build argument did not change.
	name := UniqueName("kb")
	r = d.RunWith(t, RunOptions{Timeout: kitBuildTimeout, Dir: dir},
		"--format", "json", "create", "shell", "--mode", "mountless", "--name", name, "--kit", "./wl,greeting=there")
	if r.Code != 0 {
		t.Fatalf("create with a kit folder: %s", r)
	}
	d.CleanupSandbox(t, name)
	if !strings.Contains(r.Stderr, "earlier build") || strings.Contains(r.Stderr, "Making the builder sandbox") {
		t.Errorf("the create built the folder again:\n%s", r.Stderr)
	}
	sb := d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if sb.Kit == nil || !slices.Equal(sb.Kit.Refs, []string{wl.Ref}) {
		t.Fatalf("the sandbox has the kits %+v, want %s", sb.Kit, wl.Ref)
	}
	if out := d.Sh(t, name, "cat /opt/e2e/greeting /opt/e2e/payload.txt"); out != "hello there\npayload-from-the-folder\n" {
		t.Errorf("the kit content is %q", out)
	}
	d.MustRun(t, "rm", "-f", name)

	// A declaration-only mixin.
	mxLayout := filepath.Join(dir, "out", "mx")
	r = build("--layout", mxLayout, "./mx")
	var mx api.Kit
	if err := json.Unmarshal([]byte(r.Stdout), &mx); err != nil || mx.Kind != api.KitKindMixin {
		t.Fatalf("the built mixin is %q: %v", r.Stdout, err)
	}
	mxImage := layoutKit(t, mxLayout, spec.KindMixin)

	// A set of the two kits, from the registry.
	pushKitImages(t, reg, map[string]v1.Image{"built-wl:1": wlImage, "built-mx:1": mxImage})
	r = build("-t", "e2e-team:1", "./team")
	var team api.Kit
	if err := json.Unmarshal([]byte(r.Stdout), &team); err != nil {
		t.Fatalf("kit build printed %q: %v", r.Stdout, err)
	}
	if team.Ref != "docker.io/library/e2e-team:1" || team.Kind != api.KitKindWorkload {
		t.Fatalf("the built set is %+v, want the workload docker.io/library/e2e-team:1", team)
	}
	name = UniqueName("kbs")
	if err := createKitSandbox(ctx, t, d, name, "", true, api.KitRefArgs{Ref: "e2e-team:1"}); err != nil {
		t.Fatalf("create a sandbox from the built set: %v", err)
	}
	d.WaitState(t, name, api.SandboxStateRunning, stateTimeout)
	if out := d.Sh(t, name, "cat /opt/e2e/greeting"); out != "hello there\n" {
		t.Errorf("the set has the greeting %q", out)
	}
}

// layoutKit reads the OCI layout dir of a kit build. The layout must have
// one image, with a kit descriptor of the kind kind.
func layoutKit(t *testing.T, dir, kind string) v1.Image {
	t.Helper()
	p, err := layout.FromPath(dir)
	if err != nil {
		t.Fatalf("read the layout %s: %v", dir, err)
	}
	idx, err := p.ImageIndex()
	if err != nil {
		t.Fatal(err)
	}
	im, err := idx.IndexManifest()
	if err != nil {
		t.Fatal(err)
	}
	if len(im.Manifests) != 1 || !im.Manifests[0].MediaType.IsImage() {
		t.Fatalf("the layout %s has the entries %+v, want one image", dir, im.Manifests)
	}
	img, err := p.Image(im.Manifests[0].Digest)
	if err != nil {
		t.Fatal(err)
	}
	m, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	raw := m.Annotations[spec.AnnotationDescriptor]
	d, err := spec.Decode([]byte(raw))
	if err != nil || d.Kind != kind {
		t.Fatalf("the layout %s has the descriptor %q (%v), want the kind %s", dir, raw, err, kind)
	}
	return img
}

// hubForwarder serves the Docker Hub names of a FakeNet from the real
// Docker Hub, so that BuildKit in a builder sandbox can pull the kit
// frontend. It follows the redirects of the blob downloads itself, so
// that the guest never needs the name of the content delivery network.
func hubForwarder(t *testing.T) http.Handler {
	t.Helper()
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if suite.upstreamCA != "" {
		b, err := os.ReadFile(suite.upstreamCA)
		if err != nil {
			t.Fatal(err)
		}
		pool.AppendCertsFromPEM(b)
	}
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSClientConfig:     &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 15 * time.Second,
	}
	t.Cleanup(tr.CloseIdleConnections)
	cl := &http.Client{Transport: tr, Timeout: kitBuildTimeout}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u := url.URL{Scheme: "https", Host: requestHost(r), Path: r.URL.Path, RawQuery: r.URL.RawQuery}
		req, err := http.NewRequestWithContext(r.Context(), r.Method, u.String(), r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, h := range []string{"Accept", "Authorization", "Range", "User-Agent", "Content-Type"} {
			if v := r.Header.Values(h); len(v) > 0 {
				req.Header[h] = v
			}
		}
		resp, err := cl.Do(req)
		if err != nil {
			http.Error(w, "hub forwarder: "+err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			switch http.CanonicalHeaderKey(k) {
			case "Connection", "Transfer-Encoding", "Keep-Alive":
				continue
			}
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
}
