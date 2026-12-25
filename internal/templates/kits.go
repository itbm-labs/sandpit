package templates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/docker/sandbox-kit-spec/v3/assemble"
	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/itbm-labs/sandpit/internal/kits"
)

// Kits.
//
// A kit is an OCI image with the descriptor annotation
// vnd.docker.sandbox.kit.descriptor (package kits). The store keeps a kit
// as a record with Template.Kit set. A pulled kit has its blobs, but no
// root file system and no base disk: CommitAssembled puts the layers of
// the kits of a sandbox into one image, and that image gets the
// artefacts. The template list (List) leaves out kits and composed
// images. Kits lists the kits.
//
// A kit reference can resolve to an image index. The record then has the
// digest of the manifest for this host, as for a template, and
// KitInfo.Indexes keeps the digest of the index for each reference. The
// index is a blob of the record, because the descriptor annotation of the
// index has priority (Kit Specification §9.3), and a lock pins the digest
// of the index.

// KitComposeRepository is the repository of the images that CommitAssembled
// makes. The tag is the hex part of the tag of the lock (assemble.Tag).
const KitComposeRepository = "sandpit.invalid/kit-compose"

// Limits of the text of a KitInfo. The text comes from the kit, so each
// field has a limit.
const (
	maxKitName    = 256
	maxKitText    = 1024
	maxKitURL     = 2048
	maxKitList    = 64
	maxKitTypes   = 512
	maxKitSources = kits.MaxKits
)

// KitInfo marks a record of the store as a kit, or as an image that
// CommitAssembled made from kits. The text fields come from the kit
// descriptor: they are cleaned and cut, but they are untrusted, so show
// them only as escaped text.
type KitInfo struct {
	// Composed tells that CommitAssembled made the image from kits. A
	// composed image is the template of a kit sandbox, not a kit.
	Composed bool `json:"composed,omitempty"`
	// Sources are the digests of the kits of a composed image: the
	// digests that their references resolved to (Template.KitDigests).
	Sources []string `json:"sources,omitempty"`
	// Indexes maps a reference of a kit to the digest of the image index
	// that the reference resolved to. A reference that resolved to the
	// manifest has no entry.
	Indexes map[string]string `json:"indexes,omitempty"`
	// Kind is the kind of the kit: spec.KindWorkload or spec.KindMixin.
	Kind string `json:"kind,omitempty"`
	// DisplayName, Version, Description, Author, SourceURL and Licenses
	// come from the descriptor.
	DisplayName string   `json:"display_name,omitempty"`
	Version     string   `json:"version,omitempty"`
	Description string   `json:"description,omitempty"`
	Author      string   `json:"author,omitempty"`
	SourceURL   string   `json:"source_url,omitempty"`
	Licenses    []string `json:"licenses,omitempty"`
	// Capabilities are the capability types that the kit asks for, also
	// the optional ones and the members of groups, in short form (for
	// example "network-policy@2"), sorted.
	Capabilities []string `json:"capabilities,omitempty"`
	// LayerBytes is the total size of the layer blobs, as the manifest
	// gives it (compressed).
	LayerBytes int64 `json:"layer_bytes,omitempty"`
}

// clone returns a deep copy of k, or nil.
func (k *KitInfo) clone() *KitInfo {
	if k == nil {
		return nil
	}
	c := *k
	c.Sources = slices.Clone(k.Sources)
	c.Indexes = maps.Clone(k.Indexes)
	c.Licenses = slices.Clone(k.Licenses)
	c.Capabilities = slices.Clone(k.Capabilities)
	return &c
}

// allBlobs returns the blobs of r and the image indexes of a kit. A
// template pull of the same image replaces r.Blobs, but each index stays a
// blob of the kit until the record goes.
func (r *record) allBlobs() []string {
	if r.Kit == nil || len(r.Kit.Indexes) == 0 {
		return r.Blobs
	}
	out := slices.Clone(r.Blobs)
	for _, d := range r.Kit.Indexes {
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// IsKit reports whether t is a pulled kit: a record with Kit set that
// CommitAssembled did not make.
func (t *Template) IsKit() bool { return t != nil && t.Kit != nil && !t.Kit.Composed }

// KitDigest returns the digest that the reference t.Ref resolved to: the
// digest of the image index, or t.Digest.
func (t *Template) KitDigest() string {
	if t == nil {
		return ""
	}
	if t.Kit != nil {
		if d := t.Kit.Indexes[t.Ref]; d != "" {
			return d
		}
	}
	return t.Digest
}

// KitDigests returns t.Digest and the digest of the image index of each
// reference of t, sorted and without duplicates. A composed image lists
// the kits that it uses by these digests (KitInfo.Sources).
func (t *Template) KitDigests() []string {
	if t == nil {
		return nil
	}
	out := []string{t.Digest}
	if t.Kit != nil {
		for _, ref := range t.Refs {
			if d := t.Kit.Indexes[ref]; d != "" {
				out = append(out, d)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// PullKit pulls the kit ref into the store. ref is a registry reference
// or "oci-layout:PATH[:TAG]" (kits.ParseRef); a kit folder is refused,
// because the CLI builds it first. PullKit reads the image index or the
// manifest, the configuration and the descriptor, and checks them with
// the loader of package kits: the limits (kits.MaxManifestBytes,
// kits.MaxConfigBytes, kits.MaxKitLayers, kits.MaxKitBytes and the
// descriptor size), the digests, and the descriptor. Then it writes the
// blobs and checks the size and the digest of each one. It makes no root
// file system and no base disk. A reference with a digest must resolve to
// that digest.
//
// The errors of the checks are *kits.Error values with a reason, for
// example kits.ReasonTooLarge. Concurrent pulls of one reference share one
// pull; the pull stops when the contexts of all callers end. When the
// reference pointed to another digest, it moves to the new kit, as on a
// template pull. progress gets short status lines; it can be nil.
func (s *Store) PullKit(ctx context.Context, ref string, progress func(string)) (*Template, error) {
	return s.impl.pullKit(ctx, ref, progress)
}

// Kits returns the pulled kits, newest first. It leaves out the images
// that CommitAssembled made.
func (s *Store) Kits() []*Template {
	s.impl.mu.Lock()
	defer s.impl.mu.Unlock()
	var out []*Template
	for _, r := range s.impl.sortedLocked() {
		if r.Template.IsKit() {
			out = append(out, r.clone())
		}
	}
	return out
}

// FindKit finds a pulled kit by ID, by digest (the digest of the manifest
// or of an image index of one of its references), or by reference. It
// returns ErrNotFound for an unknown kit, and for a template that is not a
// kit.
func (s *Store) FindKit(key string) (*Template, error) {
	s.impl.mu.Lock()
	defer s.impl.mu.Unlock()
	r, _, err := s.impl.findKitLocked(key)
	if err != nil {
		return nil, err
	}
	return r.clone(), nil
}

// RemoveKit removes a pulled kit by ID, digest or reference, as Remove
// does for a template. When key is one of several references of the kit,
// RemoveKit removes only that reference. inUse gets the digest of the
// record (Template.Digest); it can be nil. RemoveKit returns ErrNotFound
// for a key that names no kit, and ErrInUse when inUse reports the kit or
// a lease holds it.
func (s *Store) RemoveKit(key string, inUse func(digest string) bool) error {
	s.impl.mu.Lock()
	r, byRef, err := s.impl.findKitLocked(key)
	var target string
	if err == nil {
		target = r.Digest
		if byRef != "" {
			target = byRef
		}
	}
	s.impl.mu.Unlock()
	if err != nil {
		return err
	}
	return s.impl.remove(target, inUse)
}

// KitUsers returns the digests of the composed images (CommitAssembled)
// that use the kit t, sorted.
func (s *Store) KitUsers(t *Template) []string {
	if t == nil {
		return nil
	}
	want := map[string]bool{}
	for _, d := range t.KitDigests() {
		want[d] = true
	}
	s.impl.mu.Lock()
	defer s.impl.mu.Unlock()
	var out []string
	for _, r := range s.impl.recs {
		if r.Kit == nil || !r.Kit.Composed {
			continue
		}
		for _, d := range r.Kit.Sources {
			if want[d] {
				out = append(out, r.Digest)
				break
			}
		}
	}
	slices.Sort(out)
	return out
}

// findKitLocked finds a pulled kit by ID, digest or reference. byRef is
// the normalised reference when key matched a reference. s.mu must be
// held.
func (s *store) findKitLocked(key string) (r *record, byRef string, err error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, "", fmt.Errorf("%w: empty name", ErrNotFound)
	}
	isKit := func(r *record) bool { return r.Template.IsKit() }
	if isHex(key, 12) {
		for _, r := range s.recs {
			if isKit(r) && r.ID == key {
				return r, "", nil
			}
		}
	}
	if d, ok := parseDigest(key); ok {
		for _, r := range s.recs {
			if isKit(r) && slices.Contains(r.Template.KitDigests(), d) {
				return r, "", nil
			}
		}
		return nil, "", fmt.Errorf("%w: no kit %s", ErrNotFound, key)
	}
	ref, err := kits.ParseRef(key)
	if err == nil && ref.Image != "" {
		for _, r := range s.recs {
			if isKit(r) && slices.Contains(r.Refs, ref.Image) {
				return r, ref.Image, nil
			}
		}
		if ref.Digest != "" {
			for _, r := range s.recs {
				if isKit(r) && slices.Contains(r.Template.KitDigests(), ref.Digest) {
					return r, "", nil
				}
			}
		}
	}
	return nil, "", fmt.Errorf("%w: no kit %s", ErrNotFound, cleanKitText(key, 256))
}

// findKitRefLocked finds the record of a kit reference for a KitSource: a
// record with the reference, or, for a reference with a digest, a record
// with that digest. Any record can be a kit source, also a template that
// was not pulled as a kit: the loader checks the descriptor. matched is
// the reference of the record that the digest of an image index belongs
// to, or "". s.mu must be held.
func (s *store) findKitRefLocked(ref kits.Ref) (r *record, matched string) {
	for _, r := range s.sortedLocked() {
		if slices.Contains(r.Refs, ref.Image) {
			return r, ref.Image
		}
	}
	if ref.Digest == "" {
		return nil, ""
	}
	if r := s.recs[ref.Digest]; r != nil {
		return r, ""
	}
	for _, r := range s.sortedLocked() {
		if r.Kit == nil {
			continue
		}
		for _, ref2 := range r.Refs {
			if r.Kit.Indexes[ref2] == ref.Digest {
				return r, ref2
			}
		}
	}
	return nil, ""
}

// Kit pulls.

func (s *store) pullKit(ctx context.Context, ref string, progress func(string)) (*Template, error) {
	r, err := kits.ParseRef(ref)
	if err != nil {
		return nil, err
	}
	if r.Kind != kits.RefRegistry && r.Kind != kits.RefLayout {
		return nil, &kits.Error{Reason: kits.ReasonInvalid,
			Message: fmt.Sprintf("the kit %q is a folder; build it first with: sandpit kit build %s", r.Raw, r.Raw)}
	}
	// A kit pull does not share a call with a template pull.
	key := r.Image + "\x00kit"

	s.mu.Lock()
	c := s.inflight[key]
	id, joined := 0, false
	if c != nil {
		id, joined = c.join(progress)
	}
	if !joined {
		pctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		c = &call{done: make(chan struct{}), cancel: cancel, waiters: map[int]func(string){}}
		id, _ = c.join(progress)
		s.inflight[key] = c
		go s.runKit(pctx, r, key, c)
	}
	s.mu.Unlock()

	if joined && progress != nil {
		c.mu.Lock()
		last := c.last
		c.mu.Unlock()
		if last != "" {
			c.emitMu.Lock()
			progress(last)
			c.emitMu.Unlock()
		}
	}
	select {
	case <-c.done:
		if c.err != nil {
			return nil, c.err
		}
		return cloneTemplate(c.tmpl), nil
	case <-ctx.Done():
		c.leave(id)
		return nil, ctx.Err()
	}
}

func (s *store) runKit(ctx context.Context, r kits.Ref, key string, c *call) {
	t, err := s.doPullKit(ctx, r, c.emit)
	s.mu.Lock()
	if s.inflight[key] == c {
		delete(s.inflight, key)
	}
	s.mu.Unlock()
	if err != nil {
		// Before the waiters go on: during the sweep, the store looks busy
		// (LeftoverBytes).
		s.sweep()
	}
	c.tmpl, c.err = t, err
	close(c.done)
	c.cancel()
}

func (s *store) doPullKit(ctx context.Context, r kits.Ref, emit func(string)) (*Template, error) {
	emit("pulling kit " + r.Image)
	st, err := s.fetchKit(ctx, r)
	if err != nil {
		return nil, kitPullError(r, err)
	}
	if r.Digest != "" && st.Digest.String() != r.Digest {
		return nil, kitPullError(r, &kits.Error{Reason: kits.ReasonInvalid,
			Message: fmt.Sprintf("the reference resolved to %s, not to %s", st.Digest, r.Digest)})
	}
	emit("resolved " + r.Image + " to " + st.Digest.String())
	k, err := kits.NewLoader(oneKit{st})(ctx, r.Image)
	if err != nil {
		return nil, kitPullError(r, err)
	}
	info, err := kitInfo(st.Index, st.Manifest)
	if err != nil {
		return nil, kitPullError(r, err)
	}
	recDigest := st.Digest
	if st.Index != nil {
		recDigest = digest.FromBytes(st.Manifest)
	}
	rh, err := v1.NewHash(recDigest.String())
	if err != nil || !validHash(rh) {
		return nil, kitPullError(r, fmt.Errorf("invalid manifest digest %q", recDigest))
	}
	unlock, err := s.lockDigest(ctx, rh.String())
	if err != nil {
		return nil, err
	}
	t, dangling, err := s.storeKit(ctx, r, st, k.Manifest, info, rh, emit)
	unlock()
	s.dropDangling(dangling)
	if err != nil {
		return nil, kitPullError(r, err)
	}
	emit(fmt.Sprintf("pulled kit %s (%s)", r.Image, t.ID))
	return t, nil
}

// kitPullError adds the reference to an error of a kit pull. It keeps the
// reason of a *kits.Error, and the error of a context.
func kitPullError(r kits.Ref, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var ke *kits.Error
	if errors.As(err, &ke) {
		msg := ke.Message
		if !strings.Contains(msg, r.Image) {
			msg = "pull kit " + r.Image + ": " + msg
		}
		return &kits.Error{Reason: ke.Reason, Message: cleanKitText(msg, 2048), Types: ke.Types}
	}
	return fmt.Errorf("pull kit %s: %w", r.Image, err)
}

// storeKit writes the blobs of a checked kit and records it. The digest
// lock of rh must be held. It returns the digests of the records that lost
// their last reference.
func (s *store) storeKit(ctx context.Context, r kits.Ref, st *kits.Stored, mf ocispec.Manifest, info *KitInfo, rh v1.Hash, emit func(string)) (*Template, []string, error) {
	vmf, err := v1.ParseManifest(bytes.NewReader(st.Manifest))
	if err != nil {
		return nil, nil, &kits.Error{Reason: kits.ReasonInvalid, Message: "the manifest is not valid"}
	}
	if !vmf.Config.MediaType.IsConfig() {
		return nil, nil, &kits.Error{Reason: kits.ReasonInvalid,
			Message: fmt.Sprintf("a kit is a container image, but the configuration has the media type %q", cleanKitText(string(vmf.Config.MediaType), 128))}
	}
	if err := checkLayers(vmf.Layers); err != nil {
		return nil, nil, &kits.Error{Reason: kits.ReasonInvalid, Message: cleanKitText(err.Error(), 1024)}
	}
	rawCfg, err := readKitBlob(ctx, st.Blob, mf.Config.Digest, mf.Config.Size, kits.MaxConfigBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("read the configuration: %w", err)
	}
	cfg, err := v1.ParseConfigFile(bytes.NewReader(rawCfg))
	if err != nil {
		return nil, nil, &kits.Error{Reason: kits.ReasonInvalid, Message: "the configuration is not valid"}
	}
	if err := checkPlatform(cfg); err != nil {
		return nil, nil, &kits.Error{Reason: kits.ReasonInvalid, Message: cleanKitText(err.Error(), 1024)}
	}
	cfgHash, err := v1.NewHash(mf.Config.Digest.String())
	if err != nil {
		return nil, nil, err
	}
	var indexHash v1.Hash
	if st.Index != nil {
		if indexHash, err = v1.NewHash(st.Digest.String()); err != nil {
			return nil, nil, err
		}
	}

	s.blobMu.RLock()
	defer s.blobMu.RUnlock()

	verb := "downloading"
	if r.Kind != kits.RefRegistry {
		verb = "copying"
	}
	if err := s.writeKitLayers(ctx, st, mf.Layers, verb, emit); err != nil {
		return nil, nil, err
	}
	if err := s.writeBlob(ctx, cfgHash, int64(len(rawCfg)), bytesOpener(rawCfg)); err != nil {
		return nil, nil, fmt.Errorf("write the configuration: %w", err)
	}
	if err := s.writeBlob(ctx, rh, int64(len(st.Manifest)), bytesOpener(st.Manifest)); err != nil {
		return nil, nil, fmt.Errorf("write the manifest: %w", err)
	}
	if st.Index != nil {
		if err := s.writeBlob(ctx, indexHash, int64(len(st.Index)), bytesOpener(st.Index)); err != nil {
			return nil, nil, fmt.Errorf("write the image index: %w", err)
		}
	}

	mediaType := string(vmf.MediaType)
	if mediaType == "" {
		mediaType = string(types.OCIManifestSchema1)
	}
	blobs := []string{rh.String(), cfgHash.String()}
	for _, l := range vmf.Layers {
		blobs = append(blobs, l.Digest.String())
	}
	rec := &record{
		Template: Template{
			ID:       rh.Hex[:12],
			Digest:   rh.String(),
			PulledAt: time.Now().UTC(),
			Config:   imageConfig(cfg),
		},
		MediaType:    mediaType,
		ManifestSize: int64(len(st.Manifest)),
		Blobs:        blobs,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec2 := s.putLocked(rec)
	dangling := s.addRefLocked(rec2, r.Image)
	// The kit data replaces the data of an earlier pull. The index of
	// each other reference stays.
	ki := info.clone()
	ki.Indexes = map[string]string{}
	if rec2.Kit != nil && !rec2.Kit.Composed {
		for _, ref := range rec2.Refs {
			if d := rec2.Kit.Indexes[ref]; d != "" && ref != r.Image {
				ki.Indexes[ref] = d
			}
		}
	}
	if st.Index != nil {
		ki.Indexes[r.Image] = indexHash.String()
	}
	if len(ki.Indexes) == 0 {
		ki.Indexes = nil
	}
	rec2.Kit = ki
	for _, d := range ki.Indexes {
		if !slices.Contains(rec2.Blobs, d) {
			rec2.Blobs = append(rec2.Blobs, d)
		}
	}
	if err := s.saveLocked(); err != nil {
		return nil, dangling, err
	}
	return rec2.clone(), dangling, nil
}

// writeKitLayers writes the layer blobs of a kit, a few at a time. It
// skips a blob that the store has with the right size.
func (s *store) writeKitLayers(ctx context.Context, st *kits.Stored, layers []ocispec.Descriptor, verb string, emit func(string)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sem := make(chan struct{}, downloadJobs)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i, l := range layers {
		h, err := v1.NewHash(l.Digest.String())
		if err != nil {
			return err
		}
		p, err := s.blobPath(h)
		if err != nil {
			return err
		}
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Size() == l.Size {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			emit(fmt.Sprintf("%s layer %d/%d (%s)", verb, i+1, len(layers), formatBytes(l.Size)))
			err := s.writeBlob(ctx, h, l.Size, func() (io.ReadCloser, error) { return st.Blob(ctx, l.Digest) })
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("write layer %d/%d: %w", i+1, len(layers), err)
				}
				mu.Unlock()
				cancel()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return ctx.Err()
}

// bytesOpener returns an opener for writeBlob that reads b.
func bytesOpener(b []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

// readKitBlob reads the blob d of exactly size bytes, at most max bytes,
// and checks its digest.
func readKitBlob(ctx context.Context, open func(context.Context, digest.Digest) (io.ReadCloser, error), d digest.Digest, size, max int64) ([]byte, error) {
	if size < 0 || size > max {
		return nil, &kits.Error{Reason: kits.ReasonTooLarge, Message: fmt.Sprintf("the blob %s is larger than %d bytes", d, max)}
	}
	if err := d.Validate(); err != nil {
		return nil, fmt.Errorf("invalid digest %q", d)
	}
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
	if d.Algorithm().FromBytes(data) != d {
		return nil, fmt.Errorf("the blob does not have the digest %s", d)
	}
	return data, nil
}

// oneKit is a kits.Source with one kit.
type oneKit struct{ st *kits.Stored }

func (o oneKit) Stored(context.Context, string) (*kits.Stored, error) {
	cp := *o.st
	return &cp, nil
}

// fetchKit reads the image index or the manifest of the kit r, for this
// host, from its registry or its OCI layout. The Blob function of the
// result reads the other blobs from the same place. It reads no layer.
func (s *store) fetchKit(ctx context.Context, r kits.Ref) (*kits.Stored, error) {
	switch r.Kind {
	case kits.RefLayout:
		return kits.NewLayoutSource().Stored(ctx, r.Image)
	case kits.RefRegistry:
		return s.fetchRegistryKit(ctx, r)
	}
	return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: fmt.Sprintf("the kit %q is not a registry or OCI layout reference", r.Raw)}
}

// remoteOptions are the options of each registry call of a pull. The host
// Docker credential helpers give the credentials.
func (s *store) remoteOptions(ctx context.Context) []remote.Option {
	opts := []remote.Option{
		remote.WithContext(ctx),
		remote.WithAuthFromKeychain(authn.DefaultKeychain),
		remote.WithUserAgent("sandpit"),
	}
	if s.transport != nil {
		opts = append(opts, remote.WithTransport(s.transport))
	}
	return opts
}

// fetchRegistryKit reads the image index or the manifest of a registry
// kit. For an image index, it also reads the manifest for linux and the
// architecture of this host.
func (s *store) fetchRegistryKit(ctx context.Context, r kits.Ref) (*kits.Stored, error) {
	nref, err := name.ParseReference(r.Image)
	if err != nil {
		return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: fmt.Sprintf("the kit reference %q is not valid", r.Raw)}
	}
	nref, opts, err := s.place(ctx, nref)
	if err != nil {
		return nil, err
	}
	// A HEAD gives the size first, so that a large manifest is refused
	// before it is read. Some registries do not answer HEAD.
	if hd, err := remote.Head(nref, opts...); err == nil && hd.Size > kits.MaxManifestBytes {
		return nil, &kits.Error{Reason: kits.ReasonTooLarge, Message: fmt.Sprintf("the manifest is %d bytes; the limit is %d", hd.Size, kits.MaxManifestBytes)}
	}
	desc, err := remote.Get(nref, opts...)
	if err != nil {
		return nil, err
	}
	if len(desc.Manifest) > kits.MaxManifestBytes {
		return nil, &kits.Error{Reason: kits.ReasonTooLarge, Message: fmt.Sprintf("the manifest is %d bytes; the limit is %d", len(desc.Manifest), kits.MaxManifestBytes)}
	}
	repo := nref.Context()
	st := &kits.Stored{Digest: digest.Digest(desc.Digest.String()), Image: r.Image}
	st.Blob = func(ctx context.Context, d digest.Digest) (io.ReadCloser, error) {
		l, err := remote.Layer(repo.Digest(d.String()), append(slices.Clone(opts), remote.WithContext(ctx))...)
		if err != nil {
			return nil, err
		}
		return l.Compressed()
	}
	switch {
	case desc.MediaType.IsImage():
		st.Manifest = desc.Manifest
	case desc.MediaType.IsIndex():
		idx, err := v1.ParseIndexManifest(bytes.NewReader(desc.Manifest))
		if err != nil {
			return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: "the image index is not valid"}
		}
		child, ok := pickKitPlatform(idx.Manifests)
		if !ok {
			return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: fmt.Sprintf("the image index has no kit for %s", platform())}
		}
		if child.Size < 0 || child.Size > kits.MaxManifestBytes {
			return nil, &kits.Error{Reason: kits.ReasonTooLarge, Message: fmt.Sprintf("the manifest is %d bytes; the limit is %d", child.Size, kits.MaxManifestBytes)}
		}
		cdesc, err := remote.Get(repo.Digest(child.Digest.String()), opts...)
		if err != nil {
			return nil, err
		}
		if !cdesc.MediaType.IsImage() || len(cdesc.Manifest) > kits.MaxManifestBytes {
			return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: "the image index does not point to an image manifest"}
		}
		st.Index = desc.Manifest
		st.Manifest = cdesc.Manifest
	default:
		return nil, &kits.Error{Reason: kits.ReasonInvalid,
			Message: fmt.Sprintf("a kit is an image, not %q", cleanKitText(string(desc.MediaType), 128))}
	}
	return st, nil
}

// pickKitPlatform returns the image manifest of an image index for linux
// and the architecture of this host. A sole manifest with no platform also
// matches. A nested index does not match.
func pickKitPlatform(ds []v1.Descriptor) (v1.Descriptor, bool) {
	want := platform()
	for _, d := range ds {
		if d.MediaType.IsImage() && d.Platform != nil && d.Platform.Satisfies(want) {
			return d, true
		}
	}
	if len(ds) == 1 && ds[0].MediaType.IsImage() && ds[0].Platform == nil {
		return ds[0], true
	}
	return v1.Descriptor{}, false
}

// KitInfoOf reads the kit data of a kit image as PullKit records it: index
// is the image index (nil for a single-platform kit) and manifest is the
// manifest for this host. The result has no Indexes and no Sources. The
// errors are *kits.Error values.
func KitInfoOf(index, manifest []byte) (*KitInfo, error) { return kitInfo(index, manifest) }

// kitInfo reads the kit data of a kit image: index is the image index
// (nil for a single-platform kit) and manifest is the manifest for this
// host. The descriptor annotation of the index has priority over the one
// of the manifest. kitInfo checks the sizes and the descriptor
// (kits.CheckDescriptor), and cleans and cuts each text.
func kitInfo(index, manifest []byte) (*KitInfo, error) {
	if len(manifest) > kits.MaxManifestBytes || len(index) > kits.MaxManifestBytes {
		return nil, &kits.Error{Reason: kits.ReasonTooLarge, Message: fmt.Sprintf("the manifest is larger than %d bytes", kits.MaxManifestBytes)}
	}
	var m ocispec.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: "the manifest is not valid JSON"}
	}
	var raw []byte
	if index != nil {
		var idx ocispec.Index
		if err := json.Unmarshal(index, &idx); err != nil {
			return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: "the image index is not valid JSON"}
		}
		raw = []byte(idx.Annotations[spec.AnnotationDescriptor])
	}
	if len(raw) == 0 {
		raw = []byte(m.Annotations[spec.AnnotationDescriptor])
	}
	if err := kits.CheckDescriptor(raw); err != nil {
		return nil, err
	}
	d, err := spec.Decode(raw)
	if err != nil {
		return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: "the descriptor is not valid"}
	}
	info := &KitInfo{
		Kind:        d.Kind,
		DisplayName: cleanKitText(d.DisplayName, maxKitName),
		Version:     cleanKitText(d.Version, maxKitName),
		Description: cleanKitText(d.Description, maxKitText),
		Author:      cleanKitText(d.Author, maxKitName),
		SourceURL:   cleanKitText(d.SourceURL, maxKitURL),
	}
	for _, l := range d.Licenses {
		if len(info.Licenses) == maxKitList {
			break
		}
		if l = cleanKitText(l, maxKitName); l != "" {
			info.Licenses = append(info.Licenses, l)
		}
	}
	for _, c := range spec.DeclaredCapabilities(d.Capabilities) {
		if c.Type != "" {
			info.Capabilities = append(info.Capabilities, cleanKitText(kits.ShortType(c.Type), maxKitName))
		}
	}
	slices.Sort(info.Capabilities)
	info.Capabilities = slices.Compact(info.Capabilities)
	if len(info.Capabilities) > maxKitTypes {
		info.Capabilities = info.Capabilities[:maxKitTypes]
	}
	for _, l := range m.Layers {
		if l.Size < 0 || info.LayerBytes > (1<<62)-l.Size {
			return nil, &kits.Error{Reason: kits.ReasonTooLarge, Message: "the layers of the kit are too large"}
		}
		info.LayerBytes += l.Size
	}
	return info, nil
}

// cleanKitText makes text from a kit safe to show: it replaces control
// characters, bidi controls and bad UTF-8 with spaces. It cuts the text
// to at most max bytes and then adds "..." to show the cut.
func cleanKitText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// Kit sources.

// KitSourceOptions configure a KitSource.
type KitSourceOptions struct {
	// Remote reads a kit that the store does not have from its registry
	// or its OCI layout, and stores nothing. Without it, such a kit gives
	// an error that wraps ErrNotFound.
	Remote bool
}

// KitSource gives the kits of the store to package kits: it implements
// kits.Source. Each kit that Stored finds has a lease, as with Acquire,
// until Close: a removal or a GC does not delete its blobs while the
// composition reads them. Close the source when the composition is
// complete. A KitSource is safe for concurrent use.
type KitSource struct {
	s *store
	o KitSourceOptions

	mu       sync.Mutex
	releases []func()
	closed   bool
}

// KitSource returns a source of the kits of the store.
func (s *Store) KitSource(o KitSourceOptions) *KitSource {
	return &KitSource{s: s.impl, o: o}
}

// Close releases the leases of the kits that Stored found. A Stored after
// Close gives an error.
func (k *KitSource) Close() {
	k.mu.Lock()
	rel := k.releases
	k.releases, k.closed = nil, true
	k.mu.Unlock()
	for _, f := range rel {
		f()
	}
}

// Stored implements kits.Source. ref is a normalised kit reference
// (kits.Ref.Image). A reference with a digest must name the digest that
// the stored reference resolved to.
func (k *KitSource) Stored(ctx context.Context, ref string) (*kits.Stored, error) {
	r, err := kits.ParseRef(ref)
	if err != nil {
		return nil, err
	}
	if r.Kind != kits.RefRegistry && r.Kind != kits.RefLayout {
		return nil, &kits.Error{Reason: kits.ReasonInvalid, Message: fmt.Sprintf("the kit %q is a folder; build it first", r.Raw)}
	}
	k.mu.Lock()
	closed := k.closed
	k.mu.Unlock()
	if closed {
		return nil, errors.New("templates: the kit source is closed")
	}

	k.s.mu.Lock()
	rec, matched := k.s.findKitRefLocked(r)
	var recDigest string
	if rec != nil {
		recDigest = rec.Digest
	}
	k.s.mu.Unlock()
	if rec == nil {
		if !k.o.Remote {
			return nil, fmt.Errorf("%w: the kit %s is not on the host", ErrNotFound, r.Image)
		}
		st, err := k.s.fetchKit(ctx, r)
		if err != nil {
			return nil, kitPullError(r, err)
		}
		return st, nil
	}
	t, release, err := k.s.acquire(ctx, recDigest)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	if k.closed {
		k.mu.Unlock()
		release()
		return nil, errors.New("templates: the kit source is closed")
	}
	k.releases = append(k.releases, release)
	k.mu.Unlock()

	mh, err := v1.NewHash(t.Digest)
	if err != nil {
		return nil, err
	}
	manifest, err := k.s.readBlobVerified(mh, maxManifestSize)
	if err != nil {
		return nil, fmt.Errorf("the kit %s: read the manifest: %w", r.Image, err)
	}
	st := &kits.Stored{Digest: digest.Digest(t.Digest), Manifest: manifest, Image: r.Image, Blob: k.s.openKitBlob}
	if t.Kit != nil && matched != "" {
		if d := t.Kit.Indexes[matched]; d != "" {
			ih, err := v1.NewHash(d)
			if err != nil {
				return nil, err
			}
			index, err := k.s.readBlobVerified(ih, maxManifestSize)
			if err != nil {
				return nil, fmt.Errorf("the kit %s: read the image index: %w", r.Image, err)
			}
			st.Index, st.Digest = index, digest.Digest(d)
		}
	}
	if r.Digest != "" && st.Digest.String() != r.Digest {
		return nil, &kits.Error{Reason: kits.ReasonInvalid,
			Message: fmt.Sprintf("the kit %s on the host has the digest %s; pull the kit again", r.Image, st.Digest)}
	}
	return st, nil
}

// openKitBlob opens a blob of the layout of the store for reading. It
// refuses a file that is not a regular file.
func (s *store) openKitBlob(_ context.Context, d digest.Digest) (io.ReadCloser, error) {
	h, err := v1.NewHash(d.String())
	if err != nil {
		return nil, err
	}
	p, err := s.blobPath(h)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("the store has no blob %s; pull the kit again", d)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("the blob %s is not a regular file", d)
	}
	return f, nil
}

// Composed images.

// AssembledOptions are the options of CommitAssembled.
type AssembledOptions struct {
	// Image is the composed image of the kits (kits.Composition.Image).
	// Its layers must be blobs of the store: pull the kits first.
	Image *assemble.Image
	// Tag is the tag of the lock of the composition
	// (kits.Composition.Tag): "sandbox-kit-assembled:<16 hex digits>".
	// The image gets the reference KitComposeRepository:<16 hex digits>.
	Tag string
	// Kits are the digests of the kits of the composition, as the lock
	// pins them. KitUsers finds the composed image by them.
	Kits []string
	// Artefacts selects the artefacts of the image, as for PullWith.
	Artefacts PullOptions
}

// ComposedRef returns the reference of the composed image of a lock tag
// (kits.Composition.Tag): KitComposeRepository and the hex part of the
// tag. It returns an error for a tag that does not have the form of
// assemble.Tag.
func ComposedRef(tag string) (string, error) {
	hex, ok := strings.CutPrefix(tag, assemble.TagRepository+":")
	if !ok || !isHex(hex, 16) {
		return "", fmt.Errorf("templates: %q is not the tag of a kit lock", cleanKitText(tag, 128))
	}
	return KitComposeRepository + ":" + hex, nil
}

// CommitAssembled records the composed image of a kit composition as a
// template, and makes the artefacts that o.Artefacts selects. It writes
// the configuration and the manifest of the image; the layers must be
// blobs of the store already, with the sizes of the manifest. The template
// gets the reference ComposedRef(o.Tag) and Template.Kit with Composed set
// and the kit digests. The template list leaves it out. When the store
// has the image, CommitAssembled adds the reference and makes only the
// missing artefacts. progress gets short status lines; it can be nil.
func (s *Store) CommitAssembled(ctx context.Context, o AssembledOptions, progress func(string)) (*Template, error) {
	return s.impl.commitAssembled(ctx, o, progress)
}

func (s *store) commitAssembled(ctx context.Context, o AssembledOptions, progress func(string)) (*Template, error) {
	emit := progress
	if emit == nil {
		emit = func(string) {}
	}
	if o.Image == nil {
		return nil, errors.New("templates: no composed image")
	}
	if o.Artefacts.NoRootfs && o.Artefacts.Disk == nil {
		return nil, errors.New("templates: a composed image with no root file system needs a disk builder")
	}
	ref, err := ComposedRef(o.Tag)
	if err != nil {
		return nil, err
	}
	if len(o.Kits) == 0 || len(o.Kits) > maxKitSources {
		return nil, fmt.Errorf("templates: a composed image needs 1 to %d kit digests", maxKitSources)
	}
	sources := slices.Clone(o.Kits)
	for _, d := range sources {
		h, err := v1.NewHash(d)
		if err != nil || !validHash(h) {
			return nil, fmt.Errorf("templates: invalid kit digest %q", cleanKitText(d, 160))
		}
	}
	slices.Sort(sources)
	sources = slices.Compact(sources)

	manifest, err := o.Image.Manifest()
	if err != nil {
		return nil, fmt.Errorf("templates: the composed image: %w", err)
	}
	rawCfg, err := json.Marshal(o.Image.Config)
	if err != nil {
		return nil, err
	}
	if digest.FromBytes(rawCfg) != manifest.Config.Digest {
		return nil, errors.New("templates: the configuration of the composed image does not have its digest")
	}
	rawMf, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	vmf, err := v1.ParseManifest(bytes.NewReader(rawMf))
	if err != nil {
		return nil, err
	}
	if len(vmf.Layers) == 0 {
		return nil, errors.New("templates: the composed image has no layer")
	}
	if err := checkLayers(vmf.Layers); err != nil {
		return nil, fmt.Errorf("templates: the composed image: %w", err)
	}
	cfg, err := v1.ParseConfigFile(bytes.NewReader(rawCfg))
	if err != nil {
		return nil, err
	}
	cfgHash, err := v1.NewHash(manifest.Config.Digest.String())
	if err != nil {
		return nil, err
	}
	h, _, err := v1.SHA256(bytes.NewReader(rawMf))
	if err != nil {
		return nil, err
	}
	d := h.String()
	emit(fmt.Sprintf("composing %s from %d layers", ref, len(vmf.Layers)))

	// The lock order is the digest, then s.blobMu (doPull).
	unlockDigest, err := s.lockDigest(ctx, d)
	if err != nil {
		return nil, err
	}
	unlock := sync.OnceFunc(unlockDigest)
	defer unlock()
	s.blobMu.RLock()
	locked := true
	defer func() {
		if locked {
			s.blobMu.RUnlock()
		}
	}()
	// The layers come from the kits. A removal of a kit cannot run while
	// s.blobMu is held for reading.
	if _, err := s.layerFiles(vmf.Layers); err != nil {
		return nil, errors.New("templates: a layer of the composed image is missing or damaged in the store; pull the kits again")
	}
	if err := s.writeBlob(ctx, cfgHash, int64(len(rawCfg)), bytesOpener(rawCfg)); err != nil {
		return nil, fmt.Errorf("write config: %w", err)
	}
	if err := s.writeBlob(ctx, h, int64(len(rawMf)), bytesOpener(rawMf)); err != nil {
		return nil, fmt.Errorf("write manifest: %w", err)
	}
	info := &KitInfo{Composed: true, Sources: sources}

	s.mu.Lock()
	if r := s.recs[d]; r != nil {
		// The same image again: add the reference, then make the missing
		// artefacts with no lock.
		dangling := s.addRefLocked(r, ref)
		r.PulledAt = time.Now().UTC()
		if r.Kit == nil || r.Kit.Composed {
			r.Kit = info
		}
		err := s.saveLocked()
		s.mu.Unlock()
		unlock()
		s.blobMu.RUnlock()
		locked = false
		s.dropDangling(dangling)
		if err != nil {
			return nil, err
		}
		return s.commitArtefacts(ctx, d, o.Artefacts, emit)
	}
	s.mu.Unlock()

	var rootfs, disk string
	var size, diskBytes int64
	if !o.Artefacts.NoRootfs {
		rootfs = filepath.Join(s.rootfsPath, h.Hex)
		if !isDir(rootfs) {
			if err := s.unpack(ctx, vmf.Layers, rootfs, emit); err != nil {
				return nil, err
			}
		}
		size = diskUsage(rootfs)
	} else {
		disk, diskBytes, err = s.buildDisk(ctx, h, vmf.Layers, o.Artefacts.Disk, emit)
		if err != nil {
			return nil, err
		}
	}
	blobs := []string{d, cfgHash.String()}
	for _, l := range vmf.Layers {
		if !slices.Contains(blobs, l.Digest.String()) {
			blobs = append(blobs, l.Digest.String())
		}
	}
	rec := &record{
		Template: Template{
			ID:            h.Hex[:12],
			Digest:        d,
			SizeBytes:     size,
			PulledAt:      time.Now().UTC(),
			Config:        imageConfig(cfg),
			RootfsDir:     rootfs,
			BaseDisk:      disk,
			BaseDiskBytes: diskBytes,
			Kit:           info,
		},
		MediaType:    string(types.OCIManifestSchema1),
		ManifestSize: int64(len(rawMf)),
		Blobs:        blobs,
	}
	s.mu.Lock()
	r := s.putLocked(rec)
	r.Kit = info
	dangling := s.addRefLocked(r, ref)
	err = s.saveLocked()
	t := r.clone()
	s.mu.Unlock()
	unlock()
	s.blobMu.RUnlock()
	locked = false
	s.dropDangling(dangling)
	if err == nil && o.Artefacts.Disk != nil && !isDiskFile(t.BaseDisk) {
		t, err = s.ensureDisk(ctx, d, o.Artefacts.Disk, emit)
	}
	if err != nil {
		return nil, err
	}
	emit(fmt.Sprintf("composed %s (%s)", ref, t.ID))
	return t, nil
}

// PruneComposed removes the images that CommitAssembled made and whose
// digest no sandbox uses, with their root file systems and base disks. It
// returns the freed bytes. A nil inUse means that no sandbox uses an
// image. The layers stay while a kit or another template uses them. An
// image that also has a reference outside KitComposeRepository stays.
// inUse must not call the Store.
//
// Each composition has its own image, and the image holds a full root
// file system. A create or a recreate with the same kits makes the image
// again.
func (s *Store) PruneComposed(inUse func(digest string) bool) (int64, error) {
	return s.impl.pruneComposed(inUse)
}

// composedOnly reports whether r is an image of CommitAssembled with no
// reference outside KitComposeRepository.
func composedOnly(r *record) bool {
	if r.Kit == nil || !r.Kit.Composed {
		return false
	}
	for _, ref := range r.Refs {
		if !strings.HasPrefix(ref, KitComposeRepository+":") {
			return false
		}
	}
	return true
}

func (s *store) pruneComposed(inUse func(string) bool) (int64, error) {
	s.mu.Lock()
	var composed []string
	for d, r := range s.recs {
		if composedOnly(r) {
			composed = append(composed, d)
		}
	}
	s.mu.Unlock()
	slices.Sort(composed)
	// inUse runs with no lock of the store, as in pruneDangling.
	var unused []string
	for _, d := range composed {
		if inUse == nil || !inUse(d) {
			unused = append(unused, d)
		}
	}
	if len(unused) == 0 {
		return 0, nil
	}
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	// A pull can give an image another reference before the lock.
	freed, _, err := s.deleteUnused(context.Background(), unused, inUse, func(r *record) bool { return !composedOnly(r) })
	return freed, err
}
