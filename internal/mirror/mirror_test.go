package mirror

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// The first pull of an image goes to the registry with the host
// credentials, and the mirror keeps each manifest and blob.
func TestPullThrough(t *testing.T) {
	for _, bearer := range []bool{false, true} {
		t.Run(fmt.Sprintf("bearer=%v", bearer), func(t *testing.T) {
			f := newFixture(t, fixtureOpts{bearer: bearer})
			img := f.reg.pushImage("test/app:v1")
			f.reg.take()
			srv := f.guest(nil)
			got := pull(t, srv, "test/app:v1")
			want, blobs := imageDigests(t, img)
			if d, _ := got.Digest(); d != want {
				t.Fatalf("pulled digest %s, want %s", d, want)
			}
			hits := f.reg.take()
			var blobGets int
			for _, h := range hits {
				if !strings.HasPrefix(h.UA, UserAgent) {
					t.Errorf("upstream User-Agent %q, want the prefix %q", h.UA, UserAgent)
				}
				if h.Method == http.MethodGet && strings.Contains(h.Path, "/blobs/") {
					blobGets++
					if !h.Auth {
						t.Errorf("blob request without credentials: %s", h.Path)
					}
				}
			}
			if blobGets != len(blobs) {
				t.Errorf("%d upstream blob GETs, want %d: %+v", blobGets, len(blobs), hits)
			}
			// The manifest and all blobs are in the cache.
			var size int64
			for _, d := range append([]v1.Hash{want}, blobs...) {
				if !fileExists(blobFile(f.m, d)) {
					t.Errorf("no cache file for %s", d)
				}
				c, ok := f.m.lookup(Request{Registry: testHost, Repo: "test/app", Digest: d.String()})
				if !ok || !c.fresh {
					t.Errorf("no fresh cache entry for %s", d)
				}
				size += c.size
			}
			if f.m.Usage() != size {
				t.Errorf("usage %d, want %d", f.m.Usage(), size)
			}
			// One Access record for each guest request.
			var manifests, blobRecs int
			for _, a := range f.records() {
				switch a.Kind {
				case KindManifest:
					manifests++
				case KindBlob:
					blobRecs++
				default:
					continue
				}
				if a.Status != http.StatusOK || a.Registry != testHost || a.Repo != "test/app" || a.Cached || a.Error != "" {
					t.Errorf("record %+v", a)
				}
				if strings.Contains(a.Path, "ns=") {
					t.Errorf("record path has the query: %q", a.Path)
				}
			}
			if manifests == 0 || blobRecs != len(blobs) {
				t.Errorf("records: %d manifests, %d blobs", manifests, blobRecs)
			}
		})
	}
}

// A second sandbox gets the image from the cache: the registry gets no GET
// of a manifest or a blob, only a HEAD for the tag.
func TestCacheHitNoUpstreamGet(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	img := f.reg.pushImage("test/app:v1")
	pull(t, f.guest(nil), "test/app:v1")
	f.reg.take()
	f.records()

	got := pull(t, f.guest(nil), "test/app:v1")
	want, blobs := imageDigests(t, img)
	if d, _ := got.Digest(); d != want {
		t.Fatalf("pulled digest %s, want %s", d, want)
	}
	hits := f.reg.take()
	if g := gets(hits); len(g) != 0 {
		t.Errorf("upstream GETs on a cache hit: %+v", g)
	}
	var heads int
	for _, h := range hits {
		if h.Method == http.MethodHead {
			heads++
			if h.Path != "/v2/test/app/manifests/v1" {
				t.Errorf("unexpected upstream HEAD %s", h.Path)
			}
		}
	}
	if heads != 1 {
		t.Errorf("%d upstream HEADs, want 1 (the tag): %+v", heads, hits)
	}
	var cached int
	for _, a := range f.records() {
		if a.Kind == KindBlob {
			if !a.Cached || a.Status != http.StatusOK {
				t.Errorf("blob record %+v", a)
			}
			cached++
		}
	}
	if cached != len(blobs) {
		t.Errorf("%d cached blob records, want %d", cached, len(blobs))
	}
}

// A cache entry of one repository needs a HEAD request to the registry for
// another repository or registry. The mirror never sends a GET for it.
func TestCrossRepositoryHEAD(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	img := f.reg.pushImage("test/app:v1")
	pull(t, f.guest(nil), "test/app:v1")
	_, blobs := imageDigests(t, img)
	layer := blobs[1]
	// The registry of the test keeps blobs for all repositories. Make it
	// refuse the blobs of private/b, as a registry does for a repository
	// that does not have them.
	f.reg.setHook(func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/v2/private/b/") {
			w.WriteHeader(http.StatusNotFound)
			return true
		}
		return false
	})
	f.reg.take()
	f.records()
	srv := f.guest(nil)

	resp, body := mustDo(t, srv, http.MethodGet, "/v2/private/b/blobs/"+layer.String()+"?ns="+testHost, nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte(codeBlobUnknown)) {
		t.Errorf("other repository: %d %s", resp.StatusCode, body)
	}
	hits := f.reg.take()
	if g := gets(hits); len(g) != 0 {
		t.Errorf("upstream GETs: %+v", g)
	}
	if !hasHit(hits, http.MethodHead, "/v2/private/b/blobs/"+layer.String()) {
		t.Errorf("no upstream HEAD for the other repository: %+v", hits)
	}

	// A repository that the registry confirms gets the cache entry.
	resp, body = mustDo(t, srv, http.MethodGet, "/v2/shared/c/blobs/"+layer.String()+"?ns="+testHost, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Content-Digest") != layer.String() {
		t.Fatalf("confirmed repository: %d %s", resp.StatusCode, body)
	}
	hits = f.reg.take()
	if g := gets(hits); len(g) != 0 {
		t.Errorf("upstream GETs: %+v", g)
	}
	if !hasHit(hits, http.MethodHead, "/v2/shared/c/blobs/"+layer.String()) {
		t.Errorf("no upstream HEAD: %+v", hits)
	}
	if recs := f.records(); len(recs) != 2 || !recs[1].Cached || recs[0].Cached {
		t.Errorf("records %+v", recs)
	}
	// The source is now recorded: the next request needs no HEAD.
	mustDo(t, srv, http.MethodGet, "/v2/shared/c/blobs/"+layer.String()+"?ns="+testHost, nil)
	if hits := f.reg.take(); len(hits) != 0 {
		t.Errorf("upstream requests for a confirmed source: %+v", hits)
	}

	// Another registry: the keychain has no credentials for it, so the
	// registry answers 401 and the mirror 404.
	resp, _ = mustDo(t, srv, http.MethodGet, "/v2/test/app/blobs/"+layer.String()+"?ns=other.example.com", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("other registry: %d", resp.StatusCode)
	}
	hits = f.reg.take()
	if g := gets(hits); len(g) != 0 {
		t.Errorf("upstream GETs: %+v", g)
	}
	for _, h := range hits {
		if h.Host != "other.example.com" {
			t.Errorf("request to %s for another registry", h.Host)
		}
	}
}

func hasHit(hs []hit, method, path string) bool {
	for _, h := range hs {
		if h.Method == method && h.Path == path {
			return true
		}
	}
	return false
}

// A policy deny gives 403 DENIED, also for a cache entry and for a token
// request.
func TestDenied(t *testing.T) {
	t.Run("registry", func(t *testing.T) {
		f := newFixture(t, fixtureOpts{})
		f.reg.pushImage("test/app:v1")
		f.reg.take()
		srv := f.guest(denyHost(testHost))
		resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
		checkDenied(t, resp, body, testHost)
		if hits := f.reg.take(); len(hits) != 0 {
			t.Errorf("the registry got requests: %+v", hits)
		}
		recs := f.records()
		if len(recs) != 1 || recs[0].Status != http.StatusForbidden || !strings.Contains(recs[0].Error, "blocked by Sandpit policy") {
			t.Errorf("records %+v", recs)
		}
	})
	t.Run("cache", func(t *testing.T) {
		f := newFixture(t, fixtureOpts{})
		img := f.reg.pushImage("test/app:v1")
		pull(t, f.guest(nil), "test/app:v1")
		manifest, blobs := imageDigests(t, img)
		f.reg.take()
		srv := f.guest(denyHost(testHost))
		for _, p := range []string{"/v2/test/app/blobs/" + blobs[1].String(), "/v2/test/app/manifests/" + manifest.String()} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				resp, body := mustDo(t, srv, method, p+"?ns="+testHost, nil)
				if method == http.MethodHead {
					if resp.StatusCode != http.StatusForbidden {
						t.Errorf("HEAD %s: %d", p, resp.StatusCode)
					}
					continue
				}
				checkDenied(t, resp, body, testHost)
			}
		}
		if hits := f.reg.take(); len(hits) != 0 {
			t.Errorf("the registry got requests: %+v", hits)
		}
	})
	t.Run("token", func(t *testing.T) {
		f := newFixture(t, fixtureOpts{bearer: true})
		f.reg.pushImage("test/app:v1")
		srv := f.guest(denyHost("auth.example.com"))
		resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
		checkDenied(t, resp, body, "auth.example.com")
	})
}

func checkDenied(t *testing.T, resp *http.Response, body []byte, host string) {
	t.Helper()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403: %s", resp.StatusCode, body)
	}
	var e struct {
		Errors []struct{ Code, Message string } `json:"errors"`
	}
	if err := json.Unmarshal(body, &e); err != nil || len(e.Errors) != 1 {
		t.Fatalf("body %s: %v", body, err)
	}
	want := "Blocked by Sandpit policy: " + host + " (rule builtin:deny-all)"
	if e.Errors[0].Code != codeDenied || e.Errors[0].Message != want {
		t.Errorf("error %+v, want DENIED %q", e.Errors[0], want)
	}
}

// A blob or manifest that does not agree with its digest never reaches the
// guest as a complete answer, and never goes into the cache.
func TestDigestMismatch(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blob chunked=%v", chunked), func(t *testing.T) {
			f := newFixture(t, fixtureOpts{})
			content := make([]byte, 100<<10)
			rand.Read(content)
			d := f.reg.pushBlob("test/app", content)
			bad := bytes.Clone(content)
			bad[len(bad)-1] ^= 0xff
			f.reg.setHook(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/blobs/"+d.String()) {
					return false
				}
				if !chunked {
					w.Header().Set("Content-Length", fmt.Sprint(len(bad)))
				}
				w.WriteHeader(http.StatusOK)
				w.Write(bad[:len(bad)/2])
				w.(http.Flusher).Flush()
				w.Write(bad[len(bad)/2:])
				return true
			})
			srv := f.guest(nil)
			resp, body, err := do(t, srv, http.MethodGet, "/v2/test/app/blobs/"+d.String()+"?ns="+testHost, nil)
			if err == nil {
				t.Fatalf("the guest got a complete answer: %d, %d bytes", resp.StatusCode, len(body))
			}
			if bytes.Equal(body, bad) {
				t.Error("the guest got all the bad data")
			}
			waitFor(t, func() bool { return len(dirNames(t, f.m.tmpDir)) == 0 })
			if f.m.Usage() != 0 || len(f.blobFiles()) != 0 {
				t.Errorf("the cache kept bad data: usage %d, files %v", f.m.Usage(), f.blobFiles())
			}
		})
	}
	t.Run("manifest", func(t *testing.T) {
		f := newFixture(t, fixtureOpts{})
		img := f.reg.pushImage("test/app:v1")
		manifest, _ := imageDigests(t, img)
		other := f.reg.pushImage("test/other:v1")
		raw, _ := other.RawManifest()
		mt, _ := other.MediaType()
		f.reg.setHook(func(w http.ResponseWriter, r *http.Request) bool {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/manifests/"+manifest.String()) {
				w.Header().Set("Content-Type", string(mt))
				w.Write(raw)
				return true
			}
			return false
		})
		srv := f.guest(nil)
		resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/"+manifest.String()+"?ns="+testHost, nil)
		if resp.StatusCode != http.StatusBadGateway || !bytes.Contains(body, []byte("does not agree with its digest")) {
			t.Errorf("status %d: %s", resp.StatusCode, body)
		}
		if f.m.Usage() != 0 {
			t.Errorf("usage %d", f.m.Usage())
		}
	})
}

// waitFor waits until cond is true, at most 20 seconds.
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 2000; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

// A full blob from the cache is checked again. A bad file is dropped.
func TestCacheCorruption(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	content := make([]byte, 80<<10)
	rand.Read(content)
	d := f.reg.pushBlob("test/app", content)
	srv := f.guest(nil)
	p := "/v2/test/app/blobs/" + d.String() + "?ns=" + testHost
	if resp, body := mustDo(t, srv, http.MethodGet, p, nil); resp.StatusCode != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("first get: %d", resp.StatusCode)
	}
	bad := bytes.Clone(content)
	bad[10] ^= 1
	if err := writeFile(blobFile(f.m, d), bad); err != nil {
		t.Fatal(err)
	}
	f.reg.take()
	if _, _, err := do(t, srv, http.MethodGet, p, nil); err == nil {
		t.Fatal("the guest got a complete answer from a bad cache file")
	}
	waitFor(t, func() bool { return f.m.Usage() == 0 })
	if resp, body := mustDo(t, srv, http.MethodGet, p, nil); resp.StatusCode != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("get after the drop: %d", resp.StatusCode)
	}
	if g := gets(f.reg.take()); len(g) != 1 {
		t.Errorf("upstream GETs after the drop: %+v", g)
	}
}

// Eviction removes the least recently used entries down to EvictPercent of
// the maximum size, after a write and in the periodic pass.
func TestEviction(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	const size = 10 << 10
	var ds []v1.Hash
	for i := 0; i < 5; i++ {
		b := make([]byte, size)
		rand.Read(b)
		ds = append(ds, f.reg.pushBlob("test/blobs", b))
	}
	f.max.Store(size*7/2 + 100) // three blobs fit, the goal is about 3.15 blobs
	srv := f.guest(nil)
	get := func(d v1.Hash) {
		t.Helper()
		f.clock.Add(time.Second)
		resp, _ := mustDo(t, srv, http.MethodGet, "/v2/test/blobs/blobs/"+d.String()+"?ns="+testHost, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("get %s: %d", d, resp.StatusCode)
		}
	}
	get(ds[0])
	get(ds[1])
	get(ds[2])
	get(ds[0]) // the cache hit makes blob 0 the most recently used
	if f.m.Usage() != 3*size {
		t.Fatalf("usage %d, want %d", f.m.Usage(), 3*size)
	}
	get(ds[3])
	if fileExists(blobFile(f.m, ds[1])) {
		t.Error("the least recently used blob is still in the cache")
	}
	for _, d := range []v1.Hash{ds[0], ds[2], ds[3]} {
		if !fileExists(blobFile(f.m, d)) {
			t.Errorf("blob %s was evicted", d)
		}
	}
	if u := f.m.Usage(); u != 3*size || u > f.max.Load() {
		t.Errorf("usage %d after the eviction", u)
	}
	if fileExists(f.m.metaPath(ds[1].Hex)) {
		t.Error("the record of an evicted blob is still there")
	}

	// A smaller maximum size applies at the next periodic pass.
	f.max.Store(size*2 + 100)
	f.m.periodic()
	if u := f.m.Usage(); u != size {
		t.Errorf("usage %d after the periodic pass, want %d", u, size)
	}
	if !fileExists(blobFile(f.m, ds[3])) {
		t.Error("the most recently used blob was evicted")
	}

	// A blob larger than the goal never goes into the cache.
	f.max.Store(size)
	get(ds[4])
	if fileExists(blobFile(f.m, ds[4])) {
		t.Error("a blob larger than the goal went into the cache")
	}

	// Maximum size 0: no cache, and the pass removes all entries.
	f.max.Store(0)
	f.m.periodic()
	if f.m.Usage() != 0 || len(f.blobFiles()) != 0 {
		t.Errorf("usage %d, files %v with no cache", f.m.Usage(), f.blobFiles())
	}
	f.reg.take()
	get(ds[0])
	get(ds[0])
	if g := gets(f.reg.take()); len(g) != 2 || f.m.Usage() != 0 {
		t.Errorf("with no cache: %d upstream GETs, usage %d", len(g), f.m.Usage())
	}
}

// Clear removes all entries, and the next request goes to the registry
// again.
func TestClear(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	img := f.reg.pushImage("test/app:v1")
	srv := f.guest(nil)
	pull(t, srv, "test/app:v1")
	before := f.m.Usage()
	if before == 0 {
		t.Fatal("empty cache")
	}
	freed, err := f.m.Clear()
	if err != nil || freed != before {
		t.Fatalf("Clear: %d, %v; want %d", freed, err, before)
	}
	if f.m.Usage() != 0 || len(f.blobFiles()) != 0 || len(dirNames(t, f.m.metaDir)) != 0 {
		t.Errorf("after Clear: usage %d, blobs %v, records %v", f.m.Usage(), f.blobFiles(), dirNames(t, f.m.metaDir))
	}
	f.reg.take()
	pull(t, srv, "test/app:v1")
	_, blobs := imageDigests(t, img)
	if g := gets(f.reg.take()); len(g) < len(blobs) {
		t.Errorf("upstream GETs after Clear: %+v", g)
	}
	if freed, err := f.m.Clear(); err != nil || freed != before {
		t.Errorf("second Clear: %d, %v", freed, err)
	}
	if freed, err := f.m.Clear(); err != nil || freed != 0 {
		t.Errorf("Clear of an empty cache: %d, %v", freed, err)
	}
}

// Tags come from the registry, with a memory cache of TagTTL. The disk
// never holds a tag.
func TestTagCache(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	img := f.reg.pushImage("test/app:v1")
	manifest, _ := imageDigests(t, img)
	srv := f.guest(nil)
	f.reg.take()
	head := func() {
		t.Helper()
		resp, _ := mustDo(t, srv, http.MethodHead, "/v2/test/app/manifests/v1?ns="+testHost, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Content-Digest") != manifest.String() {
			t.Fatalf("HEAD: %d %q", resp.StatusCode, resp.Header.Get("Docker-Content-Digest"))
		}
	}
	countHeads := func() int {
		n := 0
		for _, h := range f.reg.take() {
			if h.Method == http.MethodHead && h.Path == "/v2/test/app/manifests/v1" {
				n++
			}
		}
		return n
	}
	head()
	head()
	if n := countHeads(); n != 1 {
		t.Errorf("%d upstream HEADs in the tag TTL, want 1", n)
	}
	f.clock.Add(TagTTL)
	head()
	if n := countHeads(); n != 1 {
		t.Errorf("%d upstream HEADs after the tag TTL, want 1", n)
	}
	// The digest of the tag comes from the tag cache, but the manifest
	// comes from the registry: the record does not say cached.
	f.records()
	if resp, _ := mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	if recs := f.records(); len(recs) != 1 || recs[0].Cached {
		t.Errorf("records %+v", recs)
	}
	if !hasHit(f.reg.take(), http.MethodGet, "/v2/test/app/manifests/"+manifest.String()) {
		t.Error("no upstream GET for the manifest")
	}
	// A new tag value applies after TagTTL.
	img2 := f.reg.pushImage("test/app:v1")
	m2, _ := imageDigests(t, img2)
	f.clock.Add(TagTTL)
	resp, _ := mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
	if resp.Header.Get("Docker-Content-Digest") != m2.String() {
		t.Errorf("digest %q after a new push, want %s", resp.Header.Get("Docker-Content-Digest"), m2)
	}
	// No record or file has the tag.
	for _, n := range dirNames(t, f.m.metaDir) {
		b, err := readFile(f.m.metaDir + "/" + n)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(`"v1"`)) || bytes.Contains(b, []byte(":v1")) {
			t.Errorf("record %s holds the tag: %s", n, b)
		}
	}
}

// A source counts for SourceTTL. After that, a cache hit needs a HEAD
// request again.
func TestSourceExpiry(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	img := f.reg.pushImage("test/app:v1")
	_, blobs := imageDigests(t, img)
	pull(t, f.guest(nil), "test/app:v1")
	f.clock.Add(SourceTTL + time.Minute)
	f.reg.take()
	srv := f.guest(nil)
	// The tag HEAD confirms the manifest digest and the repository for
	// the policy, but not the old source of the layer.
	pull(t, srv, "test/app:v1")
	hits := f.reg.take()
	if g := gets(hits); len(g) != 0 {
		t.Errorf("upstream GETs: %+v", g)
	}
	for _, b := range blobs {
		if !hasHit(hits, http.MethodHead, "/v2/test/app/blobs/"+b.String()) {
			t.Errorf("no upstream HEAD for %s after SourceTTL: %+v", b, hits)
		}
	}
}

// A Range request gets the range from the cache, or from the registry with
// no cache write.
func TestRange(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	content := make([]byte, 64<<10)
	rand.Read(content)
	d1 := f.reg.pushBlob("test/app", content)
	other := make([]byte, 32<<10)
	rand.Read(other)
	d2 := f.reg.pushBlob("test/app", other)
	srv := f.guest(nil)
	mustDo(t, srv, http.MethodGet, "/v2/test/app/blobs/"+d1.String()+"?ns="+testHost, nil)
	f.reg.take()

	rng := http.Header{"Range": {"bytes=100-199"}}
	resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/app/blobs/"+d1.String()+"?ns="+testHost, rng)
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, content[100:200]) {
		t.Errorf("cached range: %d, %d bytes", resp.StatusCode, len(body))
	}
	if hits := f.reg.take(); len(hits) != 0 {
		t.Errorf("upstream requests for a cached range: %+v", hits)
	}

	usage := f.m.Usage()
	resp, body = mustDo(t, srv, http.MethodGet, "/v2/test/app/blobs/"+d2.String()+"?ns="+testHost, http.Header{"Range": {"bytes=1000-32767"}})
	if resp.StatusCode != http.StatusPartialContent || !bytes.Equal(body, other[1000:]) || resp.Header.Get("Content-Range") == "" {
		t.Errorf("upstream range: %d, %d bytes, %q", resp.StatusCode, len(body), resp.Header.Get("Content-Range"))
	}
	if f.m.Usage() != usage || fileExists(blobFile(f.m, d2)) {
		t.Error("the mirror kept a partial blob")
	}
	// A range form that the mirror does not pass gets the full blob.
	resp, body = mustDo(t, srv, http.MethodGet, "/v2/test/app/blobs/"+d2.String()+"?ns="+testHost, http.Header{"Range": {"bytes=0-1,5-6"}})
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, other) {
		t.Errorf("multiple ranges: %d, %d bytes", resp.StatusCode, len(body))
	}
	// HEAD of a cached blob.
	resp, _ = mustDo(t, srv, http.MethodHead, "/v2/test/app/blobs/"+d1.String()+"?ns="+testHost, nil)
	if resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len(content)) || resp.Header.Get("Docker-Content-Digest") != d1.String() {
		t.Errorf("HEAD: %d %d", resp.StatusCode, resp.ContentLength)
	}
}

// Requests that the mirror refuses, and answers of the registry that it
// maps.
func TestStatusCodes(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	img := f.reg.pushImage("test/app:v1")
	_, blobs := imageDigests(t, img)
	srv := f.guest(nil)
	cases := []struct {
		method, path string
		status       int
		code         string
	}{
		{http.MethodGet, "/v2/", http.StatusOK, ""},
		{http.MethodHead, "/v2/", http.StatusOK, ""},
		{http.MethodPost, "/v2/test/app/blobs/uploads/", http.StatusMethodNotAllowed, codeUnsupported},
		{http.MethodPut, "/v2/test/app/manifests/v1", http.StatusMethodNotAllowed, codeUnsupported},
		{http.MethodDelete, "/v2/test/app/manifests/v1", http.StatusMethodNotAllowed, codeUnsupported},
		{http.MethodGet, "/v2/_catalog", http.StatusNotFound, codeNameUnknown},
		{http.MethodGet, "/v2/test/app/tags/list", http.StatusNotFound, codeNameUnknown},
		{http.MethodGet, "/v2/test/app/referrers/" + blobs[0].String(), http.StatusNotFound, codeNameUnknown},
		{http.MethodGet, "/v1/search", http.StatusNotFound, codeNameUnknown},
		{http.MethodGet, "/v2/test/app/manifests/v1?ns=localhost:5000", http.StatusNotFound, codeNameUnknown},
		{http.MethodGet, "/v2/test/app/manifests/v1?ns=host.sandpit.internal", http.StatusNotFound, codeNameUnknown},
		{http.MethodGet, "/v2/test/app/manifests/v1?ns=bad_host", http.StatusBadRequest, codeNameInvalid},
		{http.MethodGet, "/v2/Test/app/manifests/v1?ns=" + testHost, http.StatusBadRequest, codeNameInvalid},
		{http.MethodGet, "/v2/test/app/blobs/v1?ns=" + testHost, http.StatusBadRequest, codeNameInvalid},
		{http.MethodGet, "/v2/test/app/manifests/v1?ns=" + testHost, http.StatusOK, ""},
		{http.MethodGet, "/v2/test/missing/manifests/v1?ns=" + testHost, http.StatusNotFound, codeManifestUnknown},
		{http.MethodGet, "/v2/test/app/blobs/sha256:" + strings.Repeat("0", 64) + "?ns=" + testHost, http.StatusNotFound, codeBlobUnknown},
	}
	for _, c := range cases {
		resp, body := mustDo(t, srv, c.method, c.path, nil)
		if resp.StatusCode != c.status {
			t.Errorf("%s %s: %d, want %d: %s", c.method, c.path, resp.StatusCode, c.status, body)
			continue
		}
		if resp.Header.Get("Docker-Distribution-Api-Version") != apiVersion {
			t.Errorf("%s %s: no API version header", c.method, c.path)
		}
		if c.code != "" && c.method != http.MethodHead && !bytes.Contains(body, []byte(`"code":"`+c.code+`"`)) {
			t.Errorf("%s %s: body %s, want code %s", c.method, c.path, body, c.code)
		}
		if c.path == "/v2/" && c.method == http.MethodGet && string(body) != "{}" {
			t.Errorf("ping body %q", body)
		}
	}

	// No host credentials: the registry answers 401, the mirror 404.
	f.creds.Store(false)
	srv2 := f.guest(nil)
	resp, body := mustDo(t, srv2, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
	if resp.StatusCode != http.StatusNotFound || !bytes.Contains(body, []byte(codeManifestUnknown)) {
		t.Errorf("no credentials: %d %s", resp.StatusCode, body)
	}
	f.creds.Store(true)

	for _, s := range []struct{ upstream, want int }{
		{http.StatusInternalServerError, http.StatusBadGateway},
		{http.StatusServiceUnavailable, http.StatusBadGateway},
		{http.StatusForbidden, http.StatusNotFound},
		{http.StatusTooManyRequests, http.StatusTooManyRequests},
		{http.StatusTeapot, http.StatusBadGateway},
	} {
		f.reg.setHook(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "/manifests/") {
				w.WriteHeader(s.upstream)
				return true
			}
			return false
		})
		resp, body := mustDo(t, f.guest(nil), http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
		if resp.StatusCode != s.want {
			t.Errorf("upstream %d: %d, want %d: %s", s.upstream, resp.StatusCode, s.want, body)
		}
	}
	f.reg.setHook(nil)

	// A connection error gives 502 with no detail of the error.
	up := &policyRT{base: failRT{}}
	srv3 := httptestServer(t, f.m.Handler(up, nil))
	resp, body = mustDo(t, srv3, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
	if resp.StatusCode != http.StatusBadGateway || bytes.Contains(body, []byte("secret-detail")) {
		t.Errorf("connection error: %d %s", resp.StatusCode, body)
	}
	// A nil transport refuses each request.
	srv4 := httptestServer(t, f.m.Handler(nil, nil))
	resp, _ = mustDo(t, srv4, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("nil transport: %d", resp.StatusCode)
	}
}

type failRT struct{}

func (failRT) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("dial tcp: secret-detail?token=abc")
}

// A manifest index and its manifests go through the mirror, and the
// mirror keeps the media type of each.
func TestIndex(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	ii := f.reg.pushIndex("test/multi:v1")
	idx, _ := ii.IndexManifest()
	want, _ := ii.Digest()
	srv := f.guest(nil)
	resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/multi/manifests/v1?ns="+testHost,
		http.Header{"Accept": {"application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json"}})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Content-Digest") != want.String() {
		t.Fatalf("index: %d %s", resp.StatusCode, body)
	}
	mt, _ := ii.MediaType()
	if resp.Header.Get("Content-Type") != string(mt) {
		t.Errorf("content type %q, want %q", resp.Header.Get("Content-Type"), mt)
	}
	for _, d := range idx.Manifests {
		resp, _ := mustDo(t, srv, http.MethodGet, "/v2/test/multi/manifests/"+d.Digest.String()+"?ns="+testHost, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != string(d.MediaType) {
			t.Errorf("manifest %s: %d %q", d.Digest, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		// HEAD from the cache gives the same headers.
		resp, _ = mustDo(t, srv, http.MethodHead, "/v2/test/multi/manifests/"+d.Digest.String()+"?ns="+testHost, nil)
		if resp.StatusCode != http.StatusOK || resp.ContentLength != d.Size || resp.Header.Get("Content-Type") != string(d.MediaType) {
			t.Errorf("HEAD %s: %d %d", d.Digest, resp.StatusCode, resp.ContentLength)
		}
	}
	// HEAD of a manifest digest that is not in the cache asks the
	// registry.
	f.m.Clear()
	f.reg.take()
	resp, _ = mustDo(t, srv, http.MethodHead, "/v2/test/multi/manifests/"+want.String()+"?ns="+testHost, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Content-Digest") != want.String() {
		t.Errorf("uncached HEAD: %d", resp.StatusCode)
	}
	if g := gets(f.reg.take()); len(g) != 0 {
		t.Errorf("upstream GETs for a HEAD: %+v", g)
	}
}

// The handlers of one sandbox send at most MaxFetches requests to
// registries at the same time.
func TestFetchLimit(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	var ds []v1.Hash
	for i := 0; i < MaxFetches+2; i++ {
		b := make([]byte, 1024)
		rand.Read(b)
		ds = append(ds, f.reg.pushBlob("test/app", b))
	}
	var running, peak atomic.Int64
	gate := make(chan struct{})
	f.reg.setHook(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blobs/") {
			n := running.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			<-gate
			running.Add(-1)
		}
		return false
	})
	up := &policyRT{base: f.reg.transport()}
	srvA := httptestServer(t, f.m.SandboxHandler("sb1", up, nil))
	srvB := httptestServer(t, f.m.SandboxHandler("sb1", up, nil))
	var wg sync.WaitGroup
	for i, d := range ds {
		srv := srvA
		if i%2 == 1 {
			srv = srvB
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, _, err := do(t, srv, http.MethodGet, "/v2/test/app/blobs/"+d.String()+"?ns="+testHost, nil)
			if err != nil || resp.StatusCode != http.StatusOK {
				t.Errorf("get: %v", err)
			}
		}()
	}
	waitFor(t, func() bool { return running.Load() == MaxFetches })
	time.Sleep(200 * time.Millisecond)
	if p := peak.Load(); p != MaxFetches {
		t.Errorf("peak %d upstream requests, want %d", p, MaxFetches)
	}
	close(gate)
	wg.Wait()
	f.m.Forget("sb1")
}

// HEAD of a blob that is not in the cache asks the registry and gets no
// data.
func TestHeadBlobUncached(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	content := make([]byte, 5000)
	rand.Read(content)
	d := f.reg.pushBlob("test/app", content)
	f.reg.take()
	srv := f.guest(nil)
	resp, body := mustDo(t, srv, http.MethodHead, "/v2/test/app/blobs/"+d.String()+"?ns="+testHost, nil)
	if resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len(content)) || len(body) != 0 ||
		resp.Header.Get("Docker-Content-Digest") != d.String() {
		t.Errorf("HEAD: %d %d", resp.StatusCode, resp.ContentLength)
	}
	hits := f.reg.take()
	if g := gets(hits); len(g) != 0 || !hasHit(hits, http.MethodHead, "/v2/test/app/blobs/"+d.String()) {
		t.Errorf("upstream requests %+v", hits)
	}
	if f.m.Usage() != 0 {
		t.Errorf("usage %d after a HEAD", f.m.Usage())
	}
}

// A registry that does not give the digest of a tag in a HEAD answer, or
// that refuses HEAD: the mirror gets the manifest of the tag.
func TestTagWithoutHeadDigest(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusMethodNotAllowed} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			f := newFixture(t, fixtureOpts{})
			img := f.reg.pushImage("test/app:v1")
			manifest, _ := imageDigests(t, img)
			f.reg.setHook(func(w http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "/manifests/v1") {
					w.WriteHeader(status)
					return true
				}
				return false
			})
			f.reg.take()
			srv := f.guest(nil)
			resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Content-Digest") != manifest.String() {
				t.Fatalf("GET: %d %s", resp.StatusCode, body)
			}
			if !hasHit(f.reg.take(), http.MethodGet, "/v2/test/app/manifests/v1") {
				t.Error("no upstream GET for the tag")
			}
			// The manifest is now in the cache, and the tag in memory.
			resp, _ = mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/"+manifest.String()+"?ns="+testHost, nil)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("GET by digest: %d", resp.StatusCode)
			}
			resp, _ = mustDo(t, srv, http.MethodHead, "/v2/test/app/manifests/v1?ns="+testHost, nil)
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Docker-Content-Digest") != manifest.String() {
				t.Errorf("HEAD by tag: %d", resp.StatusCode)
			}
			if hits := f.reg.take(); len(hits) != 0 {
				t.Errorf("upstream requests: %+v", hits)
			}
		})
	}
}

// A redirect of a blob to another host goes through the policy, never gets
// the credentials, and must use HTTPS.
func TestRedirect(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	content := make([]byte, 20<<10)
	rand.Read(content)
	d := f.reg.pushBlob("test/app", content)
	f.reg.setCDN("/blob/"+d.Hex, content)
	var target atomic.Value
	target.Store("https://cdn.example.com/blob/" + d.Hex)
	f.reg.setHook(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/blobs/"+d.String()) {
			http.Redirect(w, r, target.Load().(string), http.StatusTemporaryRedirect)
			return true
		}
		return false
	})
	f.reg.take()
	p := "/v2/test/app/blobs/" + d.String() + "?ns=" + testHost
	resp, body := mustDo(t, f.guest(nil), http.MethodGet, p, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("redirected blob: %d", resp.StatusCode)
	}
	var cdn bool
	for _, h := range f.reg.take() {
		if h.Host == "cdn.example.com" {
			cdn = true
			if h.Auth {
				t.Error("the CDN got the credentials")
			}
		}
	}
	if !cdn {
		t.Error("no request to the CDN")
	}

	f.m.Clear()
	resp, body = mustDo(t, f.guest(denyHost("cdn.example.com")), http.MethodGet, p, nil)
	checkDenied(t, resp, body, "cdn.example.com")

	target.Store("http://cdn.example.com/blob/" + d.Hex)
	resp, body = mustDo(t, f.guest(nil), http.MethodGet, p, nil)
	if resp.StatusCode != http.StatusBadGateway || !bytes.Contains(body, []byte("redirect")) {
		t.Errorf("redirect to HTTP: %d %s", resp.StatusCode, body)
	}
}

func TestDiskFree(t *testing.T) {
	n, err := diskFree(t.TempDir())
	if err != nil || n <= 0 {
		t.Errorf("diskFree = %d, %v", n, err)
	}
	if _, err := diskFree("/no/such/folder"); err == nil {
		t.Error("diskFree of a missing folder")
	}
}

// A manifest request for the digest of a cached blob does not use the blob
// entry and does not drop it. When the registry gives the same data as a
// manifest, the entry gets the media type of the manifest.
func TestManifestOfBlobEntry(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	img := f.reg.pushImage("test/app:v1")
	srv := f.guest(nil)
	pull(t, srv, "test/app:v1")
	manifest, blobs := imageDigests(t, img)
	layer := blobs[1]
	usage := f.m.Usage()
	f.reg.take()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		resp, body := mustDo(t, srv, method, "/v2/test/app/manifests/"+layer.String()+"?ns="+testHost, nil)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s of a blob digest as a manifest: %d %s", method, resp.StatusCode, body)
		}
	}
	if !fileExists(blobFile(f.m, layer)) || f.m.Usage() != usage {
		t.Errorf("the blob entry was dropped: usage %d, want %d", f.m.Usage(), usage)
	}
	if !hasHit(f.reg.take(), http.MethodGet, "/v2/test/app/manifests/"+layer.String()) {
		t.Error("no upstream GET for the manifest")
	}
	// A blob larger than MaxManifestBytes stays in the cache too.
	large := make([]byte, MaxManifestBytes+1)
	rand.Read(large)
	ld := f.reg.pushBlob("test/app", large)
	if resp, _ := mustDo(t, srv, http.MethodGet, "/v2/test/app/blobs/"+ld.String()+"?ns="+testHost, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("large blob: %d", resp.StatusCode)
	}
	usage = f.m.Usage()
	if resp, _ := mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/"+ld.String()+"?ns="+testHost, nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("large blob as a manifest: %d", resp.StatusCode)
	}
	if !fileExists(blobFile(f.m, ld)) || f.m.Usage() != usage {
		t.Errorf("the large blob entry was dropped: usage %d, want %d", f.m.Usage(), usage)
	}

	// The same bytes as a blob of another repository first, then as a
	// manifest.
	raw, _ := img.RawManifest()
	mt, _ := img.MediaType()
	if d := f.reg.pushBlob("test/raw", raw); d != manifest {
		t.Fatalf("blob digest %s, want %s", d, manifest)
	}
	if _, err := f.m.Clear(); err != nil {
		t.Fatal(err)
	}
	resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/raw/blobs/"+manifest.String()+"?ns="+testHost, nil)
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, raw) {
		t.Fatalf("blob: %d", resp.StatusCode)
	}
	if c, ok := f.m.lookup(Request{Registry: testHost, Repo: "test/raw", Digest: manifest.String()}); !ok || c.mediaType != blobMediaType {
		t.Fatalf("entry %+v %v", c, ok)
	}
	resp, body = mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/"+manifest.String()+"?ns="+testHost, nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != string(mt) || !bytes.Equal(body, raw) {
		t.Fatalf("manifest: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	f.reg.take()
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		resp, _ := mustDo(t, srv, method, "/v2/test/app/manifests/"+manifest.String()+"?ns="+testHost, nil)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != string(mt) {
			t.Errorf("%s from the cache: %d %q", method, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	if hits := f.reg.take(); len(hits) != 0 {
		t.Errorf("upstream requests for a cached manifest: %+v", hits)
	}
}

// A registry that stops in the middle of a blob ends the download after the
// idle time. The guest never gets a complete answer, and the upstream slot
// of the sandbox is free again.
func TestBodyIdleTimeout(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	content := make([]byte, 64<<10)
	rand.Read(content)
	d := f.reg.pushBlob("test/app", content)
	f.m.idle = 200 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.reg.setHook(func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/blobs/"+d.String()) {
			return false
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		w.WriteHeader(http.StatusOK)
		w.Write(content[:len(content)/2])
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
		return true
	})
	up := &policyRT{base: f.reg.transport()}
	srv := httptestServer(t, f.m.SandboxHandler("sb", up, f.record))
	start := time.Now()
	_, body, err := do(t, srv, http.MethodGet, "/v2/test/app/blobs/"+d.String()+"?ns="+testHost, nil)
	if err == nil {
		t.Fatalf("the guest got a complete answer: %d bytes", len(body))
	}
	if el := time.Since(start); el > 10*time.Second {
		t.Errorf("the download stopped after %v", el)
	}
	var found bool
	waitFor(t, func() bool {
		for _, a := range f.records() {
			if a.Kind == KindBlob {
				found = true
				if !strings.Contains(a.Error, errTimeout.Error()) {
					t.Errorf("record %+v", a)
				}
			}
		}
		return found
	})
	waitFor(t, func() bool { return len(f.m.sandbox("sb").sem) == 0 })
	waitFor(t, func() bool { return len(dirNames(t, f.m.tmpDir)) == 0 })
	if f.m.Usage() != 0 {
		t.Errorf("usage %d after a stopped download", f.m.Usage())
	}
	f.m.Forget("sb")
}

// schemeRT records the URL scheme of each upstream request.
type schemeRT struct {
	base    http.RoundTripper
	mu      sync.Mutex
	schemes []string
}

func (s *schemeRT) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.schemes = append(s.schemes, r.URL.Scheme)
	s.mu.Unlock()
	return s.base.RoundTrip(r)
}

// A registry cannot move the mirror to plain HTTP with a redirect of the
// ping or of a token request.
func TestPlainHTTPRefused(t *testing.T) {
	for _, path := range []string{"/v2/", "/token"} {
		t.Run(path, func(t *testing.T) {
			f := newFixture(t, fixtureOpts{bearer: true})
			f.reg.pushImage("test/app:v1")
			f.reg.setPre(func(w http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == path && r.URL.Scheme != "http" {
					http.Redirect(w, r, "http://"+r.Host+path, http.StatusFound)
					return true
				}
				return false
			})
			up := &schemeRT{base: f.reg.transport()}
			srv := httptestServer(t, f.m.Handler(up, f.record))
			resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
			if resp.StatusCode != http.StatusBadGateway {
				t.Errorf("status %d: %s", resp.StatusCode, body)
			}
			up.mu.Lock()
			defer up.mu.Unlock()
			for _, s := range up.schemes {
				if s != "https" {
					t.Errorf("an upstream request used %q", s)
				}
			}
		})
	}
}

// An error answer whose body stops does not keep the request.
func TestErrorBodyStall(t *testing.T) {
	f := newFixture(t, fixtureOpts{})
	f.reg.pushImage("test/app:v1")
	f.m.idle = 200 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	f.reg.setPre(func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/manifests/v1") {
			return false
		}
		if r.Method == http.MethodHead {
			// The registry refuses HEAD: the mirror sends a GET.
			w.WriteHeader(http.StatusMethodNotAllowed)
			return true
		}
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
		return true
	})
	srv := f.guest(nil)
	start := time.Now()
	resp, body := mustDo(t, srv, http.MethodGet, "/v2/test/app/manifests/v1?ns="+testHost, nil)
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("status %d: %s", resp.StatusCode, body)
	}
	if el := time.Since(start); el > 5*time.Second {
		t.Errorf("the answer took %v", el)
	}
}
