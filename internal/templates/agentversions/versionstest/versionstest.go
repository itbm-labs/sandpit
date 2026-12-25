// Package versionstest has a fake of the vendors of the agents for tests:
// the npm registry, the GitHub API, the download host of Kiro CLI and the
// update service of the Antigravity CLI.
package versionstest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Registry answers requests as the vendors. It is an http.RoundTripper, so
// a test needs no network and no certificate.
type Registry struct {
	t testing.TB

	mu       sync.Mutex
	answers  map[string]answer
	requests []string
	hold     chan struct{}
}

type answer struct {
	status int
	body   []byte
}

// New returns a Registry with no version. It answers each request with the
// status 404.
func New(t testing.TB) *Registry {
	return &Registry{t: t, answers: map[string]answer{}}
}

// Set sets the answer for a URL.
func (r *Registry) Set(url string, status int, body string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers[url] = answer{status, []byte(body)}
}

// Body returns the body of the answer for a URL.
func (r *Registry) Body(url string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.answers[url].body)
}

// Hold makes the next requests wait until the test calls release, or until
// the context of the request ends.
func (r *Registry) Hold() (release func()) {
	c := make(chan struct{})
	r.mu.Lock()
	r.hold = c
	r.mu.Unlock()
	return sync.OnceFunc(func() {
		r.mu.Lock()
		r.hold = nil
		r.mu.Unlock()
		close(c)
	})
}

// Requests returns the URL of each request, and forgets them.
func (r *Registry) Requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.requests
	r.requests = nil
	return out
}

// RoundTrip answers a request.
func (r *Registry) RoundTrip(req *http.Request) (*http.Response, error) {
	url := req.URL.String()
	r.mu.Lock()
	r.requests = append(r.requests, url)
	a, ok := r.answers[url]
	hold := r.hold
	r.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-req.Context().Done():
			return nil, context.Cause(req.Context())
		}
	}
	if !ok {
		a = answer{status: http.StatusNotFound}
	}
	return &http.Response{
		StatusCode: a.status, ProtoMajor: 1, ProtoMinor: 1, Header: http.Header{},
		ContentLength: int64(len(a.body)), Body: io.NopCloser(bytes.NewReader(a.body)), Request: req,
	}, nil
}

// Manifest is the metadata of an npm package version.
type Manifest struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Dist                 Dist              `json:"dist"`
	Dependencies         map[string]string `json:"dependencies,omitempty"`
	OptionalDependencies map[string]string `json:"optionalDependencies,omitempty"`
}

// Dist is the archive of a package version.
type Dist struct {
	Integrity string `json:"integrity"`
	Tarball   string `json:"tarball"`
}

// ManifestURL is the URL of the metadata of a package version.
func ManifestURL(pkg, version string) string {
	return "https://registry.npmjs.org/" + pkg + "/" + version
}

// SetManifest sets the metadata of a package version.
func (r *Registry) SetManifest(m Manifest) {
	r.Set(ManifestURL(m.Name, m.Version), http.StatusOK, r.json(m))
}

// Change changes the metadata of a package version.
func (r *Registry) Change(pkg, version string, change func(m *Manifest)) {
	r.t.Helper()
	url := ManifestURL(pkg, version)
	var m Manifest
	if err := json.Unmarshal([]byte(r.Body(url)), &m); err != nil {
		r.t.Fatalf("the metadata of %s %s: %v", pkg, version, err)
	}
	change(&m)
	r.Set(url, http.StatusOK, r.json(m))
}

// Add adds a version of the agent of tp, with new checksums for its files.
// A dependency with its own versions keeps the one of the template. Add
// returns the release that the version must have.
func (r *Registry) Add(tp officialtemplates.Template, version string) officialtemplates.Release {
	r.t.Helper()
	tp = tp.Pinned()
	arg, err := tp.VersionArg()
	if err != nil {
		r.t.Fatal(err)
	}
	old, err := tp.Pins()
	if err != nil {
		r.t.Fatal(err)
	}
	args := map[string]string{arg: version}
	if pinned, err := tp.Release(); err == nil && tp.Name == "antigravity" {
		args[antigravityBuild] = "1234"
		if version == pinned.Version {
			args[antigravityBuild] = pinned.Args[antigravityBuild]
		}
	}
	pins, err := tp.PinsWith(args)
	if err != nil {
		r.t.Fatal(err)
	}
	deps := map[string]string{}
	for _, p := range pins {
		if p.Parent == "" {
			continue
		}
		deps[p.Dependency] = p.Version
		if p.Dependency != p.Package {
			deps[p.Dependency] = "npm:" + p.Package + "@" + p.Version
		}
	}
	type asset struct {
		URL    string `json:"browser_download_url"`
		Digest string `json:"digest"`
	}
	var assets []asset
	for i, p := range pins {
		sum := sha512.Sum512([]byte(p.URL))
		value := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
		if p.Package == "" {
			sum := sha256.Sum256([]byte(p.URL))
			value = hex.EncodeToString(sum[:])
		}
		if p.Algorithm == "sha512" {
			value = hex.EncodeToString(sum[:])
		}
		if p.URL == old[i].URL {
			value = p.Value
		}
		args[p.Arg] = value
		if p.VersionArg != "" {
			args[p.VersionArg] = p.Version
		}
		if arch := antigravityArch(p); arch != "" {
			r.Set(antigravityManifest(version, arch), http.StatusOK, r.json(map[string]string{"version": version, "url": p.URL, "sha512": value}))
			continue
		}
		if p.Package == "" {
			r.Set(p.URL+".sha256", http.StatusOK, value)
			assets = append(assets, asset{p.URL, "sha256:" + value})
			continue
		}
		m := Manifest{Name: p.Package, Version: p.Version, Dist: Dist{value, p.URL}}
		if p.Parent == "" {
			m.OptionalDependencies = deps
		}
		r.SetManifest(m)
	}
	if tp.Name == "docker-agent" {
		r.Set(githubReleases+"tags/"+version, http.StatusOK, r.json(map[string]any{"tag_name": version, "assets": assets}))
	}
	return officialtemplates.Release{Version: version, Args: args}
}

// antigravityBuild is the build argument with the number of the build of the
// Antigravity CLI.
const antigravityBuild = "ANTIGRAVITY_CLI_BUILD"

// antigravityArch returns the architecture of a pin of the Antigravity CLI,
// or "".
func antigravityArch(p officialtemplates.Pin) string {
	arch, ok := strings.CutPrefix(p.Arg, "ANTIGRAVITY_CLI_SHA512_")
	if !ok {
		return ""
	}
	return strings.ToLower(arch)
}

// antigravityManifest is the place of the manifest of a version in the
// Registry. The vendor has only the manifest of the newest version, at the
// URL with no version.
func antigravityManifest(version, arch string) string {
	return "https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/" + version + "linux_" + arch + ".json"
}

const githubReleases = "https://api.github.com/repos/docker/docker-agent/releases/"

// SetLatest makes a version of Add the newest one.
func (r *Registry) SetLatest(tp officialtemplates.Template, version string) {
	r.t.Helper()
	url := LatestURL(r.t, tp)
	switch tp.Name {
	case "kiro":
		r.Set(url, http.StatusOK, r.json(map[string]any{"version": version, "packages": []any{}}))
	case "docker-agent":
		r.Set(url, http.StatusOK, r.Body(githubReleases+"tags/"+version))
	case "antigravity":
		for _, arch := range []string{"amd64", "arm64"} {
			r.Set(antigravityManifest("", arch), http.StatusOK, r.Body(antigravityManifest(version, arch)))
		}
	default:
		r.Set(url, http.StatusOK, r.Body(strings.TrimSuffix(url, "latest")+version))
	}
}

// LatestURL is the URL that tells the newest version of the agent of tp.
func LatestURL(t testing.TB, tp officialtemplates.Template) string {
	t.Helper()
	switch tp.Name {
	case "kiro":
		return "https://prod.download.cli.kiro.dev/stable/latest/manifest.json"
	case "docker-agent":
		return githubReleases + "latest"
	case "antigravity":
		return antigravityManifest("", "amd64")
	}
	pins, err := tp.Pins()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(pins, func(p officialtemplates.Pin) bool { return p.Parent == "" })
	return ManifestURL(pins[i].Package, "latest")
}

func (r *Registry) json(v any) string { return JSON(r.t, v) }

// JSON returns v as JSON text.
func JSON(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
