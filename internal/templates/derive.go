package templates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// Derived templates.
//
// Derive makes the image of an official agent template: a base image and
// one more layer, which the daemon makes on the host. The store does not
// keep the base image as a template, but it keeps the manifest and the
// config of the base with the derived template. So the next template on
// the same base needs only its own layer, and no connection to the registry
// of the base.

// deriveLockPrefix makes the lock (lockDigest) of a reference that Derive
// makes different from the lock of a digest.
const deriveLockPrefix = "derive "

// DeriveOptions are the options of Store.Derive.
type DeriveOptions struct {
	// Base is the registry reference of the base image.
	Base string
	// BaseDigest pins the base image, as PullOptions.Digest does. Derive
	// uses another image of the reference Base only with Refresh, and when
	// the registry does not give the pinned one and the store has another
	// one. Artefacts.Digest has no effect.
	BaseDigest string
	// Ref is the reference of the new template. It must be a registry
	// reference with a tag, not a digest, an OCI layout or a Docker archive.
	Ref string
	// Key names the layer and the change of the config: the same Key always
	// gives the same bytes. Derive uses the layer of another template with
	// the same Key again, and does not call Layer.
	Key string
	// Title names the layer in the status lines, for example "the
	// claude-code layer".
	Title string
	// Layer writes the layer as an uncompressed tar stream. progress gets
	// short status lines.
	Layer func(ctx context.Context, w io.Writer, progress func(string)) error
	// Config changes the image config of the base. The labels are never
	// nil.
	Config func(c *v1.Config)
	// CreatedBy is the "created_by" text of the history entry of the layer.
	CreatedBy string
	// Refresh looks for a new base image in the registry. Without it,
	// Derive uses the base image that the store has, and connects to the
	// registry only when the store has none.
	Refresh bool
	// Artefacts selects the artefacts of the new template, as for
	// PullWith.
	Artefacts PullOptions
}

// derivation tells how Derive made a template. The store writes it in its
// index and not in the image, so that no image can claim it.
type derivation struct {
	// Key is DeriveOptions.Key.
	Key string `json:"key"`
	// Base is the normalised reference of the base image. BaseDigest and
	// BaseConfig are the digests of its manifest and its config.
	Base       string `json:"base"`
	BaseDigest string `json:"base_digest"`
	BaseConfig string `json:"base_config"`
	// BaseSignedBy are the IDs of the keys whose signatures of the base image
	// the checks found (SignatureCheck).
	BaseSignedBy []string `json:"base_signed_by,omitempty"`
	// Layer describes the layer that Derive added, and DiffID is the
	// digest of its tar bytes.
	Layer  v1.Descriptor `json:"layer"`
	DiffID string        `json:"diff_id"`
}

// Derive makes a template from a base image in a registry and one more
// layer, with no Docker. When the store has the template and the base image
// did not change, Derive returns it. progress gets short status lines; it
// can be nil.
//
// Derive downloads the base image and makes the layer at the same time. It
// checks the size and the digest of each blob of the base. The new image
// has the config of the base with the change of o.Config, and the "created"
// time of the base, so that the same base and the same layer always give
// the same digest. The manifest has the annotations LabelBaseDigest and
// LabelBaseName.
//
// With o.Refresh, Derive looks in the registry for a new base image. When
// the registry gives an error and the store has a base image that the
// template o.Ref does not have yet, Derive uses that one. Thus a base image
// that a user imported works too, also when no registry has it. Derive does
// the same when the registry does not give the image of o.BaseDigest.
//
// Derive checks the signature of the base image (SetSignatureCheck), also of
// one that the store has, except for the image of o.BaseDigest.
//
// Concurrent calls with the same references and artefacts share one run. The
// run stops when the contexts of all callers end.
func (s *Store) Derive(ctx context.Context, o DeriveOptions, progress func(string)) (*Template, error) {
	return s.impl.derive(ctx, o, progress)
}

func (s *store) derive(ctx context.Context, o DeriveOptions, progress func(string)) (*Template, error) {
	if o.Layer == nil || o.Key == "" {
		return nil, errors.New("templates: a derived template needs a layer and its key")
	}
	if o.Title == "" {
		o.Title = "the last layer"
	}
	o.Artefacts.Digest = ""
	if o.Artefacts.NoRootfs && o.Artefacts.Disk == nil {
		return nil, errors.New("templates: a derived template with no root file system needs a disk builder")
	}
	ref, err := commitRef(o.Ref)
	if err != nil {
		return nil, err
	}
	base, err := parseSource(o.Base)
	if err != nil {
		return nil, err
	}
	if base.kind != kindRegistry {
		return nil, fmt.Errorf("templates: the base image must be a registry reference, not %q", o.Base)
	}
	if o.Refresh {
		o.BaseDigest = ""
	}
	if base, err = base.pin(o.BaseDigest); err != nil {
		return nil, err
	}
	key := deriveLockPrefix + ref + "\x00" + base.norm + "\x00" + o.BaseDigest + "\x00" + o.Key + o.Artefacts.key()
	if o.Refresh {
		key += "\x00refresh"
	}
	return s.share(ctx, key, o.Artefacts.Bytes, progress, func(ctx context.Context, c *call) (*Template, error) {
		o.Artefacts.Bytes = c.emitBytes
		// One run at a time for each reference.
		unlock, err := s.lockDigest(ctx, deriveLockPrefix+ref)
		if err != nil {
			return nil, err
		}
		defer unlock()
		t, err := s.doDerive(ctx, ref, base, o, c.emit)
		if err != nil {
			return nil, fmt.Errorf("make %s: %w", ref, err)
		}
		return t, nil
	})
}

// deriveBase is the base image of a derived template.
type deriveBase struct {
	digest v1.Hash
	mf     *v1.Manifest
	cfg    *v1.ConfigFile
	// img is the image in the registry, with its raw manifest and config.
	// It is nil when the store has the blobs.
	img           v1.Image
	rawMf, rawCfg []byte
	// signed are the IDs of the keys that signed the image (checkBase).
	signed []string
	// release ends the lease that keeps the blobs of the store, or the
	// requests to the registry.
	release func()
}

func (s *store) doDerive(ctx context.Context, ref string, src source, o DeriveOptions, emit func(string)) (*Template, error) {
	if !o.Refresh {
		if d, from := s.derivedDigest(ref, src.norm, o.Key, ""); d != "" {
			signed, err := s.checkBase(ctx, src.norm, from, o.BaseDigest, emit)
			if err == nil {
				err = s.setBaseSigned(d, signed)
			}
			if err != nil {
				return nil, err
			}
			return s.commitArtefacts(ctx, d, o.Artefacts, emit)
		}
	}
	base, err := s.deriveBase(ctx, src, o.Refresh, emit)
	if err != nil {
		if (o.Refresh || o.BaseDigest != "") && ctx.Err() == nil {
			base = s.storedBase(ctx, src.norm, "")
		}
		if base == nil {
			return nil, err
		}
		if _, has := s.derivedDigest(ref, src.norm, o.Key, ""); has == base.digest.String() {
			// The store has nothing newer than what the template has.
			base.release()
			return nil, err
		}
		emit(fmt.Sprintf("using the base image of the store (%s), because the registry gave an error: %v", shortID(base.digest.String()), err))
	}
	defer base.release()
	if base.signed, err = s.checkBase(ctx, src.norm, base.digest.String(), o.BaseDigest, emit); err != nil {
		return nil, err
	}
	if d, _ := s.derivedDigest(ref, src.norm, o.Key, base.digest.String()); d != "" {
		if err := s.setBaseSigned(d, base.signed); err != nil {
			return nil, err
		}
		s.touch(d)
		emit(fmt.Sprintf("template %s is up to date", shortID(d)))
		return s.commitArtefacts(ctx, d, o.Artefacts, emit)
	}
	if n := len(base.mf.Layers); n+1 > maxLayers {
		return nil, fmt.Errorf("the base image has %d layers; it can have at most %d", n, maxLayers-1)
	}
	if len(base.cfg.RootFS.DiffIDs) != len(base.mf.Layers) {
		return nil, fmt.Errorf("the config of the base image has %d diff IDs for %d layers", len(base.cfg.RootFS.DiffIDs), len(base.mf.Layers))
	}
	d, dangling, err := s.deriveImage(ctx, ref, src, base, o, emit)
	s.dropDangling(dangling)
	if err != nil {
		return nil, err
	}
	// The same image can have a record with another artefact, for example
	// after a change of the backend.
	t, err := s.commitArtefacts(ctx, d, o.Artefacts, emit)
	if err != nil {
		return nil, err
	}
	emit(fmt.Sprintf("made %s (%s)", ref, t.ID))
	return t, nil
}

// derivedDigest returns the digest of the template ref when Derive made it
// from the base reference base with key, and the digest of its base image.
// When baseDigest is not empty, the base must have that digest. Both results
// are "" when there is no such template.
func (s *store) derivedDigest(ref, base, key, baseDigest string) (digest, from string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.recs {
		if d := r.Derived; d != nil && d.Key == key && d.Base == base && (baseDigest == "" || d.BaseDigest == baseDigest) && slices.Contains(r.Refs, ref) {
			return r.Digest, d.BaseDigest
		}
	}
	return "", ""
}

// touch sets the time of the template with digest d to now: a check found
// that its base is the newest one.
func (s *store) touch(d string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.recs[d]; r != nil {
		r.PulledAt = time.Now().UTC()
		// An error stays for the next write of the index.
		_ = s.saveLocked()
	}
}

// deriveBase finds the base image: in the store, or in the registry when
// refresh is set or the store has none. The caller runs release after the
// use of the blobs.
func (s *store) deriveBase(ctx context.Context, src source, refresh bool, emit func(string)) (*deriveBase, error) {
	if !refresh {
		if b := s.storedBase(ctx, src.norm, src.digest); b != nil {
			emit(fmt.Sprintf("using the base image %s (%s)", src.norm, b.digest.Hex[:12]))
			return b, nil
		}
	}
	emit("looking for the base image " + src.norm)
	// The requests for the layers use the context of the image. A read that
	// waits for the registry ends only with that context.
	ctx, stop := context.WithCancel(ctx)
	place := ""
	fail := func(err error) (*deriveBase, error) {
		stop()
		return nil, fmt.Errorf("the base image %s%s: %w", src.norm, place, err)
	}
	to, opts, err := s.place(ctx, src.ref)
	if err != nil {
		return fail(err)
	}
	place = placeText(src.ref, to)
	from := src.ref
	src.ref = to
	img, err := src.image(opts...)
	if err != nil {
		return fail(upstreamError(from, to, err))
	}
	b := &deriveBase{img: img, release: stop}
	if b.digest, err = img.Digest(); err != nil {
		return fail(err)
	}
	if !validHash(b.digest) {
		return fail(fmt.Errorf("invalid manifest digest %q", b.digest.String()))
	}
	if src.digest != "" && src.digest != b.digest.String() {
		return fail(fmt.Errorf("the manifest has digest %s", b.digest))
	}
	if b.mf, err = img.Manifest(); err != nil {
		return fail(fmt.Errorf("read manifest: %w", err))
	}
	if b.rawMf, err = img.RawManifest(); err != nil {
		return fail(fmt.Errorf("read manifest: %w", err))
	}
	if !b.mf.Config.MediaType.IsConfig() {
		return fail(fmt.Errorf("not a container image: config media type %q", b.mf.Config.MediaType))
	}
	if err := checkLayers(b.mf.Layers); err != nil {
		return fail(err)
	}
	if b.rawCfg, err = img.RawConfigFile(); err != nil {
		return fail(fmt.Errorf("read config: %w", err))
	}
	if b.cfg, err = img.ConfigFile(); err != nil {
		return fail(fmt.Errorf("read config: %w", err))
	}
	if err := checkPlatform(b.cfg); err != nil {
		return fail(err)
	}
	return b, nil
}

// storedBase returns the newest base image with the reference ref that the
// store has with all its blobs: a template that a pull got, or the base of
// a derived template. When digest is not empty, the base must have it. It
// returns nil when there is none. The base holds a lease on its template.
func (s *store) storedBase(ctx context.Context, ref, digest string) *deriveBase {
	type candidate struct{ template, manifest string }
	var cands []candidate
	s.mu.Lock()
	for _, r := range s.sortedLocked() {
		switch {
		case slices.Contains(r.Refs, ref) && r.Kit == nil:
			cands = append(cands, candidate{r.Digest, r.Digest})
		case r.Derived != nil && r.Derived.Base == ref:
			cands = append(cands, candidate{r.Digest, r.Derived.BaseDigest})
		}
	}
	s.mu.Unlock()
	for _, c := range cands {
		if digest != "" && c.manifest != digest {
			continue
		}
		h, err := v1.NewHash(c.manifest)
		if err != nil || !validHash(h) {
			continue
		}
		_, release, err := s.acquire(ctx, c.template)
		if err != nil {
			continue
		}
		b := &deriveBase{digest: h, release: release}
		if b.mf, err = s.readManifest(h); err == nil {
			if b.cfg, err = s.readConfig(b.mf.Config); err == nil {
				if err = checkPlatform(b.cfg); err == nil {
					_, err = s.layerFiles(b.mf.Layers)
				}
			}
		}
		if err == nil {
			return b
		}
		// A blob is missing or damaged. Another template or the registry
		// can have it.
		release()
	}
	return nil
}

// deriveImage writes the blobs and the artefacts of the derived image and
// records it. It returns the digest of the image, and the digests of the
// templates that lost their last reference.
func (s *store) deriveImage(ctx context.Context, ref string, src source, base *deriveBase, o DeriveOptions, emit func(string)) (string, []string, error) {
	hold := s.holdBlobs()
	defer hold.release()
	layer, err := s.deriveLayers(ctx, base, o, hold, emit)
	if err != nil {
		return "", nil, err
	}

	cfg := base.cfg.DeepCopy()
	if cfg.Config.Labels == nil {
		cfg.Config.Labels = map[string]string{}
	}
	if o.Config != nil {
		o.Config(&cfg.Config)
	}
	cfg.RootFS.Type = "layers"
	cfg.RootFS.DiffIDs = append(cfg.RootFS.DiffIDs, layer.diffID)
	cfg.History = append(cfg.History, v1.History{Created: base.cfg.Created, CreatedBy: o.CreatedBy})
	rawCfg, err := json.Marshal(cfg)
	if err != nil {
		return "", nil, err
	}
	cfgHash, _, err := v1.SHA256(bytes.NewReader(rawCfg))
	if err != nil {
		return "", nil, err
	}
	mf := v1.Manifest{
		SchemaVersion: 2,
		MediaType:     types.OCIManifestSchema1,
		Config:        v1.Descriptor{MediaType: types.OCIConfigJSON, Size: int64(len(rawCfg)), Digest: cfgHash},
		Annotations:   map[string]string{LabelBaseDigest: base.digest.String(), LabelBaseName: src.norm},
	}
	for _, l := range base.mf.Layers {
		mf.Layers = append(mf.Layers, v1.Descriptor{MediaType: ociLayerType(l.MediaType), Size: l.Size, Digest: l.Digest, Annotations: l.Annotations})
	}
	mf.Layers = append(mf.Layers, layer.desc)
	rawMf, err := json.Marshal(mf)
	if err != nil {
		return "", nil, err
	}
	h, _, err := v1.SHA256(bytes.NewReader(rawMf))
	if err != nil {
		return "", nil, err
	}
	digest := h.String()
	if err := hold.write(ctx, cfgHash, rawCfg); err != nil {
		return "", nil, fmt.Errorf("write config: %w", err)
	}
	if err := hold.write(ctx, h, rawMf); err != nil {
		return "", nil, fmt.Errorf("write manifest: %w", err)
	}

	// The lock order is the digest, then s.blobMu (doPull).
	unlock, err := s.lockDigest(ctx, digest)
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()
	s.mu.Lock()
	r := s.recs[digest]
	s.mu.Unlock()
	if r == nil {
		opts := o.Artefacts
		opts.baseLayers = len(base.mf.Layers)
		if r, err = s.newRecord(ctx, h, &mf, cfg, opts, emit); err != nil {
			return "", nil, err
		}
		r.ManifestSize = int64(len(rawMf))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r = s.putLocked(r)
	r.PulledAt = time.Now().UTC()
	r.Derived = &derivation{
		Key: o.Key, Base: src.norm, BaseDigest: base.digest.String(), BaseConfig: base.mf.Config.Digest.String(),
		BaseSignedBy: base.signed, Layer: layer.desc, DiffID: layer.diffID.String(),
	}
	dangling := s.addRefLocked(r, ref)
	return digest, dangling, s.saveLocked()
}

// derivedLayer is the layer that Derive adds to the base image.
type derivedLayer struct {
	desc   v1.Descriptor
	diffID v1.Hash
}

// deriveLayers writes the blobs of the base image that the store does not
// have, and the layer of o, at the same time. The first error ends the
// other work. hold keeps the blobs.
func (s *store) deriveLayers(ctx context.Context, base *deriveBase, o DeriveOptions, hold *blobHold, emit func(string)) (*derivedLayer, error) {
	if l := s.storedLayer(ctx, o.Key, hold); l != nil {
		emit(fmt.Sprintf("the store has %s (%s)", o.Title, formatBytes(l.desc.Size)))
		return l, s.writeBase(ctx, base, hold, emit, o.Artefacts.Bytes)
	}
	progress := jointProgress{emit: emit}
	const baseJob, layerJob = 0, 1
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var layer *derivedLayer
	var wg sync.WaitGroup
	wg.Go(func() {
		var err error
		if layer, err = s.makeLayer(ctx, o, hold, progress.job(layerJob)); err != nil {
			cancel(err)
			if base.img != nil {
				base.release()
			}
			return
		}
		progress.done(layerJob, fmt.Sprintf("wrote %s (%s)", o.Title, formatBytes(layer.desc.Size)))
	})
	if err := s.writeBase(ctx, base, hold, progress.job(baseJob), o.Artefacts.Bytes); err != nil {
		cancel(err)
	}
	progress.done(baseJob, "")
	wg.Wait()
	// The cause is the first error, or the reason why the caller ended.
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return layer, nil
}

// writeBase writes the blobs of a base image from a registry. bytes gets the
// bytes of the download (writeLayers).
func (s *store) writeBase(ctx context.Context, b *deriveBase, hold *blobHold, emit func(string), bytes func(done, total int64)) error {
	if b.img == nil {
		hold.addImage(b.digest, b.mf)
		return nil
	}
	// As in a pull, no GC may run while the blobs have no record.
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()
	if err := s.writeLayers(ctx, b.img, b.mf.Layers, "downloading the base image", emit, bytes); err != nil {
		return fmt.Errorf("the base image: %w", err)
	}
	if err := s.writeBlob(ctx, b.mf.Config.Digest, int64(len(b.rawCfg)), bytesOpener(b.rawCfg)); err != nil {
		return fmt.Errorf("the base image: write config: %w", err)
	}
	if err := s.writeBlob(ctx, b.digest, int64(len(b.rawMf)), bytesOpener(b.rawMf)); err != nil {
		return fmt.Errorf("the base image: write manifest: %w", err)
	}
	hold.addImage(b.digest, b.mf)
	return nil
}

// makeLayer runs o.Layer and puts the layer into the store.
func (s *store) makeLayer(ctx context.Context, o DeriveOptions, hold *blobHold, emit func(string)) (*derivedLayer, error) {
	// GC keeps the temporary file of stageLayer while layerWrites is not
	// zero.
	s.mu.Lock()
	s.layerWrites++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.layerWrites--
		s.mu.Unlock()
	}()
	pr, pw := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		pw.CloseWithError(o.Layer(ctx, pw, emit))
	}()
	lb, tmp, err := s.stageLayer(ctx, pr, types.OCILayerZStd)
	// o.Layer must not write after this function returned.
	pr.CloseWithError(errors.New("the store stopped reading the layer"))
	<-done
	if err != nil {
		return nil, err
	}
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()
	if err := s.linkLayer(lb, tmp); err != nil {
		return nil, err
	}
	hold.add(lb.digest)
	return &derivedLayer{desc: v1.Descriptor{MediaType: types.OCILayerZStd, Size: lb.size, Digest: lb.digest}, diffID: lb.diffID}, nil
}

// storedLayer returns the layer that an earlier Derive made with the same
// key, for another base image or another reference, or nil.
func (s *store) storedLayer(ctx context.Context, key string, hold *blobHold) *derivedLayer {
	s.mu.Lock()
	var digests []string
	for d, r := range s.recs {
		if r.Derived != nil && r.Derived.Key == key {
			digests = append(digests, d)
		}
	}
	s.mu.Unlock()
	slices.Sort(digests)
	for _, d := range digests {
		_, release, err := s.acquire(ctx, d)
		if err != nil {
			continue
		}
		s.mu.Lock()
		dv := s.recs[d].Derived
		s.mu.Unlock()
		l := &derivedLayer{desc: dv.Layer}
		l.diffID, err = v1.NewHash(dv.DiffID)
		if err == nil {
			err = checkLayers([]v1.Descriptor{l.desc})
		}
		if err == nil {
			_, err = s.layerFiles([]v1.Descriptor{l.desc})
		}
		if err == nil {
			hold.add(l.desc.Digest)
		}
		release()
		if err == nil {
			return l
		}
	}
	return nil
}

// blobHold keeps blobs that have no record yet: no removal and no GC
// deletes them until release runs.
type blobHold struct {
	s       *store
	digests []string
}

func (s *store) holdBlobs() *blobHold { return &blobHold{s: s} }

// add holds the blobs. A record has them, or the caller holds s.blobMu for
// reading since it wrote them.
func (b *blobHold) add(hs ...v1.Hash) {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	for _, h := range hs {
		b.s.holds[h.String()]++
		b.digests = append(b.digests, h.String())
	}
}

// addImage holds the manifest, the config and the layers of an image.
func (b *blobHold) addImage(h v1.Hash, mf *v1.Manifest) {
	b.add(h, mf.Config.Digest)
	for _, l := range mf.Layers {
		b.add(l.Digest)
	}
}

// write writes a blob with the content data and holds it.
func (b *blobHold) write(ctx context.Context, h v1.Hash, data []byte) error {
	b.s.blobMu.RLock()
	defer b.s.blobMu.RUnlock()
	if err := b.s.writeBlob(ctx, h, int64(len(data)), bytesOpener(data)); err != nil {
		return err
	}
	b.add(h)
	return nil
}

func (b *blobHold) release() {
	b.s.mu.Lock()
	defer b.s.mu.Unlock()
	for _, d := range b.digests {
		if b.s.holds[d]--; b.s.holds[d] <= 0 {
			delete(b.s.holds, d)
		}
	}
	b.digests = nil
}
