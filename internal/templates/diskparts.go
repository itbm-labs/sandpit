package templates

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	v1 "github.com/google/go-containerregistry/pkg/v1"
)

// Shared base disks.
//
// With a LayersDiskBuilder, a template can have two disks: a base disk with
// its lower layers, and a layers disk with only the changes of the others.
// The templates of one base image then share the base disk, and a new agent
// template only makes a small layers disk. A template never has more than
// two disks, because each one is a device of the virtual machine.
//
// planDisksLocked chooses where the layers split:
//
//   - A disk with all the layers exists: the template uses it.
//   - Another template has a disk with the lowest layers: that disk is the
//     base disk.
//   - Derive made the template from a base image: the layers of the base
//     image go on the base disk.
//   - Another template has the same lowest layers, but no disk of them.
//     Then the store makes that disk now, for this template and the next
//     ones.
//   - Else the template gets one disk with all its layers.
//
// The name of a disk with all the layers of a template is
// "<digest hex>.ext4", as in the earlier versions. The other names are the
// layersID of the layers, so that the name tells the content.
//
// The records tell which disks are in use, and diskHolds has the disks of
// the running builds, which no record has yet. A removal deletes only a disk
// that has neither (dropDiskLocked), in the lock of the records.

// minSharedBytes is the least size of the layer blobs that are worth a disk
// of their own when nothing else tells where the base image ends.
const minSharedBytes int64 = 64 << 20

// diskPart is one disk of a template.
type diskPart struct {
	// Name is the file name in the folder "disks".
	Name string `json:"name"`
	// Layers are the digests of the layers of the disk, in order.
	Layers []string `json:"layers"`
	// Bytes is the disk space of the file. It is -1 in a plan for a disk
	// that the store does not have.
	Bytes int64 `json:"bytes"`
}

// planDisksLocked returns the disks for the image with digest hex h and the
// layers descs. base is the number of the layers of its base image, or zero.
// With one, the plan has one disk with all the layers. s.mu must be held.
func (s *store) planDisksLocked(h string, descs []v1.Descriptor, base int, one bool) []diskPart {
	layers := descDigests(descs)
	complete := []diskPart{{Name: h + diskExt, Layers: layers, Bytes: -1}}
	if len(layers) == 0 {
		return complete
	}
	// best is the disk with the most of the lowest layers. common is the
	// largest number of the lowest layers that another template also has.
	var best diskPart
	common := 0
	for _, r := range s.recs {
		for _, p := range r.baseDisks() {
			if len(p.Layers) > len(best.Layers) && len(p.Layers) <= len(layers) &&
				slices.Equal(p.Layers, layers[:len(p.Layers)]) && isDiskFile(filepath.Join(s.disksPath, p.Name)) {
				best = p
			}
		}
		n := 0
		for n < len(layers) && n < len(r.Layers) && layers[n] == r.Layers[n] {
			n++
		}
		if n < len(layers) {
			common = max(common, n)
		}
	}
	if len(best.Layers) == len(layers) {
		return []diskPart{best}
	}
	if one {
		return complete
	}
	worth := func(n int) bool {
		var sum int64
		for _, d := range descs[:n] {
			sum += d.Size
		}
		return sum >= s.minShared
	}
	n := len(best.Layers)
	switch {
	case n > 0 && (n >= base && base > 0 || base <= 0 && worth(n)):
	case base > 0 && base < len(layers):
		n = base
	case common > 0 && worth(common):
		n = common
	default:
		return complete
	}
	if n != len(best.Layers) {
		best = diskPart{Name: layersID(nil, layers[:n]) + diskExt, Layers: layers[:n], Bytes: -1}
	}
	top := diskPart{Name: layersID(layers[:n], layers[n:]) + diskExt, Layers: layers[n:], Bytes: -1}
	if p := filepath.Join(s.disksPath, top.Name); isDiskFile(p) {
		top.Bytes = fileBytes(p)
	}
	return []diskPart{best, top}
}

// makeDisks makes the disks of the image with digest h that the store does
// not have, and returns all the disks of the image. base is the number of
// the layers of its base image, or zero. With one, or when b is no
// LayersDiskBuilder, it makes one disk with all the layers.
//
// The disks are in diskHolds. The caller gives them to unholdLocked after a
// record names them, or after an error. The blobs must stay while makeDisks
// runs: the caller holds s.blobMu for reading or a lease on the template.
func (s *store) makeDisks(ctx context.Context, h v1.Hash, descs []v1.Descriptor, base int, one bool, b DiskBuilder, emit func(string)) (parts []diskPart, err error) {
	layers, err := s.layerFiles(descs)
	if err != nil {
		return nil, fmt.Errorf("base disk: %w", err)
	}
	// The size of each disk fits all the layers: a layers disk also gets a
	// copy of each file of the base disk that its layers change.
	size, err := diskSize(layers)
	if err != nil {
		return nil, err
	}
	lb, ok := b.(LayersDiskBuilder)
	plan := func(one bool) []diskPart {
		s.mu.Lock()
		defer s.mu.Unlock()
		parts := s.planDisksLocked(h.Hex, descs, base, one)
		s.holdLocked(parts)
		return parts
	}
	unhold := func(parts []diskPart) {
		s.mu.Lock()
		trash := s.unholdLocked(parts)
		s.mu.Unlock()
		removeDisks(trash)
	}
	parts = plan(one || !ok)
	if len(parts) == 2 {
		again, err := s.makeLayersDisks(ctx, parts, layers, size, lb, b, emit)
		if err == nil {
			return parts, nil
		}
		unhold(parts)
		if !again || ctx.Err() != nil {
			return nil, err
		}
		// One disk with all the layers needs less of the guest. When the
		// problem is a layer, its build gives the same error.
		emit("the template does not share its base disk with other templates: " + err.Error())
		parts = plan(true)
	}
	p := &parts[0]
	if p.Bytes >= 0 {
		emit(fmt.Sprintf("the store has a base disk with the %s", layerCount(len(layers))))
		return parts, nil
	}
	err = s.buildDisk(ctx, p, size, emit, "the base disk", func(dst string) error { return b.BuildDisk(ctx, layers, dst) })
	if err != nil {
		unhold(parts)
		return nil, err
	}
	return parts, nil
}

// makeLayersDisks makes the base disk and the layers disk of a plan with
// two disks, when the store does not have them. After an error, again tells
// that one disk with all the layers can still work: the build of the layers
// disk failed.
func (s *store) makeLayersDisks(ctx context.Context, parts []diskPart, layers []Layer, size int64, lb LayersDiskBuilder, b DiskBuilder, emit func(string)) (again bool, err error) {
	base, top := &parts[0], &parts[1]
	n := len(base.Layers)
	if base.Bytes >= 0 {
		emit(fmt.Sprintf("the store has a base disk with %d of %s", n, layerCount(len(layers))))
	} else if err := s.buildDisk(ctx, base, size, emit, "the base disk", func(dst string) error { return b.BuildDisk(ctx, layers[:n], dst) }); err != nil {
		return false, err
	}
	if top.Bytes >= 0 {
		return false, nil
	}
	return true, s.buildDisk(ctx, top, size, emit, "the layers disk", func(dst string) error {
		return lb.BuildLayersDisk(ctx, filepath.Join(s.disksPath, base.Name), layers[n:], dst)
	})
}

// holdLocked keeps the disks of parts until unholdLocked. s.mu must be held.
func (s *store) holdLocked(parts []diskPart) {
	for _, p := range parts {
		s.diskHolds[p.Name]++
	}
}

// unholdLocked ends the hold of holdLocked, and moves the disks that nothing
// uses then to the trash. It returns the files to remove. s.mu must be held.
func (s *store) unholdLocked(parts []diskPart) []string {
	for _, p := range parts {
		if s.diskHolds[p.Name]--; s.diskHolds[p.Name] <= 0 {
			delete(s.diskHolds, p.Name)
		}
	}
	used := s.usedDisksLocked()
	var trash []string
	for _, p := range parts {
		// A disk that stays after an error goes at the next clean-up.
		if t, _ := s.dropDiskLocked(p.Name, used); t != "" {
			trash = append(trash, t)
		}
	}
	return trash
}

// usedDisksLocked counts the records that have each disk, by its name. s.mu
// must be held.
func (s *store) usedDisksLocked() map[string]int {
	used := map[string]int{}
	for _, r := range s.recs {
		for _, p := range r.disks() {
			used[p.Name]++
		}
	}
	return used
}

// dropDiskLocked moves the disk name to the trash when no record (used, from
// usedDisksLocked) and no build has it. It returns the file to remove, or ""
// when the disk stays. s.mu must be held: a build that starts after the move
// does not find the disk, so it never uses a disk that goes away.
func (s *store) dropDiskLocked(name string, used map[string]int) (string, error) {
	p := filepath.Join(s.disksPath, name)
	if used[name] > 0 || s.diskHolds[name] > 0 || !isDiskFile(p) {
		return "", nil
	}
	trash := p + trashSuffix + randHex(4)
	if err := os.Rename(p, trash); err != nil {
		return "", fmt.Errorf("templates: remove the base disk: %w", err)
	}
	return trash, nil
}

// removeDisks removes the files of dropDiskLocked and returns the freed
// bytes. A file that stays goes at the next clean-up (removeStaleDisks).
func removeDisks(files []string) (freed int64) {
	for _, p := range files {
		if n, err := removeDisk(p); err == nil {
			freed += n
		}
	}
	return freed
}

// disks returns all the disks of r: the one with all its layers, and the
// base disk and the layers disk.
func (r *record) disks() []diskPart {
	out := slices.Clone(r.Disks)
	if r.oneDisk != nil {
		p := *r.oneDisk
		p.Layers = r.Layers
		out = append(out, p)
	}
	return out
}

// baseDisks returns the disks of r that can be the base disk of another
// template: all but the layers disk.
func (r *record) baseDisks() []diskPart {
	disks := r.disks()
	if len(r.Disks) == 2 {
		disks = slices.Delete(disks, 1, 2)
	}
	return disks
}

// setDisks adds the disks of makeDisks to r. r keeps the disks that it has:
// a running sandbox can use them.
func (s *store) setDisks(r *record, parts []diskPart) {
	h, _ := v1.NewHash(r.Digest)
	// A file can be gone, and then the new disks replace it.
	if !s.haveDisks(r.Disks) {
		r.Disks = nil
	}
	if r.oneDisk != nil && !s.haveDisks([]diskPart{*r.oneDisk}) {
		r.oneDisk = nil
	}
	switch {
	case len(parts) == 1 && parts[0].Name == h.Hex+diskExt:
		r.oneDisk = &parts[0]
	case len(parts) > 0:
		r.Disks = parts
	}
	s.showDisks(r)
}

// haveDisks reports whether the files of parts exist.
func (s *store) haveDisks(parts []diskPart) bool {
	for _, p := range parts {
		if !isDiskFile(filepath.Join(s.disksPath, p.Name)) {
			return false
		}
	}
	return true
}

// showDisks sets the disks of the template of r. One disk with all the
// layers comes before two disks, because it needs less devices.
func (s *store) showDisks(r *record) {
	r.BaseDisk, r.LayersDisk, r.BaseDiskBytes = "", "", 0
	disks := r.disks()
	for _, p := range disks {
		r.BaseDiskBytes += p.Bytes
	}
	switch {
	case r.oneDisk != nil:
		r.BaseDisk = filepath.Join(s.disksPath, r.oneDisk.Name)
	case len(disks) > 0:
		r.BaseDisk = filepath.Join(s.disksPath, disks[0].Name)
		if len(disks) > 1 {
			r.LayersDisk = filepath.Join(s.disksPath, disks[1].Name)
		}
	}
}

// loadDisks sets the disks of r from the files that exist, with their sizes.
// It drops the base disk and the layers disk when one of them does not
// exist, for example after a crash in a removal, or when the record does not
// give valid names.
func (s *store) loadDisks(r *record, h v1.Hash) {
	r.oneDisk = nil
	if p := s.diskPath(h.Hex); isDiskFile(p) {
		r.oneDisk = &diskPart{Name: filepath.Base(p), Bytes: fileBytes(p)}
	}
	ok := len(r.Disks) <= 2 && !slices.ContainsFunc(r.Disks, func(p diskPart) bool {
		_, kind := parseDiskName(p.Name)
		return kind != diskFinal || len(p.Layers) == 0
	})
	if !ok || !s.haveDisks(r.Disks) {
		r.Disks = nil
	}
	for i := range r.Disks {
		r.Disks[i].Bytes = fileBytes(filepath.Join(s.disksPath, r.Disks[i].Name))
	}
	s.showDisks(r)
}
