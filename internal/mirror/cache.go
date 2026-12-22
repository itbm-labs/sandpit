package mirror

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// maxMetaBytes is the largest record file that the mirror reads.
	maxMetaBytes = 64 << 10
	// maxSources is the number of repositories that a record keeps.
	maxSources = 32
	// lastUsedWrite is the time after which a cache hit writes the record
	// again with the new last use.
	lastUsedWrite = time.Hour
	// maxMediaType is the longest media type in a record.
	maxMediaType = 255
	// blobMediaType is the media type of a blob.
	blobMediaType = "application/octet-stream"
)

// entry is one manifest or blob in the cache. The index lock protects it.
type entry struct {
	hex       string
	mediaType string
	size      int64
	sources   []source
	lastUsed  time.Time
	// saved is the last use in the record on disk.
	saved time.Time
	// readers counts the guests that read the file now. Eviction and Clear
	// keep an entry with readers.
	readers int
}

// source is a repository that a registry confirmed for an entry.
type source struct {
	Registry string    `json:"registry"`
	Repo     string    `json:"repo"`
	At       time.Time `json:"at"`
}

// meta is the record file of an entry: meta/<hex>.json.
type meta struct {
	MediaType string    `json:"media_type"`
	Size      int64     `json:"size"`
	Sources   []source  `json:"sources"`
	LastUsed  time.Time `json:"last_used"`
}

func (m *Mirror) blobPath(hex string) string { return filepath.Join(m.blobDir, hex) }
func (m *Mirror) metaPath(hex string) string { return filepath.Join(m.metaDir, hex+".json") }

// load removes the files that a stopped write left, reads the records and
// drops each entry whose files do not agree with its record.
func (m *Mirror) load() error {
	tmps, err := os.ReadDir(m.tmpDir)
	if err != nil {
		return fmt.Errorf("mirror: read the cache folder: %s", errText(err))
	}
	for _, t := range tmps {
		m.removeFile(filepath.Join(m.tmpDir, t.Name()))
	}
	metas, err := os.ReadDir(m.metaDir)
	if err != nil {
		return fmt.Errorf("mirror: read the cache folder: %s", errText(err))
	}
	for _, d := range metas {
		hexName, ok := strings.CutSuffix(d.Name(), ".json")
		if !ok || !isHex64(hexName) || !d.Type().IsRegular() {
			m.removeFile(filepath.Join(m.metaDir, d.Name()))
			continue
		}
		e, err := m.readMeta(hexName)
		if err != nil {
			m.log.Warn("mirror: dropped a cache entry", "digest", "sha256:"+hexName, "err", errText(err))
			m.removeFile(m.metaPath(hexName))
			m.removeFile(m.blobPath(hexName))
			continue
		}
		m.entries[hexName] = e
		m.usage += e.size
	}
	blobs, err := os.ReadDir(m.blobDir)
	if err != nil {
		return fmt.Errorf("mirror: read the cache folder: %s", errText(err))
	}
	for _, d := range blobs {
		if _, ok := m.entries[d.Name()]; !ok {
			m.removeFile(filepath.Join(m.blobDir, d.Name()))
		}
	}
	return nil
}

// readMeta reads the record of an entry and checks it against the blob
// file.
func (m *Mirror) readMeta(hexName string) (*entry, error) {
	f, err := os.Open(m.metaPath(hexName))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxMetaBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxMetaBytes {
		return nil, errors.New("the record is too large")
	}
	var md meta
	if err := json.Unmarshal(b, &md); err != nil {
		return nil, errors.New("the record is not valid JSON")
	}
	if md.Size < 0 || md.Size > MaxBlobBytes || md.MediaType == "" || len(md.MediaType) > maxMediaType ||
		cleanText(md.MediaType, maxMediaType) != md.MediaType {
		return nil, errors.New("the record has bad values")
	}
	if md.MediaType != blobMediaType && (!knownManifest(md.MediaType) || md.Size > MaxManifestBytes) {
		return nil, errors.New("the record has bad values")
	}
	fi, err := os.Lstat(m.blobPath(hexName))
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() != md.Size {
		return nil, errors.New("the file does not agree with its record")
	}
	e := &entry{hex: hexName, mediaType: md.MediaType, size: md.Size, lastUsed: md.LastUsed, saved: md.LastUsed}
	for _, s := range md.Sources {
		if len(e.sources) == maxSources {
			break
		}
		if s.Registry == "" || len(s.Registry) > MaxRegistryLen || s.Repo == "" || len(s.Repo) > MaxNameLen {
			continue
		}
		e.sources = append(e.sources, s)
	}
	return e, nil
}

// writeMetaLocked writes the record of an entry. The caller holds m.mu.
func (m *Mirror) writeMetaLocked(e *entry) error {
	md := meta{MediaType: e.mediaType, Size: e.size, Sources: e.sources, LastUsed: e.lastUsed}
	b, err := json.Marshal(md)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(m.tmpDir, "meta-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(b); err != nil {
		f.Close()
		m.removeFile(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		m.removeFile(tmp)
		return err
	}
	if err := os.Rename(tmp, m.metaPath(e.hex)); err != nil {
		m.removeFile(tmp)
		return err
	}
	e.saved = e.lastUsed
	return nil
}

// removeFile removes a file of the cache and logs a failure. It never
// follows a link.
func (m *Mirror) removeFile(p string) {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		m.log.Warn("mirror: cannot remove a cache file", "file", filepath.Base(p), "err", errText(err))
	}
}

// cached is the result of a cache lookup.
type cached struct {
	mediaType string
	size      int64
	// fresh tells that a registry confirmed the repository of the
	// request in the last SourceTTL.
	fresh bool
}

// lookup returns the entry of a digest, and tells if a registry confirmed
// the repository of the request for it in the last SourceTTL.
func (m *Mirror) lookup(req Request) (cached, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[req.hex()]
	if !ok {
		return cached{}, false
	}
	c := cached{mediaType: e.mediaType, size: e.size}
	now := m.now()
	for _, s := range e.sources {
		if s.Registry == req.Registry && s.Repo == req.Repo && now.Sub(s.At) < SourceTTL && !s.At.After(now.Add(time.Minute)) {
			c.fresh = true
			break
		}
	}
	return c, true
}

// addSource records that a registry confirmed the repository of the
// request for the digest of the request.
func (m *Mirror) addSource(req Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[req.hex()]
	if !ok {
		return
	}
	m.addSourceLocked(e, req)
	if err := m.writeMetaLocked(e); err != nil {
		m.log.Warn("mirror: cannot write a cache record", "digest", req.Digest, "err", errText(err))
	}
}

func (m *Mirror) addSourceLocked(e *entry, req Request) {
	now := m.now()
	for i := range e.sources {
		if e.sources[i].Registry == req.Registry && e.sources[i].Repo == req.Repo {
			e.sources[i].At = now
			return
		}
	}
	if len(e.sources) >= maxSources {
		oldest := 0
		for i := range e.sources {
			if e.sources[i].At.Before(e.sources[oldest].At) {
				oldest = i
			}
		}
		e.sources = append(e.sources[:oldest], e.sources[oldest+1:]...)
	}
	e.sources = append(e.sources, source{Registry: req.Registry, Repo: req.Repo, At: now})
}

// drop removes an entry whose file is bad or missing.
func (m *Mirror) drop(hexName string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[hexName]
	if !ok {
		return
	}
	delete(m.entries, hexName)
	m.usage -= e.size
	m.removeFile(m.metaPath(hexName))
	m.removeFile(m.blobPath(hexName))
}

// reader is an open cache file. Close ends the read.
type reader struct {
	*os.File
	m    *Mirror
	e    *entry
	once bool
}

func (r *reader) Close() error {
	err := r.File.Close()
	if !r.once {
		r.once = true
		r.m.mu.Lock()
		if r.e.readers > 0 {
			r.e.readers--
		}
		r.m.mu.Unlock()
	}
	return err
}

// open opens the file of an entry for a read and records the use. It
// returns false when the cache has no usable file for the digest.
func (m *Mirror) open(hexName string) (*reader, cached, bool) {
	m.mu.Lock()
	e, ok := m.entries[hexName]
	if !ok {
		m.mu.Unlock()
		return nil, cached{}, false
	}
	e.readers++
	c := cached{mediaType: e.mediaType, size: e.size}
	m.mu.Unlock()
	f, err := os.Open(m.blobPath(hexName))
	if err == nil {
		var fi os.FileInfo
		if fi, err = f.Stat(); err == nil && (!fi.Mode().IsRegular() || fi.Size() != c.size) {
			err = errors.New("the file does not agree with its record")
		}
		if err != nil {
			f.Close()
		}
	}
	if err != nil {
		m.mu.Lock()
		e.readers--
		m.mu.Unlock()
		m.log.Warn("mirror: dropped a cache entry", "digest", "sha256:"+hexName, "err", errText(err))
		m.drop(hexName)
		return nil, cached{}, false
	}
	m.touch(hexName)
	return &reader{File: f, m: m, e: e}, c, true
}

// touch records a use of an entry. It writes the record again when the
// last use on disk is older than lastUsedWrite.
func (m *Mirror) touch(hexName string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[hexName]
	if !ok {
		return
	}
	e.lastUsed = m.now()
	if e.lastUsed.Sub(e.saved) >= lastUsedWrite || e.lastUsed.Before(e.saved) {
		if err := m.writeMetaLocked(e); err != nil {
			m.log.Warn("mirror: cannot write a cache record", "digest", "sha256:"+hexName, "err", errText(err))
		}
	}
}

// writer writes one new entry to a temporary file. It hashes what it
// writes. Commit checks the digest and the size, and adds the entry.
type writer struct {
	m        *Mirror
	f        *os.File
	h        hash.Hash
	n        int64
	limit    int64
	reserved int64
	gen      uint64
	failed   bool
}

// newWriter starts a cache write for an entry of the given size (-1 when
// the size is not known). It returns nil when the cache is off, when the
// entry is too large for the cache, or when the disk has too little free
// space.
func (m *Mirror) newWriter(size int64) *writer {
	limit := m.maxBytes()
	if limit <= 0 {
		return nil
	}
	target := limit / 100 * EvictPercent
	if size > target {
		return nil
	}
	free, err := m.freeBytes(m.dir)
	if err == nil {
		need := m.minFree
		if size > 0 {
			need += size
		}
		if free < need {
			m.log.Debug("mirror: too little free disk space to keep a download")
			return nil
		}
	}
	m.mu.Lock()
	gen := m.gen
	m.mu.Unlock()
	reserve := max(size, 0)
	if reserve > 0 {
		m.makeRoom(reserve, limit, target)
	}
	f, err := os.CreateTemp(m.tmpDir, "blob-*")
	if err != nil {
		m.log.Warn("mirror: cannot start a cache write", "err", errText(err))
		m.release(reserve)
		return nil
	}
	return &writer{m: m, f: f, h: sha256.New(), limit: target, reserved: reserve, gen: gen}
}

// Write writes to the temporary file. A write error stops the cache write,
// but never the response to the guest, so Write always returns len(p).
func (w *writer) Write(p []byte) (int, error) {
	if w.failed {
		return len(p), nil
	}
	w.n += int64(len(p))
	if w.n > w.limit {
		w.fail("the download is too large for the cache")
		return len(p), nil
	}
	w.h.Write(p)
	if _, err := w.f.Write(p); err != nil {
		w.fail(errText(err))
	}
	return len(p), nil
}

func (w *writer) fail(reason string) {
	if w.failed {
		return
	}
	w.failed = true
	w.m.log.Warn("mirror: stopped a cache write", "err", reason)
	w.abort()
}

// abort removes the temporary file.
func (w *writer) abort() {
	if w.f == nil {
		return
	}
	name := w.f.Name()
	w.f.Close()
	w.f = nil
	w.m.removeFile(name)
	w.m.release(w.reserved)
	w.reserved = 0
}

// commit checks the digest and the size of what the writer got and adds
// the entry with its first source. The data must be complete.
func (w *writer) commit(req Request, mediaType string, size int64) {
	if w.failed || w.f == nil {
		return
	}
	if w.n != size || hex.EncodeToString(w.h.Sum(nil)) != req.hex() {
		w.m.log.Warn("mirror: the data did not agree with its digest", "digest", req.Digest)
		w.abort()
		return
	}
	name := w.f.Name()
	err := w.f.Close()
	w.f = nil
	if err != nil {
		w.m.log.Warn("mirror: stopped a cache write", "err", errText(err))
		w.m.removeFile(name)
		w.m.release(w.reserved)
		return
	}
	w.m.add(req, mediaType, size, name, w.reserved, w.gen)
}

// add renames a complete temporary file into the cache and adds its entry.
// It removes the file when a Clear came after the start of the write.
func (m *Mirror) add(req Request, mediaType string, size int64, tmp string, reserved int64, gen uint64) {
	// Call MaxBytes before the lock: it is a function of the caller.
	limit := m.maxBytes()
	m.mu.Lock()
	m.reserved -= reserved
	if gen != m.gen {
		m.mu.Unlock()
		m.removeFile(tmp)
		return
	}
	hexName := req.hex()
	if e, ok := m.entries[hexName]; ok {
		// Another download kept the same data first.
		if e.mediaType == blobMediaType && knownManifest(mediaType) {
			// The same data came as a blob first. A checked manifest
			// gives the media type: it follows from the content.
			e.mediaType = mediaType
		}
		m.addSourceLocked(e, req)
		if err := m.writeMetaLocked(e); err != nil {
			m.log.Warn("mirror: cannot write a cache record", "digest", req.Digest, "err", errText(err))
		}
		m.mu.Unlock()
		m.removeFile(tmp)
		return
	}
	if err := os.Rename(tmp, m.blobPath(hexName)); err != nil {
		m.mu.Unlock()
		m.log.Warn("mirror: cannot keep a download", "digest", req.Digest, "err", errText(err))
		m.removeFile(tmp)
		return
	}
	now := m.now()
	e := &entry{hex: hexName, mediaType: mediaType, size: size, lastUsed: now}
	m.addSourceLocked(e, req)
	if err := m.writeMetaLocked(e); err != nil {
		m.log.Warn("mirror: cannot write a cache record", "digest", req.Digest, "err", errText(err))
		m.removeFile(m.blobPath(hexName))
		m.mu.Unlock()
		return
	}
	m.entries[hexName] = e
	m.usage += size
	over := m.usage > limit
	m.mu.Unlock()
	if over {
		m.evictToTarget()
	}
}

// keep adds a manifest that the mirror read into memory and checked.
func (m *Mirror) keep(req Request, mediaType string, body []byte) {
	w := m.newWriter(int64(len(body)))
	if w == nil {
		return
	}
	w.Write(body)
	w.commit(req, mediaType, int64(len(body)))
}

// release gives back the space that a cache write reserved.
func (m *Mirror) release(n int64) {
	if n == 0 {
		return
	}
	m.mu.Lock()
	m.reserved -= n
	m.mu.Unlock()
}
