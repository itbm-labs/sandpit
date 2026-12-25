//go:build linux || darwin || windows

package microvm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/diskcopy"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Snapshots of the disk of a sandbox.
//
// All the disk state is in one file, disk.img. A snapshot folder has a copy
// of this file with the same name. The host never reads the file system in
// it: ExportSnapshot uses an export VM (export.go).

var _ backend.Snapshotter = (*driver)(nil)

// checkSnapshotDir checks the path of a snapshot folder.
func checkSnapshotDir(dir string) error {
	if !isAbsClean(dir) || filepath.Dir(dir) == dir {
		return fmt.Errorf("bad folder %q", dir)
	}
	return nil
}

// SnapshotDisk copies the disk image of the sandbox id to the new folder
// dir. It holds the lock of a stopped sandbox during the copy. The copy of
// a running sandbox holds no lock, so that a stop does not wait for it.
func (d *driver) SnapshotDisk(ctx context.Context, id, dir string, o backend.SnapshotOptions) (backend.SnapshotStats, error) {
	if _, _, err := d.dirs(id); err != nil {
		return backend.SnapshotStats{}, err
	}
	if o.Pause == nil {
		unlock := d.lock(id)
		defer unlock()
		if st, _ := d.status(id); st.State == backend.StateRunning {
			return backend.SnapshotStats{}, fmt.Errorf("sandbox %s is running", id)
		}
	}
	src, err := d.DiskFile(id)
	if err != nil {
		return backend.SnapshotStats{}, err
	}
	return copyDisk(ctx, src, dir, o)
}

// CopySnapshot copies the snapshot folder src to the new folder dst.
func (d *driver) CopySnapshot(ctx context.Context, src, dst string, o backend.SnapshotOptions) (backend.SnapshotStats, error) {
	if err := checkSnapshotDir(src); err != nil {
		return backend.SnapshotStats{}, err
	}
	return copyDisk(ctx, filepath.Join(src, diskFile), dst, o)
}

func copyDisk(ctx context.Context, src, dir string, o backend.SnapshotOptions) (backend.SnapshotStats, error) {
	if err := checkSnapshotDir(dir); err != nil {
		return backend.SnapshotStats{}, err
	}
	if _, err := os.Lstat(src); errors.Is(err, fs.ErrNotExist) {
		return backend.SnapshotStats{}, errors.New("the sandbox has no disk")
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return backend.SnapshotStats{}, err
	}
	res, err := diskcopy.CopyImage(ctx, src, filepath.Join(dir, diskFile), diskcopy.Options{Pause: o.Pause, Progress: o.Progress})
	return backend.SnapshotStats{Bytes: res.Bytes, Cloned: res.Cloned, Paused: res.Paused}, err
}

// PlaceSnapshot moves the disk image from the snapshot folder dir to the
// stopped sandbox id. See diskcopy.Place. A root reset that waits for the
// next start was for the old disk image, so its marker goes.
func (d *driver) PlaceSnapshot(_ context.Context, id, dir, old string) error {
	data, _, err := d.dirs(id)
	if err != nil {
		return err
	}
	if err := checkSnapshotDir(dir); err != nil {
		return err
	}
	unlock := d.lock(id)
	defer unlock()
	if st, _ := d.status(id); st.State == backend.StateRunning {
		return fmt.Errorf("sandbox %s is running", id)
	}
	if err := ensureDir(data, 0o700); err != nil {
		return err
	}
	if err := diskcopy.Place(data, dir, old, []string{diskFile}); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(data, resetRootFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// RemoveSnapshot removes a snapshot folder.
func (d *driver) RemoveSnapshot(_ context.Context, dir string) error {
	if err := checkSnapshotDir(dir); err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

// SnapshotUsage returns the bytes that the disk images under dir use on the
// disk.
func (d *driver) SnapshotUsage(ctx context.Context, dir string) (int64, error) {
	if err := checkSnapshotDir(dir); err != nil {
		return 0, err
	}
	var n int64
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		b, err := allocatedBytes(p, fi)
		n += b
		return errors.Join(err, ctx.Err())
	})
	if errors.Is(err, fs.ErrNotExist) {
		return n, nil
	}
	return n, err
}

// ExportSnapshot writes the upper layer of the root file system of the
// snapshot folder dir as one OCI layer, with an export VM. With no dir, it
// reads the disk of the stopped sandbox id. The export VM cannot read the
// review overlay.
func (d *driver) ExportSnapshot(ctx context.Context, id, dir string, part backend.SnapshotPart, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	if part != backend.SnapshotRoot {
		return backend.ExportStats{}, backend.ErrNoSnapshotPart
	}
	if dir == "" {
		return d.ExportChanges(ctx, id, o, w)
	}
	if err := checkSnapshotDir(dir); err != nil {
		return backend.ExportStats{}, err
	}
	exclude, err := guestproto.CleanLayerExclude(o.Exclude)
	if err != nil {
		return backend.ExportStats{}, fmt.Errorf("the exclusions of the export: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	return d.runExportVM(ctx, filepath.Join(dir, diskFile), exclude, o, w)
}
