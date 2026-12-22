package agent

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"golang.org/x/sys/unix"
)

// The export VM.
//
// The daemon boots an export VM with a guestproto.BootConfig of mode
// guestproto.BootModeExport. The VM has one disk, the read-write disk of a
// stopped sandbox, and no shares and no network card. The VMM attaches the
// disk read-write, so that ext4 can replay its journal, but stage 0 mounts
// it read-only. sandpit-init then serves only guestproto.OpLayerExport
// (layerexport.go).
//
// Stage 0 of an export VM:
//
//  1. Mount /proc, /sys and /dev in the boot share, and find the disk by
//     its serial, as for a sandbox.
//  2. Mount a staging tmpfs on /mnt.
//  3. Mount the ext4 file system of the disk read-only on /mnt/source,
//     with nosuid, nodev and noexec. The root folder does not change.
//
// The upper layer of the root overlay of the sandbox is the folder upper
// of the disk. A disk that is still all zero has no file system: the
// sandbox never started. Stage 0 then mounts nothing on /mnt/source, and
// the layer has no entries. A disk with other data is an error: stage 0
// never reads data that is not an ext4 file system.

const (
	// exportSourceName is the folder in the staging tmpfs on which stage 0
	// mounts the disk.
	exportSourceName = "source"
	// exportUpperName is the upper layer of the root overlay on the
	// read-write disk (see stageSandbox).
	exportUpperName = "upper"
)

// exportTarget is the disk of an export VM. With an export target,
// sandpit-init reads no config, runs no boot steps and serves only hello,
// health, shutdown and guestproto.OpLayerExport.
type exportTarget struct {
	// dir is the root folder of the read-only file system of the disk.
	dir string

	mu   sync.Mutex
	busy bool
}

// begin marks the start of an export. It returns false when an export
// already runs: an export VM writes one layer at a time.
func (t *exportTarget) begin() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.busy {
		return false
	}
	t.busy = true
	return true
}

// end marks the end of an export.
func (t *exportTarget) end() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.busy = false
}

// upper returns the path of the upper layer on the disk. It returns an
// empty path when the disk has no upper layer: the sandbox then made no
// changes. The upper layer must be a folder, not a link.
func (t *exportTarget) upper() (string, error) {
	p := filepath.Join(t.dir, exportUpperName)
	fi, err := os.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("the upper layer of the disk: %w", err)
	case !fi.IsDir():
		return "", errors.New("the upper layer of the disk is not a folder")
	}
	return p, nil
}

// stageExport is stage 0 of an export VM. disk is the device name of the
// read-write disk of the sandbox. See the comment at the top of this file.
func (s *vmBoot) stageExport(disk string) (*exportTarget, error) {
	dev := s.devPath(disk)
	st, err := probeDisk(dev)
	if err != nil {
		return nil, err
	}
	if st == diskOther {
		// Never mount data that is not ext4: the disk can be damaged.
		return nil, errors.New("the read-write disk has data but no ext4 file system")
	}
	stage := s.bootPath(stageDir)
	if err := s.mnt("tmpfs", stage, "tmpfs", unix.MS_NOSUID|unix.MS_NODEV, "mode=0700"); err != nil {
		return nil, err
	}
	source := filepath.Join(stage, exportSourceName)
	if err := os.Mkdir(source, 0o700); err != nil {
		return nil, err
	}
	if st == diskEmpty {
		s.log.printf("stage 0: the read-write disk is empty; the layer has no changes")
		return &exportTarget{dir: source}, nil
	}
	if err := s.mnt(dev, source, "ext4", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return nil, err
	}
	s.log.printf("stage 0: mounted the read-write disk read-only")
	return &exportTarget{dir: source}, nil
}
