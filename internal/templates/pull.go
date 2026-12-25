package templates

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

// call is one pull that several callers share.
type call struct {
	done   chan struct{}
	cancel context.CancelFunc
	tmpl   *Template
	err    error

	mu       sync.Mutex
	waiters  map[int]func(string)
	next     int
	canceled bool
	last     string
	// bytes are the functions of the waiters that get the bytes of the
	// download, and doneBytes and totalBytes are the last bytes
	// (download.go).
	bytes                 map[int]func(done, total int64)
	doneBytes, totalBytes int64
	// emitMu makes the progress calls one at a time.
	emitMu sync.Mutex
}

// join adds a waiter. It returns false when the pull was canceled.
func (c *call) join(progress func(string)) (int, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.canceled {
		return 0, false
	}
	c.next++
	c.waiters[c.next] = progress
	return c.next, true
}

// leave removes a waiter and cancels the pull when no waiter is left.
func (c *call) leave(id int) {
	c.mu.Lock()
	delete(c.waiters, id)
	delete(c.bytes, id)
	if len(c.waiters) == 0 {
		c.canceled = true
		c.cancel()
	}
	c.mu.Unlock()
}

func (c *call) emit(line string) {
	c.mu.Lock()
	c.last = line
	fns := make([]func(string), 0, len(c.waiters))
	for _, fn := range c.waiters {
		if fn != nil {
			fns = append(fns, fn)
		}
	}
	c.mu.Unlock()
	c.emitMu.Lock()
	defer c.emitMu.Unlock()
	for _, fn := range fns {
		fn(line)
	}
}

func (s *store) pull(ctx context.Context, ref string, opts PullOptions, progress func(string)) (*Template, error) {
	if opts.NoRootfs && opts.Disk == nil {
		return nil, errors.New("templates: a pull with no root file system needs a disk builder")
	}
	src, err := parseSource(ref)
	if err != nil {
		return nil, err
	}
	// Pulls that make other artefacts do not share a call.
	key := src.norm + opts.key()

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
		go s.run(pctx, src, key, opts, c)
	}
	s.mu.Unlock()
	c.onBytes(id, opts.Bytes)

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

func (s *store) run(ctx context.Context, src source, key string, opts PullOptions, c *call) {
	// All callers of the call get the bytes, not only the first one.
	opts.Bytes = c.emitBytes
	t, err := s.doPull(ctx, src, opts, c.emit)
	s.mu.Lock()
	if s.inflight[key] == c {
		delete(s.inflight, key)
	}
	s.mu.Unlock()
	if err != nil {
		// Before the waiters go on, so that a pull that failed has no work
		// left in the background.
		s.sweep()
	}
	c.tmpl, c.err = t, err
	close(c.done)
	c.cancel()
}

func (s *store) doPull(ctx context.Context, src source, opts PullOptions, emit func(string)) (*Template, error) {
	emit("pulling " + src.norm)
	img, err := src.image(ctx)
	if err != nil {
		return nil, fmt.Errorf("pull %s: %w", src.norm, err)
	}
	h, err := img.Digest()
	if err != nil {
		return nil, fmt.Errorf("pull %s: %w", src.norm, err)
	}
	if !validHash(h) {
		return nil, fmt.Errorf("pull %s: invalid manifest digest %q", src.norm, h.String())
	}
	emit("resolved " + src.norm + " to " + h.String())
	if src.kind == kindArchive {
		src.tags = archiveTags(src.path)
	}

	unlock, err := s.lockDigest(ctx, h.String())
	if err != nil {
		return nil, err
	}
	t, dangling, err := s.pullDigest(ctx, src, img, h, opts, emit)
	unlock()
	// A pull can move a reference and then fail, for example when the
	// disk build of PullWith fails. Also then, drop the templates that
	// lost their last reference.
	s.dropDangling(dangling)
	if err != nil {
		return nil, fmt.Errorf("pull %s: %w", src.norm, err)
	}
	emit(fmt.Sprintf("pulled %s (%s)", src.norm, t.ID))
	return t, nil
}

// lockDigest makes sure that only one pull at a time writes a digest.
func (s *store) lockDigest(ctx context.Context, d string) (func(), error) {
	for {
		s.mu.Lock()
		ch, busy := s.dlocks[d]
		if !busy {
			ch = make(chan struct{})
			s.dlocks[d] = ch
			s.mu.Unlock()
			return func() {
				s.mu.Lock()
				delete(s.dlocks, d)
				s.mu.Unlock()
				close(ch)
			}, nil
		}
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// pullDigest writes the blobs and the artefacts of img that opts select,
// unless the store has them, and records ref.
func (s *store) pullDigest(ctx context.Context, src source, img v1.Image, h v1.Hash, opts PullOptions, emit func(string)) (*Template, []string, error) {
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()

	digest := h.String()
	s.mu.Lock()
	if r := s.recs[digest]; r != nil && (opts.NoRootfs || isDir(r.RootfsDir)) {
		var dangling []string
		for _, n := range src.names() {
			dangling = append(dangling, s.addRefLocked(r, n)...)
		}
		r.PulledAt = time.Now().UTC()
		err := s.saveLocked()
		t := r.clone()
		s.mu.Unlock()
		emit(fmt.Sprintf("template %s is up to date", t.ID))
		if err == nil && opts.Disk != nil {
			t, err = s.ensureDisk(ctx, digest, opts.Disk, emit)
		}
		return t, dangling, err
	}
	s.mu.Unlock()

	mf, err := img.Manifest()
	if err != nil {
		return nil, nil, fmt.Errorf("read manifest: %w", err)
	}
	rawMf, err := img.RawManifest()
	if err != nil {
		return nil, nil, fmt.Errorf("read manifest: %w", err)
	}
	mediaType, err := img.MediaType()
	if err != nil || mediaType == "" {
		mediaType = mf.MediaType
	}
	if mediaType == "" {
		mediaType = types.OCIManifestSchema1
	}
	if !mf.Config.MediaType.IsConfig() {
		return nil, nil, fmt.Errorf("not a container image: config media type %q", mf.Config.MediaType)
	}
	if err := checkLayers(mf.Layers); err != nil {
		return nil, nil, err
	}
	rawCfg, err := img.RawConfigFile()
	if err != nil {
		return nil, nil, fmt.Errorf("read config: %w", err)
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return nil, nil, fmt.Errorf("read config: %w", err)
	}
	if err := checkPlatform(cfg); err != nil {
		return nil, nil, err
	}

	// Blobs: the layers, then the config, then the manifest.
	verb := "downloading"
	if src.kind != kindRegistry {
		verb = "copying"
	}
	if err := s.writeLayers(ctx, img, mf.Layers, verb, emit, opts.Bytes); err != nil {
		return nil, nil, err
	}
	if err := s.writeBlob(ctx, mf.Config.Digest, int64(len(rawCfg)), func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(string(rawCfg))), nil
	}); err != nil {
		return nil, nil, fmt.Errorf("write config: %w", err)
	}
	if err := s.writeBlob(ctx, h, int64(len(rawMf)), func() (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(string(rawMf))), nil
	}); err != nil {
		return nil, nil, fmt.Errorf("write manifest: %w", err)
	}

	var rootfs string
	var size int64
	if !opts.NoRootfs {
		rootfs = filepath.Join(s.rootfsPath, h.Hex)
		if !isDir(rootfs) {
			if err := s.unpack(ctx, mf.Layers, rootfs, emit); err != nil {
				return nil, nil, err
			}
		}
		size = diskUsage(rootfs)
	}
	// With NoRootfs, the store has no record of the digest here (else the
	// pull is up to date). The base disk comes first, so that the record
	// has an artefact when it appears.
	var disk string
	var diskBytes int64
	if opts.NoRootfs {
		disk, diskBytes, err = s.buildDisk(ctx, h, mf.Layers, opts.Disk, emit)
		if err != nil {
			return nil, nil, err
		}
	}

	blobs := []string{digest, mf.Config.Digest.String()}
	for _, l := range mf.Layers {
		blobs = append(blobs, l.Digest.String())
	}
	r := &record{
		Template: Template{
			ID:            h.Hex[:12],
			Digest:        digest,
			SizeBytes:     size,
			PulledAt:      time.Now().UTC(),
			Config:        imageConfig(cfg),
			RootfsDir:     rootfs,
			BaseDisk:      disk,
			BaseDiskBytes: diskBytes,
		},
		MediaType:    string(mediaType),
		ManifestSize: int64(len(rawMf)),
		Blobs:        blobs,
	}
	s.mu.Lock()
	r = s.putLocked(r)
	var dangling []string
	for _, n := range src.names() {
		dangling = append(dangling, s.addRefLocked(r, n)...)
	}
	err = s.saveLocked()
	t := r.clone()
	s.mu.Unlock()
	// The record can name a disk file that is gone: ensureDisk then makes
	// the disk again.
	if err == nil && opts.Disk != nil && !isDiskFile(t.BaseDisk) {
		t, err = s.ensureDisk(ctx, digest, opts.Disk, emit)
	}
	return t, dangling, err
}

// dropDangling removes templates that lost their last reference, when no
// sandbox uses them.
func (s *store) dropDangling(digests []string) {
	if len(digests) == 0 {
		return
	}
	s.mu.Lock()
	inUse := s.inUse
	s.mu.Unlock()
	if inUse == nil {
		return
	}
	var unused []string
	for _, d := range digests {
		if !inUse(d) {
			unused = append(unused, d)
		}
	}
	if len(unused) == 0 {
		return
	}
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	// A new pull can give the template a reference again.
	_, _, _ = s.deleteUnused(context.Background(), unused, inUse, func(r *record) bool { return len(r.Refs) > 0 })
}

func checkPlatform(cfg *v1.ConfigFile) error {
	want := platform()
	if (cfg.OS != "" && cfg.OS != want.OS) || (cfg.Architecture != "" && cfg.Architecture != want.Architecture) {
		return fmt.Errorf("the image is for %s/%s, but this host needs %s", cfg.OS, cfg.Architecture, want)
	}
	return nil
}

func imageConfig(cfg *v1.ConfigFile) ImageConfig {
	c := cfg.Config
	return ImageConfig{
		User:       c.User,
		Workdir:    c.WorkingDir,
		Env:        c.Env,
		Entrypoint: c.Entrypoint,
		Cmd:        c.Cmd,
		Labels:     c.Labels,
	}
}

// writeLayers downloads the layer blobs, a few at a time. bytes gets the
// bytes of the download, and 0, 0 at its end. It is nil when nobody shows
// them, for example in an import.
func (s *store) writeLayers(ctx context.Context, img v1.Image, layers []v1.Descriptor, verb string, emit func(string), bytes func(done, total int64)) error {
	if bytes == nil {
		bytes = func(int64, int64) {}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	missing := make([]bool, len(layers))
	dl := &download{report: bytes}
	seen := map[v1.Hash]bool{}
	for i, l := range layers {
		p, err := s.blobPath(l.Digest)
		if err != nil {
			return err
		}
		// An image can have the same layer more than one time, for example an
		// empty layer.
		if seen[l.Digest] {
			continue
		}
		seen[l.Digest] = true
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Size() == l.Size {
			continue
		}
		missing[i] = true
		// The sizes come from the registry, so the sum must not overflow.
		if l.Size > 0 && l.Size <= math.MaxInt64-dl.total {
			dl.total += l.Size
		}
	}
	if dl.total > 0 {
		bytes(0, dl.total)
		defer bytes(0, 0)
	}
	sem := make(chan struct{}, downloadJobs)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i, l := range layers {
		if !missing[i] {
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
			err := s.writeBlob(ctx, l.Digest, l.Size, func() (io.ReadCloser, error) {
				layer, err := img.LayerByDigest(l.Digest)
				if err != nil {
					return nil, err
				}
				rc, err := layer.Compressed()
				if err != nil {
					return nil, err
				}
				return dl.reader(rc), nil
			})
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("download layer %d/%d: %w", i+1, len(layers), err)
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

// writeBlob writes a blob through a temporary file, checks the size and
// the digest, and renames the file. It does nothing when the blob exists
// with the right size.
func (s *store) writeBlob(ctx context.Context, h v1.Hash, size int64, open func() (io.ReadCloser, error)) error {
	p, err := s.blobPath(h)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && (size < 0 || fi.Size() == size) {
		return nil
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	hasher, err := v1.Hasher(h.Algorithm)
	if err != nil {
		return err
	}
	rc, err := open()
	if err != nil {
		return err
	}
	defer rc.Close()
	f, err := os.CreateTemp(dir, h.Hex+tmpSuffix+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	limit := size
	if limit < 0 {
		limit = maxBlobSize
	}
	n, err := io.Copy(io.MultiWriter(f, hasher), ctxReader{ctx, io.LimitReader(rc, limit+1)})
	if err != nil {
		f.Close()
		return err
	}
	if n > limit {
		f.Close()
		return fmt.Errorf("blob %s is larger than %d bytes", h, limit)
	}
	if size >= 0 && n != size {
		f.Close()
		return fmt.Errorf("blob %s has %d bytes, want %d", h, n, size)
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != h.Hex {
		f.Close()
		return fmt.Errorf("blob %s has digest %s:%s", h, h.Algorithm, got)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		// On Windows, the rename fails while another writer of the same blob
		// does its rename. The file of that writer has the same digest.
		if fi, serr := os.Stat(p); serr != nil || !fi.Mode().IsRegular() || fi.Size() != n {
			return err
		}
	}
	syncDir(dir)
	return nil
}

// unpack unpacks the layers into a temporary folder, then renames it to
// rootfs, so that a crash never leaves a partial root file system.
func (s *store) unpack(ctx context.Context, layers []v1.Descriptor, rootfs string, emit func(string)) error {
	tmp := rootfs + tmpSuffix
	if _, err := os.Lstat(tmp); err == nil {
		if err := s.removeTree(ctx, tmp); err != nil {
			return fmt.Errorf("remove unfinished root file system: %w", err)
		}
	}
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = s.removeTree(context.WithoutCancel(ctx), tmp)
		}
	}()
	paths := make([]string, 0, len(layers))
	for _, l := range layers {
		p, err := s.blobPath(l.Digest)
		if err != nil {
			return err
		}
		paths = append(paths, p)
	}
	// One call for all layers: the limits of the unpacker (size and
	// number of entries) are for one call, so they apply to the image,
	// not to each layer.
	if len(layers) == 1 {
		emit("unpacking 1 layer")
	} else {
		emit(fmt.Sprintf("unpacking %d layers", len(layers)))
	}
	if err := s.u.UnpackLayers(ctx, paths, tmp); err != nil {
		return fmt.Errorf("unpack: %w", err)
	}
	if err := os.Rename(tmp, rootfs); err != nil {
		return err
	}
	ok = true
	syncDir(filepath.Dir(rootfs))
	return nil
}

func formatBytes(n int64) string {
	switch {
	case n < 0:
		return "unknown size"
	case n < 1<<10:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	case n < 1<<30:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	default:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprint(time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
