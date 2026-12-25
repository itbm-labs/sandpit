package templates

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
)

// Labels of a saved template.
const (
	// LabelBaseDigest is the manifest digest of the base template of a
	// saved template. Commit sets it.
	LabelBaseDigest = "org.opencontainers.image.base.digest"
	// LabelBaseName is the reference of the base template of a saved
	// template. Commit sets it.
	LabelBaseName = "org.opencontainers.image.base.name"
	// LabelSaveExclude holds more paths that a template save leaves out:
	// a JSON array of absolute guest paths or "~/" paths. A saved template
	// keeps the label of its base.
	LabelSaveExclude = "io.sandpit.save.exclude"
)

const (
	// defaultCreatedBy is the history entry of a saved layer when
	// CommitOptions.CreatedBy is empty.
	defaultCreatedBy = "sandpit template save"
	// maxConfigSize limits a config blob that Commit reads again.
	maxConfigSize = 8 << 20
	// commitLevel is the gzip level of a saved layer.
	commitLevel = gzip.DefaultCompression
)

// CommitOptions are the options of Store.Commit.
type CommitOptions struct {
	// Base is the ID, the digest or the reference of the base template,
	// as for Get. Commit holds a lease on it until it returns.
	Base string
	// Ref is the reference of the new template, for example
	// "my-template:1". It must be a registry reference with a tag or with
	// no tag, not a digest, an OCI layout or a Docker archive. Commit
	// normalises it ("docker.io/library/my-template:1"). When Ref points
	// to another template, it moves to the new template, as on a pull.
	Ref string
	// Layer is the new layer: an uncompressed tar stream that package
	// savelayer filtered. Commit reads it to the end.
	Layer io.Reader
	// Labels are added to the labels of the base. They replace a label of
	// the base with the same key. Commit then sets LabelBaseDigest and
	// LabelBaseName.
	Labels map[string]string
	// CreatedBy is the "created_by" text of the history entry of the new
	// layer. Empty means "sandpit template save".
	CreatedBy string
	// Artefacts selects the artefacts of the new template, as for
	// PullWith.
	Artefacts PullOptions
}

// Commit makes a new template from a base template and one more layer, for
// a template save. progress gets short status lines; it can be nil.
//
// Commit gzips the layer into a blob of the store, and hashes the gzip
// bytes (the digest) and the tar bytes (the diff ID). The new image config
// is the config of the base, with the diff ID added to rootfs.diff_ids, a
// history entry, the time of the commit as "created", and the labels. The
// new manifest is an OCI manifest with the layers of the base and the new
// tar+gzip layer, and the annotations LabelBaseDigest and LabelBaseName.
// The labels and the config never come from the layer.
//
// Commit makes the artefacts that o.Artefacts selects before it records
// the template, so that a crash never leaves a record with no artefact.
// The record lists the blobs of all layers, so the base template can go
// later and the new template keeps its layers. When the commit gives a
// digest that the store has, Commit adds the reference to that template.
func (s *Store) Commit(ctx context.Context, o CommitOptions, progress func(string)) (*Template, error) {
	return s.impl.commit(ctx, o, progress)
}

// layerBlob is the result of writeLayerBlob.
type layerBlob struct {
	digest v1.Hash // of the compressed bytes
	diffID v1.Hash // of the tar bytes
	size   int64   // of the compressed bytes
	raw    int64   // of the tar bytes
}

func (s *store) commit(ctx context.Context, o CommitOptions, progress func(string)) (*Template, error) {
	emit := progress
	if emit == nil {
		emit = func(string) {}
	}
	if o.Layer == nil {
		return nil, errors.New("templates: commit with no layer")
	}
	if o.Artefacts.NoRootfs && o.Artefacts.Disk == nil {
		return nil, errors.New("templates: a commit with no root file system needs a disk builder")
	}
	ref, err := commitRef(o.Ref)
	if err != nil {
		return nil, err
	}
	for k := range o.Labels {
		if k == "" {
			return nil, errors.New("templates: commit with an empty label key")
		}
	}
	createdBy := o.CreatedBy
	if createdBy == "" {
		createdBy = defaultCreatedBy
	}

	base, release, err := s.acquire(ctx, o.Base)
	if err != nil {
		return nil, err
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	emit(fmt.Sprintf("saving %s from template %s", ref, base.ID))
	bh, err := v1.NewHash(base.Digest)
	if err != nil {
		return nil, err
	}
	bmf, err := s.readManifest(bh)
	if err != nil {
		return nil, fmt.Errorf("template %s: %w", base.ID, err)
	}
	bcfg, err := s.readConfig(bmf.Config)
	if err != nil {
		return nil, fmt.Errorf("template %s: %w", base.ID, err)
	}
	if len(bcfg.RootFS.DiffIDs) != len(bmf.Layers) {
		return nil, fmt.Errorf("template %s: the config has %d diff IDs for %d layers", base.ID, len(bcfg.RootFS.DiffIDs), len(bmf.Layers))
	}
	if len(bmf.Layers)+1 > maxLayers {
		return nil, fmt.Errorf("template %s has %d layers; a saved template can have at most %d", base.ID, len(bmf.Layers), maxLayers)
	}

	t, dangling, err := s.commitBlobs(ctx, o, ref, createdBy, base, bmf, bcfg, emit)
	// The base can go now: the new record lists its blobs.
	release()
	released = true
	s.dropDangling(dangling)
	if err != nil {
		return nil, fmt.Errorf("commit %s: %w", ref, err)
	}
	emit(fmt.Sprintf("saved %s (%s)", ref, t.ID))
	return t, nil
}

// commitBlobs writes the blobs and the artefacts of the new image, and
// records it. It returns the digests of the templates that lost their last
// reference.
func (s *store) commitBlobs(ctx context.Context, o CommitOptions, ref, createdBy string, base *Template,
	bmf *v1.Manifest, bcfg *v1.ConfigFile, emit func(string)) (*Template, []string, error) {
	// The layer streams for as long as the export runs, up to hours. It
	// goes to a temporary file with no lock of the blobs, so that a
	// removal, a GC or a pull does not wait for the export. GC keeps the
	// temporary layer files while layerWrites is not zero. The lease of
	// Commit keeps the blobs of the base.
	s.mu.Lock()
	s.layerWrites++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.layerWrites--
		s.mu.Unlock()
	}()
	emit("writing the layer")
	lb, tmp, err := s.stageLayer(ctx, o.Layer, types.OCILayer)
	if err != nil {
		return nil, nil, fmt.Errorf("write the layer: %w", err)
	}

	// The new blobs have no record until the end. GC removes the blobs
	// that no record uses, so it must not run until then.
	s.blobMu.RLock()
	locked := true
	defer func() {
		if locked {
			s.blobMu.RUnlock()
		}
	}()
	if err := s.linkLayer(lb, tmp); err != nil {
		return nil, nil, fmt.Errorf("write the layer: %w", err)
	}
	emit(fmt.Sprintf("wrote the layer (%s, %s compressed)", formatBytes(lb.raw), formatBytes(lb.size)))

	now := time.Now().UTC().Truncate(time.Second)
	cfg := bcfg.DeepCopy()
	cfg.Created = v1.Time{Time: now}
	cfg.RootFS.Type = "layers"
	cfg.RootFS.DiffIDs = append(cfg.RootFS.DiffIDs, lb.diffID)
	cfg.History = append(cfg.History, v1.History{Created: v1.Time{Time: now}, CreatedBy: createdBy})
	labels := maps.Clone(cfg.Config.Labels)
	if labels == nil {
		labels = map[string]string{}
	}
	maps.Copy(labels, o.Labels)
	labels[LabelBaseDigest] = base.Digest
	labels[LabelBaseName] = base.Ref
	cfg.Config.Labels = labels
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		return nil, nil, err
	}
	cfgHash, _, err := v1.SHA256(bytes.NewReader(rawCfg))
	if err != nil {
		return nil, nil, err
	}
	if err := s.writeBlob(ctx, cfgHash, int64(len(rawCfg)), func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(rawCfg)), nil
	}); err != nil {
		return nil, nil, fmt.Errorf("write config: %w", err)
	}

	layers := make([]v1.Descriptor, 0, len(bmf.Layers)+1)
	for _, l := range bmf.Layers {
		layers = append(layers, v1.Descriptor{
			MediaType:   ociLayerType(l.MediaType),
			Size:        l.Size,
			Digest:      l.Digest,
			Annotations: l.Annotations,
		})
	}
	layers = append(layers, v1.Descriptor{MediaType: types.OCILayer, Size: lb.size, Digest: lb.digest})
	mf := v1.Manifest{
		SchemaVersion: 2,
		MediaType:     types.OCIManifestSchema1,
		Config:        v1.Descriptor{MediaType: types.OCIConfigJSON, Size: int64(len(rawCfg)), Digest: cfgHash},
		Layers:        layers,
		Annotations:   map[string]string{LabelBaseDigest: base.Digest, LabelBaseName: base.Ref},
	}
	rawMf, err := json.Marshal(mf)
	if err != nil {
		return nil, nil, err
	}
	h, _, err := v1.SHA256(bytes.NewReader(rawMf))
	if err != nil {
		return nil, nil, err
	}
	if err := s.writeBlob(ctx, h, int64(len(rawMf)), func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(rawMf)), nil
	}); err != nil {
		return nil, nil, fmt.Errorf("write manifest: %w", err)
	}
	digest := h.String()

	// The lock order is the digest, then s.blobMu (doPull and
	// ensureRootfs). This function holds s.blobMu, so it must not wait for
	// the digest. The new digest has the time of the commit, so a pull or
	// another commit of it at the same time is very rare.
	unlock, ok := s.tryLockDigest(digest)
	if !ok {
		return nil, nil, fmt.Errorf("a pull or a save of image %s runs at the same time; try again", shortID(digest))
	}
	defer unlock()

	s.mu.Lock()
	if r := s.recs[digest]; r != nil {
		// The same image again: add the reference, then make the
		// missing artefacts with no lock.
		dangling := s.addRefLocked(r, ref)
		r.PulledAt = time.Now().UTC()
		err := s.saveLocked()
		s.mu.Unlock()
		unlock()
		s.blobMu.RUnlock()
		locked = false
		if err != nil {
			return nil, dangling, err
		}
		t, err := s.commitArtefacts(ctx, digest, o.Artefacts, emit)
		return t, dangling, err
	}
	s.mu.Unlock()

	r, err := s.newRecord(ctx, h, &mf, cfg, o.Artefacts, emit)
	if err != nil {
		return nil, nil, err
	}
	r.ManifestSize = int64(len(rawMf))
	s.mu.Lock()
	r = s.putLocked(r)
	dangling := s.addRefLocked(r, ref)
	err = s.saveLocked()
	t := r.clone()
	s.mu.Unlock()
	unlock()
	s.blobMu.RUnlock()
	locked = false
	if err == nil && o.Artefacts.Disk != nil && !t.hasDisk(o.Artefacts.OneDisk) {
		t, err = s.ensureDisk(ctx, digest, o.Artefacts.Disk, o.Artefacts.OneDisk, emit)
	}
	return t, dangling, err
}

// commitArtefacts makes the artefacts that opts select for a template that
// the store has. No lock of the store may be held.
func (s *store) commitArtefacts(ctx context.Context, digest string, opts PullOptions, emit func(string)) (*Template, error) {
	t, err := s.get(digest)
	if err != nil {
		return nil, err
	}
	if !opts.NoRootfs && !t.hasRootfs(opts.OneFolder) {
		if t, err = s.ensureRootfs(ctx, digest, opts.OneFolder, emit); err != nil {
			return nil, err
		}
	}
	if opts.Disk != nil && !t.hasDisk(opts.OneDisk) {
		if t, err = s.ensureDisk(ctx, digest, opts.Disk, opts.OneDisk, emit); err != nil {
			return nil, err
		}
	}
	return t, nil
}

// tryLockDigest takes the digest lock of lockDigest when no other holder
// has it. It never waits.
func (s *store) tryLockDigest(d string) (func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.dlocks[d]; busy {
		return nil, false
	}
	ch := make(chan struct{})
	s.dlocks[d] = ch
	done := false
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if done {
			return
		}
		done = true
		delete(s.dlocks, d)
		close(ch)
	}, true
}

// commitRef normalises the reference of a saved template.
func commitRef(ref string) (string, error) {
	src, err := parseSource(ref)
	if err != nil {
		return "", err
	}
	if src.kind != kindRegistry {
		return "", fmt.Errorf("templates: a saved template needs a registry reference, for example my-template:1, not %q", ref)
	}
	if src.digest != "" {
		return "", fmt.Errorf("templates: the reference of a saved template must not have a digest: %q", ref)
	}
	return src.norm, nil
}

// ociLayerType gives the OCI media type of a Docker layer media type. The
// bytes of the two types are the same.
func ociLayerType(mt types.MediaType) types.MediaType {
	switch mt {
	case types.DockerLayer:
		return types.OCILayer
	case types.DockerUncompressedLayer:
		return types.OCIUncompressedLayer
	}
	return mt
}

// readManifest reads the manifest blob of the image with digest h, and
// checks its digest and its layers.
func (s *store) readManifest(h v1.Hash) (*v1.Manifest, error) {
	b, err := s.readBlobVerified(h, maxManifestSize)
	if err != nil {
		return nil, fmt.Errorf("read the manifest: %w", err)
	}
	mf, err := v1.ParseManifest(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("read the manifest: %w", err)
	}
	if !mf.Config.MediaType.IsConfig() {
		return nil, fmt.Errorf("not a container image: config media type %q", mf.Config.MediaType)
	}
	if err := checkLayers(mf.Layers); err != nil {
		return nil, err
	}
	return mf, nil
}

// readConfig reads the config blob of a manifest, and checks its digest.
func (s *store) readConfig(d v1.Descriptor) (*v1.ConfigFile, error) {
	if !validHash(d.Digest) {
		return nil, fmt.Errorf("invalid config digest %q", d.Digest.String())
	}
	b, err := s.readBlobVerified(d.Digest, maxConfigSize)
	if err != nil {
		return nil, fmt.Errorf("read the config: %w", err)
	}
	cfg, err := v1.ParseConfigFile(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("read the config: %w", err)
	}
	return cfg, nil
}

// readBlobVerified reads a blob of at most max bytes, and checks its
// digest. The file is on the disk of the host, so it reads it again.
func (s *store) readBlobVerified(h v1.Hash, max int64) ([]byte, error) {
	p, err := s.blobPath(h)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("%w; pull the template again", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("the blob is larger than %d bytes", max)
	}
	hasher, err := v1.Hasher(h.Algorithm)
	if err != nil {
		return nil, err
	}
	hasher.Write(b)
	if hex.EncodeToString(hasher.Sum(nil)) != h.Hex {
		return nil, errors.New("the blob does not have its digest; pull the template again")
	}
	return b, nil
}

// layerTmpPrefix starts the name of the temporary file of stageLayer.
const layerTmpPrefix = "layer" + tmpSuffix + "-"

// stageLayer compresses the tar stream r into a temporary file in the blob
// folder, and returns the digests and the path of the file. mt gives the
// compression: gzip for types.OCILayer, and zstd for types.OCILayerZStd. It
// hashes the compressed bytes and the tar bytes, and reads at most
// maxBlobSize tar bytes.
// It needs no lock of the blobs, but the caller must count the write in
// layerWrites until linkLayer, so that GC keeps the file.
func (s *store) stageLayer(ctx context.Context, r io.Reader, mt types.MediaType) (layerBlob, string, error) {
	dir := filepath.Join(s.layoutPath, "blobs", "sha256")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return layerBlob{}, "", err
	}
	f, err := os.CreateTemp(dir, layerTmpPrefix+"*")
	if err != nil {
		return layerBlob{}, "", err
	}
	tmp := f.Name()
	closed, ok := false, false
	defer func() {
		if !closed {
			f.Close()
		}
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	zh, dh := sha256.New(), sha256.New()
	zc := &countWriter{}
	zw, err := layerCompressor(io.MultiWriter(f, zh, zc), mt)
	if err != nil {
		return layerBlob{}, "", err
	}
	n, err := io.Copy(io.MultiWriter(zw, dh), ctxReader{ctx, io.LimitReader(r, maxBlobSize+1)})
	if err != nil {
		return layerBlob{}, "", err
	}
	if n > maxBlobSize {
		return layerBlob{}, "", fmt.Errorf("the layer is larger than %s", formatBytes(maxBlobSize))
	}
	if err := zw.Close(); err != nil {
		return layerBlob{}, "", err
	}
	if err := f.Sync(); err != nil {
		return layerBlob{}, "", err
	}
	// Close the file before the rename of linkLayer: Windows cannot
	// rename an open file.
	closed = true
	if err := f.Close(); err != nil {
		return layerBlob{}, "", err
	}
	ok = true
	return layerBlob{
		digest: v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(zh.Sum(nil))},
		diffID: v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(dh.Sum(nil))},
		size:   zc.n,
		raw:    n,
	}, tmp, nil
}

// layerCompressor returns the compressor of a new layer with the media type
// mt. The same tar bytes always give the same compressed bytes: the zstd
// encoder uses one goroutine. An agent layer uses zstd, because each
// sandbox backend unpacks it some times faster than gzip.
func layerCompressor(w io.Writer, mt types.MediaType) (io.WriteCloser, error) {
	if mt == types.OCILayerZStd {
		return zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1))
	}
	return gzip.NewWriterLevel(w, commitLevel)
}

// linkLayer gives the temporary file tmp of stageLayer the digest name of
// the layer, or removes it when the store has the layer. s.blobMu must be
// held for reading.
func (s *store) linkLayer(lb layerBlob, tmp string) error {
	dir := filepath.Dir(tmp)
	dst := filepath.Join(dir, lb.digest.Hex)
	if fi, err := os.Lstat(dst); err == nil && fi.Mode().IsRegular() && fi.Size() == lb.size {
		// The store has this layer.
		_ = os.Remove(tmp)
		return nil
	}
	// os.CreateTemp made the file with mode 0600.
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	syncDir(dir)
	return nil
}

// countWriter counts the bytes that it gets.
type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
}
