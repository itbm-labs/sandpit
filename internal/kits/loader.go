package kits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"
	"sync"
	"syscall"

	"github.com/docker/sandbox-kit-spec/v3/load"
	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// Source gives the kits that a composition uses. The template store
// implements it for the kits that it keeps, and NewLayoutSource for OCI
// layouts. Each value that a Source gives is untrusted: the loader checks
// sizes and digests.
type Source interface {
	// Stored returns the kit that ref names. ref is a normalised
	// reference (Ref.Image) of the kind RefRegistry or RefLayout.
	Stored(ctx context.Context, ref string) (*Stored, error)
}

// BlobSource is a Source that opens the blobs of all its kits by digest,
// as a content store does. The loader uses its Blob method for a Stored
// that has no Blob function.
type BlobSource interface {
	Source
	// Blob opens a blob (a configuration or a layer) by its digest. The
	// caller closes the stream.
	Blob(ctx context.Context, d digest.Digest) (io.ReadCloser, error)
}

// Stored is a kit as a Source has it.
type Stored struct {
	// Digest is the digest that the reference resolved to: the digest of
	// Index for a multi-platform kit, else the digest of Manifest.
	Digest digest.Digest
	// Index is the image index that the reference resolved to, as raw
	// bytes, or nil for a single-platform kit. The descriptor annotation
	// of the index has priority over the one of the manifest (Kit
	// Specification §9.3).
	Index []byte
	// Manifest is the image manifest for the platform of the host, as
	// raw bytes.
	Manifest []byte
	// Image is the reference with which the runtime finds the content of
	// the kit, for example a tag of the template store. It can be empty
	// for a registry reference: the library then uses the reference with
	// Digest. A Source must set it for an OCI layout.
	Image string
	// Blob opens a blob of the kit (the configuration or a layer) by its
	// digest. The caller closes the stream. It can be nil when the Source
	// is a BlobSource.
	Blob func(ctx context.Context, d digest.Digest) (io.ReadCloser, error)
}

// NewLoader returns a load.Loader that reads kits from src. It checks the
// limits of this package, the digests of the index, the manifest and the
// configuration, and it refuses a published set (kind: set). Its layer
// streams stop at the size that the manifest gives.
func NewLoader(src Source) load.Loader {
	return newLoader(src, nil)
}

// budget counts the layers and bytes of all kits of one composition.
type budget struct {
	mu     sync.Mutex
	layers int
	bytes  int64
}

func (b *budget) add(ref string, layers int, size int64) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.layers += layers
	b.bytes += size
	if b.layers > MaxLayers {
		return errorf(ReasonTooLarge, "the kits have more than %d layers together", MaxLayers)
	}
	if b.bytes > MaxCompositionBytes {
		return errorf(ReasonTooLarge, "the layers of the kits are larger than %d GiB together", MaxCompositionBytes>>30)
	}
	return nil
}

func newLoader(src Source, b *budget) load.Loader {
	return func(ctx context.Context, ref string) (*load.Kit, error) {
		r, err := ParseRef(ref)
		if err != nil {
			return nil, err
		}
		if r.Kind == RefDir {
			return nil, errorf(ReasonInvalid, "the kit %q is a folder; build it first", r.Raw)
		}
		if src == nil {
			return nil, errorf(ReasonInvalid, "no source of kits")
		}
		st, err := src.Stored(ctx, ref)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, wrapError(ReasonInvalid, err, nil)
		}
		if st != nil && st.Blob == nil {
			if bs, ok := src.(BlobSource); ok {
				cp := *st
				cp.Blob = bs.Blob
				st = &cp
			}
		}
		if st == nil || st.Blob == nil {
			return nil, errorf(ReasonInvalid, "the source has no kit %q", ref)
		}
		k, err := loadStored(ctx, ref, r, st)
		if err != nil {
			return nil, err
		}
		if err := b.add(ref, len(k.Manifest.Layers), layerBytes(k.Manifest.Layers)); err != nil {
			return nil, err
		}
		return k, nil
	}
}

// loadStored checks st and turns it into a load.Kit.
func loadStored(ctx context.Context, ref string, r Ref, st *Stored) (*load.Kit, error) {
	if err := checkDigest(st.Digest); err != nil {
		return nil, errorf(ReasonInvalid, "kit %q: %v", ref, err)
	}
	if len(st.Manifest) > MaxManifestBytes || len(st.Index) > MaxManifestBytes {
		return nil, errorf(ReasonTooLarge, "kit %q: the manifest is larger than %d bytes", ref, MaxManifestBytes)
	}
	var manifest ocispec.Manifest
	if err := json.Unmarshal(st.Manifest, &manifest); err != nil {
		return nil, errorf(ReasonInvalid, "kit %q: the manifest is not valid JSON", ref)
	}
	var raw []byte
	if st.Index != nil {
		ann, err := checkIndex(st)
		if err != nil {
			return nil, errorf(ReasonInvalid, "kit %q: %v", ref, err)
		}
		raw = ann
	} else if !sameContent(st.Digest, st.Manifest) {
		return nil, errorf(ReasonInvalid, "kit %q: the manifest does not have the digest %s", ref, st.Digest)
	}
	if err := checkManifest(manifest); err != nil {
		return nil, errorf(ReasonInvalid, "kit %q: %v", ref, err)
	}
	if manifest.Config.Size > MaxConfigBytes {
		return nil, errorf(ReasonTooLarge, "kit %q: the configuration is %d bytes; the limit is %d", ref, manifest.Config.Size, MaxConfigBytes)
	}
	if size := layerBytes(manifest.Layers); size > MaxKitBytes || size < 0 {
		return nil, errorf(ReasonTooLarge, "kit %q: the layers are larger than %d GiB", ref, MaxKitBytes>>30)
	}
	if len(manifest.Layers) > MaxKitLayers {
		return nil, errorf(ReasonTooLarge, "kit %q has %d layers; the limit is %d", ref, len(manifest.Layers), MaxKitLayers)
	}
	if len(raw) == 0 {
		raw = []byte(manifest.Annotations[spec.AnnotationDescriptor])
	}
	if err := CheckDescriptor(raw); err != nil {
		var e *Error
		if errors.As(err, &e) {
			return nil, &Error{Reason: e.Reason, Message: cleanText(fmt.Sprintf("kit %q: %s", ref, e.Message), maxErrText), err: e.err}
		}
		return nil, err
	}
	config, err := readConfig(ctx, st, manifest.Config)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, wrapError(ReasonInvalid, fmt.Errorf("kit %q: %w", ref, err), nil)
	}
	image := st.Image
	if image == "" && r.Kind == RefLayout {
		image = r.Image
	}
	layers := manifest.Layers
	open := st.Blob
	return &load.Kit{
		Digest:     st.Digest,
		Manifest:   manifest,
		Config:     config,
		Image:      image,
		Descriptor: append([]byte(nil), raw...),
		LayerLoader: func(ctx context.Context, layer ocispec.Descriptor) (io.ReadCloser, error) {
			if !hasLayer(layers, layer) {
				return nil, fmt.Errorf("the layer %s is not in the manifest", layer.Digest)
			}
			rc, err := open(ctx, layer.Digest)
			if err != nil {
				return nil, err
			}
			return &sizedReader{rc: rc, left: layer.Size}, nil
		},
	}, nil
}

// CheckDescriptor checks a published descriptor annotation before the
// library decodes it again: the size, a strict decode, and the kind. A
// published set (kind: set) is refused, because the build turns a set into
// a workload or a mixin (Kit Specification §3.4).
func CheckDescriptor(raw []byte) error {
	if len(raw) == 0 {
		return errorf(ReasonInvalid, "the image has no %s annotation, so it is not a kit", spec.AnnotationDescriptor)
	}
	if len(raw) > MaxDescriptorBytes {
		return errorf(ReasonTooLarge, "the descriptor is %d bytes; the limit is %d", len(raw), MaxDescriptorBytes)
	}
	d, err := spec.Decode(raw)
	if err != nil {
		return wrapError(ReasonInvalid, err, nil)
	}
	switch d.Kind {
	case spec.KindWorkload, spec.KindMixin:
	case spec.KindSet:
		return errorf(ReasonInvalid, "the kit is a set of kits (kind: set); build it with sandpit kit build, which turns a set into one kit")
	default:
		return errorf(ReasonInvalid, "the kit has the unknown kind %q", d.Kind)
	}
	if _, err := spec.ValidatePublished(raw, d); err != nil {
		return wrapError(ReasonInvalid, err, nil)
	}
	return nil
}

// checkDigest checks that d is a sha256 or sha512 digest.
func checkDigest(d digest.Digest) error {
	if err := d.Validate(); err != nil {
		return fmt.Errorf("the digest %q is not valid", d)
	}
	if a := d.Algorithm(); a != digest.SHA256 && a != digest.SHA512 {
		return fmt.Errorf("the digest algorithm %s is not supported", a)
	}
	return nil
}

// sameContent reports whether data has the digest d.
func sameContent(d digest.Digest, data []byte) bool {
	if d.Validate() != nil {
		return false
	}
	return d.Algorithm().FromBytes(data) == d
}

// checkIndex checks the index of st: its digest, its form, and that it
// lists the manifest. It returns the descriptor annotation of the index.
func checkIndex(st *Stored) ([]byte, error) {
	if !sameContent(st.Digest, st.Index) {
		return nil, fmt.Errorf("the index does not have the digest %s", st.Digest)
	}
	var index ocispec.Index
	if err := json.Unmarshal(st.Index, &index); err != nil {
		return nil, errors.New("the index is not valid JSON")
	}
	if index.SchemaVersion != 2 {
		return nil, fmt.Errorf("the index has schemaVersion %d, not 2", index.SchemaVersion)
	}
	if index.ArtifactType != "" {
		return nil, errors.New("a kit index has no artifactType")
	}
	listed := false
	for _, m := range index.Manifests {
		if isImageManifest(m.MediaType) && checkDigest(m.Digest) == nil && sameContent(m.Digest, st.Manifest) {
			listed = true
			break
		}
	}
	if !listed {
		return nil, errors.New("the index does not list the manifest")
	}
	return []byte(index.Annotations[spec.AnnotationDescriptor]), nil
}

// checkManifest checks the form of a kit manifest.
func checkManifest(m ocispec.Manifest) error {
	if m.SchemaVersion != 2 {
		return fmt.Errorf("the manifest has schemaVersion %d, not 2", m.SchemaVersion)
	}
	if m.MediaType != "" && !isImageManifest(m.MediaType) {
		return fmt.Errorf("a kit is an image manifest, not %q", m.MediaType)
	}
	if err := checkDigest(m.Config.Digest); err != nil {
		return fmt.Errorf("the configuration: %v", err)
	}
	if m.Config.Size < 0 {
		return errors.New("the configuration has a negative size")
	}
	if len(m.Layers) == 0 {
		return errors.New("the manifest has no layer")
	}
	for _, l := range m.Layers {
		if err := checkDigest(l.Digest); err != nil {
			return fmt.Errorf("a layer: %v", err)
		}
		if l.Size < 0 {
			return fmt.Errorf("the layer %s has a negative size", l.Digest)
		}
	}
	return nil
}

func isImageManifest(mt string) bool {
	return mt == ocispec.MediaTypeImageManifest || mt == "application/vnd.docker.distribution.manifest.v2+json"
}

func isIndex(mt string) bool {
	return mt == ocispec.MediaTypeImageIndex || mt == "application/vnd.docker.distribution.manifest.list.v2+json"
}

// layerBytes returns the total size of layers, or -1 when the sum
// overflows.
func layerBytes(layers []ocispec.Descriptor) int64 {
	var n int64
	for _, l := range layers {
		if l.Size < 0 || n > (1<<62)-l.Size {
			return -1
		}
		n += l.Size
	}
	return n
}

func hasLayer(layers []ocispec.Descriptor, l ocispec.Descriptor) bool {
	for _, m := range layers {
		if m.Digest == l.Digest && m.Size == l.Size {
			return true
		}
	}
	return false
}

// readConfig reads and checks the image configuration of a kit.
func readConfig(ctx context.Context, st *Stored, d ocispec.Descriptor) (ocispec.Image, error) {
	data, err := readBlob(ctx, st.Blob, d.Digest, d.Size)
	if err != nil {
		return ocispec.Image{}, fmt.Errorf("the configuration: %w", err)
	}
	var config ocispec.Image
	if err := json.Unmarshal(data, &config); err != nil {
		return ocispec.Image{}, errors.New("the configuration is not valid JSON")
	}
	return config, nil
}

// readBlob reads the blob d of exactly size bytes and checks its digest.
func readBlob(ctx context.Context, open func(context.Context, digest.Digest) (io.ReadCloser, error), d digest.Digest, size int64) ([]byte, error) {
	rc, err := open(ctx, d)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, size+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != size {
		return nil, fmt.Errorf("the blob %s does not have the size %d", d, size)
	}
	if !sameContent(d, data) {
		return nil, fmt.Errorf("the blob does not have the digest %s", d)
	}
	return data, nil
}

// sizedReader gives at most left bytes of rc. More data is an error.
type sizedReader struct {
	rc   io.ReadCloser
	left int64
}

func (s *sizedReader) Read(p []byte) (int, error) {
	if s.left <= 0 {
		var one [1]byte
		if n, _ := s.rc.Read(one[:]); n > 0 {
			return 0, errors.New("the layer is larger than the manifest says")
		}
		return 0, io.EOF
	}
	if int64(len(p)) > s.left {
		p = p[:s.left]
	}
	n, err := s.rc.Read(p)
	s.left -= int64(n)
	if err == io.EOF && s.left > 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, err
}

func (s *sizedReader) Close() error { return s.rc.Close() }

// Layout files (OCI image layout specification).
const (
	layoutIndexFile = "index.json"
	layoutRefName   = "org.opencontainers.image.ref.name"
)

// NewLayoutSource returns a Source that reads kits from OCI image layouts on
// this host: each reference is "oci-layout:PATH[:TAG]". Without a tag the
// index of the layout must hold one image. An image index in the layout
// gives the manifest for linux and the architecture of this host. All
// reads go through os.Root, so a link cannot lead out of the layout.
func NewLayoutSource() Source { return layoutSource{} }

type layoutSource struct{}

func (layoutSource) Stored(ctx context.Context, ref string) (*Stored, error) {
	r, err := ParseRef(ref)
	if err != nil {
		return nil, err
	}
	if r.Kind != RefLayout {
		return nil, errorf(ReasonInvalid, "%q is not an OCI layout reference", ref)
	}
	dir := r.Dir
	open := func(ctx context.Context, d digest.Digest) (io.ReadCloser, error) {
		return openLayoutBlob(ctx, dir, d)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errorf(ReasonInvalid, "cannot open the OCI layout %q", dir)
	}
	defer root.Close()
	indexData, err := readRootFile(root, layoutIndexFile, MaxManifestBytes)
	if err != nil {
		return nil, errorf(ReasonInvalid, "the OCI layout %q: %v", dir, err)
	}
	var top ocispec.Index
	if err := json.Unmarshal(indexData, &top); err != nil {
		return nil, errorf(ReasonInvalid, "the OCI layout %q has an index.json that is not valid JSON", dir)
	}
	desc, err := pickTagged(top.Manifests, r.Tag)
	if err != nil {
		return nil, errorf(ReasonInvalid, "the OCI layout %q: %v", dir, err)
	}
	if err := checkDigest(desc.Digest); err != nil {
		return nil, errorf(ReasonInvalid, "the OCI layout %q: %v", dir, err)
	}
	if desc.Size < 0 || desc.Size > MaxManifestBytes {
		return nil, errorf(ReasonTooLarge, "the OCI layout %q: the manifest is larger than %d bytes", dir, MaxManifestBytes)
	}
	data, err := readBlob(ctx, open, desc.Digest, desc.Size)
	if err != nil {
		return nil, errorf(ReasonInvalid, "the OCI layout %q: %v", dir, err)
	}
	st := &Stored{Digest: desc.Digest, Image: r.Image, Blob: open}
	if !isIndex(desc.MediaType) {
		st.Manifest = data
		return st, nil
	}
	var index ocispec.Index
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, errorf(ReasonInvalid, "the OCI layout %q has an image index that is not valid JSON", dir)
	}
	m, err := pickPlatform(index.Manifests)
	if err != nil {
		return nil, errorf(ReasonInvalid, "the OCI layout %q: %v", dir, err)
	}
	if err := checkDigest(m.Digest); err != nil {
		return nil, errorf(ReasonInvalid, "the OCI layout %q: %v", dir, err)
	}
	if m.Size < 0 || m.Size > MaxManifestBytes {
		return nil, errorf(ReasonTooLarge, "the OCI layout %q: the manifest is larger than %d bytes", dir, MaxManifestBytes)
	}
	manifest, err := readBlob(ctx, open, m.Digest, m.Size)
	if err != nil {
		return nil, errorf(ReasonInvalid, "the OCI layout %q: %v", dir, err)
	}
	st.Index = data
	st.Manifest = manifest
	return st, nil
}

// pickTagged returns the entry of the layout index with the tag, or the
// only entry when tag is empty.
func pickTagged(ds []ocispec.Descriptor, tag string) (ocispec.Descriptor, error) {
	if tag == "" {
		if len(ds) != 1 {
			return ocispec.Descriptor{}, fmt.Errorf("the layout has %d images; give a tag", len(ds))
		}
		return ds[0], nil
	}
	var found []ocispec.Descriptor
	for _, d := range ds {
		if d.Annotations[layoutRefName] == tag {
			found = append(found, d)
		}
	}
	if len(found) != 1 {
		return ocispec.Descriptor{}, fmt.Errorf("the layout has %d images with the tag %q", len(found), tag)
	}
	return found[0], nil
}

// pickPlatform returns the image manifest of an image index for linux and
// the architecture of this host. A sole manifest with no platform also
// matches.
func pickPlatform(ds []ocispec.Descriptor) (ocispec.Descriptor, error) {
	var match []ocispec.Descriptor
	for _, d := range ds {
		if !isImageManifest(d.MediaType) {
			continue
		}
		if d.Platform == nil {
			if len(ds) == 1 {
				return d, nil
			}
			continue
		}
		if d.Platform.OS == "linux" && d.Platform.Architecture == runtime.GOARCH {
			match = append(match, d)
		}
	}
	if len(match) != 1 {
		return ocispec.Descriptor{}, fmt.Errorf("the image index has %d manifests for linux/%s", len(match), runtime.GOARCH)
	}
	return match[0], nil
}

// openLayoutBlob opens blobs/<algorithm>/<hex> of the layout dir.
func openLayoutBlob(_ context.Context, dir string, d digest.Digest) (io.ReadCloser, error) {
	if err := checkDigest(d); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, errors.New("cannot open the OCI layout")
	}
	defer root.Close()
	f, err := openRegular(root, "blobs/"+d.Algorithm().String()+"/"+d.Encoded())
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("the layout has no blob %s", d)
		}
		if errors.Is(err, errNotRegular) {
			return nil, fmt.Errorf("the blob %s is not a regular file", d)
		}
		return nil, fmt.Errorf("cannot open the blob %s", d)
	}
	return f, nil
}

// errNotRegular tells that a layout file is not a regular file.
var errNotRegular = errors.New("not a regular file")

// openRegular opens the file name of root for reading. It refuses a file
// that is not a regular file with errNotRegular. On Unix it opens with
// O_NONBLOCK, so that a named pipe in the layout does not block the open.
func openRegular(root *os.Root, name string) (*os.File, error) {
	flag := os.O_RDONLY
	if runtime.GOOS != "windows" {
		flag |= syscall.O_NONBLOCK
	}
	f, err := root.OpenFile(name, flag, 0)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, errNotRegular
	}
	return f, nil
}

// readRootFile reads the regular file name of root, at most max bytes.
func readRootFile(root *os.Root, name string, max int64) ([]byte, error) {
	f, err := openRegular(root, name)
	if errors.Is(err, errNotRegular) {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot open %s", name)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read %s", name)
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", name, max)
	}
	return data, nil
}
