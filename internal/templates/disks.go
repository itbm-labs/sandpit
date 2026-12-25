package templates

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// Base disks.
//
// The folder "disks" of the store holds one base disk for each image
// digest: "<digest hex>.ext4", mode 0444. A DiskBuilder writes the disk
// into a sparse temporary file "<digest hex>.ext4.tmp-<random>" in the same
// folder. The store syncs the file and renames it into place, so that a
// crash never leaves a partial disk under the final name.

const (
	// diskExt is the file name extension of a base disk.
	diskExt = ".ext4"
	// diskTmpInfix follows the digest hex in the name of an unfinished
	// base disk.
	diskTmpInfix = diskExt + tmpSuffix + "-"
	// diskFreeBytes is the space of a base disk in addition to the space
	// for the layers.
	diskFreeBytes int64 = 2 << 30
	// diskLayerFactor is the space of a base disk for each byte of a layer
	// blob. A compressed layer often unpacks to several times its size.
	diskLayerFactor = 4
	// diskAlign is the unit of the size of a base disk.
	diskAlign int64 = 1 << 20
	// maxDiskBytes limits the size of a base disk.
	maxDiskBytes int64 = 1 << 40
	// maxManifestSize limits a manifest blob that the store reads again.
	maxManifestSize = 4 << 20
	// diskLockPrefix makes the digest lock (lockDigest) of a disk build
	// different from the lock of a pull.
	diskLockPrefix = "disk "
)

// key returns the part of the key of a shared pull that the options give.
// The zero value gives "", so that Pull keeps its key.
func (o PullOptions) key() string {
	pin := ""
	if o.Digest != "" {
		pin = "\x00" + o.Digest
	}
	switch {
	case o.Disk == nil && o.OneFolder:
		return pin + "\x00folder"
	case o.Disk == nil:
		return pin
	case o.NoRootfs:
		return pin + "\x00disk"
	case o.OneFolder:
		return pin + "\x00folder+disk"
	default:
		return pin + "\x00rootfs+disk"
	}
}

// ensureDisk returns the template of key with its base disk. It makes the
// disk with b when the template has none. Concurrent calls for one digest
// share one build (runDisk).
func (s *store) ensureDisk(ctx context.Context, key string, b DiskBuilder, progress func(string)) (*Template, error) {
	if b == nil {
		return nil, errors.New("templates: no disk builder")
	}
	t, release, err := s.acquire(ctx, key)
	if err != nil {
		return nil, err
	}
	defer release()
	d := t.Digest

	s.mu.Lock()
	r := s.recs[d]
	if r == nil {
		// The lease keeps the record, so this does not occur.
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	if isDiskFile(r.BaseDisk) {
		t := r.clone()
		s.mu.Unlock()
		return t, nil
	}
	c := s.diskCalls[d]
	id, joined := 0, false
	if c != nil {
		id, joined = c.join(progress)
	}
	if !joined {
		bctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		c = &call{done: make(chan struct{}), cancel: cancel, waiters: map[int]func(string){}}
		id, _ = c.join(progress)
		s.diskCalls[d] = c
		// The build holds its own lease until it ends, also when all
		// callers leave before then.
		s.leases[d]++
		go s.runDisk(bctx, d, b, c)
	}
	s.mu.Unlock()

	if joined {
		c.replay(progress)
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

// runDisk runs one shared disk build, then ends the call and its lease.
func (s *store) runDisk(ctx context.Context, d string, b DiskBuilder, c *call) {
	t, err := s.diskFor(ctx, d, b, c.emit)
	s.mu.Lock()
	if s.diskCalls[d] == c {
		delete(s.diskCalls, d)
	}
	if s.leases[d]--; s.leases[d] <= 0 {
		delete(s.leases, d)
	}
	s.mu.Unlock()
	c.tmpl, c.err = t, err
	close(c.done)
	c.cancel()
}

// diskFor makes the base disk of the template with digest d from the blobs
// of the store, unless the template has one, and records it. The caller
// holds a lease on the template, so that the record and its blobs stay.
func (s *store) diskFor(ctx context.Context, d string, b DiskBuilder, emit func(string)) (*Template, error) {
	// One build at a time for each digest: a build that all callers left
	// can still run when a new call starts.
	unlock, err := s.lockDigest(ctx, diskLockPrefix+d)
	if err != nil {
		return nil, err
	}
	defer unlock()

	s.mu.Lock()
	r := s.recs[d]
	if r == nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrNotFound, d)
	}
	if isDiskFile(r.BaseDisk) {
		t := r.clone()
		s.mu.Unlock()
		return t, nil
	}
	id := r.ID
	s.mu.Unlock()

	h, err := v1.NewHash(d)
	if err != nil {
		return nil, err
	}
	descs, err := s.manifestLayers(h)
	if err != nil {
		return nil, fmt.Errorf("the base disk of template %s: %w", id, err)
	}
	disk, n, err := s.buildDisk(ctx, h, descs, b, emit)
	if err != nil {
		return nil, fmt.Errorf("template %s: %w", id, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	r = s.recs[d]
	if r == nil {
		// The lease keeps the record, so this does not occur. GC removes
		// the disk.
		return nil, fmt.Errorf("%w: %s", ErrNotFound, d)
	}
	r.BaseDisk, r.BaseDiskBytes = disk, n
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return r.clone(), nil
}

// buildDisk makes the base disk of the image with digest h from the layer
// blobs of the store. It writes a sparse temporary file in the folder of
// the base disks, gives it to b, checks it, syncs it, sets mode 0444 and
// renames it into place. On an error it removes the temporary file. It
// returns the path and the disk space of the base disk.
//
// The blobs must stay while buildDisk runs: the caller holds s.blobMu for
// reading or a lease on the template. Only one buildDisk at a time may run
// for a digest.
func (s *store) buildDisk(ctx context.Context, h v1.Hash, descs []v1.Descriptor, b DiskBuilder, emit func(string)) (string, int64, error) {
	layers, err := s.layerFiles(descs)
	if err != nil {
		return "", 0, fmt.Errorf("base disk: %w", err)
	}
	size, err := diskSize(layers)
	if err != nil {
		return "", 0, err
	}
	if err := os.MkdirAll(s.disksPath, 0o700); err != nil {
		return "", 0, fmt.Errorf("base disk: %w", err)
	}

	// GC keeps the temporary file of a running build. The count goes
	// down only after the file is renamed or removed.
	s.mu.Lock()
	s.diskBuilds[h.Hex]++
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if s.diskBuilds[h.Hex]--; s.diskBuilds[h.Hex] <= 0 {
			delete(s.diskBuilds, h.Hex)
		}
		s.mu.Unlock()
	}()

	f, err := os.CreateTemp(s.disksPath, h.Hex+diskTmpInfix+"*")
	if err != nil {
		return "", 0, fmt.Errorf("base disk: %w", err)
	}
	tmp := f.Name()
	closed, renamed := false, false
	defer func() {
		if !closed {
			f.Close()
		}
		if !renamed {
			_ = os.Remove(tmp)
		}
	}()
	// Truncate sets the length and allocates no blocks: the file is
	// sparse.
	if err := f.Truncate(size); err != nil {
		return "", 0, fmt.Errorf("base disk: %w", err)
	}
	emit(fmt.Sprintf("building the base disk (%s, %s)", layerCount(len(layers)), formatBytes(size)))
	if err := b.BuildDisk(ctx, layers, tmp); err != nil {
		return "", 0, fmt.Errorf("build the base disk: %w", err)
	}
	if err := checkBuiltDisk(f, tmp, size); err != nil {
		return "", 0, err
	}
	if err := f.Chmod(0o444); err != nil {
		return "", 0, fmt.Errorf("base disk: %w", err)
	}
	if err := f.Sync(); err != nil {
		return "", 0, fmt.Errorf("base disk: %w", err)
	}
	closed = true
	if err := f.Close(); err != nil {
		return "", 0, fmt.Errorf("base disk: %w", err)
	}
	dst := s.diskPath(h.Hex)
	if err := os.Rename(tmp, dst); err != nil {
		return "", 0, fmt.Errorf("base disk: %w", err)
	}
	renamed = true
	syncDir(s.disksPath)
	n := fileBytes(dst)
	emit("built the base disk (it uses " + formatBytes(n) + ")")
	return dst, n, nil
}

// checkBuiltDisk checks the file that a DiskBuilder wrote: the path must
// still name the file f, which the store made, and its length must be
// size. The store does not read the contents.
func checkBuiltDisk(f *os.File, path string, size int64) error {
	fi, err := f.Stat()
	if err != nil {
		return fmt.Errorf("base disk: %w", err)
	}
	li, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("base disk: %w", err)
	}
	if !li.Mode().IsRegular() || !os.SameFile(fi, li) {
		return errors.New("the disk builder replaced the base disk file")
	}
	if fi.Size() != size {
		return fmt.Errorf("the disk builder changed the size of the base disk from %d to %d bytes", size, fi.Size())
	}
	return nil
}

// diskSize returns the length of the base disk for the layers: 2 GiB plus
// 4 times the bytes of the layer blobs, rounded up to a full MiB.
func diskSize(layers []Layer) (int64, error) {
	var sum int64
	for _, l := range layers {
		if l.Size < 0 {
			return 0, fmt.Errorf("base disk: layer %s has a negative size", l.Digest)
		}
		// No overflow: sum stays at or below maxDiskBytes.
		if l.Size > maxDiskBytes-sum {
			return 0, fmt.Errorf("base disk: the layers are larger than the disk limit of %s", formatBytes(maxDiskBytes))
		}
		sum += l.Size
	}
	if sum > (maxDiskBytes-diskFreeBytes)/diskLayerFactor {
		return 0, fmt.Errorf("base disk: the layers need more than the disk limit of %s", formatBytes(maxDiskBytes))
	}
	size := diskFreeBytes + diskLayerFactor*sum
	return (size + diskAlign - 1) / diskAlign * diskAlign, nil
}

// ensureRootfs returns the template of key with its unpacked root file
// system, with one as one folder. It unpacks the blobs of the store when
// the template has none.
func (s *store) ensureRootfs(ctx context.Context, key string, one bool, progress func(string)) (*Template, error) {
	if progress == nil {
		progress = func(string) {}
	}
	t, release, err := s.acquire(ctx, key)
	if err != nil {
		return nil, err
	}
	defer release()
	if t.hasRootfs(one) {
		return t, nil
	}
	d := t.Digest
	// One writer of the root file system at a time, as for a pull. The
	// lock order is the same as in doPull: the digest, then s.blobMu.
	unlock, err := s.lockDigest(ctx, d)
	if err != nil {
		return nil, err
	}
	defer unlock()
	s.blobMu.RLock()
	defer s.blobMu.RUnlock()

	s.mu.Lock()
	r := s.recs[d]
	if r == nil {
		// The lease keeps the record, so this does not occur.
		s.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	if r.hasRootfs(one) {
		t := r.clone()
		s.mu.Unlock()
		return t, nil
	}
	s.mu.Unlock()

	h, err := v1.NewHash(d)
	if err != nil {
		return nil, err
	}
	descs, err := s.manifestLayers(h)
	if err == nil {
		_, err = s.layerFiles(descs)
	}
	if err != nil {
		return nil, fmt.Errorf("the root file system of template %s: %w", t.ID, err)
	}
	made := &record{Layers: descDigests(descs)}
	if err := s.makeRootfs(ctx, made, h, descs, one, progress); err != nil {
		return nil, fmt.Errorf("template %s: %w", t.ID, err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	r = s.recs[d]
	if r == nil {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	r.addRootfs(made)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return r.clone(), nil
}

// manifestLayers reads the manifest blob of the image with digest h from
// the layout of the store, and returns its layers. A pull checked the
// manifest; manifestLayers checks the digest and the layers again, because
// the file is on the disk of the host.
func (s *store) manifestLayers(h v1.Hash) ([]v1.Descriptor, error) {
	p, err := s.blobPath(h)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("read the manifest: %w; pull the template again", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxManifestSize+1))
	if err != nil {
		return nil, fmt.Errorf("read the manifest: %w", err)
	}
	if len(b) > maxManifestSize {
		return nil, fmt.Errorf("the manifest is larger than %d bytes", maxManifestSize)
	}
	hasher, err := v1.Hasher(h.Algorithm)
	if err != nil {
		return nil, err
	}
	hasher.Write(b)
	if hex.EncodeToString(hasher.Sum(nil)) != h.Hex {
		return nil, errors.New("the manifest blob does not have the digest of the template; pull the template again")
	}
	mf, err := v1.ParseManifest(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("read the manifest: %w", err)
	}
	if err := checkLayers(mf.Layers); err != nil {
		return nil, err
	}
	return mf.Layers, nil
}

// checkLayers checks the layer descriptors of a manifest: the number of
// layers, the media types and the digests.
func checkLayers(layers []v1.Descriptor) error {
	if len(layers) > maxLayers {
		return fmt.Errorf("the image has %d layers; the limit is %d", len(layers), maxLayers)
	}
	for _, l := range layers {
		if !l.MediaType.IsLayer() || !l.MediaType.IsDistributable() {
			return fmt.Errorf("unsupported layer media type %q", l.MediaType)
		}
		if !validHash(l.Digest) {
			return fmt.Errorf("invalid layer digest %q", l.Digest.String())
		}
	}
	return nil
}

// layerFiles returns the blob files of the layers, in order. Each blob
// must be a regular file with the size of its descriptor.
func (s *store) layerFiles(descs []v1.Descriptor) ([]Layer, error) {
	out := make([]Layer, 0, len(descs))
	for i, d := range descs {
		p, err := s.blobPath(d.Digest)
		if err != nil {
			return nil, err
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return nil, fmt.Errorf("layer %d/%d: %w; pull the template again", i+1, len(descs), err)
		}
		if !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("layer %d/%d: the blob is not a regular file", i+1, len(descs))
		}
		if d.Size >= 0 && fi.Size() != d.Size {
			return nil, fmt.Errorf("layer %d/%d: the blob has %d bytes, want %d; pull the template again", i+1, len(descs), fi.Size(), d.Size)
		}
		out = append(out, Layer{Path: p, Digest: d.Digest.String(), MediaType: string(d.MediaType), Size: fi.Size()})
	}
	return out, nil
}

// diskPath returns the path of the base disk of a digest hex.
func (s *store) diskPath(digestHex string) string {
	return filepath.Join(s.disksPath, digestHex+diskExt)
}

// artefactPaths returns the paths of the root file system and the base
// disk of a digest. It returns empty paths for an invalid digest.
func (s *store) artefactPaths(digest string) (rootfs, disk string) {
	h, err := v1.NewHash(digest)
	if err != nil || !validHash(h) {
		return "", ""
	}
	return filepath.Join(s.rootfsPath, h.Hex), s.diskPath(h.Hex)
}

// removeStaleDisks removes the files in the folder of the base disks that
// no record and no running build has: unfinished disks of an earlier
// process, and base disks of templates that the store does not have. It
// keeps the files that the store did not make. It returns the freed bytes.
// No pull may run.
func (s *store) removeStaleDisks() int64 {
	entries, err := os.ReadDir(s.disksPath)
	if err != nil {
		return 0
	}
	s.mu.Lock()
	have := make(map[string]bool, len(s.recs))
	for d := range s.recs {
		if h, err := v1.NewHash(d); err == nil {
			have[h.Hex] = true
		}
	}
	building := maps.Clone(s.diskBuilds)
	s.mu.Unlock()

	var freed int64
	for _, e := range entries {
		n := e.Name()
		dh, final, ok := parseDiskName(n)
		if !ok || (final && have[dh]) || (!final && building[dh] > 0) {
			continue
		}
		if size, err := removeDisk(filepath.Join(s.disksPath, n)); err == nil {
			freed += size
		}
	}
	return freed
}

// parseDiskName parses the name of a file in the folder of the base
// disks: "<hex>.ext4" (final) or "<hex>.ext4.tmp-<random>". ok is false
// for a name that the store does not make.
func parseDiskName(name string) (digestHex string, final, ok bool) {
	dh, rest, found := strings.Cut(name, ".")
	if !found || !(isHex(dh, 64) || isHex(dh, 128)) {
		return "", false, false
	}
	switch rest = "." + rest; {
	case rest == diskExt:
		return dh, true, true
	case strings.HasPrefix(rest, diskTmpInfix) && len(rest) > len(diskTmpInfix):
		return dh, false, true
	}
	return "", false, false
}

// isDiskFile tells if p names a regular file. It does not follow a
// symbolic link.
func isDiskFile(p string) bool {
	if p == "" {
		return false
	}
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode().IsRegular()
}

// fileBytes returns the disk space of a file: the blocks that it uses, not
// its length.
func fileBytes(p string) int64 {
	fi, err := os.Lstat(p)
	if err != nil {
		return 0
	}
	n, _, _ := fileUsage(fi)
	return n
}

// removeDisk removes a base disk file, and returns the disk space that it
// used. A missing file is no error.
func removeDisk(p string) (int64, error) {
	if p == "" {
		return 0, nil
	}
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("templates: remove %s: %w", p, err)
	}
	n, _, _ := fileUsage(fi)
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("templates: remove %s: %w", p, err)
	}
	return n, nil
}

// replay gives the last status line of the call to a new waiter.
func (c *call) replay(progress func(string)) {
	if progress == nil {
		return
	}
	c.mu.Lock()
	last := c.last
	c.mu.Unlock()
	if last != "" {
		c.emitMu.Lock()
		progress(last)
		c.emitMu.Unlock()
	}
}

func layerCount(n int) string {
	if n == 1 {
		return "1 layer"
	}
	return fmt.Sprintf("%d layers", n)
}
