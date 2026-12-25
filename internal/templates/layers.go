package templates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	v1 "github.com/google/go-containerregistry/pkg/v1"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
)

// Shared layers of the root file systems.
//
// With a StackUnpacker, a root file system is a list of folders, the lowest
// first. Each folder has what its layers change, and a backend shows all of
// them together with overlayfs. The templates with the same lower layers
// have the same lower folders. So a new agent template on a base image that
// the store has only unpacks the layer of the agent.
//
// The folder "layers" of the store holds these folders. The name of a
// folder is a hash of the digests of all the layers up to and with its own
// (layersID). The store checked the digest of each blob, so the name tells
// the content, and an image can never get the folder of other layers.
//
// The folder "rootfs/<digest hex>" of a template has all its layers. The
// store makes it when it cannot share the layers, or when a backend needs
// one folder. Such a folder of a base image also works as the lowest folder
// of other templates. An earlier version made only these folders, so its
// templates share their layers with the new ones, with no new download.
//
// The records tell which folders are in use (usedTreesLocked). A removal
// deletes only the folders that no other record has.
//
// The store writes a folder "<id>.tmp" and renames it when it is complete.
// "<id>.tmp-work" is for the mounts of the unpacker.

const (
	layersName = "layers"
	// layersLockPrefix makes the lock of a folder of layers (lockDigest)
	// different from the lock of a pull.
	layersLockPrefix = "layers "
	// workSuffix follows the name of a folder in the name of the folder
	// for the mounts of the unpacker.
	workSuffix = tmpSuffix + "-work"

	// singleLayers is the number of the lowest layers that have a folder
	// of their own. The layers above them share a folder in groups of
	// layerGroup, because overlayfs searches a file in each folder. So an
	// image with maxLayers layers has 54 folders.
	singleLayers = 24
	layerGroup   = 16
)

// rootPart is one folder of the root file system of a template.
type rootPart struct {
	// Path is the folder, relative to the folder of the store:
	// "layers/<id>", or "rootfs/<digest hex>" for the folder of a base
	// image with all its layers.
	Path string `json:"path"`
	// Layers are the digests of the layers of the folder, in order.
	Layers []string `json:"layers"`
	// Bytes is the disk space of the folder.
	Bytes int64 `json:"bytes"`
}

// layersID returns the name of the folder of layers above the layers below.
func layersID(below, layers []string) string {
	h := sha256.New()
	fmt.Fprintf(h, "sandpit layers 1\n%d\n", len(below))
	for _, d := range below {
		fmt.Fprintln(h, d)
	}
	for _, d := range layers {
		fmt.Fprintln(h, d)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// groupEnd returns the end of the group of layers that starts at the layer
// i of n. The groups depend only on the place of the layers, so that images
// with the same lower layers get the same folders.
func groupEnd(i, n int) int {
	if i < singleLayers {
		return min(i+1, n)
	}
	return min(i+layerGroup-(i-singleLayers)%layerGroup, n)
}

// planParts returns the folders for the layers of an image. A folder that
// the store has gets its size, and one that it does not have the size -1.
// The caller holds s.blobMu, so that no folder goes away.
//
// The lowest folder can be one that has all the layers of a base image. The
// plan starts with it when that saves more work than the folders of the
// single layers.
func (s *store) planParts(layers []string) []rootPart {
	sizes := map[string]int64{}
	var full rootPart
	s.mu.Lock()
	for _, r := range s.recs {
		for _, p := range r.trees() {
			sizes[p.Path] = p.Bytes
			if strings.HasPrefix(p.Path, rootfsName+"/") && len(p.Layers) > 0 && len(p.Layers) > len(full.Layers) &&
				len(p.Layers) <= len(layers) && slices.Equal(p.Layers, layers[:len(p.Layers)]) && isDir(filepath.Join(s.dir, p.Path)) {
				full = p
			}
		}
	}
	s.mu.Unlock()

	split := func(from int) (parts []rootPart, have int) {
		have = from
		for i := from; i < len(layers); {
			end := groupEnd(i, len(layers))
			p := rootPart{Path: layersName + "/" + layersID(layers[:i], layers[i:end]), Layers: slices.Clone(layers[i:end]), Bytes: -1}
			if dir := filepath.Join(s.dir, p.Path); isDir(dir) {
				if n, ok := sizes[p.Path]; ok {
					p.Bytes = n
				} else {
					p.Bytes = diskUsage(dir)
				}
				if have == i {
					have = end
				}
			}
			parts = append(parts, p)
			i = end
		}
		return parts, have
	}
	parts, have := split(0)
	if len(full.Layers) > have {
		above, _ := split(len(full.Layers))
		parts = append([]rootPart{full}, above...)
	}
	return parts
}

// samePaths reports whether two plans have the same folders, and the same
// folders are missing.
func samePaths(a, b []rootPart) bool {
	return slices.EqualFunc(a, b, func(x, y rootPart) bool { return x.Path == y.Path && (x.Bytes < 0) == (y.Bytes < 0) })
}

// lockParts returns the folders for the layers of an image (planParts), and
// locks the ones that are missing, so that only one pull unpacks a folder.
//
// Images with the same lower layers have the same folders in the same
// order, and lockParts locks them from the lowest to the topmost. While it
// waits, another pull can make a folder, and the plan can change. Then
// lockParts gives the locks back and starts again: it never waits for a
// lower folder while it holds the lock of a higher one.
func (s *store) lockParts(ctx context.Context, layers []string) ([]rootPart, func(), error) {
	for {
		plan := s.planParts(layers)
		var unlocks []func()
		unlock := func() {
			for _, u := range unlocks {
				u()
			}
		}
		for _, p := range plan {
			if p.Bytes >= 0 {
				continue
			}
			u, err := s.lockDigest(ctx, layersLockPrefix+p.Path)
			if err != nil {
				unlock()
				return nil, nil, err
			}
			unlocks = append(unlocks, u)
		}
		if samePaths(plan, s.planParts(layers)) {
			return plan, unlock, nil
		}
		unlock()
	}
}

// unpackParts makes the folders of the root file system of an image that
// the store does not have, and returns all the folders of the image. The
// error matches unpack.ErrNoStack when the store cannot make such folders;
// then the layers must go into one folder. The caller holds s.blobMu for
// reading until a record names the folders, so that no removal and no GC
// deletes them.
func (s *store) unpackParts(ctx context.Context, descs []v1.Descriptor, emit func(string)) ([]rootPart, error) {
	u, ok := s.u.(StackUnpacker)
	if !ok || len(descs) == 0 {
		return nil, unpack.ErrNoStack
	}
	layers := make([]string, len(descs))
	blobs := make([]string, len(descs))
	for i, d := range descs {
		p, err := s.blobPath(d.Digest)
		if err != nil {
			return nil, err
		}
		layers[i], blobs[i] = d.Digest.String(), p
	}
	parts, unlock, err := s.lockParts(ctx, layers)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// tmps are the unfinished folders and the folder for the mounts.
	var tmps []string
	defer func() {
		for _, dir := range tmps {
			_ = s.removeTree(context.WithoutCancel(ctx), dir)
		}
	}()
	mkdir := func(dir string) error {
		if _, err := os.Lstat(dir); err == nil {
			if err := s.removeTree(ctx, dir); err != nil {
				return fmt.Errorf("remove an unfinished folder: %w", err)
			}
		}
		if err := os.Mkdir(dir, 0o755); err != nil {
			return err
		}
		tmps = append(tmps, dir)
		// The umask of the daemon must not change the root folder.
		return os.Chmod(dir, 0o755)
	}
	if err := os.MkdirAll(s.layersPath, 0o700); err != nil {
		return nil, err
	}
	folders := make([]unpack.Folder, len(parts))
	work, missing, next := "", 0, 0
	for i, p := range parts {
		dir := filepath.Join(s.dir, p.Path)
		folders[i].Dir = dir
		if p.Bytes < 0 {
			folders[i].Dir = dir + tmpSuffix
			folders[i].Layers = blobs[next : next+len(p.Layers)]
			missing += len(p.Layers)
			if err := mkdir(folders[i].Dir); err != nil {
				return nil, err
			}
			if work == "" {
				work = dir + workSuffix
				if err := mkdir(work); err != nil {
					return nil, err
				}
			}
		}
		next += len(p.Layers)
	}
	switch missing {
	case 0:
		emit(fmt.Sprintf("the store has the %s unpacked", layerCount(len(layers))))
		return parts, nil
	case len(layers):
		emit("unpacking " + layerCount(missing))
	default:
		emit(fmt.Sprintf("unpacking %d of %s; the store has the others", missing, layerCount(len(layers))))
	}
	if err := u.UnpackStack(ctx, folders, work); err != nil {
		if errors.Is(err, unpack.ErrNoStack) {
			return nil, err
		}
		return nil, fmt.Errorf("unpack: %w", err)
	}
	// The lowest folder first: after a crash, a folder never misses the
	// folders below it.
	for i := range parts {
		if parts[i].Bytes >= 0 {
			continue
		}
		dir := filepath.Join(s.dir, parts[i].Path)
		if err := os.Rename(folders[i].Dir, dir); err != nil {
			return nil, err
		}
		parts[i].Bytes = diskUsage(dir)
	}
	syncDir(s.layersPath)
	return parts, nil
}

// makeRootfs makes the unpacked root file system of the image with digest h
// in r, unless the store has it. With one, it makes one folder. The caller
// holds the digest lock and s.blobMu for reading, and the blobs are in the
// store.
func (s *store) makeRootfs(ctx context.Context, r *record, h v1.Hash, descs []v1.Descriptor, one bool, emit func(string)) error {
	dir := filepath.Join(s.rootfsPath, h.Hex)
	if !isDir(dir) && !one {
		parts, err := s.unpackParts(ctx, descs, emit)
		if err == nil {
			s.setParts(r, parts)
			return nil
		}
		if !errors.Is(err, unpack.ErrNoStack) {
			return err
		}
		if _, ok := s.u.(StackUnpacker); ok && len(descs) > 0 {
			emit("the template does not share its layers with other templates: " + err.Error())
		}
	}
	if !isDir(dir) {
		if err := s.unpack(ctx, descs, dir, emit); err != nil {
			return err
		}
	}
	r.RootfsDir, r.RootfsBytes = dir, diskUsage(dir)
	r.sumSizes()
	return nil
}

// setParts sets the folders of the root file system of r.
func (s *store) setParts(r *record, parts []rootPart) {
	r.Parts, r.RootfsDirs = parts, nil
	for _, p := range parts {
		r.RootfsDirs = append(r.RootfsDirs, filepath.Join(s.dir, p.Path))
	}
	r.sumSizes()
}

// addRootfs gives r the layers and the root file system of o, which is a
// new record of the same image. r keeps the folders that o does not have: a
// running sandbox can use them.
func (r *record) addRootfs(o *record) {
	if len(o.Layers) > 0 {
		r.Layers = o.Layers
	}
	if o.RootfsDir != "" {
		r.RootfsDir, r.RootfsBytes = o.RootfsDir, o.RootfsBytes
	}
	if len(o.Parts) > 0 {
		r.Parts, r.RootfsDirs = o.Parts, o.RootfsDirs
	}
	r.sumSizes()
}

// sumSizes sets the size of the root file system from its folders.
func (r *record) sumSizes() {
	r.SizeBytes = 0
	for _, p := range r.trees() {
		r.SizeBytes += p.Bytes
	}
}

// trees returns all the folders of the unpacked root file system of r: the
// shared folders, and the one folder with all the layers.
func (r *record) trees() []rootPart {
	out := slices.Clone(r.Parts)
	if r.RootfsDir != "" {
		p := rootPart{Path: rootfsName + "/" + filepath.Base(r.RootfsDir), Layers: r.Layers, Bytes: r.RootfsBytes}
		if !slices.ContainsFunc(out, func(o rootPart) bool { return o.Path == p.Path }) {
			out = append(out, p)
		}
	}
	return out
}

// checkParts drops the folders of r when one of them does not exist, for
// example after a crash in a removal, or when its path is not a folder of
// the store.
func (s *store) checkParts(r *record) {
	parts := r.Parts
	r.Parts, r.RootfsDirs = nil, nil
	for _, p := range parts {
		dir, name, ok := strings.Cut(p.Path, "/")
		if !ok || dir != layersName && dir != rootfsName || !isTreeName(name) || !isDir(filepath.Join(s.dir, p.Path)) {
			return
		}
	}
	if len(parts) > 0 {
		s.setParts(r, parts)
	}
}

// isTreeName tells if name can be the name of a complete folder of a root
// file system: a hash as hex digits.
func isTreeName(name string) bool { return isHex(name, 64) || isHex(name, 128) }

// usedTreesLocked counts the records that have each folder of a root file
// system, by its path relative to the store. s.mu must be held.
func (s *store) usedTreesLocked() map[string]int {
	used := map[string]int{}
	for _, r := range s.recs {
		for _, p := range r.trees() {
			used[p.Path]++
		}
	}
	return used
}

// removeStaleLayers removes the folders of layers that no record has, and
// the unfinished and the removed ones. It keeps the entries that the store
// did not make. It returns the freed bytes. No pull may run.
func (s *store) removeStaleLayers(ctx context.Context) int64 {
	entries, err := os.ReadDir(s.layersPath)
	if err != nil {
		return 0
	}
	s.mu.Lock()
	used := s.usedTreesLocked()
	s.mu.Unlock()
	var freed int64
	for _, e := range entries {
		n := e.Name()
		id, rest, _ := strings.Cut(n, ".")
		switch {
		case !isTreeName(id):
			continue
		case rest == "":
			if n != id || used[layersName+"/"+id] > 0 {
				continue
			}
		case !strings.HasPrefix("."+rest, tmpSuffix) && !strings.HasPrefix("."+rest, trashSuffix):
			continue
		}
		p := filepath.Join(s.layersPath, n)
		if rest == "" {
			// A crash in the removal must not leave a folder with only
			// some of its files under the name of a complete one.
			p = moveToTrash(p)
		}
		size := diskUsage(p)
		if s.removeTree(ctx, p) == nil {
			freed += size
		}
	}
	return freed
}
