package mirror

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

const (
	testUser  = "mirror-user"
	testPass  = "mirror-pass-1"
	testToken = "test-registry-token"
	testHost  = "example.com"
)

// hit is one request that the test registry got.
type hit struct {
	Method, Host, Path, UA string
	Auth                   bool
}

// testRegistry is the registry of go-containerregistry behind a TLS server
// with basic auth, or with a bearer token from auth.example.com.
type testRegistry struct {
	t      *testing.T
	srv    *httptest.Server
	reg    http.Handler
	bearer bool

	mu   sync.Mutex
	hits []hit
	// cdn holds the files of cdn.example.com by path. It needs no
	// credentials.
	cdn map[string][]byte
	// hook can answer a request before the registry. It returns true when
	// it answered.
	hook func(w http.ResponseWriter, r *http.Request) bool
	// pre is hook before the check of the credentials.
	pre func(w http.ResponseWriter, r *http.Request) bool
}

func newTestRegistry(t *testing.T, bearer bool) *testRegistry {
	t.Helper()
	tr := &testRegistry{t: t, bearer: bearer, reg: registry.New(registry.Logger(log.New(io.Discard, "", 0)))}
	tr.srv = httptest.NewTLSServer(http.HandlerFunc(tr.serve))
	t.Cleanup(tr.srv.Close)
	return tr
}

func (tr *testRegistry) serve(w http.ResponseWriter, r *http.Request) {
	user, pass, basicOK := r.BasicAuth()
	basicOK = basicOK && user == testUser && pass == testPass
	bearerOK := r.Header.Get("Authorization") == "Bearer "+testToken
	tr.mu.Lock()
	tr.hits = append(tr.hits, hit{Method: r.Method, Host: r.Host, Path: r.URL.Path, UA: r.Header.Get("User-Agent"), Auth: r.Header.Get("Authorization") != ""})
	hook, pre := tr.hook, tr.pre
	cdn := tr.cdn[r.URL.Path]
	tr.mu.Unlock()
	if pre != nil && pre(w, r) {
		return
	}
	if r.Host == "cdn.example.com" {
		if cdn == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(cdn)))
		w.Write(cdn)
		return
	}
	if r.URL.Path == "/token" {
		if !basicOK {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"token": testToken, "expires_in": 300})
		return
	}
	switch {
	case tr.bearer && !bearerOK:
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.example.com/token",service="example.com"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	case !tr.bearer && !basicOK:
		w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if hook != nil && hook(w, r) {
		return
	}
	tr.reg.ServeHTTP(w, r)
}

func (tr *testRegistry) setCDN(path string, b []byte) {
	tr.mu.Lock()
	if tr.cdn == nil {
		tr.cdn = map[string][]byte{}
	}
	tr.cdn[path] = b
	tr.mu.Unlock()
}

func (tr *testRegistry) setHook(h func(w http.ResponseWriter, r *http.Request) bool) {
	tr.mu.Lock()
	tr.hook = h
	tr.mu.Unlock()
}

func (tr *testRegistry) setPre(h func(w http.ResponseWriter, r *http.Request) bool) {
	tr.mu.Lock()
	tr.pre = h
	tr.mu.Unlock()
}

// take returns the requests since the last call and forgets them.
func (tr *testRegistry) take() []hit {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	h := tr.hits
	tr.hits = nil
	return h
}

// transport dials the test server for each host and trusts its
// certificate (example.com and *.example.com).
func (tr *testRegistry) transport() *http.Transport {
	pool := x509.NewCertPool()
	pool.AddCert(tr.srv.Certificate())
	addr := tr.srv.Listener.Addr().String()
	return &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
	}
}

func (tr *testRegistry) pushOptions() []remote.Option {
	return []remote.Option{
		remote.WithTransport(tr.transport()),
		remote.WithAuth(&authn.Basic{Username: testUser, Password: testPass}),
	}
}

// pushImage pushes a random image to example.com/<repoTag>.
func (tr *testRegistry) pushImage(repoTag string) v1.Image {
	tr.t.Helper()
	img, err := random.Image(3000, 2)
	if err != nil {
		tr.t.Fatal(err)
	}
	tr.push(repoTag, img)
	return img
}

func (tr *testRegistry) push(repoTag string, img v1.Image) {
	tr.t.Helper()
	ref, err := name.ParseReference(testHost + "/" + repoTag)
	if err != nil {
		tr.t.Fatal(err)
	}
	if err := remote.Write(ref, img, tr.pushOptions()...); err != nil {
		tr.t.Fatalf("push %s: %v", repoTag, err)
	}
}

// pushIndex pushes a random index with two images.
func (tr *testRegistry) pushIndex(repoTag string) v1.ImageIndex {
	tr.t.Helper()
	ii, err := random.Index(1000, 1, 2)
	if err != nil {
		tr.t.Fatal(err)
	}
	ref, err := name.ParseReference(testHost + "/" + repoTag)
	if err != nil {
		tr.t.Fatal(err)
	}
	if err := remote.WriteIndex(ref, ii, tr.pushOptions()...); err != nil {
		tr.t.Fatalf("push %s: %v", repoTag, err)
	}
	return ii
}

// pushBlob pushes a blob with the given content to example.com/<repo>.
func (tr *testRegistry) pushBlob(repo string, b []byte) v1.Hash {
	tr.t.Helper()
	r, err := name.NewRepository(testHost + "/" + repo)
	if err != nil {
		tr.t.Fatal(err)
	}
	l := static.NewLayer(b, types.DockerLayer)
	if err := remote.WriteLayer(r, l, tr.pushOptions()...); err != nil {
		tr.t.Fatalf("push blob: %v", err)
	}
	d, _ := l.Digest()
	return d
}

// policyRT is the upstream transport of the tests. It refuses the hosts of
// deny with a *DeniedError, as the gateway does.
type policyRT struct {
	base http.RoundTripper
	deny func(host string) bool
	n    atomic.Int64
}

func (p *policyRT) RoundTrip(r *http.Request) (*http.Response, error) {
	p.n.Add(1)
	if p.deny != nil && p.deny(r.URL.Hostname()) {
		return nil, &DeniedError{Host: r.URL.Hostname(), RuleID: "builtin:deny-all", Reason: "test"}
	}
	return p.base.RoundTrip(r)
}

func denyHost(hosts ...string) func(string) bool {
	return func(h string) bool {
		for _, x := range hosts {
			if h == x {
				return true
			}
		}
		return false
	}
}

// testKeychain gives the test credentials for example.com and nothing for
// other registries.
type testKeychain struct{ calls atomic.Int64 }

func (k *testKeychain) Resolve(r authn.Resource) (authn.Authenticator, error) {
	k.calls.Add(1)
	if r.RegistryStr() == testHost {
		return &authn.Basic{Username: testUser, Password: testPass}, nil
	}
	return authn.Anonymous, nil
}

// clock is a fake clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fixture is a mirror with a test registry and a guest-side server.
type fixture struct {
	t     *testing.T
	m     *Mirror
	reg   *testRegistry
	clock *clock
	kc    *testKeychain
	max   atomic.Int64
	creds atomic.Bool

	mu   sync.Mutex
	recs []Access
}

type fixtureOpts struct {
	bearer bool
}

func newFixture(t *testing.T, fo fixtureOpts) *fixture {
	t.Helper()
	f := &fixture{t: t, reg: newTestRegistry(t, fo.bearer), clock: newClock(), kc: &testKeychain{}}
	f.max.Store(1 << 30)
	f.creds.Store(true)
	f.m = f.open(t.TempDir())
	return f
}

func (f *fixture) open(dir string) *Mirror {
	f.t.Helper()
	m, err := Open(Options{
		Dir:             dir,
		MaxBytes:        f.max.Load,
		HostCredentials: f.creds.Load,
		Keychain:        f.kc,
		hooks:           &testHooks{now: f.clock.Now, freeBytes: func(string) (int64, error) { return 1 << 40, nil }},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { m.Close() })
	return m
}

func (f *fixture) record(a Access) {
	f.mu.Lock()
	f.recs = append(f.recs, a)
	f.mu.Unlock()
}

// records returns the Access records since the last call.
func (f *fixture) records() []Access {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.recs
	f.recs = nil
	return r
}

// guest starts a guest-side server with a new handler of the mirror.
func (f *fixture) guest(deny func(string) bool) *httptest.Server {
	f.t.Helper()
	up := &policyRT{base: f.reg.transport(), deny: deny}
	srv := httptest.NewServer(f.m.Handler(up, f.record))
	f.t.Cleanup(srv.Close)
	return srv
}

// do sends one request of a guest.
func do(t *testing.T, srv *httptest.Server, method, path string, hdr http.Header) (*http.Response, []byte, error) {
	t.Helper()
	req, err := http.NewRequest(method, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp, b, err
}

// mustDo is do for a request that must give a complete answer.
func mustDo(t *testing.T, srv *httptest.Server, method, path string, hdr http.Header) (*http.Response, []byte) {
	t.Helper()
	resp, b, err := do(t, srv, method, path, hdr)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return resp, b
}

// nsRT adds ns=example.com to each request of a go-containerregistry
// client, as dockerd does for a hosts.toml mirror.
type nsRT struct {
	base http.RoundTripper
	ns   string
}

func (n nsRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	q := r.URL.Query()
	q.Set("ns", n.ns)
	r.URL.RawQuery = q.Encode()
	return n.base.RoundTrip(r)
}

// pull pulls an image through the guest-side server with
// go-containerregistry, reads all its blobs and checks them.
func pull(t *testing.T, srv *httptest.Server, repoTag string) v1.Image {
	t.Helper()
	host := strings.TrimPrefix(srv.URL, "http://")
	ref, err := name.ParseReference(host+"/"+repoTag, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	img, err := remote.Image(ref, remote.WithTransport(nsRT{base: srv.Client().Transport, ns: testHost}))
	if err != nil {
		t.Fatalf("pull %s: %v", repoTag, err)
	}
	if _, err := img.RawConfigFile(); err != nil {
		t.Fatalf("pull config: %v", err)
	}
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range layers {
		rc, err := l.Compressed()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			t.Fatalf("read layer: %v", err)
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("read layer: %v", err)
		}
	}
	return img
}

// blobPaths returns the names of the blob files in the cache.
func (f *fixture) blobFiles() []string {
	f.t.Helper()
	return dirNames(f.t, f.m.blobDir)
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ds, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range ds {
		out = append(out, d.Name())
	}
	return out
}

// imageDigests returns the digests of the manifest, the config and the
// layers of an image.
func imageDigests(t *testing.T, img v1.Image) (manifest v1.Hash, blobs []v1.Hash) {
	t.Helper()
	manifest, err := img.Digest()
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := img.ConfigName()
	if err != nil {
		t.Fatal(err)
	}
	blobs = append(blobs, cfg)
	layers, err := img.Layers()
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range layers {
		d, err := l.Digest()
		if err != nil {
			t.Fatal(err)
		}
		blobs = append(blobs, d)
	}
	return manifest, blobs
}

// gets returns the GET requests for manifests and blobs.
func gets(hs []hit) []hit {
	var out []hit
	for _, h := range hs {
		if h.Method == http.MethodGet && (strings.Contains(h.Path, "/manifests/") || strings.Contains(h.Path, "/blobs/")) {
			out = append(out, h)
		}
	}
	return out
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func blobFile(m *Mirror, d v1.Hash) string { return filepath.Join(m.blobDir, d.Hex) }

func writeFile(p string, b []byte) error { return os.WriteFile(p, b, 0o600) }

func readFile(p string) ([]byte, error) { return os.ReadFile(p) }

func httptestServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}
