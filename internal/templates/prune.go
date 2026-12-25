package templates

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// A pull that stops leaves the blobs that it has in full, so that the next
// try goes on from there. No template uses them. sweep removes them after
// leftoverAge, and Prune removes them at once.

// leftoverAge is the time that the blobs of a pull that stopped stay for the
// next try.
const leftoverAge = time.Hour

// pruneWait is the time that Prune waits for a pull that runs.
const pruneWait = 10 * time.Second

// ErrBusy is returned by Prune when a pull or a save writes to the store.
var ErrBusy = errors.New("the template store is busy")

// PruneOptions are the options of Prune.
type PruneOptions struct {
	// InUse tells if a sandbox uses a digest. Nil means that no sandbox uses
	// a template. It must not call the Store.
	InUse func(digest string) bool
	// All also selects the templates that have a reference. Without it,
	// Prune removes only the templates that lost their last reference, as
	// PruneDangling. Prune never selects a kit that has a reference.
	All bool
	// DryRun removes nothing.
	DryRun bool
}

// PruneResult is the result of Prune.
type PruneResult struct {
	// Templates are the removed templates, sorted by reference.
	Templates []*Template
	// LeftoverBytes is the disk space of the files that no template used, for
	// example of a pull that stopped. FreedBytes includes it.
	LeftoverBytes int64
	FreedBytes    int64
}

// Prune removes the templates that no sandbox uses, and the files that no
// template uses. While a pull writes to the store, Prune waits a short time
// and then returns ErrBusy, because the files can be of the pull.
func (s *Store) Prune(ctx context.Context, o PruneOptions) (*PruneResult, error) {
	return s.impl.prune(ctx, o)
}

// LeftoverBytes returns the size of the blobs that no template uses. ok is
// false while a pull runs, because the blobs can be of the pull.
func (s *Store) LeftoverBytes() (n int64, ok bool) {
	s.impl.leftoverMu.Lock()
	defer s.impl.leftoverMu.Unlock()
	if !s.impl.blobMu.TryLock() {
		return 0, false
	}
	defer s.impl.blobMu.Unlock()
	for _, b := range s.impl.unreferencedBlobs() {
		n += b.size
	}
	return n, true
}

// RemoveOrphans removes the root file systems that no template names. They
// stay when the index of the store goes away and the files do not, for
// example because the user removed the data folder with rm, which cannot
// remove the files of subordinate IDs. It keeps a root file system whose
// digest inUse reports, because a sandbox can run from it. It returns the
// bytes that it removed. inUse must not call the Store.
func (s *Store) RemoveOrphans(ctx context.Context, inUse func(digest string) bool) (int64, error) {
	if err := s.impl.lockBlobs(ctx); err != nil {
		return 0, err
	}
	defer s.impl.blobMu.Unlock()
	return s.impl.removeOrphanTrees(ctx, inUse), nil
}

// prunable tells if Prune selects r.
func prunable(r *record, all bool) bool {
	if len(r.Refs) == 0 || composedOnly(r) {
		return true
	}
	return all && !r.IsKit()
}

func (s *store) prune(ctx context.Context, o PruneOptions) (*PruneResult, error) {
	if err := s.lockBlobs(ctx); err != nil {
		return nil, err
	}
	defer s.blobMu.Unlock()
	if o.DryRun {
		return s.pruneDryRun(o), nil
	}
	list := s.unusedTemplates(o)
	digests := make([]string, len(list))
	for i, t := range list {
		digests[i] = t.Digest
	}
	freed, _, err := s.deleteUnused(ctx, digests, o.InUse, func(r *record) bool { return !prunable(r, o.All) })
	res := &PruneResult{FreedBytes: freed}
	s.mu.Lock()
	for _, t := range list {
		if s.recs[t.Digest] == nil {
			res.Templates = append(res.Templates, t)
		}
	}
	s.mu.Unlock()
	res.LeftoverBytes = s.removeUnreferencedBlobs() + s.removeStaleTrees(ctx) + s.removeOrphanTrees(ctx, o.InUse)
	res.FreedBytes += res.LeftoverBytes
	return res, err
}

// pruneDryRun tells what prune removes. s.blobMu must be held for writing.
func (s *store) pruneDryRun(o PruneOptions) *PruneResult {
	res := &PruneResult{}
	for _, b := range s.unreferencedBlobs() {
		res.LeftoverBytes += b.size
	}
	for _, p := range s.orphanTrees(o.InUse) {
		res.LeftoverBytes += diskUsage(p)
	}
	res.FreedBytes = res.LeftoverBytes
	res.Templates = s.unusedTemplates(o)

	// The folders, the disks and the blobs that only the removed templates
	// use. Each one counts one time.
	gone := map[string]bool{}
	for _, t := range res.Templates {
		gone[t.Digest] = true
	}
	var blobs []string
	s.mu.Lock()
	stay := map[string]bool{}
	files := map[string]int64{}
	for d, r := range s.recs {
		if gone[d] {
			blobs = append(blobs, r.allBlobs()...)
		} else {
			for _, b := range r.allBlobs() {
				stay[b] = true
			}
		}
		for _, p := range r.trees() {
			files[p.Path] = p.Bytes
			stay[p.Path] = stay[p.Path] || !gone[d]
		}
		for _, p := range r.disks() {
			name := disksName + "/" + p.Name
			files[name] = p.Bytes
			stay[name] = stay[name] || !gone[d] || s.diskHolds[p.Name] > 0
		}
	}
	s.mu.Unlock()
	for name, n := range files {
		if !stay[name] {
			res.FreedBytes += n
		}
	}
	slices.Sort(blobs)
	for _, b := range slices.Compact(blobs) {
		if stay[b] {
			continue
		}
		p, err := s.blobPathStr(b)
		if err != nil {
			continue
		}
		if fi, err := os.Lstat(p); err == nil {
			res.FreedBytes += fi.Size()
		}
	}
	return res
}

// unusedTemplates returns the templates that o selects, that no sandbox uses
// and that nobody holds.
func (s *store) unusedTemplates(o PruneOptions) []*Template {
	var list []*Template
	s.mu.Lock()
	for d, r := range s.recs {
		if prunable(r, o.All) && s.leases[d] == 0 {
			list = append(list, r.clone())
		}
	}
	s.mu.Unlock()
	// InUse runs with no lock of the store, as in pruneDangling.
	list = slices.DeleteFunc(list, func(t *Template) bool { return o.InUse != nil && o.InUse(t.Digest) })
	sort.Slice(list, func(i, j int) bool {
		if list[i].Ref != list[j].Ref {
			return list[i].Ref < list[j].Ref
		}
		return list[i].Digest < list[j].Digest
	})
	return list
}

// orphanTrees returns the folders of the root file systems that no template
// names and whose digest inUse does not report. s.blobMu must be held for
// writing: a pull unpacks the files before it records the template.
func (s *store) orphanTrees(inUse func(string) bool) []string {
	entries, _ := os.ReadDir(s.rootfsPath)
	// The folder of a base image can be the lowest one of an agent template,
	// also when the template of the base image is gone.
	s.mu.Lock()
	trees := s.usedTreesLocked()
	s.mu.Unlock()
	var out []string
	for _, e := range entries {
		h := v1.Hash{Algorithm: "sha256", Hex: e.Name()}
		if len(h.Hex) == 128 {
			h.Algorithm = "sha512"
		}
		if !e.IsDir() || !validHash(h) {
			continue
		}
		s.mu.Lock()
		known := s.recs[h.String()] != nil || s.leases[h.String()] > 0 || trees[rootfsName+"/"+e.Name()] > 0
		s.mu.Unlock()
		if known || inUse != nil && inUse(h.String()) {
			continue
		}
		out = append(out, filepath.Join(s.rootfsPath, e.Name()))
	}
	return out
}

// removeOrphanTrees removes orphanTrees and returns the bytes that they
// used. A folder first gets a name that cleanStale removes, so that a
// remove that stops does not leave a part of a root file system with the
// name of a full one.
func (s *store) removeOrphanTrees(ctx context.Context, inUse func(string) bool) int64 {
	var freed int64
	for _, p := range s.orphanTrees(inUse) {
		if n, err := s.removeRootfs(ctx, moveToTrash(p)); err == nil {
			freed += n
		}
	}
	return freed
}

// lockBlobs locks blobMu for writing. A Lock that waits would stop all new
// pulls until the pull that runs ends, so lockBlobs tries again and again.
func (s *store) lockBlobs(ctx context.Context) error {
	limit := time.NewTimer(pruneWait)
	defer limit.Stop()
	for !s.blobMu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-limit.C:
			return ErrBusy
		case <-time.After(50 * time.Millisecond):
		}
	}
	return nil
}

// sweep removes the blobs that no template uses and that are older than
// leftoverAge. It runs when the store opens and after a pull that stopped,
// and plans the next run for the blobs that stay.
func (s *store) sweep() {
	s.leftoverMu.Lock()
	defer s.leftoverMu.Unlock()
	wait := time.Duration(0)
	if s.blobMu.TryLock() {
		now := time.Now()
		for _, b := range s.unreferencedBlobs() {
			// A clock that went back must not keep a blob. But the clock of
			// Windows moves in steps of 16 ms, so the time of a new file can
			// be a little later than now.
			if left := leftoverAge - now.Sub(b.mod); left > 0 && left <= leftoverAge+time.Second {
				wait = max(wait, left)
				continue
			}
			_ = os.Remove(b.path)
		}
		s.blobMu.Unlock()
	} else {
		// A pull runs. Its own blobs are not old enough before this time.
		wait = leftoverAge
	}
	if wait == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sweeper != nil {
		s.sweeper.Stop()
	}
	s.sweeper = time.AfterFunc(wait+time.Second, s.sweep)
}
