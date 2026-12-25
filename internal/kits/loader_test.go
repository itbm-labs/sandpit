package kits

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/load"
	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

var update = flag.Bool("update", false, "write the OCI layouts in testdata/layouts")

// remanifest changes the manifest of b with fn. It stores the new manifest
// and gives b its digest.
func remanifest(t testing.TB, b *built, fn func(*ocispec.Manifest)) {
	t.Helper()
	var m ocispec.Manifest
	if err := json.Unmarshal(b.stored.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	fn(&m)
	data := mustJSON(t, m)
	b.blobs[digest.FromBytes(data)] = data
	b.stored.Manifest = data
	b.stored.Digest = digest.FromBytes(data)
	b.manifestDigest = b.stored.Digest
}

// manifestOf decodes the manifest of b.
func manifestOf(t testing.TB, b *built) ocispec.Manifest {
	t.Helper()
	var m ocispec.Manifest
	if err := json.Unmarshal(b.stored.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// reindex replaces the index of b with index.
func reindex(t testing.TB, b *built, index any) {
	t.Helper()
	data := mustJSON(t, index)
	b.blobs[digest.FromBytes(data)] = data
	b.stored.Index = data
	b.stored.Digest = digest.FromBytes(data)
}

func loadOne(t *testing.T, b *built) (*load.Kit, error) {
	t.Helper()
	src := newMemSource()
	src.put(agentRef, b)
	return NewLoader(src)(context.Background(), agentRef)
}

func TestCheckDescriptor(t *testing.T) {
	valid := mustJSON(t, workload(capability("sbx@1", nil)))
	big := workload(capability("sbx@1", nil))
	big.Description = strings.Repeat("d", MaxDescriptorBytes)
	tests := []struct {
		name   string
		raw    []byte
		reason string
		part   string
	}{
		{"workload", valid, "", ""},
		{"mixin", mustJSON(t, toolsKit()), "", ""},
		{"yaml", []byte("schemaVersion: \"3\"\nkind: mixin\nprovides: [\"x@1.0.0\"]\n"), "", ""},
		{"empty", nil, ReasonInvalid, "not a kit"},
		{"too large", mustJSON(t, big), ReasonTooLarge, "limit"},
		{"not yaml", []byte("{{{"), ReasonInvalid, ""},
		{"unknown field", []byte(`{"schemaVersion":"3","kind":"workload","bogus":1}`), ReasonInvalid, ""},
		{"schema version", []byte(`{"schemaVersion":"2","kind":"workload"}`), ReasonInvalid, "schemaVersion"},
		{"set", []byte(`{"schemaVersion":"3","kind":"set","kits":[{"ref":"example.com/a:1"}]}`), ReasonInvalid, "kind: set"},
		{"unknown kind", []byte(`{"schemaVersion":"3","kind":"bundle"}`), ReasonInvalid, "unknown kind"},
		{"bad type", []byte(`{"schemaVersion":"3","kind":"workload","capabilities":[{"type":"Not A Type"}]}`), ReasonInvalid, ""},
		{"control character", []byte("{\"schemaVersion\":\"3\",\"kind\":\"wo\x1brkload\"}"), ReasonInvalid, ""},
		{"bidi control", []byte("{\"schemaVersion\":\"3\",\"kind\":\"wo\u202erkload\"}"), ReasonInvalid, "unknown kind"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckDescriptor(tt.raw)
			if tt.reason == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if tt.part == "" {
				wantReason(t, err, tt.reason)
			} else {
				wantReason(t, err, tt.reason, tt.part)
			}
		})
	}
}

func TestLoader(t *testing.T) {
	b := buildKit(t, kitSpec{desc: agentKit(), env: []string{"A=1"}})
	k, err := loadOne(t, b)
	if err != nil {
		t.Fatal(err)
	}
	if k.Digest != b.manifestDigest {
		t.Errorf("Digest = %s, want %s", k.Digest, b.manifestDigest)
	}
	if k.Image != "" {
		t.Errorf("Image = %q, want empty for a registry kit", k.Image)
	}
	if !bytes.Equal(k.Descriptor, mustJSON(t, agentKit())) {
		t.Errorf("Descriptor = %s", k.Descriptor)
	}
	if k.Config.OS != "linux" || len(k.Config.Config.Env) != 1 {
		t.Errorf("Config = %+v", k.Config)
	}
	l := k.Manifest.Layers[0]
	rc, err := k.LayerLoader(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	if digest.FromBytes(data) != l.Digest {
		t.Errorf("layer digest %s, want %s", digest.FromBytes(data), l.Digest)
	}
	if _, err := k.LayerLoader(context.Background(), ocispec.Descriptor{Digest: digest.FromString("other"), Size: 5}); err == nil {
		t.Error("LayerLoader opened a layer that is not in the manifest")
	}
	// A blob that is longer than the manifest says is an error.
	b.blobs[l.Digest] = append(bytes.Clone(data), 'x')
	k, err = loadOne(t, b)
	if err != nil {
		t.Fatal(err)
	}
	rc, err = k.LayerLoader(context.Background(), l)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if _, err := io.ReadAll(rc); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("read of a long layer: %v", err)
	}
}

func TestLoaderStoreImage(t *testing.T) {
	b := buildKit(t, kitSpec{desc: agentKit()})
	b.stored.Image = "sandpit-kit:abc"
	k, err := loadOne(t, b)
	if err != nil {
		t.Fatal(err)
	}
	if k.Image != "sandpit-kit:abc" {
		t.Errorf("Image = %q", k.Image)
	}
}

func TestLoaderIndex(t *testing.T) {
	workloadRaw := mustJSON(t, agentKit())
	mixinRaw := mustJSON(t, toolsKit())
	t.Run("index annotation wins", func(t *testing.T) {
		b := buildKit(t, kitSpec{raw: workloadRaw, index: true, indexRaw: mixinRaw})
		k, err := loadOne(t, b)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(k.Descriptor, mixinRaw) {
			t.Errorf("Descriptor = %s, want the index annotation", k.Descriptor)
		}
		if k.Digest != b.stored.Digest || k.Digest == b.manifestDigest {
			t.Errorf("Digest = %s, want the index digest %s", k.Digest, b.stored.Digest)
		}
	})
	t.Run("manifest annotation", func(t *testing.T) {
		b := buildKit(t, kitSpec{raw: workloadRaw, index: true})
		k, err := loadOne(t, b)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(k.Descriptor, workloadRaw) {
			t.Errorf("Descriptor = %s", k.Descriptor)
		}
	})
	index := func(b *built) ocispec.Index {
		return ocispec.Index{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageIndex,
			Manifests: []ocispec.Descriptor{b.manifestDesc},
		}
	}
	tests := []struct {
		name   string
		change func(t *testing.T, b *built)
		part   string
	}{
		{"digest", func(t *testing.T, b *built) { b.stored.Digest = b.manifestDigest }, "digest"},
		{"not JSON", func(t *testing.T, b *built) { reindex(t, b, "x") }, "not valid JSON"},
		{"schema version", func(t *testing.T, b *built) {
			i := index(b)
			i.SchemaVersion = 1
			reindex(t, b, i)
		}, "schemaVersion"},
		{"artifact type", func(t *testing.T, b *built) {
			i := index(b)
			i.ArtifactType = "application/x-other"
			reindex(t, b, i)
		}, "artifactType"},
		{"manifest not listed", func(t *testing.T, b *built) {
			i := index(b)
			i.Manifests[0].Digest = digest.FromString("other")
			reindex(t, b, i)
		}, "does not list"},
		{"listed as index", func(t *testing.T, b *built) {
			i := index(b)
			i.Manifests[0].MediaType = ocispec.MediaTypeImageIndex
			reindex(t, b, i)
		}, "does not list"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := buildKit(t, kitSpec{raw: workloadRaw, index: true})
			tt.change(t, b)
			_, err := loadOne(t, b)
			wantReason(t, err, ReasonInvalid, tt.part)
		})
	}
}

func TestLoaderRefuses(t *testing.T) {
	desc := workload(capability("sbx@1", nil))
	tests := []struct {
		name   string
		change func(t *testing.T, b *built)
		reason string
		part   string
	}{
		{"sha384 digest", func(t *testing.T, b *built) {
			b.stored.Digest = digest.SHA384.FromBytes(b.stored.Manifest)
		}, ReasonInvalid, "sha384"},
		{"bad digest", func(t *testing.T, b *built) { b.stored.Digest = "sha256:zz" }, ReasonInvalid, "not valid"},
		{"manifest too large", func(t *testing.T, b *built) {
			b.stored.Manifest = make([]byte, MaxManifestBytes+1)
		}, ReasonTooLarge, "manifest"},
		{"index too large", func(t *testing.T, b *built) {
			b.stored.Index = make([]byte, MaxManifestBytes+1)
		}, ReasonTooLarge, "manifest"},
		{"manifest not JSON", func(t *testing.T, b *built) {
			b.stored.Manifest = []byte("{")
			b.stored.Digest = digest.FromBytes(b.stored.Manifest)
		}, ReasonInvalid, "not valid JSON"},
		{"manifest digest", func(t *testing.T, b *built) {
			b.stored.Digest = digest.FromString("other")
		}, ReasonInvalid, "digest"},
		{"sha512 manifest", func(t *testing.T, b *built) {
			b.stored.Digest = digest.SHA512.FromBytes(b.stored.Manifest)
		}, "", ""},
		{"schema version", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.SchemaVersion = 1 })
		}, ReasonInvalid, "schemaVersion"},
		{"media type", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.MediaType = ocispec.MediaTypeImageIndex })
		}, ReasonInvalid, "image manifest"},
		{"no media type", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.MediaType = "" })
		}, "", ""},
		{"no layer", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Layers = nil })
		}, ReasonInvalid, "no layer"},
		{"layer digest", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Layers[0].Digest = "md5:abc" })
		}, ReasonInvalid, "layer"},
		{"negative layer size", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Layers[0].Size = -1 })
		}, ReasonInvalid, "negative"},
		{"too many layers", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) {
				for len(m.Layers) <= MaxKitLayers {
					m.Layers = append(m.Layers, m.Layers[0])
				}
			})
		}, ReasonTooLarge, "layers"},
		{"layers too large", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Layers[0].Size = MaxKitBytes + 1 })
		}, ReasonTooLarge, "GiB"},
		{"layer size overflow", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) {
				m.Layers[0].Size = 1 << 62
				m.Layers = append(m.Layers, m.Layers[0])
			})
		}, ReasonTooLarge, "GiB"},
		{"config digest", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Config.Digest = "sha256:short" })
		}, ReasonInvalid, "configuration"},
		{"config negative size", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Config.Size = -1 })
		}, ReasonInvalid, "negative"},
		{"config too large", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Config.Size = MaxConfigBytes + 1 })
		}, ReasonTooLarge, "configuration"},
		{"config missing", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Config.Digest = digest.FromString("none") })
		}, ReasonInvalid, "configuration"},
		{"config content", func(t *testing.T, b *built) {
			m := manifestOf(t, b)
			b.blobs[m.Config.Digest] = bytes.Repeat([]byte(" "), int(m.Config.Size))
		}, ReasonInvalid, "digest"},
		{"config size", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Config.Size-- })
		}, ReasonInvalid, "size"},
		{"config not JSON", func(t *testing.T, b *built) {
			cfg := []byte("not json")
			b.blobs[digest.FromBytes(cfg)] = cfg
			remanifest(t, b, func(m *ocispec.Manifest) {
				m.Config.Digest = digest.FromBytes(cfg)
				m.Config.Size = int64(len(cfg))
			})
		}, ReasonInvalid, "not valid JSON"},
		{"no annotation", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) { m.Annotations = nil })
		}, ReasonInvalid, "not a kit"},
		{"set", func(t *testing.T, b *built) {
			remanifest(t, b, func(m *ocispec.Manifest) {
				m.Annotations[spec.AnnotationDescriptor] = `{"schemaVersion":"3","kind":"set","kits":[{"ref":"example.com/a:1"}]}`
			})
		}, ReasonInvalid, "kind: set"},
		{"no blob function", func(*testing.T, *built) {}, ReasonInvalid, "no kit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := buildKit(t, kitSpec{desc: desc})
			tt.change(t, b)
			src := newMemSource()
			src.put(agentRef, b)
			if tt.name == "no blob function" {
				src.kits[agentRef].Blob = nil
			}
			_, err := NewLoader(src)(context.Background(), agentRef)
			if tt.reason == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantReason(t, err, tt.reason, tt.part)
		})
	}
}

// nilSource gives no kit and no error.
type nilSource struct{}

func (nilSource) Stored(context.Context, string) (*Stored, error) { return nil, nil }

func TestLoaderSource(t *testing.T) {
	ctx := context.Background()
	_, err := newLoader(nil, nil)(ctx, agentRef)
	wantReason(t, err, ReasonInvalid, "no source")
	_, err = NewLoader(nilSource{})(ctx, agentRef)
	wantReason(t, err, ReasonInvalid, "no kit")
	_, err = NewLoader(nilSource{})(ctx, "/some/folder")
	wantReason(t, err, ReasonInvalid, "folder")
	_, err = NewLoader(nilSource{})(ctx, "Not A Reference")
	wantReason(t, err, ReasonInvalid)
	// The error of a source is cleaned.
	_, err = NewLoader(newMemSource())(ctx, agentRef)
	wantReason(t, err, ReasonInvalid, "no kit")
}

// storeSource is a BlobSource: its Stored values have no Blob function.
type storeSource struct{ *memSource }

func (s storeSource) Stored(ctx context.Context, ref string) (*Stored, error) {
	st, err := s.memSource.Stored(ctx, ref)
	if err != nil {
		return nil, err
	}
	st.Blob = nil
	return st, nil
}

func (s storeSource) Blob(ctx context.Context, d digest.Digest) (io.ReadCloser, error) {
	return s.open(ctx, d)
}

func TestLoaderBlobSource(t *testing.T) {
	withClaims(t, testClaims...)
	src := storeSource{newTestSource(t)}
	c, err := Compose(context.Background(), agentRefs(), ComposeOptions{Source: src, VerifyLayers: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Kits) != 2 {
		t.Errorf("%d kits", len(c.Kits))
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if len(src.opens) == 0 {
		t.Error("the loader opened no blob through the BlobSource")
	}
}

func TestSizedReader(t *testing.T) {
	read := func(data string, size int64) (string, error) {
		r := &sizedReader{rc: io.NopCloser(strings.NewReader(data)), left: size}
		out, err := io.ReadAll(r)
		return string(out), err
	}
	if out, err := read("abcd", 4); err != nil || out != "abcd" {
		t.Errorf("exact: %q, %v", out, err)
	}
	if _, err := read("abc", 4); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("short: %v", err)
	}
	if _, err := read("abcde", 4); err == nil {
		t.Error("long: no error")
	}
	if out, err := read("", 0); err != nil || out != "" {
		t.Errorf("empty: %q, %v", out, err)
	}
}

func TestLayerBytes(t *testing.T) {
	if n := layerBytes([]ocispec.Descriptor{{Size: 3}, {Size: 4}}); n != 7 {
		t.Errorf("layerBytes = %d", n)
	}
	if n := layerBytes([]ocispec.Descriptor{{Size: -1}}); n != -1 {
		t.Errorf("negative: %d", n)
	}
	if n := layerBytes([]ocispec.Descriptor{{Size: 1 << 62}, {Size: 1 << 62}}); n != -1 {
		t.Errorf("overflow: %d", n)
	}
}

// layoutSet is the content of an OCI layout: blobs and the entries of
// index.json.
type layoutSet struct {
	blobs   map[digest.Digest][]byte
	entries []ocispec.Descriptor
}

func (l *layoutSet) add(b *built, tag string, d ocispec.Descriptor) {
	if l.blobs == nil {
		l.blobs = map[digest.Digest][]byte{}
	}
	for k, v := range b.blobs {
		l.blobs[k] = v
	}
	d.Platform = nil
	d.Annotations = map[string]string{layoutRefName: tag}
	l.entries = append(l.entries, d)
}

// writeLayout writes l as an OCI layout in dir. It removes dir first.
func writeLayout(t testing.TB, dir string, l layoutSet) {
	t.Helper()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	for d, data := range l.blobs {
		p := filepath.Join(dir, "blobs", d.Algorithm().String(), d.Encoded())
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	index := ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex, Manifests: l.entries}
	if err := os.WriteFile(filepath.Join(dir, ocispec.ImageLayoutFile), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, layoutIndexFile), mustJSON(t, index), 0o644); err != nil {
		t.Fatal(err)
	}
}

// multiDisplayName is the display name of the index annotation of the
// multi layout. The manifests have another name.
const multiDisplayName = "Multi index"

// testLayouts returns the layouts of testdata/layouts.
func testLayouts(t testing.TB) map[string]layoutSet {
	t.Helper()
	out := map[string]layoutSet{}

	var w layoutSet
	b := buildKit(t, kitSpec{desc: agentKit(), arch: "amd64", env: []string{"PATH=/usr/bin"}})
	w.add(b, "1.0", b.manifestDesc)
	out["workload"] = w

	var m layoutSet
	b = buildKit(t, kitSpec{desc: toolsKit(), arch: "amd64"})
	m.add(b, "1.0", b.manifestDesc)
	v2 := toolsKit()
	v2.Version = "2.0.0"
	b = buildKit(t, kitSpec{desc: v2, arch: "amd64"})
	m.add(b, "2.0", b.manifestDesc)
	out["mixin"] = m

	var multi layoutSet
	md := workload(capability("sbx@1", nil))
	md.DisplayName = "Multi manifest"
	id := workload(capability("sbx@1", nil))
	id.DisplayName = multiDisplayName
	amd := buildKit(t, kitSpec{desc: md, arch: "amd64"})
	arm := buildKit(t, kitSpec{desc: md, arch: "arm64"})
	index := ocispec.Index{
		Versioned:   specs.Versioned{SchemaVersion: 2},
		MediaType:   ocispec.MediaTypeImageIndex,
		Manifests:   []ocispec.Descriptor{amd.manifestDesc, arm.manifestDesc},
		Annotations: map[string]string{spec.AnnotationDescriptor: string(mustJSON(t, id))},
	}
	idx := mustJSON(t, index)
	for k, v := range arm.blobs {
		amd.blobs[k] = v
	}
	amd.blobs[digest.FromBytes(idx)] = idx
	multi.add(amd, "1.0", ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex, Digest: digest.FromBytes(idx), Size: int64(len(idx))})
	out["multi"] = multi

	var set layoutSet
	b = buildKit(t, kitSpec{raw: []byte(`{"schemaVersion":"3","kind":"set","displayName":"A set","kits":[{"ref":"example.com/kits/agent:1"}]}`), arch: "amd64"})
	set.add(b, "1.0", b.manifestDesc)
	out["set"] = set
	return out
}

// TestWriteLayouts writes testdata/layouts with -update.
func TestWriteLayouts(t *testing.T) {
	if !*update {
		t.Skip("run with -update to write testdata/layouts")
	}
	for name, l := range testLayouts(t) {
		writeLayout(t, filepath.Join("testdata", "layouts", name), l)
	}
}

func layoutRef(t testing.TB, name, tag string) string {
	t.Helper()
	ref := PrefixLayout + testdataPath(t, "layouts", name)
	if tag != "" {
		ref += ":" + tag
	}
	return ref
}

func TestLayoutSource(t *testing.T) {
	ctx := context.Background()
	src := NewLayoutSource()
	ref := layoutRef(t, "workload", "1.0")
	st, err := src.Stored(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if st.Image != ref || st.Index != nil || !sameContent(st.Digest, st.Manifest) {
		t.Errorf("Stored = %+v", st)
	}
	k, err := NewLoader(src)(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if k.Image != ref {
		t.Errorf("Image = %q", k.Image)
	}
	// The one image of a layout needs no tag.
	if _, err := src.Stored(ctx, layoutRef(t, "workload", "")); err != nil {
		t.Errorf("no tag: %v", err)
	}
	// Two tags: a tag picks one.
	one, err := src.Stored(ctx, layoutRef(t, "mixin", "1.0"))
	if err != nil {
		t.Fatal(err)
	}
	two, err := src.Stored(ctx, layoutRef(t, "mixin", "2.0"))
	if err != nil {
		t.Fatal(err)
	}
	if one.Digest == two.Digest {
		t.Error("the tags 1.0 and 2.0 give one digest")
	}
	_, err = src.Stored(ctx, layoutRef(t, "mixin", ""))
	wantReason(t, err, ReasonInvalid, "give a tag")
	_, err = src.Stored(ctx, layoutRef(t, "mixin", "3.0"))
	wantReason(t, err, ReasonInvalid, "0 images")
	_, err = src.Stored(ctx, agentRef)
	wantReason(t, err, ReasonInvalid, "not an OCI layout")
	_, err = src.Stored(ctx, PrefixLayout+filepath.Join(t.TempDir(), "none"))
	wantReason(t, err, ReasonInvalid, "cannot open")
	_, err = src.Stored(ctx, "oci-layout:relative/path")
	wantReason(t, err, ReasonInvalid)
	// A layout of a set loads, and the loader refuses it.
	_, err = NewLoader(src)(ctx, layoutRef(t, "set", "1.0"))
	wantReason(t, err, ReasonInvalid, "kind: set")
}

func TestLayoutSourceMulti(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("the multi layout has amd64 and arm64 only")
	}
	ctx := context.Background()
	ref := layoutRef(t, "multi", "1.0")
	st, err := NewLayoutSource().Stored(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if st.Index == nil || !sameContent(st.Digest, st.Index) {
		t.Fatalf("Stored has no index or a wrong digest")
	}
	k, err := NewLoader(NewLayoutSource())(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if k.Config.Architecture != runtime.GOARCH {
		t.Errorf("architecture %q, want %q", k.Config.Architecture, runtime.GOARCH)
	}
	if !strings.Contains(string(k.Descriptor), multiDisplayName) {
		t.Errorf("the index annotation does not win: %s", k.Descriptor)
	}
}

func TestLayoutSourceRefuses(t *testing.T) {
	ctx := context.Background()
	write := func(t *testing.T) (string, layoutSet, *built) {
		dir := filepath.Join(t.TempDir(), "layout")
		var l layoutSet
		b := buildKit(t, kitSpec{desc: toolsKit()})
		l.add(b, "1.0", b.manifestDesc)
		writeLayout(t, dir, l)
		return dir, l, b
	}
	blobPath := func(dir string, d digest.Digest) string {
		return filepath.Join(dir, "blobs", d.Algorithm().String(), d.Encoded())
	}

	t.Run("link out of the layout", func(t *testing.T) {
		dir, _, b := write(t)
		outside := filepath.Join(t.TempDir(), "outside")
		m := manifestOf(t, b)
		if err := os.WriteFile(outside, b.blobs[m.Config.Digest], 0o644); err != nil {
			t.Fatal(err)
		}
		p := blobPath(dir, m.Config.Digest)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, p); err != nil {
			t.Skipf("no symbolic links: %v", err)
		}
		_, err := NewLoader(NewLayoutSource())(ctx, PrefixLayout+dir+":1.0")
		wantReason(t, err, ReasonInvalid, "configuration")
	})
	t.Run("blob is a folder", func(t *testing.T) {
		dir, _, b := write(t)
		p := blobPath(dir, b.manifestDigest)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := NewLayoutSource().Stored(ctx, PrefixLayout+dir+":1.0")
		wantReason(t, err, ReasonInvalid, "regular file")
	})
	// A named pipe must not block the open: the open must fail at once.
	fifo := func(t *testing.T, p string) {
		t.Helper()
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "windows" {
			t.Skip("a folder on Windows has no named pipes")
		}
		mkfifo, err := exec.LookPath("mkfifo")
		if err != nil {
			t.Skipf("no mkfifo: %v", err)
		}
		if out, err := exec.Command(mkfifo, p).CombinedOutput(); err != nil {
			t.Skipf("mkfifo: %v: %s", err, out)
		}
	}
	withTimeout := func(t *testing.T, fn func() error) error {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- fn() }()
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("the open of a named pipe blocks")
			return nil
		}
	}
	t.Run("index.json is a named pipe", func(t *testing.T) {
		dir, _, _ := write(t)
		fifo(t, filepath.Join(dir, layoutIndexFile))
		err := withTimeout(t, func() error {
			_, err := NewLayoutSource().Stored(ctx, PrefixLayout+dir)
			return err
		})
		wantReason(t, err, ReasonInvalid, "regular file")
	})
	t.Run("blob is a named pipe", func(t *testing.T) {
		dir, _, b := write(t)
		fifo(t, blobPath(dir, manifestOf(t, b).Config.Digest))
		err := withTimeout(t, func() error {
			_, err := NewLoader(NewLayoutSource())(ctx, PrefixLayout+dir+":1.0")
			return err
		})
		wantReason(t, err, ReasonInvalid, "regular file")
	})
	t.Run("manifest changed", func(t *testing.T) {
		dir, _, b := write(t)
		if err := os.WriteFile(blobPath(dir, b.manifestDigest), bytes.Repeat([]byte("x"), len(b.stored.Manifest)), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := NewLayoutSource().Stored(ctx, PrefixLayout+dir+":1.0")
		wantReason(t, err, ReasonInvalid, "digest")
	})
	t.Run("index.json not JSON", func(t *testing.T) {
		dir, _, _ := write(t)
		if err := os.WriteFile(filepath.Join(dir, layoutIndexFile), []byte("{"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := NewLayoutSource().Stored(ctx, PrefixLayout+dir)
		wantReason(t, err, ReasonInvalid, "not valid JSON")
	})
	t.Run("index.json too large", func(t *testing.T) {
		dir, _, _ := write(t)
		if err := os.WriteFile(filepath.Join(dir, layoutIndexFile), make([]byte, MaxManifestBytes+1), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := NewLayoutSource().Stored(ctx, PrefixLayout+dir)
		wantReason(t, err, ReasonInvalid, "larger")
	})
	t.Run("manifest too large", func(t *testing.T) {
		dir, l, _ := write(t)
		l.entries[0].Size = MaxManifestBytes + 1
		writeLayout(t, dir, l)
		_, err := NewLayoutSource().Stored(ctx, PrefixLayout+dir)
		wantReason(t, err, ReasonTooLarge)
	})
	t.Run("sha384 entry", func(t *testing.T) {
		dir, l, b := write(t)
		l.entries[0].Digest = digest.SHA384.FromBytes(b.stored.Manifest)
		writeLayout(t, dir, l)
		_, err := NewLayoutSource().Stored(ctx, PrefixLayout+dir)
		wantReason(t, err, ReasonInvalid, "sha384")
	})
	t.Run("no manifest for this host", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "layout")
		other := "arm64"
		if runtime.GOARCH == "arm64" {
			other = "amd64"
		}
		b := buildKit(t, kitSpec{desc: toolsKit(), arch: other})
		index := ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{b.manifestDesc}}
		idx := mustJSON(t, index)
		b.blobs[digest.FromBytes(idx)] = idx
		var l layoutSet
		l.add(b, "1.0", ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex, Digest: digest.FromBytes(idx), Size: int64(len(idx))})
		writeLayout(t, dir, l)
		_, err := NewLayoutSource().Stored(ctx, PrefixLayout+dir)
		wantReason(t, err, ReasonInvalid, "0 manifests")
	})
	t.Run("sole manifest without platform", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "layout")
		b := buildKit(t, kitSpec{desc: toolsKit()})
		d := b.manifestDesc
		d.Platform = nil
		index := ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex, Manifests: []ocispec.Descriptor{d}}
		idx := mustJSON(t, index)
		b.blobs[digest.FromBytes(idx)] = idx
		var l layoutSet
		l.add(b, "1.0", ocispec.Descriptor{MediaType: ocispec.MediaTypeImageIndex, Digest: digest.FromBytes(idx), Size: int64(len(idx))})
		writeLayout(t, dir, l)
		if _, err := NewLoader(NewLayoutSource())(ctx, PrefixLayout+dir); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPickPlatform(t *testing.T) {
	mk := func(os, arch string) ocispec.Descriptor {
		return ocispec.Descriptor{MediaType: ocispec.MediaTypeImageManifest, Digest: digest.FromString(os + arch), Platform: &ocispec.Platform{OS: os, Architecture: arch}}
	}
	host := mk("linux", runtime.GOARCH)
	if d, err := pickPlatform([]ocispec.Descriptor{mk("windows", runtime.GOARCH), host, mk("linux", "s390x-other")}); err != nil || d.Digest != host.Digest {
		t.Errorf("pickPlatform = %v, %v", d, err)
	}
	if _, err := pickPlatform([]ocispec.Descriptor{host, host}); err == nil {
		t.Error("two matches: no error")
	}
	if _, err := pickPlatform(nil); err == nil {
		t.Error("no manifest: no error")
	}
	nested := host
	nested.MediaType = ocispec.MediaTypeImageIndex
	if _, err := pickPlatform([]ocispec.Descriptor{nested}); err == nil {
		t.Error("nested index: no error")
	}
}
