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
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/overlay"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// The export VM.
//
// ExportChanges writes the changes of a stopped sandbox as one OCI layer.
// The upper layer of the root overlay is in disk.img, so the host cannot
// read it. An export VM reads it: a builder VM (see build.go) with the
// sandbox disk as its one disk. The VM has 1 vCPU, 512 MiB of memory, no
// network card and no shares. Its boot configuration has the mode
// guestproto.BootModeExport. The VMM attaches disk.img read-write, so that
// ext4 can replay its journal, and stage 0 of sandpit-init mounts it
// read-only. The guest agent then writes the upper layer as a tar stream
// (guestproto.OpLayerExport), and the driver copies the stream to the
// caller with guestproto.CopyLayerStream.
//
// The driver holds the lock of the sandbox for the whole export, so the
// sandbox cannot start, stop or go away during the export. It refuses a
// running sandbox. The export has a time limit of exportTimeout. At the
// end, the driver asks the guest to power off, and it kills the helper as
// stopBuilder does when the helper does not end. The work folder is a
// builder VM folder (<runtime>/build/<id>). The export works the same with
// libkrun, vz and OpenVMM.
//
// The layer, the counts and the skipped paths come from the VM. The
// counts and the end of the stream are checked, and the text is cleaned,
// but the caller must parse the tar stream as untrusted data.

// exportCPUs and exportMemoryMiB are the size of the export VM. It writes
// one stream that is not compressed, so it needs less than a builder VM.
const (
	exportCPUs      = 1
	exportMemoryMiB = 512
)

// Timeouts of an export. Variables, so that tests can change them.
var (
	// exportTimeout limits a whole export.
	exportTimeout = 2 * time.Hour
	// exportStopTimeout limits the wait for the power off of the export
	// VM after the export.
	exportStopTimeout = 30 * time.Second
)

var _ backend.ChangeExporter = (*driver)(nil)

// ExportChanges writes the changes of the stopped sandbox id to its root
// file system to w as one OCI layer: an uncompressed tar stream of the
// upper layer of the root overlay, made by an export VM. It implements
// backend.ChangeExporter.
//
// The owners in the layer are the guest IDs on the disk. The paths in
// o.Exclude are guest paths. The workspace in review mode, the Docker
// folder and the shadow folders are not in the upper layer, so they are
// never in the layer.
//
// The byte limit o.MaxBytes applies while the layer streams. The guest
// cannot get the entry limit o.MaxEntries: it stops at its own limit of
// 2,000,000 entries, and ExportChanges then checks the count of the end
// of the stream. A layer over a limit gives an error that matches
// overlay.ErrLimit. A redirect or a metacopy attribute in the upper layer
// gives an error that matches overlay.ErrRedirect. The data that went to w
// is then not a complete tar stream. The paths in ExportStats.Skipped are
// guest paths, cleaned for display.
func (d *driver) ExportChanges(ctx context.Context, id string, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	data, _, err := d.dirs(id)
	if err != nil {
		return backend.ExportStats{}, err
	}
	exclude, err := guestproto.CleanLayerExclude(o.Exclude)
	if err != nil {
		return backend.ExportStats{}, fmt.Errorf("the exclusions of the export: %w", err)
	}
	unlock := d.lock(id)
	defer unlock()
	if st, _ := d.status(id); st.State == backend.StateRunning {
		return backend.ExportStats{}, fmt.Errorf("sandbox %s is running; stop it before the export", id)
	}
	if reset, err := resetPending(data); err != nil {
		return backend.ExportStats{}, err
	} else if reset {
		return backend.ExportStats{}, fmt.Errorf("sandbox %s: %w", id, errResetPending)
	}
	disk := filepath.Join(data, diskFile)
	fi, err := os.Lstat(disk)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return backend.ExportStats{}, fmt.Errorf("sandbox %s has no disk", id)
	case err != nil:
		return backend.ExportStats{}, err
	case !fi.Mode().IsRegular():
		return backend.ExportStats{}, fmt.Errorf("the disk of sandbox %s is not a regular file", id)
	}
	ctx, cancel := context.WithTimeout(ctx, exportTimeout)
	defer cancel()
	return d.runExportVM(ctx, disk, exclude, o, w)
}

// runExportVM boots an export VM with the disk, runs the export, and stops
// the VM. When it returns, the helper of the VM has ended, so nothing
// reads or writes the disk any more.
func (d *driver) runExportVM(ctx context.Context, disk string, exclude []string, o backend.ExportOptions, w io.Writer) (st backend.ExportStats, err error) {
	t, err := d.findTools()
	if err != nil {
		return backend.ExportStats{}, err
	}
	vm := &vmmconf.VM{
		CPUs:      exportCPUs,
		MemoryMiB: exportMemoryMiB,
		Disks:     []vmspec.Disk{{ID: guestproto.DiskSerialRW, Path: disk}},
	}
	if err := d.setVMM(vm); err != nil {
		return backend.ExportStats{}, err
	}
	id, work, err := d.newBuildDir()
	if err != nil {
		return backend.ExportStats{}, err
	}
	defer d.removeBuildDir(id, work)
	run, boot := filepath.Join(work, "run"), filepath.Join(work, "boot")
	if err := os.Mkdir(run, 0o700); err != nil {
		return backend.ExportStats{}, err
	}
	bc := &guestproto.BootConfig{Mode: guestproto.BootModeExport, RWSerial: guestproto.DiskSerialRW}
	if err := bc.Validate(); err != nil {
		return backend.ExportStats{}, err
	}
	if err := writeBootShare(boot, bc, t.mke2fs, nil); err != nil {
		return backend.ExportStats{}, fmt.Errorf("write the boot share of the export VM: %w", err)
	}
	vm.BootDir = boot
	cfg := helperConfig(id, "", run, work, t.init, vm)
	cfgPath := filepath.Join(run, vmmconf.ConfigFile)
	if err := cfg.Write(cfgPath); err != nil {
		return backend.ExportStats{}, fmt.Errorf("write %s: %w", cfgPath, err)
	}
	root, err := os.OpenRoot(run)
	if err != nil {
		return backend.ExportStats{}, err
	}
	defer root.Close()
	if err := vmmconf.MakeDir(root, vmmconf.GuestDir, 0o700); err != nil {
		return backend.ExportStats{}, err
	}
	logPath := filepath.Join(run, vmmconf.LogFile)
	logf, err := vmmconf.CreateLog(root, vmmconf.LogFile)
	if err != nil {
		return backend.ExportStats{}, fmt.Errorf("make %s: %w", logPath, err)
	}
	c, err := d.startHelper(id, t.vmm, cfgPath, logf, true, helperJail{memoryMiB: exportMemoryMiB})
	logf.Close()
	if err != nil {
		return backend.ExportStats{}, fmt.Errorf("start the export VM: %w%s", err, logTail(logPath))
	}
	// The helper must end before ExportChanges returns: the sandbox can
	// start again after the export. An error of the VM gets the end of its
	// log. An error that already tells why, for example an error of w or
	// a failure that the guest reported, does not.
	withLog := true
	defer func() {
		if !d.stopBuilder(c) && err == nil {
			err, withLog = fmt.Errorf("the export VM (process %d) did not stop", c.pid), true
		}
		if err != nil && withLog {
			err = fmt.Errorf("%w%s", err, logTail(logPath))
		}
	}()

	hello, err := d.waitReady(ctx, run, id, c)
	if err != nil {
		return backend.ExportStats{}, fmt.Errorf("start the export VM: %w", err)
	}
	if !slices.Contains(hello.Features, guestproto.FeatureLayerExport) {
		return backend.ExportStats{}, errors.New("the guest agent of the export VM cannot export layers; install sandpit-init of the same release as the daemon")
	}
	conn, err := dialSocket(ctx, agentSocket(run))
	if err != nil {
		return backend.ExportStats{}, fmt.Errorf("connect to the export VM: %w", err)
	}
	gc, _, err := guestproto.NewClient(conn)
	if err != nil {
		return backend.ExportStats{}, fmt.Errorf("connect to the export VM: %s", cleanText(err.Error(), maxGuestText))
	}
	defer gc.Close()
	out := &layerOut{w: w}
	st, err = receiveLayer(ctx, gc, exclude, o, out)
	if out.err != nil {
		// The reader of the layer stopped first. Its error tells why.
		withLog = false
		return st, out.err
	}
	if err != nil {
		withLog = !errors.Is(err, overlay.ErrRedirect) && !errors.Is(err, overlay.ErrLimit) && ctx.Err() == nil
		return st, err
	}
	// The export is complete. Ask the guest to power off, and wait for the
	// end of the helper.
	go func() {
		_, _ = gc.Call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 5000})
	}()
	select {
	case <-c.done:
	case <-time.After(exportStopTimeout):
		d.log.Warn("the export VM did not power off after the export; killing it", "pid", c.pid)
	case <-ctx.Done():
		return st, ctx.Err()
	}
	return st, nil
}

// receiveLayer runs guestproto.OpLayerExport on c and copies the layer to
// w. It turns the failures of the guest into the errors of the overlay
// package, and checks the entry limit. The texts of the guest are cleaned.
func receiveLayer(ctx context.Context, c *guestproto.Client, exclude []string, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	s, _, err := c.Stream(guestproto.Request{Op: guestproto.OpLayerExport, Exclude: exclude})
	if err != nil {
		return backend.ExportStats{}, fmt.Errorf("the export VM refused the export: %s", cleanText(err.Error(), maxGuestText))
	}
	defer s.Close()
	stop := context.AfterFunc(ctx, func() { s.Close() })
	defer stop()
	end, err := guestproto.CopyLayerStream(s, w, max(o.MaxBytes, 0))
	if ctx.Err() != nil {
		return backend.ExportStats{Bytes: end.Bytes}, ctx.Err()
	}
	switch {
	case errors.Is(err, guestproto.ErrLayerExport):
		return backend.ExportStats{}, guestExportError(end)
	case errors.Is(err, guestproto.ErrLayerLimit):
		return backend.ExportStats{Bytes: end.Bytes}, fmt.Errorf("the layer is larger than %d bytes: %w", o.MaxBytes, overlay.ErrLimit)
	case err != nil:
		return backend.ExportStats{Bytes: end.Bytes}, fmt.Errorf("the layer of the export VM: %w", err)
	}
	if o.MaxEntries > 0 && end.Entries > o.MaxEntries {
		return backend.ExportStats{Bytes: end.Bytes}, fmt.Errorf("the layer has %d entries, more than %d: %w", end.Entries, o.MaxEntries, overlay.ErrLimit)
	}
	st := backend.ExportStats{Entries: end.Entries, Bytes: end.Bytes}
	for _, p := range end.Skipped {
		st.Skipped = append(st.Skipped, "/"+cleanText(p, guestproto.MaxLayerPath))
	}
	return st, nil
}

// layerOut is the writer of the layer. It keeps the first error of w, so
// that the driver can give the error of the caller unchanged.
type layerOut struct {
	w   io.Writer
	err error
}

func (o *layerOut) Write(p []byte) (int, error) {
	if o.err != nil {
		return 0, o.err
	}
	n, err := o.w.Write(p)
	if err == nil && n < len(p) {
		err = io.ErrShortWrite
	}
	o.err = err
	return n, err
}

// guestExportError returns the error of an end frame that tells a failed
// export. A code of the guest gives an error that matches the error of the
// overlay package with the same meaning.
func guestExportError(end guestproto.LayerEnd) error {
	msg := cleanText(end.Error, maxGuestText)
	if msg == "" {
		msg = "no reason given"
	}
	switch end.Code {
	case guestproto.LayerCodeRedirect:
		return fmt.Errorf("the export VM could not export the changes: %s: %w", msg, overlay.ErrRedirect)
	case guestproto.LayerCodeLimit:
		return fmt.Errorf("the export VM could not export the changes: %s: %w", msg, overlay.ErrLimit)
	}
	return fmt.Errorf("the export VM could not export the changes: %s", msg)
}
