package gvisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/diskcopy"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// Snapshots of the disk of a sandbox.
//
// The disk state is in folders of the data folder: the upper layer, the
// upper layer of the review overlay, the Docker storage, and the shadow
// folders and files. A snapshot folder has the same entries with the same
// names. It does not have the work folders of the overlays and the guest
// files, which each start makes again.
//
// With no root, the files belong to subordinate IDs. So "sandpit-vmm
// disk-copy" and "sandpit-vmm disk-place" do the work in the outer user
// namespace, as "sandpit-vmm rm" does for a remove.

var _ backend.Snapshotter = (*driver)(nil)

// diskParts returns the parts of the disk state that the folder dir has,
// as relative slash paths. layersOnly leaves out the Docker storage and the
// shadow folders.
func diskParts(dir string, layersOnly bool) ([]string, error) {
	names := []string{vmmconf.UpperDir, path.Join(vmmconf.ReviewDir, vmmconf.UpperDir)}
	if !layersOnly {
		names = append(names, vmmconf.DockerDir)
		entries, err := os.ReadDir(filepath.Join(dir, vmmconf.ShadowDir))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		for _, e := range entries {
			names = append(names, path.Join(vmmconf.ShadowDir, e.Name()))
		}
	}
	var out []string
	for _, n := range names {
		switch fi, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(n))); {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, err
		case !fi.IsDir() && (!fi.Mode().IsRegular() || path.Dir(n) != vmmconf.ShadowDir):
			// Only a shadow can be a file (backend.Shadow.File).
			return nil, fmt.Errorf("%s is not a folder", n)
		default:
			out = append(out, n)
		}
	}
	return out, nil
}

// checkSnapshotDir checks the path of a snapshot folder.
func checkSnapshotDir(dirs ...string) error {
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
			return fmt.Errorf("bad folder %q", dir)
		}
	}
	return nil
}

// SnapshotDisk copies the disk state of the sandbox id to the new folder
// dir. It holds the lock of a stopped sandbox during the copy. The copy of
// a running sandbox holds no lock, so that a stop does not wait for it.
func (d *driver) SnapshotDisk(ctx context.Context, id, dir string, o backend.SnapshotOptions) (backend.SnapshotStats, error) {
	data, _, err := d.dirs(id)
	if err != nil {
		return backend.SnapshotStats{}, err
	}
	if o.Pause == nil {
		unlock := d.lock(id)
		defer unlock()
		if st, _ := d.status(id); st.State == backend.StateRunning {
			return backend.SnapshotStats{}, fmt.Errorf("sandbox %s is running", id)
		}
	}
	return d.copyDisk(ctx, data, dir, o)
}

// CopySnapshot copies the snapshot folder src to the new folder dst.
func (d *driver) CopySnapshot(ctx context.Context, src, dst string, o backend.SnapshotOptions) (backend.SnapshotStats, error) {
	if err := checkSnapshotDir(src); err != nil {
		return backend.SnapshotStats{}, err
	}
	return d.copyDisk(ctx, src, dst, o)
}

func (d *driver) copyDisk(ctx context.Context, src, dst string, o backend.SnapshotOptions) (backend.SnapshotStats, error) {
	var st backend.SnapshotStats
	if err := checkSnapshotDir(dst); err != nil {
		return st, err
	}
	parts, err := diskParts(src, o.LayersOnly)
	if err != nil {
		return st, err
	}
	if len(parts) == 0 {
		return st, errors.New("the sandbox has no disk")
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		return st, err
	}
	var trees []diskcopy.Tree
	for _, n := range parts {
		t := diskcopy.Tree{Src: filepath.Join(src, n), Dst: filepath.Join(dst, n)}
		if err := os.MkdirAll(filepath.Dir(t.Dst), 0o755); err != nil {
			return st, err
		}
		trees = append(trees, t)
	}
	plan, err := d.newPlan()
	if err != nil {
		return st, err
	}
	if !plan.Rootless {
		res, err := diskcopy.CopyTrees(ctx, trees, diskcopy.Options{Pause: o.Pause, Progress: o.Progress})
		return backend.SnapshotStats{Bytes: res.Bytes, Cloned: res.Cloned, Paused: res.Paused}, err
	}
	return d.copyWithVMM(ctx, plan, trees, o)
}

// copyWithVMM copies trees with "sandpit-vmm disk-copy".
func (d *driver) copyWithVMM(ctx context.Context, plan userns.Plan, trees []diskcopy.Tree, o backend.SnapshotOptions) (backend.SnapshotStats, error) {
	var st backend.SnapshotStats
	vmmPath, err := findBinary("sandpit-vmm", d.opts.VMMPath)
	if err != nil {
		return st, err
	}
	list, err := json.Marshal(trees)
	if err != nil {
		return st, err
	}
	args := []string{"disk-copy", "--trees=" + string(list)}
	r, w, err := os.Pipe()
	if err != nil {
		return st, err
	}
	defer r.Close()
	c := &copyControl{ctx: ctx, o: o, in: w}
	defer c.close()
	if o.Pause != nil {
		args = append(args, "--live")
	}
	err = runVMMStream(ctx, vmmPath, plan, streamIO{stdin: r, stdout: c}, args...)
	c.close()
	switch {
	case c.err != nil:
		return c.st, c.err
	case err != nil && c.full:
		return c.st, fmt.Errorf("%w: %w", err, syscall.ENOSPC)
	case err != nil:
		return c.st, err
	case !c.ended:
		return c.st, errors.New("sandpit-vmm disk-copy gave no result")
	}
	return c.st, nil
}

// copyControl reads the messages of "sandpit-vmm disk-copy" and answers
// them. runVMMStream calls Write from one goroutine, and copyWithVMM uses
// the fields after it returned.
type copyControl struct {
	ctx    context.Context
	o      backend.SnapshotOptions
	in     *os.File
	buf    []byte
	st     backend.SnapshotStats
	ended  bool
	full   bool
	err    error
	resume func()
}

// maxCopyMessage is the longest message of "sandpit-vmm disk-copy".
const maxCopyMessage = 4 << 10

func (c *copyControl) Write(p []byte) (int, error) {
	c.buf = append(c.buf, p...)
	for {
		i := bytes.IndexByte(c.buf, '\n')
		if i < 0 {
			if len(c.buf) > maxCopyMessage {
				return 0, errors.New("sandpit-vmm disk-copy sent a message that is too long")
			}
			return len(p), nil
		}
		var msg vmmconf.DiskCopyMessage
		if err := json.Unmarshal(c.buf[:i], &msg); err != nil {
			return 0, fmt.Errorf("sandpit-vmm disk-copy sent a bad message: %w", err)
		}
		c.buf = c.buf[i+1:]
		c.message(msg)
	}
}

func (c *copyControl) message(msg vmmconf.DiskCopyMessage) {
	switch {
	case msg.Pause && c.o.Pause != nil && c.resume == nil:
		start := time.Now()
		resume, err := c.o.Pause(c.ctx)
		if err != nil {
			c.err = err
			c.in.Close() // The command ends with an error.
			return
		}
		c.resume = sync.OnceFunc(func() {
			resume()
			c.st.Paused = time.Since(start)
		})
		if _, err := c.in.WriteString("go\n"); err != nil {
			c.err = err
		}
	case msg.Resume && c.resume != nil:
		c.resume()
	case msg.Full:
		c.full = true
	case msg.End:
		c.ended = true
		c.st.Bytes, c.st.Cloned = msg.Done, msg.Cloned
	case msg.Done > 0:
		c.st.Bytes = msg.Done
		if c.o.Progress != nil {
			c.o.Progress(msg.Done)
		}
	}
}

// close lets the guest continue when the command did not get so far.
func (c *copyControl) close() {
	if c.resume != nil {
		c.resume()
	}
	c.in.Close()
}

// placeMark is the name of a file in a snapshot folder: a PlaceSnapshot of
// the folder already moved the parts that only the sandbox had.
const placeMark = "placing"

// PlaceSnapshot moves the disk state from the snapshot folder dir to the
// stopped sandbox id. See diskcopy.Place. A part that the sandbox has and
// that the snapshot does not have goes to the folder old first, so that no
// part of the later state stays.
func (d *driver) PlaceSnapshot(ctx context.Context, id, dir, old string) error {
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
	parts, err := diskParts(dir, false)
	if err != nil {
		return err
	}
	if len(parts) == 0 {
		return nil // An earlier call did the work.
	}
	for _, p := range []string{data, old} {
		if p == "" {
			continue
		}
		if err := os.MkdirAll(p, 0o700); err != nil {
			return err
		}
	}
	mark := filepath.Join(dir, placeMark)
	if _, err := os.Lstat(mark); errors.Is(err, fs.ErrNotExist) {
		have, err := diskParts(data, false)
		if err != nil {
			return err
		}
		have = slices.DeleteFunc(have, func(p string) bool { return slices.Contains(parts, p) })
		if len(have) > 0 && old == "" {
			return fmt.Errorf("sandbox %s has a disk", id)
		}
		if err := d.placeParts(ctx, old, data, "", have); err != nil {
			return err
		}
		if err := os.WriteFile(mark, nil, 0o600); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return d.placeParts(ctx, data, dir, old, parts)
}

// placeParts is diskcopy.Place for the folders of a sandbox.
func (d *driver) placeParts(ctx context.Context, live, staged, old string, parts []string) error {
	if len(parts) == 0 {
		return nil
	}
	plan, err := d.newPlan()
	if err != nil {
		return err
	}
	if !plan.Rootless {
		return diskcopy.Place(live, staged, old, parts)
	}
	vmmPath, err := findBinary("sandpit-vmm", d.opts.VMMPath)
	if err != nil {
		return err
	}
	args := []string{"disk-place", "--staged=" + staged, "--live=" + live}
	if old != "" {
		args = append(args, "--old="+old)
	}
	_, err = runVMM(ctx, vmmPath, false, plan, append(append(args, "--"), parts...)...)
	return err
}

// RemoveSnapshot removes a folder with files of subordinate IDs.
func (d *driver) RemoveSnapshot(ctx context.Context, dir string) error { return d.RemoveTree(ctx, dir) }

// SnapshotUsage returns the bytes that dir uses on the disk.
func (d *driver) SnapshotUsage(ctx context.Context, dir string) (int64, error) {
	if err := checkSnapshotDir(dir); err != nil {
		return 0, err
	}
	return d.measureTree(ctx, dir)
}

// ExportSnapshot writes one part of the snapshot folder dir as one OCI
// layer. With no dir, it reads the disk of the stopped sandbox id.
func (d *driver) ExportSnapshot(ctx context.Context, id, dir string, part backend.SnapshotPart, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	if dir == "" {
		data, _, err := d.dirs(id)
		if err != nil {
			return backend.ExportStats{}, err
		}
		unlock := d.lock(id)
		defer unlock()
		if st, _ := d.status(id); st.State == backend.StateRunning {
			return backend.ExportStats{}, fmt.Errorf("sandbox %s is running", id)
		}
		dir = data
	} else if err := checkSnapshotDir(dir); err != nil {
		return backend.ExportStats{}, err
	}
	upper := filepath.Join(dir, vmmconf.UpperDir)
	switch part {
	case backend.SnapshotRoot:
	case backend.SnapshotReview:
		upper = filepath.Join(dir, vmmconf.ReviewDir, vmmconf.UpperDir)
	default:
		return backend.ExportStats{}, backend.ErrNoSnapshotPart
	}
	fi, err := os.Lstat(upper)
	if errors.Is(err, fs.ErrNotExist) {
		return backend.ExportStats{}, backend.ErrNoSnapshotPart
	}
	if err != nil {
		return backend.ExportStats{}, err
	}
	if !fi.IsDir() {
		return backend.ExportStats{}, fmt.Errorf("%s is not a folder", upper)
	}
	plan, err := d.newPlan()
	if err != nil {
		return backend.ExportStats{}, err
	}
	return d.exportUpper(ctx, upper, o, w, plan)
}

// exportUpper writes the upper layer folder upper as one OCI layer.
func (d *driver) exportUpper(ctx context.Context, upper string, o backend.ExportOptions, w io.Writer, plan userns.Plan) (backend.ExportStats, error) {
	lo := overlay.LayerOptions{
		Exclude:    o.Exclude,
		MapOwner:   plan.HostToGuest,
		UserXattr:  plan.Rootless,
		MaxBytes:   o.MaxBytes,
		MaxEntries: o.MaxEntries,
	}
	var st overlay.LayerStats
	var err error
	if plan.Rootless {
		st, err = d.exportWithVMM(ctx, plan, upper, lo, w)
	} else {
		st, err = overlay.WriteLayer(ctx, upper, lo, w)
	}
	out := backend.ExportStats{Entries: st.Entries, Bytes: st.Bytes}
	for _, p := range st.Skipped {
		out.Skipped = append(out.Skipped, "/"+p)
	}
	return out, err
}
