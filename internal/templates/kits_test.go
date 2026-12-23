package templates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/itbm-labs/sandpit/internal/kits"
)

// kitDescriptor returns a published descriptor. kind is spec.KindWorkload
// or spec.KindMixin.
func kitDescriptor(t testing.TB, kind, name string, caps ...spec.Capability) string {
	t.Helper()
	d := &spec.Descriptor{
		SchemaVersion: spec.SchemaVersion,
		Kind:          kind,
		DisplayName:   name,
		Description:   "A kit\tfor tests\x1b[31m",
		Author:        "Sandpit tests",
		Version:       "1.0.0",
		Licenses:      []string{"Apache-2.0"},
		Provides:      []string{strings.ToLower(strings.ReplaceAll(name, " ", "-")) + "@1.0.0"},
		Capabilities:  caps,
	}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// optionalCap returns an optional capability request of the Sandpit
// namespace.
func optionalCap(typ string) spec.Capability {
	full, err := kits.FullType(typ)
	if err != nil {
		panic(err)
	}
	return spec.Capability{Type: full, Optional: true}
}

// kitImage makes a kit image with one layer and the descriptor raw.
func kitImage(t *testing.T, raw string, files map[string]string) v1.Image {
	t.Helper()
	img := testImage(t, runtime.GOARCH, nil, files)
	if raw == "" {
		return img
	}
	return mutate.Annotations(img, map[string]string{spec.AnnotationDescriptor: raw}).(v1.Image)
}

// kitIndex wraps img in an image index for this host. raw is the
// annotation of the index; it can be empty.
func kitIndex(t testing.TB, img v1.Image, raw string) v1.ImageIndex {
	t.Helper()
	idx := mutate.IndexMediaType(empty.Index, types.OCIImageIndex)
	idx = mutate.AppendManifests(idx, mutate.IndexAddendum{
		Add:        img,
		Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: runtime.GOARCH}},
	})
	if raw != "" {
		idx = mutate.Annotations(idx, map[string]string{spec.AnnotationDescriptor: raw}).(v1.ImageIndex)
	}
	return idx
}

func pushIndex(t *testing.T, ref string, idx v1.ImageIndex) {
	t.Helper()
	r, err := name.ParseReference(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(r, idx); err != nil {
		t.Fatal(err)
	}
}

func indexDigest(t *testing.T, idx v1.ImageIndex) string {
	t.Helper()
	h, err := idx.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return h.String()
}

func wantKitReason(t *testing.T, err error, reason string) {
	t.Helper()
	var ke *kits.Error
	if !errors.As(err, &ke) {
		t.Fatalf("error %v (%T) is not a *kits.Error", err, err)
	}
	if ke.Reason != reason {
		t.Fatalf("reason %q, want %q (error: %v)", ke.Reason, reason, err)
	}
}

func blobExists(t *testing.T, s *Store, d string) bool {
	t.Helper()
	p, err := s.impl.blobPathStr(d)
	if err != nil {
		t.Fatal(err)
	}
	_, err = os.Lstat(p)
	return err == nil
}

func layerDigests(t *testing.T, img v1.Image) []string {
	t.Helper()
	m, err := img.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range m.Layers {
		out = append(out, l.Digest.String())
	}
	return out
}

func TestPullKitRoundTrip(t *testing.T) {
	s, u, dir := openStore(t)
	host := testRegistry(t)
	ref := host + "/kits/agent:1"
	raw := kitDescriptor(t, spec.KindWorkload, "Test agent", optionalCap("sbx@1"), optionalCap("long-running@1"))
	img := kitImage(t, raw, map[string]string{"opt/agent/run": "agent"})
	push(t, ref, img)
	want := digestOf(t, img)

	var lines []string
	k, err := s.PullKit(context.Background(), ref, func(l string) { lines = append(lines, l) })
	if err != nil {
		t.Fatal(err)
	}
	if !k.IsKit() || k.Digest != want || k.KitDigest() != want || k.Ref != ref {
		t.Fatalf("kit = %+v, kit info %+v", k, k.Kit)
	}
	if k.RootfsDir != "" || k.BaseDisk != "" || u.calls.Load() != 0 {
		t.Errorf("a kit pull made artefacts: rootfs %q, disk %q, %d unpacks", k.RootfsDir, k.BaseDisk, u.calls.Load())
	}
	ki := k.Kit
	if ki.Kind != spec.KindWorkload || ki.DisplayName != "Test agent" || ki.Version != "1.0.0" || ki.Author != "Sandpit tests" {
		t.Errorf("kit info = %+v", ki)
	}
	if ki.Description != "A kit for tests [31m" {
		t.Errorf("Description = %q: control characters must go", ki.Description)
	}
	if !slices.Equal(ki.Capabilities, []string{"long-running@1", "sbx@1"}) || !slices.Equal(ki.Licenses, []string{"Apache-2.0"}) {
		t.Errorf("Capabilities = %v, Licenses = %v", ki.Capabilities, ki.Licenses)
	}
	if ki.LayerBytes <= 0 {
		t.Errorf("LayerBytes = %d", ki.LayerBytes)
	}
	if len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), "pulled kit "+ref) {
		t.Errorf("progress = %q", lines)
	}
	for _, d := range layerDigests(t, img) {
		if !blobExists(t, s, d) {
			t.Errorf("no layer blob %s", d)
		}
	}

	// The template list leaves out the kit; Kits and FindKit show it.
	if l := s.List(); len(l) != 0 {
		t.Errorf("List = %d templates, want none", len(l))
	}
	if l := s.Kits(); len(l) != 1 || l[0].Digest != want {
		t.Fatalf("Kits = %+v", l)
	}
	for _, key := range []string{k.ID, want, ref, host + "/kits/agent@" + want} {
		got, err := s.FindKit(key)
		if err != nil || got.Digest != want {
			t.Errorf("FindKit(%q) = %v, %v", key, got, err)
		}
	}
	if _, err := s.FindKit(host + "/kits/other:1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("FindKit(unknown) = %v, want ErrNotFound", err)
	}

	// A copy cannot change the record.
	k.Kit.Capabilities[0] = "changed"
	if got, _ := s.FindKit(ref); got.Kit.Capabilities[0] != "long-running@1" {
		t.Error("a copy of the kit shares its KitInfo with the store")
	}

	// The kit stays after a reopen, although it has no artefacts.
	s2, err := Open(dir, u)
	if err != nil {
		t.Fatal(err)
	}
	l := s2.Kits()
	if len(l) != 1 || l[0].Digest != want || l[0].Kit.DisplayName != "Test agent" || l[0].Kit.LayerBytes != ki.LayerBytes {
		t.Fatalf("Kits after reopen = %+v", l)
	}
	if len(s2.List()) != 0 {
		t.Error("List after reopen shows the kit")
	}

	// A second pull of the same kit keeps one record.
	if _, err := s2.PullKit(context.Background(), ref, nil); err != nil {
		t.Fatal(err)
	}
	if l := s2.Kits(); len(l) != 1 {
		t.Errorf("Kits after a second pull = %d", len(l))
	}

	if err := s2.RemoveKit(ref, nil); err != nil {
		t.Fatal(err)
	}
	if l := s2.Kits(); len(l) != 0 {
		t.Errorf("Kits after RemoveKit = %+v", l)
	}
	for _, d := range layerDigests(t, img) {
		if blobExists(t, s2, d) {
			t.Errorf("layer blob %s stays after RemoveKit", d)
		}
	}
	if err := s2.RemoveKit(ref, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("second RemoveKit = %v, want ErrNotFound", err)
	}
}

func TestPullKitLayout(t *testing.T) {
	s, _, _ := openStore(t)
	dir := filepath.Join(t.TempDir(), "layout")
	img := kitImage(t, kitDescriptor(t, spec.KindWorkload, "Layout"), map[string]string{"opt/layout/x": "x"})
	writeLayout(t, dir, map[string]v1.Image{"v1": img})
	ref := "oci-layout:" + dir + ":v1"

	k, err := s.PullKit(context.Background(), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !k.IsKit() || k.Kit.DisplayName != "Layout" || k.Digest != digestOf(t, img) || k.Ref != ref {
		t.Fatalf("kit = %+v, %+v", k, k.Kit)
	}
	// The blobs are copies: the layout can go.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	src := s.KitSource(KitSourceOptions{})
	defer src.Close()
	c, err := kits.Compose(context.Background(), []kits.RefArgs{{Ref: ref}}, kits.ComposeOptions{Source: src, VerifyLayers: true})
	if err != nil {
		t.Fatalf("Compose from the store = %v", err)
	}
	if len(c.Kits) != 1 || c.Kits[0].Digest != k.Digest {
		t.Errorf("composition pins %+v", c.Kits)
	}

	// A kit folder is refused: the CLI builds it first.
	_, err = s.PullKit(context.Background(), t.TempDir(), nil)
	wantKitReason(t, err, kits.ReasonInvalid)
	if !strings.Contains(err.Error(), "build it first") {
		t.Errorf("error %q has no hint", err)
	}
}

func TestPullKitIndex(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	ref := host + "/kits/multi:1"
	img := kitImage(t, kitDescriptor(t, spec.KindWorkload, "From the manifest"), map[string]string{"opt/m": "m"})
	idx := kitIndex(t, img, kitDescriptor(t, spec.KindWorkload, "From the index", optionalCap("sbx@1")))
	pushIndex(t, ref, idx)
	id, md := indexDigest(t, idx), digestOf(t, img)

	k, err := s.PullKit(context.Background(), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The record has the manifest digest; the reference resolved to the
	// index, whose annotation has priority.
	if k.Digest != md || k.KitDigest() != id || k.Kit.Indexes[ref] != id {
		t.Fatalf("Digest %s, KitDigest %s, Indexes %v; want %s and %s", k.Digest, k.KitDigest(), k.Kit.Indexes, md, id)
	}
	if k.Kit.DisplayName != "From the index" || !slices.Equal(k.Kit.Capabilities, []string{"sbx@1"}) {
		t.Errorf("kit info = %+v", k.Kit)
	}
	if !slices.Equal(k.KitDigests(), sortedPair(md, id)) {
		t.Errorf("KitDigests = %v", k.KitDigests())
	}
	if !blobExists(t, s, id) {
		t.Error("the image index is not a blob of the store")
	}
	if got, err := s.FindKit(id); err != nil || got.Digest != md {
		t.Errorf("FindKit(index digest) = %v, %v", got, err)
	}

	// The kit source gives the index, so that the lock pins its digest.
	src := s.KitSource(KitSourceOptions{})
	defer src.Close()
	st, err := src.Stored(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if st.Digest.String() != id || st.Index == nil || digest.FromBytes(st.Manifest).String() != md {
		t.Errorf("Stored: digest %s, index %d bytes", st.Digest, len(st.Index))
	}
	// A reference by the digest of the index finds the kit too.
	st, err = src.Stored(context.Background(), host+"/kits/multi@"+id)
	if err != nil || st.Digest.String() != id {
		t.Errorf("Stored(by index digest) = %v, %v", st, err)
	}
	c, err := kits.Compose(context.Background(), []kits.RefArgs{{Ref: ref}}, kits.ComposeOptions{Source: src, VerifyLayers: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Kits) != 1 || c.Kits[0].Digest != id {
		t.Errorf("composition pins %v, want %s", c.Kits, id)
	}

	// GC of unused blobs keeps the index of a kit.
	src.Close()
	s.impl.blobMu.Lock()
	s.impl.removeUnreferencedBlobs()
	s.impl.blobMu.Unlock()
	if !blobExists(t, s, id) {
		t.Error("removeUnreferencedBlobs removed the image index of a kit")
	}

	// A template pull of the same image replaces the blob list of the
	// record. The removal of the kit still removes the image index.
	if _, err := s.Pull(context.Background(), ref, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveKit(ref, nil); err != nil {
		t.Fatal(err)
	}
	if blobExists(t, s, id) {
		t.Error("the image index of a kit stays after RemoveKit")
	}
}

func sortedPair(a, b string) []string {
	out := []string{a, b}
	slices.Sort(out)
	return out
}

func TestPullKitDigestPins(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	img1 := kitImage(t, kitDescriptor(t, spec.KindWorkload, "One"), map[string]string{"v": "1"})
	img2 := kitImage(t, kitDescriptor(t, spec.KindWorkload, "Two"), map[string]string{"v": "2"})
	push(t, host+"/kits/pin:1", img1)
	d1, d2 := digestOf(t, img1), digestOf(t, img2)
	byDigest := host + "/kits/pin@" + d1

	k, err := s.PullKit(context.Background(), byDigest, nil)
	if err != nil {
		t.Fatal(err)
	}
	if k.Digest != d1 || k.Ref != byDigest {
		t.Fatalf("kit by digest = %s %s", k.Ref, k.Digest)
	}
	// A digest that the registry does not have is an error, and the store
	// keeps no record.
	if _, err := s.PullKit(context.Background(), host+"/kits/pin@"+d2, nil); err == nil {
		t.Fatal("pull of an unknown digest worked")
	}
	if l := s.Kits(); len(l) != 1 {
		t.Errorf("Kits = %d, want 1", len(l))
	}

	src := s.KitSource(KitSourceOptions{})
	defer src.Close()
	if st, err := src.Stored(context.Background(), byDigest); err != nil || st.Digest.String() != d1 {
		t.Errorf("Stored(by digest) = %v, %v", st, err)
	}
	// Another repository with the same digest names the same content.
	if _, err := src.Stored(context.Background(), "example.com/other@"+d1); err != nil {
		t.Errorf("Stored(same digest, other repository) = %v", err)
	}
	// The source refuses a digest that the store does not have, with
	// ErrNotFound, also when the tag is on the host.
	if _, err := src.Stored(context.Background(), host+"/kits/pin@"+d2); !errors.Is(err, ErrNotFound) {
		t.Errorf("Stored(unknown digest) = %v, want ErrNotFound", err)
	}
	if _, err := src.Stored(context.Background(), host+"/kits/pin:1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Stored(tag that was not pulled) = %v, want ErrNotFound", err)
	}

	// With Remote, the source reads a missing kit from the registry, and
	// the store keeps nothing.
	rsrc := s.KitSource(KitSourceOptions{Remote: true})
	defer rsrc.Close()
	st, err := rsrc.Stored(context.Background(), host+"/kits/pin:1")
	if err != nil || st.Digest.String() != d1 {
		t.Fatalf("remote Stored = %v, %v", st, err)
	}
	if got, _ := s.FindKit(host + "/kits/pin:1"); got != nil {
		t.Error("a remote read of the source added a reference to the store")
	}

	// A tag that moves moves the reference to the new kit, and the old
	// kit goes when no sandbox uses it.
	s.SetInUse(func(string) bool { return false })
	push(t, host+"/kits/pin:1", img2)
	if _, err := s.PullKit(context.Background(), host+"/kits/pin:1", nil); err != nil {
		t.Fatal(err)
	}
	push(t, host+"/kits/pin:1", img1)
	if _, err := s.PullKit(context.Background(), host+"/kits/pin:1", nil); err != nil {
		t.Fatal(err)
	}
	k1, err := s.FindKit(host + "/kits/pin:1")
	if err != nil || k1.Digest != d1 || !slices.Contains(k1.Refs, byDigest) {
		t.Errorf("after the move: %+v, %v", k1, err)
	}
	if _, err := s.FindKit(d2); !errors.Is(err, ErrNotFound) {
		t.Errorf("the kit of the old tag stays: %v", err)
	}
}

// writeRawKitLayout writes an OCI layout with one manifest under tag. The
// layout has no other blob.
func writeRawKitLayout(t *testing.T, dir, tag string, m ocispec.Manifest) {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	d := digest.FromBytes(raw)
	blobs := filepath.Join(dir, "blobs", "sha256")
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blobs, d.Encoded()), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	idx := ocispec.Index{
		Versioned: specs.Versioned{SchemaVersion: 2},
		MediaType: ocispec.MediaTypeImageIndex,
		Manifests: []ocispec.Descriptor{{
			MediaType:   ocispec.MediaTypeImageManifest,
			Digest:      d,
			Size:        int64(len(raw)),
			Annotations: map[string]string{annotationRefName: tag},
		}},
	}
	b, err := json.Marshal(idx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rawKitManifest(t *testing.T, layers []ocispec.Descriptor) ocispec.Manifest {
	t.Helper()
	cfg := []byte(`{"architecture":"` + runtime.GOARCH + `","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`)
	return ocispec.Manifest{
		Versioned:   specs.Versioned{SchemaVersion: 2},
		MediaType:   ocispec.MediaTypeImageManifest,
		Config:      ocispec.Descriptor{MediaType: ocispec.MediaTypeImageConfig, Digest: digest.FromBytes(cfg), Size: int64(len(cfg))},
		Layers:      layers,
		Annotations: map[string]string{spec.AnnotationDescriptor: kitDescriptor(t, spec.KindWorkload, "Large")},
	}
}

func TestPullKitTooLarge(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	layer := ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayerGzip, Digest: digest.FromString("layer"), Size: 1024}

	t.Run("descriptor", func(t *testing.T) {
		d := &spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindWorkload, DisplayName: "Big",
			Provides: []string{"big@1.0.0"}, Description: strings.Repeat("x", kits.MaxDescriptorBytes)}
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		ref := host + "/kits/big:1"
		push(t, ref, kitImage(t, string(raw), map[string]string{"x": "x"}))
		_, err = s.PullKit(context.Background(), ref, nil)
		wantKitReason(t, err, kits.ReasonTooLarge)
		if strings.Contains(err.Error(), "xxxxxxxx") {
			t.Error("the error repeats the descriptor")
		}
	})
	t.Run("manifest", func(t *testing.T) {
		img := kitImage(t, kitDescriptor(t, spec.KindWorkload, "Big manifest"), map[string]string{"x": "y"})
		img = mutate.Annotations(img, map[string]string{"org.example.pad": strings.Repeat("p", kits.MaxManifestBytes)}).(v1.Image)
		ref := host + "/kits/bigmanifest:1"
		push(t, ref, img)
		_, err := s.PullKit(context.Background(), ref, nil)
		wantKitReason(t, err, kits.ReasonTooLarge)
	})
	t.Run("layer bytes", func(t *testing.T) {
		dir := t.TempDir()
		big := layer
		big.Size = kits.MaxKitBytes + 1
		writeRawKitLayout(t, dir, "v1", rawKitManifest(t, []ocispec.Descriptor{big}))
		_, err := s.PullKit(context.Background(), "oci-layout:"+dir+":v1", nil)
		wantKitReason(t, err, kits.ReasonTooLarge)
	})
	t.Run("layers", func(t *testing.T) {
		dir := t.TempDir()
		var ls []ocispec.Descriptor
		for i := range kits.MaxKitLayers + 1 {
			l := layer
			l.Digest = digest.FromString(fmt.Sprint("layer", i))
			ls = append(ls, l)
		}
		writeRawKitLayout(t, dir, "v1", rawKitManifest(t, ls))
		_, err := s.PullKit(context.Background(), "oci-layout:"+dir+":v1", nil)
		wantKitReason(t, err, kits.ReasonTooLarge)
	})
	if l := s.Kits(); len(l) != 0 {
		t.Errorf("Kits = %+v after refused pulls", l)
	}
}

func TestPullKitRefusesTemplate(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	ref := host + "/test/plain:1"
	push(t, ref, testImage(t, runtime.GOARCH, nil, map[string]string{"a": "b"}))
	_, err := s.PullKit(context.Background(), ref, nil)
	wantKitReason(t, err, kits.ReasonInvalid)
	if !strings.Contains(err.Error(), "not a kit") {
		t.Errorf("error = %v", err)
	}
	if !strings.Contains(err.Error(), ref) {
		t.Errorf("error %q does not name the reference", err)
	}

	// Another architecture is refused.
	other := "arm64"
	if runtime.GOARCH == "arm64" {
		other = "amd64"
	}
	img := testImage(t, other, nil, map[string]string{"a": "c"})
	img = mutate.Annotations(img, map[string]string{spec.AnnotationDescriptor: kitDescriptor(t, spec.KindWorkload, "Other")}).(v1.Image)
	push(t, host+"/kits/other:1", img)
	_, err = s.PullKit(context.Background(), host+"/kits/other:1", nil)
	wantKitReason(t, err, kits.ReasonInvalid)
	if len(s.Kits()) != 0 || len(s.List()) != 0 {
		t.Error("a refused pull left a record")
	}
}

func TestPullKitCancel(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	ref := host + "/kits/cancel:1"
	push(t, ref, kitImage(t, kitDescriptor(t, spec.KindWorkload, "Cancel"), map[string]string{"c": "c"}))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.PullKit(ctx, ref, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("PullKit with a cancelled context = %v", err)
	}
}

func TestKitAndTemplateShareRecord(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	ref := host + "/kits/both:1"
	img := kitImage(t, kitDescriptor(t, spec.KindWorkload, "Both"), map[string]string{"b": "b"})
	push(t, ref, img)
	if _, err := s.PullKit(context.Background(), ref, nil); err != nil {
		t.Fatal(err)
	}
	// A kit with no root file system is not a template.
	if _, err := s.Get(ref); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get of a kit = %v, want ErrNotFound", err)
	}
	if _, _, err := s.Acquire(context.Background(), ref); !errors.Is(err, ErrNotFound) {
		t.Errorf("Acquire of a kit = %v, want ErrNotFound", err)
	}
	if err := s.Remove(ref, nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("Remove of a kit = %v, want ErrNotFound", err)
	}
	if len(s.Kits()) != 1 {
		t.Fatal("a template removal removed the kit")
	}
	// A template pull of the same image adds a root file system: the
	// record is then a template and a kit.
	tm, err := s.Pull(context.Background(), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tm.RootfsDir == "" || !tm.IsKit() {
		t.Fatalf("template = %+v", tm)
	}
	if len(s.List()) != 1 || len(s.Kits()) != 1 {
		t.Errorf("List %d, Kits %d; want 1 and 1", len(s.List()), len(s.Kits()))
	}
	if got, err := s.Get(ref); err != nil || got.Digest != tm.Digest {
		t.Errorf("Get of the template = %v, %v", got, err)
	}
}

func TestKitSourceLeaseAndCommitAssembled(t *testing.T) {
	s, u, dir := openStore(t)
	host := testRegistry(t)
	ref := host + "/kits/agent:2"
	img := kitImage(t, kitDescriptor(t, spec.KindWorkload, "Agent", optionalCap("sbx@1")), map[string]string{"opt/agent/bin": "agent"})
	push(t, ref, img)
	k, err := s.PullKit(context.Background(), ref, nil)
	if err != nil {
		t.Fatal(err)
	}

	src := s.KitSource(KitSourceOptions{})
	c, err := kits.Compose(context.Background(), []kits.RefArgs{{Ref: ref}}, kits.ComposeOptions{Source: src, VerifyLayers: true})
	if err != nil {
		t.Fatal(err)
	}
	// The source holds the kit while the composition reads it.
	if err := s.RemoveKit(ref, nil); !errors.Is(err, ErrInUse) {
		t.Errorf("RemoveKit with a lease = %v, want ErrInUse", err)
	}
	src.Close()
	if _, err := src.Stored(context.Background(), ref); err == nil {
		t.Error("Stored after Close worked")
	}

	var sources []string
	for _, unit := range c.Kits {
		sources = append(sources, unit.Digest)
	}
	o := AssembledOptions{Image: c.Image, Tag: c.Tag(), Kits: sources}
	tm, err := s.CommitAssembled(context.Background(), o, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantRef, err := ComposedRef(c.Tag())
	if err != nil {
		t.Fatal(err)
	}
	if tm.Ref != wantRef || tm.Kit == nil || !tm.Kit.Composed || tm.IsKit() || tm.RootfsDir == "" {
		t.Fatalf("composed template = %+v, %+v", tm, tm.Kit)
	}
	if u.calls.Load() == 0 {
		t.Error("CommitAssembled did not unpack the layers")
	}
	if got, err := s.Get(wantRef); err != nil || got.Digest != tm.Digest {
		t.Errorf("Get(composed) = %v, %v", got, err)
	}
	if len(s.List()) != 0 || len(s.Kits()) != 1 {
		t.Errorf("List %d, Kits %d; want 0 and 1", len(s.List()), len(s.Kits()))
	}
	if users := s.KitUsers(k); !slices.Equal(users, []string{tm.Digest}) {
		t.Errorf("KitUsers = %v, want %s", users, tm.Digest)
	}

	// The same composition again adds nothing.
	tm2, err := s.CommitAssembled(context.Background(), o, nil)
	if err != nil || tm2.Digest != tm.Digest {
		t.Fatalf("second CommitAssembled = %v, %v", tm2, err)
	}

	// The composed image stays after a reopen.
	s2, err := Open(dir, u)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s2.Get(wantRef); err != nil || got.Kit == nil || !got.Kit.Composed || !slices.Equal(got.Kit.Sources, sources) {
		t.Errorf("composed after reopen = %+v, %v", got, err)
	}

	// The removal of the kit keeps the layers that the composed image
	// uses.
	if err := s2.RemoveKit(ref, nil); err != nil {
		t.Fatal(err)
	}
	for _, d := range layerDigests(t, img) {
		if !blobExists(t, s2, d) {
			t.Errorf("RemoveKit removed the layer %s of a composed image", d)
		}
	}
	if users := s2.KitUsers(k); !slices.Equal(users, []string{tm.Digest}) {
		t.Errorf("KitUsers after RemoveKit = %v", users)
	}
}

// TestPruneComposed checks that PruneComposed removes a composed image
// that no sandbox uses, with its root file system, and keeps the kit and
// its layers.
func TestPruneComposed(t *testing.T) {
	s, _, _ := openStore(t)
	host := testRegistry(t)
	ref := host + "/kits/prune:1"
	img := kitImage(t, kitDescriptor(t, spec.KindWorkload, "Prune"), map[string]string{"opt/prune": "prune"})
	push(t, ref, img)
	k, err := s.PullKit(context.Background(), ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	src := s.KitSource(KitSourceOptions{})
	c, err := kits.Compose(context.Background(), []kits.RefArgs{{Ref: ref}}, kits.ComposeOptions{Source: src, VerifyLayers: true})
	src.Close()
	if err != nil {
		t.Fatal(err)
	}
	o := AssembledOptions{Image: c.Image, Tag: c.Tag(), Kits: []string{c.Kits[0].Digest}}
	tm, err := s.CommitAssembled(context.Background(), o, nil)
	if err != nil {
		t.Fatal(err)
	}

	// No composed image: nothing to do. A template that is not composed
	// stays.
	inUse := func(d string) bool { return d == tm.Digest }
	if freed, err := s.PruneComposed(inUse); err != nil || freed != 0 {
		t.Fatalf("PruneComposed with a sandbox = %d, %v", freed, err)
	}
	if _, err := s.Get(tm.Ref); err != nil {
		t.Fatalf("PruneComposed removed an image in use: %v", err)
	}

	// A lease of Acquire keeps the image.
	_, release, err := s.Acquire(context.Background(), tm.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneComposed(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(tm.Ref); err != nil {
		t.Fatalf("PruneComposed removed an image with a lease: %v", err)
	}
	release()

	// Another reference keeps the image.
	s.impl.mu.Lock()
	r := s.impl.recs[tm.Digest]
	r.Refs = append(r.Refs, "example.com/saved:1")
	s.impl.mu.Unlock()
	if _, err := s.PruneComposed(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(tm.Ref); err != nil {
		t.Fatalf("PruneComposed removed an image with another reference: %v", err)
	}
	s.impl.mu.Lock()
	r.Refs = r.Refs[:len(r.Refs)-1]
	s.impl.mu.Unlock()

	freed, err := s.PruneComposed(nil)
	if err != nil {
		t.Fatal(err)
	}
	if freed <= 0 {
		t.Errorf("PruneComposed freed %d bytes", freed)
	}
	if _, err := s.Get(tm.Ref); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after PruneComposed = %v, want ErrNotFound", err)
	}
	if _, err := os.Stat(tm.RootfsDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the root file system stays: %v", err)
	}
	if _, err := s.FindKit(ref); err != nil {
		t.Errorf("PruneComposed removed the kit: %v", err)
	}
	for _, d := range layerDigests(t, img) {
		if !blobExists(t, s, d) {
			t.Errorf("PruneComposed removed the layer %s of the kit", d)
		}
	}
	if users := s.KitUsers(k); len(users) != 0 {
		t.Errorf("KitUsers after PruneComposed = %v", users)
	}
	if freed, err := s.PruneComposed(nil); err != nil || freed != 0 {
		t.Errorf("second PruneComposed = %d, %v", freed, err)
	}

	// The same composition makes the image again.
	if _, err := s.CommitAssembled(context.Background(), o, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(tm.Ref); err != nil {
		t.Errorf("Get after a new CommitAssembled = %v", err)
	}
}

func TestCommitAssembledChecks(t *testing.T) {
	s, _, _ := openStore(t)
	if _, err := s.CommitAssembled(context.Background(), AssembledOptions{}, nil); err == nil {
		t.Error("CommitAssembled with no image worked")
	}
	for _, tag := range []string{"", "sandbox-kit-assembled:abc", "other:0123456789abcdef", "sandbox-kit-assembled:0123456789ABCDEF"} {
		if _, err := ComposedRef(tag); err == nil {
			t.Errorf("ComposedRef(%q) worked", tag)
		}
	}
	if got, err := ComposedRef("sandbox-kit-assembled:0123456789abcdef"); err != nil || got != KitComposeRepository+":0123456789abcdef" {
		t.Errorf("ComposedRef = %q, %v", got, err)
	}

	// A composition whose layers are not in the store is refused.
	host := testRegistry(t)
	ref := host + "/kits/missing:1"
	img := kitImage(t, kitDescriptor(t, spec.KindWorkload, "Missing"), map[string]string{"m": "m"})
	push(t, ref, img)
	rsrc := s.KitSource(KitSourceOptions{Remote: true})
	defer rsrc.Close()
	c, err := kits.Compose(context.Background(), []kits.RefArgs{{Ref: ref}}, kits.ComposeOptions{Source: rsrc})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.CommitAssembled(context.Background(), AssembledOptions{Image: c.Image, Tag: c.Tag(), Kits: []string{c.Kits[0].Digest}}, nil)
	if err == nil || !strings.Contains(err.Error(), "pull the kits again") {
		t.Errorf("CommitAssembled with missing layers = %v", err)
	}
	_, err = s.CommitAssembled(context.Background(), AssembledOptions{Image: c.Image, Tag: c.Tag(), Kits: []string{"sha256:bad"}}, nil)
	if err == nil {
		t.Error("CommitAssembled with a bad kit digest worked")
	}
	if len(s.List()) != 0 {
		t.Error("a refused commit left a template")
	}
}

func TestKitInfoText(t *testing.T) {
	d := &spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindMixin, DisplayName: "Name\u202ewith bidi",
		Provides: []string{"bidi@1.0.0"}}
	rawb, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(rawb)
	m := ocispec.Manifest{
		Versioned:   specs.Versioned{SchemaVersion: 2},
		Annotations: map[string]string{spec.AnnotationDescriptor: raw},
		Layers:      []ocispec.Descriptor{{Size: 10}, {Size: 20}},
	}
	b, _ := json.Marshal(m)
	info, err := kitInfo(nil, b)
	if err != nil {
		t.Fatal(err)
	}
	if info.DisplayName != "Name with bidi" || info.LayerBytes != 30 || info.Kind != spec.KindMixin {
		t.Errorf("info = %+v", info)
	}
	m.Layers = []ocispec.Descriptor{{Size: -1}}
	b, _ = json.Marshal(m)
	_, err = kitInfo(nil, b)
	wantKitReason(t, err, kits.ReasonTooLarge)
	_, err = kitInfo(nil, []byte("{"))
	wantKitReason(t, err, kits.ReasonInvalid)
	_, err = kitInfo([]byte("{"), b)
	wantKitReason(t, err, kits.ReasonInvalid)

	if got := cleanKitText("abc\x00def", 100); got != "abc def" {
		t.Errorf("cleanKitText = %q", got)
	}
	if got := cleanKitText(strings.Repeat("é", 10), 7); got != "ééé..." {
		t.Errorf("cleanKitText cut = %q", got)
	}
}
