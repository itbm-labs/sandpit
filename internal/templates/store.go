package templates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm-labs/sandpit/internal/registrymap"
)

const (
	indexName  = "index.json"
	layoutName = "layout"
	rootfsName = "rootfs"
	disksName  = "disks"

	indexVersion = 1
	// maxBlobSize limits a blob with no size in its descriptor.
	maxBlobSize int64 = 64 << 30
	// maxLayers limits the layers of one image.
	maxLayers = 500
	// downloadJobs is the number of layers that Pull downloads at the same
	// time.
	downloadJobs = 3

	tmpSuffix   = ".tmp"
	trashSuffix = ".trash-"

	annotationRefName = "org.opencontainers.image.ref.name"
)

// record is a template in index.json.
type record struct {
	Template
	// MediaType and ManifestSize describe the manifest blob.
	MediaType    string `json:"media_type,omitempty"`
	ManifestSize int64  `json:"manifest_size,omitempty"`
	// Blobs are the digests of the manifest, the config and the layers.
	Blobs []string `json:"blobs"`
	// Layers are the digests of the layers, in order.
	Layers []string `json:"layers,omitempty"`
	// Parts are the folders of a root file system that shares its layers
	// with other templates, the lowest first (layers.go).
	Parts []rootPart `json:"parts,omitempty"`
	// RootfsBytes is the disk space of RootfsDir.
	RootfsBytes int64 `json:"rootfs_bytes,omitempty"`
	// Disks are the base disk and the layers disk of a template that shares
	// its base disk with other templates (diskparts.go).
	Disks []diskPart `json:"disks,omitempty"`
	// oneDisk is the disk with all the layers. The index does not have it:
	// load finds the file by the digest of the template.
	oneDisk *diskPart
	// heldDisks are the disks of a new record that newRecord made.
	// putLocked ends their hold (holdLocked).
	heldDisks []diskPart
	// Derived is set for a template that Derive made.
	Derived *derivation `json:"derived,omitempty"`
}

type indexDoc struct {
	Version   int       `json:"version"`
	Templates []*record `json:"templates"`
}

type store struct {
	dir        string
	layoutPath string
	rootfsPath string
	layersPath string
	disksPath  string
	u          Unpacker
	// transport is the HTTP transport of the registry pulls, or nil. Only
	// SetTransport writes it, before the first pull.
	transport http.RoundTripper
	// upstreams gives the registries that replace others, or is nil. Only
	// SetUpstreams writes it, before the first pull.
	upstreams func() registrymap.Map
	// openErr is the error of the index write of open (Store.OpenErr).
	openErr error

	// checkSig is the check of the signatures (Store.SetSignatureCheck), or
	// nil.
	checkSig SignatureCheck

	// blobMu protects the blobs and root file systems: a pull and
	// EnsureRootfs hold it for reading while they write, Remove and GC
	// hold it for writing. A disk build of EnsureDisk does not hold it: a
	// lease keeps its template and blobs, and diskHolds keeps its files.
	// A commit holds it for reading only from the link
	// of its layer to its record: layerWrites keeps the temporary file of
	// the layer.
	blobMu sync.RWMutex

	// leftoverMu lets only one of LeftoverBytes and sweep run at a time.
	// They only try to lock blobMu, and a lock of the other one looks like
	// a pull. It is locked before blobMu, and never while blobMu is held.
	leftoverMu sync.Mutex

	// calls has the goroutines of the shared pulls and disk builds.
	calls sync.WaitGroup

	// mu protects the fields below and the index files.
	mu       sync.Mutex
	recs     map[string]*record // by digest
	inflight map[string]*call   // by normalised reference
	dlocks   map[string]chan struct{}
	inUse    func(string) bool
	// leases counts the holds of Acquire, by digest. A template with a
	// lease is never removed.
	leases map[string]int
	// claims are the digests that a removal checks or deletes. Acquire
	// waits until the claim ends.
	claims map[string]chan struct{}
	// diskCalls are the shared disk builds of EnsureDisk, by digest and
	// kind (ensureDisk).
	diskCalls map[string]*call
	// diskHolds counts the disk builds that make or use a disk, by the file
	// name of the disk (holdLocked). No removal and no GC deletes these
	// disks and their temporary files.
	diskHolds map[string]int
	// minShared is minSharedBytes. Tests change it.
	minShared int64
	// sweeper is the timer of the next sweep, or nil (prune.go).
	sweeper *time.Timer
	// layerWrites counts the commits that write the temporary file of a
	// layer with no lock of the blobs (stageLayer). While it is not
	// zero, GC keeps the temporary layer files.
	layerWrites int
	// holds counts the uses of blobs that have no record yet, by digest
	// (holdBlobs). No removal and no GC deletes them.
	holds map[string]int
}

func open(dir string, u Unpacker) (*Store, error) {
	if dir == "" {
		return nil, errors.New("templates: empty store folder")
	}
	if u == nil {
		return nil, errors.New("templates: no unpacker")
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	s := &store{
		dir:        dir,
		layoutPath: filepath.Join(dir, layoutName),
		rootfsPath: filepath.Join(dir, rootfsName),
		layersPath: filepath.Join(dir, layersName),
		disksPath:  filepath.Join(dir, disksName),
		u:          u,
		recs:       map[string]*record{},
		inflight:   map[string]*call{},
		dlocks:     map[string]chan struct{}{},
		leases:     map[string]int{},
		claims:     map[string]chan struct{}{},
		diskCalls:  map[string]*call{},
		diskHolds:  map[string]int{},
		minShared:  minSharedBytes,
		holds:      map[string]int{},
	}
	for _, d := range []string{dir, filepath.Join(s.layoutPath, "blobs", "sha256"), s.rootfsPath, s.layersPath} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("templates: %w", err)
		}
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	s.cleanStale(context.Background())
	s.sweep()
	// A write that fails here does not stop the caller. On a full disk, the
	// daemon must start, because the user removes sandboxes and templates
	// with it. The records are right in memory, load makes the same records
	// from the old index, and each later change writes the files again.
	s.mu.Lock()
	s.openErr = s.saveLocked()
	s.mu.Unlock()
	return &Store{impl: s}, nil
}

func (s *store) setInUse(inUse func(string) bool) {
	s.mu.Lock()
	s.inUse = inUse
	s.mu.Unlock()
}

// load reads index.json. It sets the artefacts of each record from the
// files that exist. A record that has no root file system, no base disk
// and no kit data is dropped; GC removes its blobs.
func (s *store) load() error {
	b, err := os.ReadFile(filepath.Join(s.dir, indexName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("templates: read index: %w", err)
	}
	var doc indexDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return fmt.Errorf("templates: read index %s: %w", filepath.Join(s.dir, indexName), err)
	}
	if doc.Version > indexVersion {
		return fmt.Errorf("templates: index version %d is newer than this Sandpit", doc.Version)
	}
	for _, r := range doc.Templates {
		if r == nil {
			continue
		}
		h, err := v1.NewHash(r.Digest)
		if err != nil {
			continue
		}
		r.ID = h.Hex[:12]
		if r.RootfsBytes == 0 && len(r.Parts) == 0 {
			// An earlier version only had SizeBytes.
			r.RootfsBytes = r.SizeBytes
		}
		r.RootfsDir = filepath.Join(s.rootfsPath, h.Hex)
		if !isDir(r.RootfsDir) {
			r.RootfsDir, r.RootfsBytes = "", 0
		}
		s.checkParts(r)
		r.sumSizes()
		s.loadDisks(r, h)
		if !r.hasArtefact() && r.Kit == nil {
			continue
		}
		if len(r.Layers) == 0 && r.hasArtefact() {
			// An earlier version did not record the layers. Without them,
			// other templates cannot use the root file system.
			if descs, err := s.manifestLayers(h); err == nil {
				r.Layers = descDigests(descs)
			}
		}
		s.recs[r.Digest] = r
	}
	return nil
}

// saveLocked writes index.json and the files of the OCI layout. It writes
// only a file with a new content, so that an open with no change needs no
// free disk space. s.mu must be held.
func (s *store) saveLocked() error {
	recs := s.sortedLocked()
	doc := indexDoc{Version: indexVersion, Templates: recs}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileChanged(filepath.Join(s.dir, indexName), append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("templates: write index: %w", err)
	}
	if err := writeFileChanged(filepath.Join(s.layoutPath, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`+"\n"), 0o600); err != nil {
		return fmt.Errorf("templates: write oci-layout: %w", err)
	}

	idx := v1.IndexManifest{SchemaVersion: 2, MediaType: types.OCIImageIndex, Manifests: []v1.Descriptor{}}
	for _, r := range recs {
		h, err := v1.NewHash(r.Digest)
		if err != nil {
			continue
		}
		desc := v1.Descriptor{MediaType: types.MediaType(r.MediaType), Size: r.ManifestSize, Digest: h}
		if desc.MediaType == "" {
			desc.MediaType = types.OCIManifestSchema1
		}
		if len(r.Refs) == 0 {
			idx.Manifests = append(idx.Manifests, desc)
		}
		for _, ref := range r.Refs {
			d := desc
			d.Annotations = map[string]string{annotationRefName: ref}
			idx.Manifests = append(idx.Manifests, d)
		}
	}
	b, err = json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileChanged(filepath.Join(s.layoutPath, "index.json"), append(b, '\n'), 0o600); err != nil {
		return fmt.Errorf("templates: write layout index: %w", err)
	}
	return nil
}

// putLocked adds r to the records and returns the record of its digest.
// When the store has a record of the digest, putLocked updates that record
// from r and keeps its references and its artefacts, so that a pull can
// add an artefact to a template. s.mu must be held.
func (s *store) putLocked(r *record) *record {
	old := s.recs[r.Digest]
	defer func(held []diskPart) {
		// The record names the disks now, so none of them goes away.
		_ = s.unholdLocked(held)
	}(r.heldDisks)
	r.heldDisks = nil
	s.stampLocked(r)
	if old == nil {
		s.recs[r.Digest] = r
		return r
	}
	old.PulledAt, old.Config = r.PulledAt, r.Config
	old.MediaType, old.ManifestSize, old.Blobs = r.MediaType, r.ManifestSize, r.Blobs
	old.addRootfs(r)
	if r.oneDisk != nil {
		s.setDisks(old, []diskPart{*r.oneDisk})
	}
	if len(r.Disks) > 0 {
		s.setDisks(old, r.Disks)
	}
	return old
}

// stampLocked sets the time of r to now. The new time is later than each time
// of the last moment in the store: the clock of Windows has steps, and a clock
// can go back a little, but the newest record must be the last one. s.mu must
// be held.
func (s *store) stampLocked(r *record) {
	now := time.Now().UTC()
	for _, o := range s.recs {
		if d := o.PulledAt.Sub(now); d >= 0 && d < time.Second {
			now = o.PulledAt.Add(time.Microsecond)
		}
	}
	r.PulledAt = now
}

// sortedLocked returns the records, newest first.
func (s *store) sortedLocked() []*record {
	out := make([]*record, 0, len(s.recs))
	for _, r := range s.recs {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].PulledAt.Equal(out[j].PulledAt) {
			return out[i].PulledAt.After(out[j].PulledAt)
		}
		return out[i].Digest < out[j].Digest
	})
	return out
}

func (s *store) list() []*Template {
	s.mu.Lock()
	defer s.mu.Unlock()
	recs := s.sortedLocked()
	out := make([]*Template, len(recs))
	for i, r := range recs {
		out[i] = r.clone()
	}
	return out
}

func (s *store) get(key string) (*Template, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, _, err := s.findLocked(key)
	if err != nil {
		return nil, err
	}
	return r.clone(), nil
}

// acquire finds a template as get does and holds a lease on it until the
// release function runs. It waits while a removal checks or deletes the
// template.
func (s *store) acquire(ctx context.Context, key string) (*Template, func(), error) {
	for {
		s.mu.Lock()
		r, _, err := s.findLocked(key)
		if err != nil {
			s.mu.Unlock()
			return nil, nil, err
		}
		if ch := s.claims[r.Digest]; ch != nil {
			s.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		d := r.Digest
		s.leases[d]++
		t := r.clone()
		s.mu.Unlock()
		var once sync.Once
		return t, func() {
			once.Do(func() {
				s.mu.Lock()
				if s.leases[d]--; s.leases[d] <= 0 {
					delete(s.leases, d)
				}
				s.mu.Unlock()
			})
		}, nil
	}
}

// findLocked finds a record by ID, digest or reference. byRef is the
// normalised reference when the key matched a reference.
func (s *store) findLocked(key string) (r *record, byRef string, err error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, "", fmt.Errorf("%w: empty name", ErrNotFound)
	}
	if isHex(key, 12) {
		for _, r := range s.recs {
			if r.ID == key {
				return r, "", nil
			}
		}
	}
	if d, ok := parseDigest(key); ok {
		if r := s.recs[d]; r != nil {
			return r, "", nil
		}
		return nil, "", fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	src, err := parseSource(key)
	if err == nil {
		if src.digest != "" {
			if r := s.recs[src.digest]; r != nil {
				return r, "", nil
			}
		}
		for _, r := range s.recs {
			for _, ref := range r.Refs {
				if ref == src.norm {
					return r, ref, nil
				}
			}
		}
	}
	return nil, "", fmt.Errorf("%w: %s", ErrNotFound, key)
}

// addRefLocked adds ref to r and removes it from the other records. It
// returns the digests of records that have no reference now.
func (s *store) addRefLocked(r *record, ref string) []string {
	var dangling []string
	for _, o := range s.recs {
		if o == r {
			continue
		}
		if i := indexOf(o.Refs, ref); i >= 0 {
			o.Refs = append(o.Refs[:i:i], o.Refs[i+1:]...)
			if o.Ref == ref {
				if len(o.Refs) > 0 {
					o.Ref = o.Refs[0]
				} else {
					o.Ref = danglingRef(ref, o.Digest)
				}
			}
			if len(o.Refs) == 0 {
				dangling = append(dangling, o.Digest)
			}
		}
	}
	if indexOf(r.Refs, ref) < 0 {
		r.Refs = append(r.Refs, ref)
	}
	r.Ref = ref
	return dangling
}

// danglingRef is the Ref of a template that lost its last reference: the
// repository with the digest, or the digest.
func danglingRef(ref, digest string) string {
	if strings.HasPrefix(ref, "oci-layout:") || strings.HasPrefix(ref, "docker-archive:") {
		return digest
	}
	if i := strings.LastIndex(ref, "@"); i >= 0 {
		return ref[:i] + "@" + digest
	}
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		return ref[:i] + "@" + digest
	}
	return ref + "@" + digest
}

func (s *store) remove(key string, inUse func(string) bool) error {
	s.blobMu.Lock()
	defer s.blobMu.Unlock()

	s.mu.Lock()
	r, byRef, err := s.findLocked(key)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if byRef != "" && len(r.Refs) > 1 {
		// Remove only this reference. The image stays for the others.
		i := indexOf(r.Refs, byRef)
		r.Refs = append(r.Refs[:i:i], r.Refs[i+1:]...)
		if r.Ref == byRef {
			r.Ref = r.Refs[0]
		}
		err := s.saveLocked()
		s.mu.Unlock()
		return err
	}
	digest, ref := r.Digest, r.Ref
	s.mu.Unlock()

	_, kept, err := s.deleteUnused(context.Background(), []string{digest}, inUse, nil)
	if len(kept) > 0 {
		return fmt.Errorf("%w: %s (%s)", ErrInUse, ref, shortID(digest))
	}
	return err
}

func (s *store) gc(inUse func(string) bool) (int64, error) {
	s.blobMu.Lock()
	defer s.blobMu.Unlock()

	s.mu.Lock()
	var digests []string
	for d := range s.recs {
		digests = append(digests, d)
	}
	s.mu.Unlock()
	sort.Strings(digests)

	freed, _, err := s.deleteUnused(context.Background(), digests, inUse, nil)
	freed += s.removeUnreferencedBlobs()
	freed += s.removeStaleTrees(context.Background())
	return freed, err
}

func (s *store) pruneDangling(inUse func(string) bool) (int64, error) {
	s.mu.Lock()
	var dangling []string
	for d, r := range s.recs {
		if len(r.Refs) == 0 {
			dangling = append(dangling, d)
		}
	}
	s.mu.Unlock()
	sort.Strings(dangling)
	// inUse runs with no lock of the store, as in dropDangling.
	var unused []string
	for _, d := range dangling {
		if inUse == nil || !inUse(d) {
			unused = append(unused, d)
		}
	}
	if len(unused) == 0 {
		// The usual case: no lock, so that no pull waits.
		return 0, nil
	}

	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	// A pull can give a template a reference again before the lock.
	freed, _, err := s.deleteUnused(context.Background(), unused, inUse, func(r *record) bool { return len(r.Refs) > 0 })
	freed += s.removeUnreferencedBlobs()
	freed += s.removeStaleTrees(context.Background())
	return freed, err
}

// deleteUnused removes the templates with the given digests that have no
// lease of Acquire and that inUse does not report, as deleteLocked does
// with keep. It returns the digests that stay because of a lease or of
// inUse. s.blobMu must be held for writing.
//
// It claims each digest before it calls inUse, so that Acquire waits: a
// create that holds a lease until its sandbox records the digest then
// never loses its template. inUse runs with no lock of the store.
func (s *store) deleteUnused(ctx context.Context, digests []string, inUse func(string) bool, keep func(*record) bool) (int64, []string, error) {
	var claimed, kept []string
	ch := make(chan struct{})
	s.mu.Lock()
	for _, d := range digests {
		switch {
		case s.recs[d] == nil:
		case s.leases[d] > 0 || s.claims[d] != nil:
			kept = append(kept, d)
		default:
			s.claims[d] = ch
			claimed = append(claimed, d)
		}
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		for _, d := range claimed {
			delete(s.claims, d)
		}
		s.mu.Unlock()
		close(ch)
	}()
	var del []string
	for _, d := range claimed {
		if inUse != nil && inUse(d) {
			kept = append(kept, d)
		} else {
			del = append(del, d)
		}
	}
	freed, err := s.deleteLocked(ctx, del, keep)
	return freed, kept, err
}

// deleteLocked removes the records with the given digests, their root
// file systems, their base disks and the blobs that no other record uses.
// When keep is set, a record for which keep returns true stays. s.blobMu
// must be held for writing. It returns the freed bytes.
//
// A folder of a root file system stays while another record has it: the
// templates share the folders of their lower layers, and the folder of a
// base image can be the lowest one of an agent template.
//
// deleteLocked moves each folder to the trash before the record leaves
// index.json. After a crash between the two steps, load drops the record
// when it has no other artefact, and cleanStale removes the trash. In the
// other order, a crash leaves a root file system that no record names, and
// no clean-up removes it. The record leaves the map in the same lock as
// the move, so that Get never reports a removed template whose root file
// system is still at its path. The disks move to the trash in the same way
// (dropDiskLocked).
func (s *store) deleteLocked(ctx context.Context, digests []string, keep func(*record) bool) (int64, error) {
	s.mu.Lock()
	var gone []*record
	var trash []string
	for _, d := range digests {
		r := s.recs[d]
		if r == nil || (keep != nil && keep(r)) {
			continue
		}
		delete(s.recs, d)
		gone = append(gone, r)
	}
	if len(gone) == 0 {
		s.mu.Unlock()
		return 0, nil
	}
	usedTrees := s.usedTreesLocked()
	for _, r := range gone {
		// The path of the one folder comes from the digest, not from the
		// record, so that it goes also when the record does not show it.
		var trees []string
		if h, err := v1.NewHash(r.Digest); err == nil && validHash(h) {
			trees = append(trees, rootfsName+"/"+h.Hex)
		}
		for _, p := range r.Parts {
			trees = append(trees, p.Path)
		}
		// The topmost folder first: after a crash, a folder never misses
		// the folders below it.
		for _, p := range slices.Backward(trees) {
			if usedTrees[p] == 0 {
				if t := moveToTrash(filepath.Join(s.dir, p)); t != "" {
					trash = append(trash, t)
				}
			}
		}
	}
	var errs []error
	var disks []string
	usedDisks := s.usedDisksLocked()
	for _, r := range gone {
		// As for the folders: the name of the one disk comes from the
		// digest, and the layers disk goes before the base disk.
		var names []string
		if h, err := v1.NewHash(r.Digest); err == nil && validHash(h) {
			names = append(names, h.Hex+diskExt)
		}
		for _, p := range r.Disks {
			names = append(names, p.Name)
		}
		for _, name := range slices.Backward(names) {
			t, err := s.dropDiskLocked(name, usedDisks)
			if err != nil {
				errs = append(errs, err)
			} else if t != "" {
				disks = append(disks, t)
			}
		}
	}
	// The moves must be on the disk before the new index.
	syncDir(s.rootfsPath)
	syncDir(s.layersPath)
	syncDir(s.disksPath)
	used := s.usedBlobsLocked()
	err := s.saveLocked()
	s.mu.Unlock()

	var freed int64
	for _, dir := range trash {
		size, rerr := s.removeRootfs(ctx, dir)
		if rerr != nil {
			errs = append(errs, rerr)
		} else {
			freed += size
		}
	}
	for _, disk := range disks {
		size, rerr := removeDisk(disk)
		if rerr != nil {
			errs = append(errs, rerr)
		} else {
			freed += size
		}
	}
	for _, r := range gone {
		for _, b := range r.allBlobs() {
			if used[b] {
				continue
			}
			p, err := s.blobPathStr(b)
			if err != nil {
				continue
			}
			if fi, err := os.Lstat(p); err == nil {
				if err := os.Remove(p); err == nil {
					freed += fi.Size()
				}
			}
		}
	}
	if err != nil {
		// On a full disk, the index has room only after the removal.
		s.mu.Lock()
		err = s.saveLocked()
		s.mu.Unlock()
	}
	if err != nil {
		errs = append([]error{err}, errs...)
	}
	return freed, errors.Join(errs...)
}

// usedBlobsLocked returns the digests of all blobs that a record uses,
// also the image indexes of a kit and the base of a derived template, and
// of the blobs that holdBlobs keeps.
func (s *store) usedBlobsLocked() map[string]bool {
	used := map[string]bool{}
	for d := range s.holds {
		used[d] = true
	}
	for _, r := range s.recs {
		for _, b := range r.allBlobs() {
			used[b] = true
		}
	}
	return used
}

// moveToTrash gives a root file system a trash name in the same folder, so
// that removeStaleTrees removes it after a crash. It returns the folder to
// remove: the trash, or dir when the rename fails. It returns "" when dir
// is not a folder.
func moveToTrash(dir string) string {
	if !isDir(dir) {
		return ""
	}
	trash := dir + trashSuffix + randHex(4)
	if err := os.Rename(dir, trash); err != nil {
		return dir
	}
	return trash
}

// removeRootfs removes a root file system that moveToTrash moved. It
// returns the bytes that it used. An empty dir has nothing to remove.
func (s *store) removeRootfs(ctx context.Context, dir string) (int64, error) {
	if dir == "" || !isDir(dir) {
		return 0, nil
	}
	size := diskUsage(dir)
	if err := s.removeTree(ctx, dir); err != nil {
		return 0, fmt.Errorf("templates: remove %s: %w", dir, err)
	}
	return size, nil
}

// removeTree removes a folder. When the process cannot remove a file, it
// makes the folders writable and tries again, then it asks the Unpacker.
func (s *store) removeTree(ctx context.Context, dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	err := os.RemoveAll(dir)
	if err == nil {
		return nil
	}
	if tr, ok := s.u.(TreeRemover); ok {
		return tr.RemoveTree(ctx, dir)
	}
	return err
}

// removeUnreferencedBlobs removes blobs and temporary files that no record
// uses. s.blobMu must be held for writing.
func (s *store) removeUnreferencedBlobs() int64 {
	var freed int64
	for _, b := range s.unreferencedBlobs() {
		if os.Remove(b.path) == nil {
			freed += b.size
		}
	}
	return freed
}

// blobFile is a file in the folder of the blobs.
type blobFile struct {
	path string
	size int64
	mod  time.Time
}

// unreferencedBlobs returns the blobs and the temporary files that no record
// uses. While a pull runs, its blobs are in the list too.
func (s *store) unreferencedBlobs() []blobFile {
	s.mu.Lock()
	used := s.usedBlobsLocked()
	s.mu.Unlock()
	var out []blobFile
	algs, _ := os.ReadDir(filepath.Join(s.layoutPath, "blobs"))
	for _, alg := range algs {
		if !alg.IsDir() {
			continue
		}
		dir := filepath.Join(s.layoutPath, "blobs", alg.Name())
		files, _ := os.ReadDir(dir)
		// After the read of the folder: a commit counts its layer write
		// before it makes the temporary file.
		s.mu.Lock()
		writing := s.layerWrites > 0
		s.mu.Unlock()
		for _, f := range files {
			if used[alg.Name()+":"+f.Name()] || writing && strings.HasPrefix(f.Name(), layerTmpPrefix) {
				continue
			}
			p := filepath.Join(dir, f.Name())
			fi, err := os.Lstat(p)
			if err != nil || fi.IsDir() {
				continue
			}
			out = append(out, blobFile{path: p, size: fi.Size(), mod: fi.ModTime()})
		}
	}
	return out
}

// removeStaleTrees removes unfinished and removed root file systems, the
// folders of layers that no record has (removeStaleLayers), and stale base
// disks (removeStaleDisks). No pull may run.
func (s *store) removeStaleTrees(ctx context.Context) int64 {
	freed := s.removeStaleDisks() + s.removeStaleLayers(ctx)
	entries, _ := os.ReadDir(s.rootfsPath)
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, tmpSuffix) && !strings.Contains(n, trashSuffix) {
			continue
		}
		p := filepath.Join(s.rootfsPath, n)
		size := diskUsage(p)
		if s.removeTree(ctx, p) == nil {
			freed += size
		}
	}
	return freed
}

// cleanStale removes temporary files that an earlier process left.
func (s *store) cleanStale(ctx context.Context) {
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	s.removeStaleTrees(ctx)
	algs, _ := os.ReadDir(filepath.Join(s.layoutPath, "blobs"))
	for _, alg := range algs {
		dir := filepath.Join(s.layoutPath, "blobs", alg.Name())
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			if strings.Contains(f.Name(), tmpSuffix) {
				_ = os.Remove(filepath.Join(dir, f.Name()))
			}
		}
	}
}

func (s *store) usage() int64 {
	s.mu.Lock()
	var total int64
	// The templates share folders and disks, so each one counts one time.
	seen := map[string]bool{}
	add := func(p string, n int64) {
		if !seen[p] {
			seen[p] = true
			total += n
		}
	}
	for _, r := range s.recs {
		for _, p := range r.trees() {
			add(p.Path, p.Bytes)
		}
		for _, p := range r.disks() {
			add(disksName+"/"+p.Name, p.Bytes)
		}
	}
	s.mu.Unlock()
	_ = filepath.WalkDir(s.layoutPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func (s *store) blobPath(h v1.Hash) (string, error) {
	if !validHash(h) {
		return "", fmt.Errorf("invalid digest %q", h.String())
	}
	return filepath.Join(s.layoutPath, "blobs", h.Algorithm, h.Hex), nil
}

func (s *store) blobPathStr(d string) (string, error) {
	h, err := v1.NewHash(d)
	if err != nil {
		return "", err
	}
	return s.blobPath(h)
}

func (r *record) clone() *Template { return cloneTemplate(&r.Template) }

// cloneTemplate returns a deep copy of t.
func cloneTemplate(src *Template) *Template {
	t := *src
	t.Refs = slices.Clone(src.Refs)
	t.RootfsDirs = slices.Clone(src.RootfsDirs)
	t.SignedBy = slices.Clone(src.SignedBy)
	t.Config.Env = slices.Clone(src.Config.Env)
	t.Config.Entrypoint = slices.Clone(src.Config.Entrypoint)
	t.Config.Cmd = slices.Clone(src.Config.Cmd)
	t.Config.Labels = maps.Clone(src.Config.Labels)
	t.Kit = src.Kit.clone()
	return &t
}

// writeFileAtomic writes a file with a temporary file and a rename, so
// that a crash never leaves a partial file.
func writeFileAtomic(name string, data []byte, perm fs.FileMode) error {
	dir := filepath.Dir(name)
	f, err := os.CreateTemp(dir, "."+filepath.Base(name)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, name); err != nil {
		return err
	}
	syncDir(dir)
	return nil
}

// writeFileChanged is writeFileAtomic for a file that already has another
// content or does not exist.
func writeFileChanged(name string, data []byte, perm fs.FileMode) error {
	if old, err := os.ReadFile(name); err == nil && bytes.Equal(old, data) {
		return nil
	}
	return writeFileAtomic(name, data, perm)
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		d.Close()
	}
}

// diskUsage returns the bytes that the files under dir use. It counts each
// inode once and skips what it cannot read.
func diskUsage(dir string) int64 {
	var total int64
	seen := map[[2]uint64]bool{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		size, key, ok := fileUsage(fi)
		if ok {
			if seen[key] {
				return nil
			}
			seen[key] = true
		}
		total += size
		return nil
	})
	return total
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// parseDigest accepts "sha256:<hex>" or a bare 64-digit hex string.
func parseDigest(s string) (string, bool) {
	if isHex(s, 64) {
		return "sha256:" + s, true
	}
	if strings.Contains(s, "/") || strings.Contains(s, "@") {
		return "", false
	}
	h, err := v1.NewHash(s)
	if err != nil {
		return "", false
	}
	return h.String(), true
}

func validHash(h v1.Hash) bool {
	switch h.Algorithm {
	case "sha256":
		return isHex(h.Hex, 64)
	case "sha512":
		return isHex(h.Hex, 128)
	}
	return false
}

func shortID(digest string) string {
	if h, err := v1.NewHash(digest); err == nil && len(h.Hex) >= 12 {
		return h.Hex[:12]
	}
	return digest
}

// ctxReader stops reading when the context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
