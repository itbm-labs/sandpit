package gateway

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/mirror"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Public test addresses of the registry, its token server and its CDN.
const (
	ipRegistry = "34.100.0.30"
	ipAuth     = "34.100.0.31"
	ipCDN      = "34.100.0.32"
)

const mirrorPolicy = `default: deny-all
rules:
  - allow: network
    id: registry
    hosts: ["registry.example", "auth.example", "get-only.example"]
  - allow: http
    id: get-only
    hosts: ["get-only.example"]
    methods: [GET]
`

// testToken is the bearer token of the fake token server.
const testToken = "registry-token-1"

// guestSecret is a header value of the guest. No upstream request may
// carry it.
const guestSecret = "guest-secret-value-1"

// fakeRegistry is a small registry with one image: test/app:v1 with one
// blob. With bearer, it asks for a token from auth.example. With redirect,
// a blob GET answers 307 to the CDN.
type fakeRegistry struct {
	manifest, blob             []byte
	manifestDigest, blobDigest string
	bearer, redirect           bool
	// corrupt makes a blob GET send other data of the same size.
	corrupt bool

	mu   sync.Mutex
	hits []string // "METHOD host path"
	bad  []string // a request that carried a guest value
	ua   []string
}

func newFakeRegistry() *fakeRegistry {
	blob := []byte("layer data of the test image")
	bsum := sha256.Sum256(blob)
	r := &fakeRegistry{blob: blob, blobDigest: "sha256:" + hex.EncodeToString(bsum[:])}
	r.manifest = []byte(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",` +
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"` + r.blobDigest + `","size":` + strconv.Itoa(len(blob)) + `},` +
		`"layers":[]}`)
	msum := sha256.Sum256(r.manifest)
	r.manifestDigest = "sha256:" + hex.EncodeToString(msum[:])
	return r
}

func (r *fakeRegistry) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hits = append(r.hits, req.Method+" "+req.Host+" "+req.URL.Path)
	r.ua = append(r.ua, req.Header.Get("User-Agent"))
	for k, v := range req.Header {
		if strings.Contains(strings.Join(v, ","), guestSecret) {
			r.bad = append(r.bad, k)
		}
	}
	if strings.Contains(req.URL.RawQuery, guestSecret) {
		r.bad = append(r.bad, "query")
	}
}

func (r *fakeRegistry) count(method, path string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, h := range r.hits {
		f := strings.Fields(h)
		if f[0] == method && f[2] == path {
			n++
		}
	}
	return n
}

func (r *fakeRegistry) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.record(req)
	if r.bearer && req.Header.Get("Authorization") != "Bearer "+testToken {
		w.Header().Set("WWW-Authenticate", `Bearer realm="https://auth.example/token",service="registry.example"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch req.URL.Path {
	case "/v2/":
		w.WriteHeader(http.StatusOK)
	case "/v2/test/app/manifests/v1", "/v2/test/app/manifests/" + r.manifestDigest:
		w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
		w.Header().Set("Docker-Content-Digest", r.manifestDigest)
		w.Header().Set("Content-Length", strconv.Itoa(len(r.manifest)))
		if req.Method == http.MethodGet {
			_, _ = w.Write(r.manifest)
		}
	case "/v2/test/app/blobs/" + r.blobDigest:
		if r.redirect && req.Method == http.MethodGet {
			http.Redirect(w, req, "https://cdn.example/blob", http.StatusTemporaryRedirect)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(r.blob)))
		w.Header().Set("Docker-Content-Digest", r.blobDigest)
		if req.Method == http.MethodGet {
			blob := r.blob
			if r.corrupt {
				blob = []byte(strings.ToUpper(string(blob)))
			}
			_, _ = w.Write(blob)
		}
	default:
		http.NotFound(w, req)
	}
}

// tokenServer is auth.example and cdn.example.
func (r *fakeRegistry) tokenServer(w http.ResponseWriter, req *http.Request) {
	r.record(req)
	switch req.URL.Path {
	case "/token":
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"token":"`+testToken+`"}`)
	case "/blob":
		_, _ = w.Write(r.blob)
	default:
		http.NotFound(w, req)
	}
}

// openMirror opens a mirror with no host credentials in a test folder.
func openMirror(t *testing.T) *mirror.Mirror {
	t.Helper()
	m, err := mirror.Open(mirror.Options{
		Dir:      t.TempDir(),
		MaxBytes: func() int64 { return 1 << 30 },
		Keychain: authn.NewMultiKeychain(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

func withMirror(m *mirror.Mirror) harnessOpt {
	return func(_ *harness, o *Options) { o.Mirror = m }
}

func withSandboxName(name string) harnessOpt {
	return func(h *harness, _ *Options) { h.sb.Name = name }
}

// mirrorHarness starts a gateway with the mirror and the fake registry at
// registry.example, auth.example and cdn.example. The upstream connections
// give the public address that the gateway dialled as their remote
// address.
func mirrorHarness(t *testing.T, policyYAML string, m *mirror.Mirror, reg *fakeRegistry, opts ...harnessOpt) *harness {
	t.Helper()
	h := newHarness(t, policyYAML, append([]harnessOpt{withMirror(m), withDialRemote()}, opts...)...)
	h.upstreamTLS(ipRegistry, reg, "registry.example", "get-only.example")
	h.upstreamTLS(ipAuth, http.HandlerFunc(reg.tokenServer), "auth.example")
	h.upstreamTLS(ipCDN, http.HandlerFunc(reg.tokenServer), "cdn.example")
	return h
}

const mirrorBase = "http://" + netconf.MirrorName + ":5000"

func manifestURL(ns string) string {
	return mirrorBase + "/v2/test/app/manifests/v1?ns=" + ns
}

func blobURL(reg *fakeRegistry, ns string) string {
	return mirrorBase + "/v2/test/app/blobs/" + reg.blobDigest + "?ns=" + ns
}

// mirrorRecords returns the audit records of the mirror for a path.
func (h *harness) mirrorRecords(path string) []audit.Record {
	return h.records(func(r audit.Record) bool { return r.PathType == audit.PathMirror && r.Path == path })
}

// waitMirrorRecords waits until there are n mirror records for the path.
func (h *harness) waitMirrorRecords(path string, n int) []audit.Record {
	h.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rs := h.mirrorRecords(path)
		if len(rs) >= n {
			return rs
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("got %d mirror records for %s, want %d: %+v", len(rs), path, n, h.records(func(audit.Record) bool { return true }))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestMirrorDNS(t *testing.T) {
	for _, on := range []bool{true, false} {
		var opts []harnessOpt
		if on {
			opts = append(opts, withMirror(openMirror(t)))
		}
		h := newHarness(t, mirrorPolicy, opts...)
		if ip, ok := h.guestLookup(netconf.MirrorName); !ok || ip != netconf.GatewayIP.String() {
			t.Errorf("mirror on=%v: %s resolves to %q, %v", on, netconf.MirrorName, ip, ok)
		}
	}
	if !strings.Contains(netconf.NoProxy, netconf.MirrorName) {
		t.Errorf("NO_PROXY %q does not have %s", netconf.NoProxy, netconf.MirrorName)
	}
	if netconf.MirrorURL != "http://"+netconf.MirrorName+":"+strconv.Itoa(netconf.MirrorPort) {
		t.Errorf("MirrorURL %q", netconf.MirrorURL)
	}
}

// With no mirror, each way to the mirror is denied with the rule of the
// sandbox network.
func TestMirrorOff(t *testing.T) {
	h := newHarness(t, mirrorPolicy)
	c := h.open(netip.AddrPortFrom(netconf.GatewayIP, netconf.MirrorPort).String())
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "GET /v2/ HTTP/1.1\r\nHost: registry.sandpit.internal:5000\r\n\r\n")
	if b, _ := io.ReadAll(c); len(b) != 0 {
		t.Errorf("the gateway answered with no mirror: %q", b)
	}
	r := h.waitRecord("direct deny", func(r audit.Record) bool {
		return r.Host == netconf.MirrorName && r.PathType == audit.PathTCP
	})
	if r.Decision != "deny" || r.RuleID != policy.RuleGateway || r.Port != netconf.MirrorPort {
		t.Errorf("record %+v", r)
	}

	resp, body := get(t, h.proxyClient(), http.MethodGet, mirrorBase+"/v2/", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleGateway) {
		t.Errorf("absolute form: %d %q", resp.StatusCode, body)
	}
	r = h.waitRecord("forward deny", func(r audit.Record) bool {
		return r.Host == netconf.MirrorName && r.PathType == audit.PathForward
	})
	if r.Decision != "deny" || r.RuleID != policy.RuleGateway || r.Path != "/v2/" || r.Status != http.StatusForbidden {
		t.Errorf("record %+v", r)
	}
	if len(h.records(func(r audit.Record) bool { return r.PathType == audit.PathMirror })) != 0 {
		t.Error("mirror records with no mirror")
	}
}

// A sandbox with NoMirror (mirror.enabled was off at its start) gets the
// deny of a gateway with no mirror, also when the gateway has a mirror.
func TestMirrorOffForSandbox(t *testing.T) {
	reg := newFakeRegistry()
	noMirror := func(h *harness, _ *Options) { h.sb.NoMirror = true }
	h := mirrorHarness(t, mirrorPolicy, openMirror(t), reg, noMirror)
	c := h.open(netip.AddrPortFrom(netconf.GatewayIP, netconf.MirrorPort).String())
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "GET /v2/ HTTP/1.1\r\nHost: registry.sandpit.internal:5000\r\n\r\n")
	if b, _ := io.ReadAll(c); len(b) != 0 {
		t.Errorf("the gateway answered for a sandbox with no mirror: %q", b)
	}
	r := h.waitRecord("direct deny", func(r audit.Record) bool {
		return r.Host == netconf.MirrorName && r.PathType == audit.PathTCP
	})
	if r.Decision != "deny" || r.RuleID != policy.RuleGateway || r.Port != netconf.MirrorPort {
		t.Errorf("record %+v", r)
	}
	resp, body := get(t, h.proxyClient(), http.MethodGet, manifestURL("registry.example"), nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleGateway) {
		t.Errorf("absolute form: %d %q", resp.StatusCode, body)
	}
	h.waitRecord("forward deny", func(r audit.Record) bool {
		return r.Host == netconf.MirrorName && r.PathType == audit.PathForward && r.RuleID == policy.RuleGateway
	})
	reg.mu.Lock()
	hits := len(reg.hits)
	reg.mu.Unlock()
	if hits != 0 {
		t.Errorf("the registry got %d requests", hits)
	}
	if len(h.records(func(r audit.Record) bool { return r.PathType == audit.PathMirror })) != 0 {
		t.Error("mirror records for a sandbox with no mirror")
	}
}

// The mirror pulls through the gateway: the version check, a manifest by
// tag and a blob, each with one audit record. The token request goes
// through the policy too, and no guest header goes upstream.
func TestMirrorPull(t *testing.T) {
	reg := newFakeRegistry()
	reg.bearer = true
	m := openMirror(t)
	h := mirrorHarness(t, mirrorPolicy, m, reg)
	c := h.client(false)
	hdr := map[string]string{"Authorization": "Bearer " + guestSecret, "X-Guest": guestSecret}

	resp, body := get(t, c, http.MethodGet, mirrorBase+"/v2/", nil, hdr)
	if resp.StatusCode != http.StatusOK || body != "{}" {
		t.Fatalf("/v2/: %d %q", resp.StatusCode, body)
	}
	r := h.waitMirrorRecords("/v2/", 1)[0]
	if r.Decision != "allow" || r.RuleID != ruleMirror || r.Host != netconf.MirrorName || r.Port != netconf.MirrorPort ||
		r.Method != http.MethodGet || r.Status != http.StatusOK || r.BytesReceived != 2 || r.Sandbox != sandboxName {
		t.Errorf("/v2/ record %+v", r)
	}

	resp, body = get(t, c, http.MethodGet, manifestURL("registry.example"), nil, hdr)
	if resp.StatusCode != http.StatusOK || body != string(reg.manifest) || resp.Header.Get("Docker-Content-Digest") != reg.manifestDigest {
		t.Fatalf("manifest: %d %q", resp.StatusCode, body)
	}
	r = h.waitMirrorRecords("/v2/test/app/manifests/v1", 1)[0]
	if r.Decision != "allow" || r.RuleID != "registry" || r.Host != "registry.example" || r.Port != 443 ||
		r.IP != ipRegistry || r.Status != http.StatusOK || r.BytesReceived != int64(len(reg.manifest)) {
		t.Errorf("manifest record %+v", r)
	}
	if !strings.Contains(r.Reason, "registry.example/test/app:v1") {
		t.Errorf("manifest reason %q", r.Reason)
	}
	if reg.count(http.MethodGet, "/token") == 0 {
		t.Error("the mirror did not get a token")
	}

	blobPath := "/v2/test/app/blobs/" + reg.blobDigest
	resp, body = get(t, c, http.MethodGet, blobURL(reg, "registry.example"), nil, hdr)
	if resp.StatusCode != http.StatusOK || body != string(reg.blob) {
		t.Fatalf("blob: %d %q", resp.StatusCode, body)
	}
	r = h.waitMirrorRecords(blobPath, 1)[0]
	if r.Decision != "allow" || r.RuleID != "registry" || r.Status != http.StatusOK || r.BytesReceived != int64(len(reg.blob)) {
		t.Errorf("blob record %+v", r)
	}
	gets := reg.count(http.MethodGet, blobPath)

	// The second GET comes from the cache, with no upstream GET.
	if m.Usage() == 0 {
		t.Skip("the mirror kept nothing: the disk has less free space than mirror.MinFreeBytes")
	}
	resp, body = get(t, c, http.MethodGet, blobURL(reg, "registry.example"), nil, hdr)
	if resp.StatusCode != http.StatusOK || body != string(reg.blob) {
		t.Fatalf("cached blob: %d %q", resp.StatusCode, body)
	}
	if n := reg.count(http.MethodGet, blobPath); n != gets {
		t.Errorf("the cached blob made %d upstream GETs", n-gets)
	}
	r = h.waitMirrorRecords(blobPath, 2)[1]
	if r.Decision != "allow" || r.RuleID != ruleMirror || !strings.Contains(r.Reason, "from its cache") || r.Host != "registry.example" {
		t.Errorf("cached blob record %+v", r)
	}

	reg.mu.Lock()
	defer reg.mu.Unlock()
	if len(reg.bad) != 0 {
		t.Errorf("upstream requests carried guest values in %q", reg.bad)
	}
	for _, ua := range reg.ua {
		if !strings.HasPrefix(ua, mirror.UserAgent) {
			t.Errorf("upstream User-Agent %q", ua)
		}
	}
	// One record for each guest request, and no query in any record.
	all := h.records(func(r audit.Record) bool { return r.PathType == audit.PathMirror })
	if len(all) != 4 {
		t.Errorf("%d mirror records for 4 requests: %+v", len(all), all)
	}
	for _, r := range all {
		if strings.Contains(r.Path, "?") || strings.Contains(r.Reason, "ns=") || strings.Contains(r.Reason, guestSecret) {
			t.Errorf("record with query or guest data: %+v", r)
		}
	}
}

// localManifest is a mirror.LocalImages with the manifest of a fake
// registry.
type localManifest struct{ reg *fakeRegistry }

func (l localManifest) LocalManifest(registry, repo, ref string) (string, string, []byte, bool) {
	ok := registry == "registry.example" && repo == "test/app" && ref == "v1"
	return l.reg.manifestDigest, "application/vnd.oci.image.manifest.v1+json", l.reg.manifest, ok
}

func (localManifest) LocalBlob(string, string, string) (io.ReadSeekCloser, int64, bool) {
	return nil, 0, false
}

// Only a sandbox with LocalImages gets an image of the host, and the audit
// record says where it came from.
func TestMirrorLocalImages(t *testing.T) {
	reg := newFakeRegistry()
	m, err := mirror.Open(mirror.Options{Dir: t.TempDir(), Keychain: authn.NewMultiKeychain(), Local: localManifest{reg}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	for _, local := range []bool{true, false} {
		h := mirrorHarness(t, mirrorPolicy, m, reg, func(h *harness, _ *Options) { h.sb.LocalImages = func() bool { return local } })
		reg.mu.Lock()
		reg.hits = nil
		reg.mu.Unlock()
		resp, body := get(t, h.client(false), http.MethodGet, manifestURL("registry.example"), nil, nil)
		if resp.StatusCode != http.StatusOK || body != string(reg.manifest) {
			t.Fatalf("local %v: manifest %d %q", local, resp.StatusCode, body)
		}
		r := h.waitMirrorRecords("/v2/test/app/manifests/v1", 1)[0]
		reg.mu.Lock()
		hits := len(reg.hits)
		reg.mu.Unlock()
		if local != (hits == 0) || local != strings.Contains(r.Reason, "from the template store of the host") {
			t.Errorf("local %v: %d upstream requests, reason %q", local, hits, r.Reason)
		}
	}
}

// The policy has no decision about an image of the host, because no request
// leaves the host. An image that the host does not have still gets the
// decision of the policy.
func TestMirrorLocalImagesDenyAll(t *testing.T) {
	reg := newFakeRegistry()
	m, err := mirror.Open(mirror.Options{Dir: t.TempDir(), Keychain: authn.NewMultiKeychain(), Local: localManifest{reg}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	h := mirrorHarness(t, "default: deny-all\n", m, reg, func(h *harness, _ *Options) { h.sb.LocalImages = func() bool { return true } })
	c := h.client(false)
	resp, body := get(t, c, http.MethodGet, manifestURL("registry.example"), nil, nil)
	if resp.StatusCode != http.StatusOK || body != string(reg.manifest) {
		t.Errorf("image of the host: %d %q", resp.StatusCode, body)
	}
	resp, body = get(t, c, http.MethodGet, blobURL(reg, "registry.example"), nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "DENIED") {
		t.Errorf("blob that the host does not have: %d %q", resp.StatusCode, body)
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	if len(reg.hits) != 0 {
		t.Errorf("the registry got %d requests", len(reg.hits))
	}
}

// A deny-all sandbox gets 403 DENIED from the mirror, also for a blob that
// another sandbox put in the cache, and the registry gets no request.
func TestMirrorDenyAll(t *testing.T) {
	reg := newFakeRegistry()
	m := openMirror(t)
	allowed := mirrorHarness(t, mirrorPolicy, m, reg)
	resp, _ := get(t, allowed.client(false), http.MethodGet, blobURL(reg, "registry.example"), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("blob for the allowed sandbox: %d", resp.StatusCode)
	}

	h := mirrorHarness(t, "default: deny-all\n", m, reg, withSandboxName("deny-box"))
	c := h.client(false)
	for _, u := range []string{manifestURL("registry.example"), blobURL(reg, "registry.example")} {
		resp, body := get(t, c, http.MethodGet, u, nil, nil)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "DENIED") ||
			!strings.Contains(body, "Blocked by Sandpit policy: registry.example (rule "+policy.RulePresetDefault+")") {
			t.Errorf("%s: %d %q", u, resp.StatusCode, body)
		}
	}
	for _, p := range []string{"/v2/test/app/manifests/v1", "/v2/test/app/blobs/" + reg.blobDigest} {
		rs := h.waitMirrorRecords(p, 1)
		var mine []audit.Record
		for _, r := range rs {
			if r.Sandbox == "deny-box" {
				mine = append(mine, r)
			}
		}
		if len(mine) != 1 {
			t.Fatalf("%s: %d records of the deny-all sandbox", p, len(mine))
		}
		r := mine[0]
		if r.Decision != "deny" || r.RuleID != policy.RulePresetDefault || r.Host != "registry.example" || r.Port != 443 ||
			r.Status != http.StatusForbidden || !strings.Contains(r.Reason, "registry mirror needed registry.example:443") {
			t.Errorf("%s: record %+v", p, r)
		}
	}
	if h.dialed(ipRegistry + ":443") {
		t.Error("the gateway of the deny-all sandbox dialled the registry")
	}
}

// A redirect and a token request go through the policy: a host that the
// policy refuses gives 403 DENIED and a deny record for that host.
func TestMirrorHopsDenied(t *testing.T) {
	t.Run("redirect", func(t *testing.T) {
		reg := newFakeRegistry()
		reg.redirect = true
		h := mirrorHarness(t, mirrorPolicy, openMirror(t), reg)
		resp, body := get(t, h.client(false), http.MethodGet, blobURL(reg, "registry.example"), nil, nil)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "cdn.example") {
			t.Fatalf("blob: %d %q", resp.StatusCode, body)
		}
		r := h.waitMirrorRecords("/v2/test/app/blobs/"+reg.blobDigest, 1)[0]
		if r.Decision != "deny" || r.Host != "cdn.example" || r.RuleID != policy.RulePresetDefault ||
			!strings.Contains(r.Reason, "registry.example/test/app@"+reg.blobDigest) {
			t.Errorf("record %+v", r)
		}
		if h.dialed(ipCDN + ":443") {
			t.Error("the gateway dialled the CDN")
		}
	})
	t.Run("token", func(t *testing.T) {
		reg := newFakeRegistry()
		reg.bearer = true
		const policyNoAuth = "default: deny-all\nrules:\n  - allow: network\n    id: registry\n    hosts: [\"registry.example\"]\n"
		h := mirrorHarness(t, policyNoAuth, openMirror(t), reg)
		resp, body := get(t, h.client(false), http.MethodGet, manifestURL("registry.example"), nil, nil)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "auth.example") {
			t.Fatalf("manifest: %d %q", resp.StatusCode, body)
		}
		r := h.waitMirrorRecords("/v2/test/app/manifests/v1", 1)[0]
		if r.Decision != "deny" || r.Host != "auth.example" {
			t.Errorf("record %+v", r)
		}
		if h.dialed(ipAuth + ":443") {
			t.Error("the gateway dialled the token server")
		}
	})
	t.Run("http rule", func(t *testing.T) {
		// Only GET is allowed: the HEAD request for the tag is refused.
		reg := newFakeRegistry()
		h := mirrorHarness(t, mirrorPolicy, openMirror(t), reg)
		resp, body := get(t, h.client(false), http.MethodGet, manifestURL("get-only.example"), nil, nil)
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "get-only.example") {
			t.Fatalf("manifest: %d %q", resp.StatusCode, body)
		}
		r := h.waitMirrorRecords("/v2/test/app/manifests/v1", 1)[0]
		if r.Decision != "deny" || r.Host != "get-only.example" {
			t.Errorf("record %+v", r)
		}
		if reg.count(http.MethodHead, "/v2/test/app/manifests/v1") != 0 {
			t.Error("the HEAD request reached the registry")
		}
	})
}

// An allowed redirect: the record names the registry and its address,
// not the address of the redirect host.
func TestMirrorRedirectAllowed(t *testing.T) {
	const policyYAML = "default: deny-all\nrules:\n  - allow: network\n    id: registry\n    hosts: [\"registry.example\", \"cdn.example\"]\n"
	reg := newFakeRegistry()
	reg.redirect = true
	h := mirrorHarness(t, policyYAML, openMirror(t), reg)
	resp, body := get(t, h.client(false), http.MethodGet, blobURL(reg, "registry.example"), nil, nil)
	if resp.StatusCode != http.StatusOK || body != string(reg.blob) {
		t.Fatalf("blob: %d %q", resp.StatusCode, body)
	}
	if !h.dialed(ipCDN + ":443") {
		t.Error("the gateway did not dial the CDN")
	}
	r := h.waitMirrorRecords("/v2/test/app/blobs/"+reg.blobDigest, 1)[0]
	if r.Decision != "allow" || r.Host != "registry.example" || r.IP != ipRegistry || !strings.Contains(r.Reason, "3 requests") {
		t.Errorf("record %+v", r)
	}
}

// Absolute-form requests and CONNECT tunnels for the mirror name on the
// forward proxy go to the mirror. Other ports and https are denied.
func TestMirrorForwardProxy(t *testing.T) {
	reg := newFakeRegistry()
	h := mirrorHarness(t, mirrorPolicy, openMirror(t), reg)
	pc := h.proxyClient()

	resp, body := get(t, pc, http.MethodGet, manifestURL("registry.example"), nil, nil)
	if resp.StatusCode != http.StatusOK || body != string(reg.manifest) {
		t.Fatalf("absolute form: %d %q", resp.StatusCode, body)
	}
	r := h.waitMirrorRecords("/v2/test/app/manifests/v1", 1)[0]
	if r.Decision != "allow" || r.Host != "registry.example" || r.RuleID != "registry" {
		t.Errorf("record %+v", r)
	}

	resp, body = get(t, pc, http.MethodGet, "http://"+netconf.MirrorName+"/v2/", nil, nil)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, policy.RuleGateway) {
		t.Errorf("port 80: %d %q", resp.StatusCode, body)
	}

	// A CONNECT tunnel to the mirror.
	c := h.open(netip.AddrPortFrom(netconf.GatewayIP, netconf.ProxyPort).String())
	br := bufio.NewReader(c)
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, "CONNECT registry.sandpit.internal:5000 HTTP/1.1\r\nHost: registry.sandpit.internal:5000\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT: %v %v", resp, err)
	}
	resp, body = rawRequest(t, c, br, "GET /v2/ HTTP/1.1\r\nHost: registry.sandpit.internal:5000\r\n\r\n")
	if resp.StatusCode != http.StatusOK || body != "{}" {
		t.Errorf("GET in the tunnel: %d %q", resp.StatusCode, body)
	}
	h.waitMirrorRecords("/v2/", 1)

	// CONNECT to another port of the name.
	c2 := h.open(netip.AddrPortFrom(netconf.GatewayIP, netconf.ProxyPort).String())
	resp, _ = rawRequest(t, c2, bufio.NewReader(c2), "CONNECT registry.sandpit.internal:443 HTTP/1.1\r\nHost: registry.sandpit.internal:443\r\n\r\n")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("CONNECT to port 443: %d", resp.StatusCode)
	}
	r = h.waitRecord("CONNECT deny", func(r audit.Record) bool {
		return r.Host == netconf.MirrorName && r.Port == 443 && r.PathType == audit.PathForward
	})
	if r.Decision != "deny" || r.RuleID != policy.RuleGateway {
		t.Errorf("CONNECT record %+v", r)
	}
	if h.res.looked(netconf.MirrorName) {
		t.Error("the gateway resolved the mirror name on the host")
	}
}

// Requests that the mirror does not serve get 404 and a record with the
// mirror rule, and they make no upstream request.
func TestMirrorRefusedRequest(t *testing.T) {
	reg := newFakeRegistry()
	h := mirrorHarness(t, mirrorPolicy, openMirror(t), reg)
	c := h.client(false)
	resp, _ := get(t, c, http.MethodGet, mirrorBase+"/v2/test/app/tags/list?ns=registry.example", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("tags list: %d", resp.StatusCode)
	}
	resp, _ = get(t, c, http.MethodPut, mirrorBase+"/v2/test/app/manifests/v1", strings.NewReader("x"), nil)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", resp.StatusCode)
	}
	r := h.waitMirrorRecords("/v2/test/app/tags/list", 1)[0]
	if r.Decision != "allow" || r.RuleID != ruleMirror || r.Status != http.StatusNotFound || !strings.Contains(r.Reason, "does not serve") {
		t.Errorf("record %+v", r)
	}
	r = h.waitMirrorRecords("/v2/test/app/manifests/v1", 1)[0]
	if r.Method != http.MethodPut || r.Status != http.StatusMethodNotAllowed {
		t.Errorf("record %+v", r)
	}
	if h.dialed(ipRegistry + ":443") {
		t.Error("a refused request reached the registry")
	}
}

// A blob whose data does not agree with its digest: the mirror stops the
// response, and the audit record tells why.
func TestMirrorDigestMismatch(t *testing.T) {
	reg := newFakeRegistry()
	reg.corrupt = true
	m := openMirror(t)
	h := mirrorHarness(t, mirrorPolicy, m, reg)
	req, err := http.NewRequest(http.MethodGet, blobURL(reg, "registry.example"), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The gateway closes the connection: the guest gets no answer, or an
	// answer with a short body.
	if resp, err := h.client(false).Do(req); err == nil {
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err == nil {
			t.Errorf("the guest got a whole answer: %d %q", resp.StatusCode, b)
		}
	}
	r := h.waitMirrorRecords("/v2/test/app/blobs/"+reg.blobDigest, 1)[0]
	if r.Decision != "allow" || r.RuleID != "registry" || !strings.Contains(r.Reason, "stopped before the end") ||
		!strings.Contains(r.Reason, "digest") {
		t.Errorf("record %+v", r)
	}
	if m.Usage() != 0 {
		t.Errorf("the mirror kept %d bytes of a bad blob", m.Usage())
	}
}

// A registry that the policy allows but the host cannot resolve: the guest
// gets 502, and the record has the decision of the policy.
func TestMirrorResolveFailure(t *testing.T) {
	const policyYAML = "default: deny-all\nrules:\n  - allow: network\n    id: registry\n    hosts: [\"missing.example\"]\n"
	h := mirrorHarness(t, policyYAML, openMirror(t), newFakeRegistry())
	resp, _ := get(t, h.client(false), http.MethodGet, manifestURL("missing.example"), nil, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("manifest: %d, want 502", resp.StatusCode)
	}
	r := h.waitMirrorRecords("/v2/test/app/manifests/v1", 1)[0]
	if r.Decision != "allow" || r.RuleID != "registry" || r.Host != "missing.example" || r.Status != http.StatusBadGateway ||
		!strings.Contains(r.Reason, "The mirror answered 502") {
		t.Errorf("record %+v", r)
	}
}

func TestMirrorWhat(t *testing.T) {
	cases := map[string]mirror.Access{
		"the version check (/v2/)":                {Kind: mirror.KindPing},
		"the manifest r.example/a/b:v1":           {Kind: mirror.KindManifest, Registry: "r.example", Repo: "a/b", Ref: "v1"},
		"the blob r.example/a@sha256:00":          {Kind: mirror.KindBlob, Registry: "r.example", Repo: "a", Ref: "sha256:00"},
		"a request that it does not serve":        {Kind: mirror.KindOther},
		"the manifest r.example/a@sha256:" + "ab": {Kind: mirror.KindManifest, Registry: "r.example", Repo: "a", Ref: "sha256:ab"},
	}
	for want, a := range cases {
		if got := mirrorWhat(a); got != want {
			t.Errorf("mirrorWhat(%+v) = %q, want %q", a, got, want)
		}
	}
}

// remoteConn is a test connection that gives the address that the gateway
// dialled as its remote address, as a real upstream connection does.
type remoteConn struct {
	net.Conn
	remote net.Addr
}

func (c *remoteConn) RemoteAddr() net.Addr { return c.remote }

// withDialRemote makes the upstream connections of the test give the
// dialled address as the remote address.
func withDialRemote() harnessOpt {
	return func(_ *harness, o *Options) {
		inner := o.Dial
		o.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := inner(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			ap, perr := netip.ParseAddrPort(addr)
			if perr != nil {
				return c, nil
			}
			return &remoteConn{Conn: c, remote: net.TCPAddrFromAddrPort(ap)}, nil
		}
	}
}

// dialCount counts the dials to addr.
func (h *harness) dialCount(addr string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, d := range h.dials {
		if d == addr {
			n++
		}
	}
	return n
}

// The mirror uses an open registry connection again while the policy
// allows its address. When a rule denies the address, the gateway closes
// the connection and dials an address that the policy allows.
func TestMirrorReusedConn(t *testing.T) {
	const ipRegistry2 = "34.100.0.33"
	reg := newFakeRegistry()
	h := mirrorHarness(t, mirrorPolicy, openMirror(t), reg)
	h.mu.Lock()
	local := h.routes[ipRegistry+":443"]
	h.mu.Unlock()
	h.route(ipRegistry2+":443", local)
	h.res.set("registry.example", ipRegistry, ipRegistry2)
	c := h.client(false)

	resp, _ := get(t, c, http.MethodGet, manifestURL("registry.example"), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("manifest: %d", resp.StatusCode)
	}
	resp, _ = get(t, c, http.MethodGet, blobURL(reg, "registry.example"), nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("blob: %d", resp.StatusCode)
	}
	if n := h.dialCount(ipRegistry + ":443"); n != 1 {
		t.Errorf("%d dials to %s for two requests, want 1", n, ipRegistry)
	}
	r := h.waitMirrorRecords("/v2/test/app/blobs/"+reg.blobDigest, 1)[0]
	if r.IP != ipRegistry {
		t.Errorf("blob record IP %q, want %s", r.IP, ipRegistry)
	}

	if _, err := h.engine.AddRule(policy.Rule{Action: policy.Deny, Kind: policy.KindNetwork, Hosts: []string{ipRegistry}}); err != nil {
		t.Fatal(err)
	}
	const missing = "/v2/test/app/manifests/missing"
	resp, _ = get(t, c, http.MethodGet, mirrorBase+missing+"?ns=registry.example", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("manifest after the deny rule: %d, want 404 from the registry", resp.StatusCode)
	}
	if !h.dialed(ipRegistry2 + ":443") {
		t.Errorf("the gateway did not dial %s", ipRegistry2)
	}
	if n := h.dialCount(ipRegistry + ":443"); n != 1 {
		t.Errorf("%d dials to the denied address %s", n, ipRegistry)
	}
	r = h.waitMirrorRecords(missing, 1)[0]
	if r.IP != ipRegistry2 || r.Decision != "allow" {
		t.Errorf("record after the deny rule %+v", r)
	}
}
