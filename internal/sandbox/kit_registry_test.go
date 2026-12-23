package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/templates"
)

func TestKitK22bTypesClaimed(t *testing.T) {
	for _, typ := range []string{spec.CapabilityKitRegistry, spec.CapabilityClipboard, spec.CapabilityDockerAuth} {
		if hs := kitHandlersFor(map[string]bool{typ: true}); len(hs) != 1 {
			t.Errorf("%d handlers claim %s, want 1", len(hs), typ)
		}
	}
}

// fakeKitSource is a kitStoredSource of fixed kits, by reference.
type fakeKitSource map[string]*kits.Stored

func (s fakeKitSource) Stored(_ context.Context, ref string) (*kits.Stored, error) {
	if st, ok := s[ref]; ok {
		return st, nil
	}
	return nil, errors.New("no such kit")
}

func (fakeKitSource) Close() {}

// testRegistryKit returns a stored kit with one layer, and its blobs.
func testRegistryKit(t *testing.T, index bool) (*kits.Stored, []byte, []byte) {
	t.Helper()
	config := []byte(`{"architecture":"amd64","os":"linux"}`)
	layer := []byte("the layer of the kit")
	foreign := []byte("a blob of another image")
	mf := ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    ocispec.Descriptor{MediaType: ocispec.MediaTypeImageConfig, Digest: digest.FromBytes(config), Size: int64(len(config))},
		Layers:    []ocispec.Descriptor{{MediaType: ocispec.MediaTypeImageLayerGzip, Digest: digest.FromBytes(layer), Size: int64(len(layer))}},
	}
	mfb, err := json.Marshal(mf)
	if err != nil {
		t.Fatal(err)
	}
	blobs := map[digest.Digest][]byte{digest.FromBytes(config): config, digest.FromBytes(layer): layer, digest.FromBytes(foreign): foreign}
	st := &kits.Stored{
		Manifest: mfb,
		Blob: func(_ context.Context, d digest.Digest) (io.ReadCloser, error) {
			b, ok := blobs[d]
			if !ok {
				return nil, os.ErrNotExist
			}
			return io.NopCloser(bytes.NewReader(b)), nil
		},
	}
	if index {
		idx := ocispec.Index{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageIndex,
			Manifests: []ocispec.Descriptor{{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(mfb), Size: int64(len(mfb))}},
		}
		if st.Index, err = json.Marshal(idx); err != nil {
			t.Fatal(err)
		}
	}
	return st, layer, foreign
}

func TestKitRegistryServer(t *testing.T) {
	single, layer, foreign := testRegistryKit(t, false)
	multi, _, _ := testRegistryKit(t, true)
	tpls := []*templates.Template{
		{Ref: "ghcr.io/acme/kit:1", Refs: []string{"ghcr.io/acme/kit:1", "ghcr.io/acme/kit:latest"}, Kit: &templates.KitInfo{}},
		{Ref: "ghcr.io/acme/composed:1", Kit: &templates.KitInfo{Composed: true}},
		{Ref: "ghcr.io/acme/plain:1"},
		{Ref: "docker.io/library/multi:2", Kit: &templates.KitInfo{}},
		{Ref: "oci-layout:/tmp/layout:v1", Kit: &templates.KitInfo{}},
	}
	src := fakeKitSource{
		"ghcr.io/acme/kit:1": single, "ghcr.io/acme/kit:latest": single,
		"ghcr.io/acme/composed:1": single, "ghcr.io/acme/plain:1": single,
		"docker.io/library/multi:2": multi,
	}
	s := &kitRegistryServer{
		m:       &manager{log: slog.New(slog.DiscardHandler)},
		sandbox: "box",
		kits:    func() []*templates.Template { return tpls },
		source:  func() kitStoredSource { return src },
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)

	do := func(method, path string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, b
	}
	mfDigest := digest.FromBytes(single.Manifest).String()

	resp, body := do("GET", "/v2/")
	if resp.StatusCode != 200 || string(body) != "{}" || resp.Header.Get("Docker-Distribution-API-Version") != "registry/2.0" {
		t.Fatalf("/v2/: %d %q", resp.StatusCode, body)
	}

	resp, body = do("GET", "/v2/ghcr.io/acme/kit/tags/list")
	var tags struct {
		Name string   `json:"name"`
		Tags []string `json:"tags"`
	}
	if err := json.Unmarshal(body, &tags); err != nil || resp.StatusCode != 200 || tags.Name != "ghcr.io/acme/kit" || !slices.Equal(tags.Tags, []string{"1", "latest"}) {
		t.Fatalf("tags: %d %q", resp.StatusCode, body)
	}

	for _, ref := range []string{"1", "latest", mfDigest} {
		resp, body = do("GET", "/v2/ghcr.io/acme/kit/manifests/"+ref)
		if resp.StatusCode != 200 || !bytes.Equal(body, single.Manifest) || resp.Header.Get("Docker-Content-Digest") != mfDigest ||
			resp.Header.Get("Content-Type") != ocispec.MediaTypeImageManifest {
			t.Fatalf("manifest %s: %d %v", ref, resp.StatusCode, resp.Header)
		}
	}
	resp, body = do("HEAD", "/v2/ghcr.io/acme/kit/manifests/1")
	if resp.StatusCode != 200 || len(body) != 0 || resp.ContentLength != int64(len(single.Manifest)) {
		t.Fatalf("HEAD manifest: %d %d", resp.StatusCode, resp.ContentLength)
	}

	// A kit with an index: the tag gives the index, a digest gives the
	// manifest. The Docker Hub short name works.
	resp, body = do("GET", "/v2/multi/manifests/2")
	if resp.StatusCode != 200 || !bytes.Equal(body, multi.Index) || resp.Header.Get("Content-Type") != ocispec.MediaTypeImageIndex {
		t.Fatalf("index by tag: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	resp, body = do("GET", "/v2/library/multi/manifests/"+digest.FromBytes(multi.Manifest).String())
	if resp.StatusCode != 200 || !bytes.Equal(body, multi.Manifest) {
		t.Fatalf("manifest of the index by digest: %d", resp.StatusCode)
	}

	resp, body = do("GET", "/v2/ghcr.io/acme/kit/blobs/"+digest.FromBytes(layer).String())
	if resp.StatusCode != 200 || !bytes.Equal(body, layer) || resp.Header.Get("Docker-Content-Digest") != digest.FromBytes(layer).String() {
		t.Fatalf("blob: %d %q", resp.StatusCode, body)
	}
	resp, body = do("HEAD", "/v2/ghcr.io/acme/kit/blobs/"+digest.FromBytes(layer).String())
	if resp.StatusCode != 200 || len(body) != 0 || resp.ContentLength != int64(len(layer)) {
		t.Fatalf("HEAD blob: %d", resp.StatusCode)
	}

	for _, c := range []struct {
		method, path string
		status       int
		code         string
	}{
		{"POST", "/v2/ghcr.io/acme/kit/blobs/uploads/", 405, "UNSUPPORTED"},
		{"PUT", "/v2/ghcr.io/acme/kit/manifests/2", 405, "UNSUPPORTED"},
		{"DELETE", "/v2/ghcr.io/acme/kit/manifests/1", 405, "UNSUPPORTED"},
		{"GET", "/v2/ghcr.io/acme/kit/blobs/" + digest.FromBytes(foreign).String(), 404, "BLOB_UNKNOWN"},
		{"GET", "/v2/ghcr.io/acme/kit/blobs/sha256:abc", 404, "DIGEST_INVALID"},
		{"GET", "/v2/ghcr.io/acme/kit/manifests/9", 404, "MANIFEST_UNKNOWN"},
		{"GET", "/v2/ghcr.io/acme/kit/manifests/sha256:" + strings.Repeat("0", 64), 404, "MANIFEST_UNKNOWN"},
		{"GET", "/v2/ghcr.io/acme/kit/manifests/bad%20tag", 404, "MANIFEST_INVALID"},
		{"GET", "/v2/ghcr.io/acme/composed/manifests/1", 404, "MANIFEST_UNKNOWN"},
		{"GET", "/v2/ghcr.io/acme/plain/manifests/1", 404, "MANIFEST_UNKNOWN"},
		{"GET", "/v2/ghcr.io/acme/plain/tags/list", 404, "NAME_UNKNOWN"},
		{"GET", "/v2/Bad_Name/manifests/1", 404, "NAME_INVALID"},
		{"GET", "/v2/ghcr.io/acme/kit", 404, "NAME_UNKNOWN"},
		{"GET", "/other", 404, "NAME_UNKNOWN"},
	} {
		resp, body := do(c.method, c.path)
		var e struct {
			Errors []registryError `json:"errors"`
		}
		_ = json.Unmarshal(body, &e)
		if resp.StatusCode != c.status || len(e.Errors) != 1 || e.Errors[0].Code != c.code {
			t.Errorf("%s %s: %d %q, want %d %s", c.method, c.path, resp.StatusCode, body, c.status, c.code)
		}
		if c.status == 405 && resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("%s %s: Allow %q", c.method, c.path, resp.Header.Get("Allow"))
		}
	}
}

func TestPipeListener(t *testing.T) {
	l := newPipeListener()
	a, b := net.Pipe()
	defer b.Close()
	done := make(chan bool, 1)
	go func() { done <- l.give(a) }()
	c, err := l.Accept()
	if err != nil || c != a || !<-done {
		t.Fatalf("Accept: %v", err)
	}
	if l.Addr().Network() != "pipe" || l.Addr().String() == "" {
		t.Error("the address is not right")
	}
	_ = l.Close()
	_ = l.Close()
	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Accept after Close: %v", err)
	}
	if l.give(b) {
		t.Error("give after Close worked")
	}
}

// guestHTTP sends one HTTP request through the guest connection of a
// reverse call, and returns the answer.
func guestHTTP(t *testing.T, c *reverseCall, raw string) (*http.Response, []byte) {
	t.Helper()
	if err := guestproto.WriteJSON(c.st, guestproto.Response{OK: true}); err != nil {
		t.Fatal(err)
	}
	_ = c.st.SetDeadline(time.Now().Add(10 * time.Second))
	fc := guestproto.NewForwardConn(c.st)
	if _, err := io.WriteString(fc, raw); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(fc), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	_ = fc.CloseWrite()
	_ = fc.Close()
	close(c.done)
	return resp, body
}

// TestKitRegistryStart checks that a start announces the kit registry and
// makes the guest listen on its port, that a guest connection reaches the
// registry, and that a stop closes it.
func TestKitRegistryStart(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, "kit-registry@1", false), lifecycleCap(t, spec.Lifecycle{
		Install: []spec.InstallHook{{Command: spec.CommandLine{"/bin/true"}, Env: []string{kitRegistryEnv}}},
		Startup: []spec.StartupHook{{Command: spec.CommandLine{"/bin/true"}}},
	}))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "kreg", Kits: []kits.RefArgs{{Ref: ref}}})
	calls := te.setReverseGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "kreg"))

	kc := te.drv.spec(sb.ID).Guest.Kit
	if kc == nil || kc.RuntimeEnv[kitRegistryEnv] != "127.0.0.1:27411" {
		t.Fatalf("runtime env %v", kc)
	}
	if !slices.Contains(kc.Install[0].Env, kitRegistryEnv+"=127.0.0.1:27411") || slices.ContainsFunc(kc.Startup[0].Env, func(s string) bool {
		return strings.HasPrefix(s, kitRegistryEnv+"=")
	}) {
		t.Fatalf("hook env %q %q", kc.Install[0].Env, kc.Startup[0].Env)
	}
	c := nextReverse(t, calls)
	if c.req.GuestPort != guestproto.KitRegistryPort || c.req.Proto != guestproto.ReverseTCP {
		t.Fatalf("reverse call %+v", c.req)
	}
	resp, body := guestHTTP(t, c, "GET /v2/ HTTP/1.1\r\nHost: 127.0.0.1:27411\r\nConnection: close\r\n\r\n")
	if resp.StatusCode != 200 || string(body) != "{}" {
		t.Fatalf("GET /v2/: %d %q", resp.StatusCode, body)
	}
	c = nextReverse(t, calls)
	resp, _ = guestHTTP(t, c, "POST /v2/x/blobs/uploads/ HTTP/1.1\r\nHost: 127.0.0.1:27411\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("POST: %d", resp.StatusCode)
	}

	e, xerr := te.mi.lookup("kreg")
	if xerr != nil {
		t.Fatal(xerr)
	}
	if kitLocalOf(e, guestproto.KitRegistryPort) == nil {
		t.Fatal("no registry service after the start")
	}
	te.mustOp(te.m.Stop(bg, "kreg", time.Second))
	if kitLocalOf(e, guestproto.KitRegistryPort) != nil {
		t.Fatal("a registry service after the stop")
	}
}

// TestKitRegistryRecovered checks that a new daemon opens the registry of
// a running sandbox again.
func TestKitRegistryRecovered(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, "kit-registry@1", false))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "kregrec", Kits: []kits.RefArgs{{Ref: ref}}})
	calls := te.setReverseGuest(sb.ID, nil)
	te.mustOp(te.m.Start(bg, "kregrec"))
	nextReverse(t, calls)

	te.reopen()
	c := nextReverse(t, calls)
	if c.req.GuestPort != guestproto.KitRegistryPort {
		t.Fatalf("call after the restart %+v", c.req)
	}
	resp, _ := guestHTTP(t, c, "GET /v2/ HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n")
	if resp.StatusCode != 200 {
		t.Fatalf("GET /v2/ after the restart: %d", resp.StatusCode)
	}
}

// TestKitRegistryPortInUse checks that a start fails when the guest cannot
// listen on the port of the registry.
func TestKitRegistryPortInUse(t *testing.T) {
	te := newTestEnv(t, withKitGrants)
	ref := writeRuntimeKitLayout(t, nil, kitCap(t, "kit-registry@1", false))
	grantKit(te, ref)
	sb := te.create(CreateRequest{Agent: "shell", Name: "kreguse", Kits: []kits.RefArgs{{Ref: ref}}})
	te.setReverseGuest(sb.ID, func(guestproto.PortReverse) string { return "address already in use" })
	op, err := te.m.Start(bg, "kreguse")
	xe := te.wantOpFailed(op, err, CodeConflict, ReasonKitCapabilityUnsupported)
	if !strings.Contains(xe.Message, "kit-registry@1") || !strings.Contains(xe.Message, "27411") {
		t.Errorf("message %q", xe.Message)
	}
}
