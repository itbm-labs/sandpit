package kits

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// withClaims replaces the claimed types for one test.
func withClaims(t testing.TB, types ...string) {
	t.Helper()
	claims.Lock()
	old := claims.types
	claims.types = map[string]bool{}
	claims.Unlock()
	for _, typ := range types {
		Claim(typ)
	}
	t.Cleanup(func() {
		claims.Lock()
		claims.types = old
		claims.Unlock()
	})
}

// testClaims are the types that most tests claim. kvm@1 and the types of
// example.com are not claimed.
var testClaims = []string{"sbx@1", "lifecycle@1", "network-policy@1", "network-policy@2", "volume@1", "port@1", "long-running@1", "credential@1"}

// kitSpec describes a kit that buildKit makes in memory.
type kitSpec struct {
	desc  *spec.Descriptor
	raw   []byte            // the annotation; desc is not used when set
	files map[string]string // the files of the one layer
	env   []string          // the environment of the image configuration
	arch  string            // the architecture; empty means runtime.GOARCH
	// index wraps the manifest in an image index with another platform.
	index bool
	// indexRaw is the annotation of the index.
	indexRaw []byte
	// copies repeats the one layer in the manifest; 0 means 1.
	copies int
}

// built is a kit that buildKit made: its Stored and its blobs.
type built struct {
	stored *Stored
	blobs  map[digest.Digest][]byte
	// manifestDigest is the digest of the platform manifest.
	manifestDigest digest.Digest
	manifestDesc   ocispec.Descriptor
}

func mustJSON(t testing.TB, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// layer makes a gzip layer with files. It returns the blob and the diff ID.
func layer(t testing.TB, files map[string]string) ([]byte, digest.Digest) {
	t.Helper()
	var plain bytes.Buffer
	tw := tar.NewWriter(&plain)
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	dirs := map[string]bool{}
	for _, n := range names {
		for d := filepath.Dir(n); d != "." && d != "/" && !dirs[d]; d = filepath.Dir(d) {
			dirs[d] = true
		}
	}
	dirNames := make([]string, 0, len(dirs))
	for d := range dirs {
		dirNames = append(dirNames, d)
	}
	sort.Strings(dirNames)
	for _, d := range dirNames {
		if err := tw.WriteHeader(&tar.Header{Name: d + "/", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range names {
		body := files[n]
		if err := tw.WriteHeader(&tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var zipped bytes.Buffer
	gz := gzip.NewWriter(&zipped)
	if _, err := gz.Write(plain.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return zipped.Bytes(), digest.FromBytes(plain.Bytes())
}

// buildKit makes a kit in memory.
func buildKit(t testing.TB, ks kitSpec) *built {
	t.Helper()
	raw := ks.raw
	if raw == nil {
		raw = mustJSON(t, ks.desc)
	}
	files := ks.files
	if files == nil {
		files = map[string]string{"opt/kit/" + digest.FromBytes(raw).Encoded()[:12]: "kit"}
	}
	arch := ks.arch
	if arch == "" {
		arch = runtime.GOARCH
	}
	blobs := map[digest.Digest][]byte{}
	l, diffID := layer(t, files)
	blobs[digest.FromBytes(l)] = l
	copies := max(ks.copies, 1)
	diffIDs := make([]digest.Digest, copies)
	layers := make([]ocispec.Descriptor, copies)
	for i := range copies {
		diffIDs[i] = diffID
		layers[i] = ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayerGzip, Digest: digest.FromBytes(l), Size: int64(len(l))}
	}
	config := ocispec.Image{
		Platform: ocispec.Platform{OS: "linux", Architecture: arch},
		Config:   ocispec.ImageConfig{Env: ks.env, WorkingDir: "/work"},
		RootFS:   ocispec.RootFS{Type: "layers", DiffIDs: diffIDs},
	}
	cfg := mustJSON(t, config)
	blobs[digest.FromBytes(cfg)] = cfg
	manifest := ocispec.Manifest{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageManifest,
		Config:    ocispec.Descriptor{MediaType: ocispec.MediaTypeImageConfig, Digest: digest.FromBytes(cfg), Size: int64(len(cfg))},
		Layers:    layers,
	}
	if len(raw) > 0 {
		manifest.Annotations = map[string]string{spec.AnnotationDescriptor: string(raw)}
	}
	m := mustJSON(t, manifest)
	blobs[digest.FromBytes(m)] = m
	b := &built{blobs: blobs, manifestDigest: digest.FromBytes(m)}
	b.manifestDesc = ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(m), Size: int64(len(m)),
		Platform: &ocispec.Platform{OS: "linux", Architecture: arch}}
	b.stored = &Stored{Digest: digest.FromBytes(m), Manifest: m}
	if ks.index {
		other := "arm64"
		if arch == "arm64" {
			other = "amd64"
		}
		// The other platform has the same manifest; only the platform
		// differs, which is enough for the index walk.
		index := ocispec.Index{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageIndex,
			Manifests: []ocispec.Descriptor{
				b.manifestDesc,
				{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromBytes(m), Size: int64(len(m)), Platform: &ocispec.Platform{OS: "linux", Architecture: other}},
			},
		}
		if len(ks.indexRaw) > 0 {
			index.Annotations = map[string]string{spec.AnnotationDescriptor: string(ks.indexRaw)}
		}
		idx := mustJSON(t, index)
		blobs[digest.FromBytes(idx)] = idx
		b.stored.Index = idx
		b.stored.Digest = digest.FromBytes(idx)
	}
	return b
}

// memSource is a Source in memory.
type memSource struct {
	mu    sync.Mutex
	kits  map[string]*Stored
	blobs map[digest.Digest][]byte
	opens map[digest.Digest]int
}

func newMemSource() *memSource {
	return &memSource{kits: map[string]*Stored{}, blobs: map[digest.Digest][]byte{}, opens: map[digest.Digest]int{}}
}

// add adds the kit ks under ref (a normalised reference).
func (m *memSource) add(t testing.TB, ref string, ks kitSpec) *built {
	t.Helper()
	b := buildKit(t, ks)
	m.put(ref, b)
	return b
}

func (m *memSource) put(ref string, b *built) {
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.Copy(m.blobs, b.blobs)
	st := *b.stored
	st.Blob = m.open
	m.kits[ref] = &st
}

func (m *memSource) open(_ context.Context, d digest.Digest) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.blobs[d]
	if !ok {
		return nil, fmt.Errorf("no blob %s", d)
	}
	m.opens[d]++
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (m *memSource) Stored(_ context.Context, ref string) (*Stored, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.kits[ref]
	if !ok {
		return nil, fmt.Errorf("no kit %s", ref)
	}
	cp := *st
	return &cp, nil
}

// capability makes a capability request. typ can have the short form.
func capability(typ string, config map[string]any) spec.Capability {
	if !strings.Contains(typ, "/") {
		typ = Namespace + "/" + typ
	}
	return spec.Capability{Type: typ, Config: config}
}

// optional makes an optional capability request.
func optional(typ string, config map[string]any) spec.Capability {
	c := capability(typ, config)
	c.Optional = true
	return c
}

// group makes a group of capability requests.
func group(name string, opt bool, members ...spec.Capability) spec.Capability {
	return spec.Capability{Group: &spec.CapabilityGroup{Name: name, Optional: opt, Capabilities: members}}
}

// workload returns the descriptor of a workload kit.
func workload(caps ...spec.Capability) *spec.Descriptor {
	return &spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindWorkload, DisplayName: "Test workload",
		Provides: []string{"agent@1.0.0"}, Capabilities: caps}
}

// mixin returns the descriptor of a mixin kit that provides name.
func mixin(name string, caps ...spec.Capability) *spec.Descriptor {
	return &spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindMixin, DisplayName: "Mixin " + name,
		Provides: []string{name + "@1.0.0"}, Capabilities: caps}
}

// reasonOf returns the reason of an *Error, or "" for another error.
func reasonOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

// wantReason fails the test when err does not have the reason and a
// message that contains each of parts.
func wantReason(t *testing.T, err error, reason string, parts ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("no error; want reason %s", reason)
	}
	if got := reasonOf(err); got != reason {
		t.Fatalf("reason %q, want %q (error: %v)", got, reason, err)
	}
	for _, p := range parts {
		if !strings.Contains(err.Error(), p) {
			t.Errorf("error %q does not contain %q", err, p)
		}
	}
	if !plainText(err.Error()) {
		t.Errorf("error %q has a control character", err)
	}
}

// testdataPath returns the absolute path of a file in testdata.
func testdataPath(t testing.TB, elem ...string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join(append([]string{"testdata"}, elem...)...))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	return p
}
