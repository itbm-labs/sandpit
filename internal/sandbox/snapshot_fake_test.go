package sandbox

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/diskcopy"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/paths"
)

// fakeDisk is the folder of the disk of a sandbox of a snapDriver, in the
// data folder of the sandbox and in a snapshot folder.
const fakeDisk = "upper"

// snapDriver is the fake driver with backend.Snapshotter. The disk of a
// sandbox is the folder fakeDisk in its data folder.
type snapDriver struct {
	*fakeDriver
	paths paths.Paths

	smu sync.Mutex
	// copyErr is the error of each copy of a disk. copyHook, when it is not
	// nil, runs in each copy before the pause.
	copyErr  error
	copyHook func(ctx context.Context) error
	// placeErrs is the number of PlaceSnapshot calls that fail after half
	// of the work.
	placeErrs int
	// removeHook, when it is not nil, runs before each remove of a folder.
	removeHook func(dir string)
	// noReview makes ExportSnapshot of the review layer fail, as on the
	// microVM backends.
	noReview bool
	copies   int
	layers   int
}

var _ backend.Snapshotter = (*snapDriver)(nil)

// withSnapshots gives the manager the fake driver with backend.Snapshotter.
func withSnapshots(te *testEnv, o *Options) {
	te.snap = &snapDriver{fakeDriver: te.drv, paths: te.paths}
	o.Drivers = map[string]backend.Driver{"gvisor": te.snap}
}

func (d *snapDriver) disk(id string) string {
	return filepath.Join(d.paths.SandboxDataDir(id), fakeDisk)
}

func (d *snapDriver) set(f func()) {
	d.smu.Lock()
	defer d.smu.Unlock()
	f()
}

func (d *snapDriver) SnapshotDisk(ctx context.Context, id, dir string, o backend.SnapshotOptions) (backend.SnapshotStats, error) {
	d.smu.Lock()
	hook, err := d.copyHook, d.copyErr
	d.copies++
	if o.LayersOnly {
		d.layers++
	}
	d.smu.Unlock()
	if st, _ := d.Status(ctx, id); (st.State == backend.StateRunning) != (o.Pause != nil) {
		return backend.SnapshotStats{}, fmt.Errorf("the sandbox is %s, and the copy has a pause: %v", st.State, o.Pause != nil)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return backend.SnapshotStats{}, err
	}
	// A part of the copy, for the tests of an error.
	if err := os.MkdirAll(filepath.Join(dir, fakeDisk), 0o755); err != nil {
		return backend.SnapshotStats{}, err
	}
	if hook != nil {
		if err := hook(ctx); err != nil {
			return backend.SnapshotStats{}, err
		}
	}
	if err != nil {
		return backend.SnapshotStats{}, err
	}
	if o.Pause != nil {
		resume, err := o.Pause(ctx)
		if err != nil {
			return backend.SnapshotStats{}, err
		}
		defer resume()
	}
	n, err := copyFakeTree(d.disk(id), filepath.Join(dir, fakeDisk))
	if o.Progress != nil {
		o.Progress(n)
	}
	return backend.SnapshotStats{Bytes: n}, err
}

func (d *snapDriver) CopySnapshot(ctx context.Context, src, dst string, _ backend.SnapshotOptions) (backend.SnapshotStats, error) {
	d.smu.Lock()
	hook, err := d.copyHook, d.copyErr
	d.smu.Unlock()
	if err := os.Mkdir(dst, 0o700); err != nil {
		return backend.SnapshotStats{}, err
	}
	if hook != nil {
		if err := hook(ctx); err != nil {
			return backend.SnapshotStats{}, err
		}
	}
	if err != nil {
		return backend.SnapshotStats{}, err
	}
	n, err := copyFakeTree(filepath.Join(src, fakeDisk), filepath.Join(dst, fakeDisk))
	return backend.SnapshotStats{Bytes: n}, err
}

func (d *snapDriver) PlaceSnapshot(ctx context.Context, id, dir, old string) error {
	if st, _ := d.Status(ctx, id); st.State == backend.StateRunning {
		return errors.New("the sandbox runs")
	}
	if old == "" {
		if _, err := os.Lstat(d.disk(id)); err == nil {
			return errors.New("the sandbox has a disk")
		}
	}
	d.smu.Lock()
	half := d.placeErrs > 0
	if half {
		d.placeErrs--
	}
	d.smu.Unlock()
	if half {
		if old != "" {
			if err := os.MkdirAll(old, 0o700); err != nil {
				return err
			}
			if err := os.Rename(d.disk(id), filepath.Join(old, fakeDisk)); err != nil {
				return err
			}
		}
		return errors.New("the disk went away\x1b[2J")
	}
	return diskcopy.Place(d.paths.SandboxDataDir(id), dir, old, []string{fakeDisk})
}

func (d *snapDriver) RemoveSnapshot(_ context.Context, dir string) error {
	// The tests must never remove a folder outside the data folder.
	if rel, err := filepath.Rel(d.paths.CheckpointsDir(), dir); err != nil || !filepath.IsLocal(rel) || rel == "." {
		return fmt.Errorf("%s is not a checkpoint folder", dir)
	}
	d.smu.Lock()
	hook := d.removeHook
	d.smu.Unlock()
	if hook != nil {
		hook(dir)
	}
	return os.RemoveAll(dir)
}

func (d *snapDriver) SnapshotUsage(_ context.Context, dir string) (int64, error) {
	var n int64
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		fi, err := e.Info()
		if err == nil {
			n += fi.Size()
		}
		return err
	})
	return n, err
}

func (d *snapDriver) ExportSnapshot(ctx context.Context, id, dir string, part backend.SnapshotPart, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	if part != backend.SnapshotRoot {
		d.smu.Lock()
		no := d.noReview
		d.smu.Unlock()
		if no || part != backend.SnapshotReview {
			return backend.ExportStats{}, backend.ErrNoSnapshotPart
		}
	}
	src := filepath.Join(dir, fakeDisk)
	if dir == "" {
		if st, _ := d.Status(ctx, id); st.State == backend.StateRunning {
			return backend.ExportStats{}, errors.New("the sandbox runs")
		}
		src = d.disk(id)
	}
	if part == backend.SnapshotReview {
		src = filepath.Join(src, "review")
	}
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(src, p)
		rel = filepath.ToSlash(rel)
		if rel == "." || part == backend.SnapshotRoot && (rel == "review" || strings.HasPrefix(rel, "review/")) || slices.ContainsFunc(o.Exclude, func(x string) bool { return within("/"+rel, x) }) {
			return nil
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		h, err := tar.FileInfoHeader(fi, "")
		if err != nil {
			return err
		}
		h.Name = rel
		if e.IsDir() {
			h.Name += "/"
		}
		if err := tw.WriteHeader(h); err != nil || !e.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(p)
		if err == nil {
			_, err = tw.Write(data)
		}
		return err
	})
	if err != nil {
		return backend.ExportStats{}, err
	}
	return backend.ExportStats{}, tw.Close()
}

// copyFakeTree copies the regular files of the folder src to the folder dst,
// and returns their size. A missing src is an empty folder.
func copyFakeTree(src, dst string) (int64, error) {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return 0, err
	}
	var n int64
	err := filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if e.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		n += int64(len(data))
		return os.WriteFile(filepath.Join(dst, rel), data, 0o644)
	})
	return n, err
}

// writeDisk writes a file to the disk of the sandbox id.
func (te *testEnv) writeDisk(id, name, text string) {
	te.t.Helper()
	writeText(te.t, filepath.Join(te.snap.disk(id), name), text)
}

// readDisk returns a file of the disk of the sandbox id, or "" when it does
// not exist.
func (te *testEnv) readDisk(id, name string) string {
	return readOr(filepath.Join(te.snap.disk(id), name))
}

// readOr returns the text of a file, or "" when it does not exist.
func readOr(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return string(b)
}

// snapGuest gives the fake guest of a sandbox the features of a current
// guest agent.
func (te *testEnv) snapGuest(id string, more ...string) *fakeGuest {
	g := te.drv.guest(id)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.features = append([]string{guestproto.FeaturePortForward, guestproto.FeatureDiskFreeze}, more...)
	return g
}

// newSnapEnv is newTestEnv with snapshots and with enough free disk space.
func newSnapEnv(t *testing.T, opts ...envOpt) *testEnv {
	t.Helper()
	te := newTestEnv(t, append([]envOpt{withSnapshots}, opts...)...)
	te.snapSpace()
	return te
}

// snapSpace gives the host enough free disk space for the tests. A copy does
// not share blocks, also on a file system that can do this (APFS on macOS).
func (te *testEnv) snapSpace() {
	te.mi.diskFree = func(string) (int64, error) { return 1 << 40, nil }
	te.mi.canClone = func(string) bool { return false }
}
