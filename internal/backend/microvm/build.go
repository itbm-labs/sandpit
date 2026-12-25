//go:build linux || darwin || windows

package microvm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend/helperproc"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	"github.com/itbm-labs/sandpit/internal/vmm/vmspec"
)

// The builder VM.
//
// BuildDisk makes the base disk of a template in a small VM with the guest
// kernel of the sandboxes. The VM has up to 4 vCPUs, 1 GiB of memory, no
// network card and one disk: the target file of the template store. The TSI
// network of libkrun is off, as in each VM. On macOS, the builder VM is a
// vz helper too, and on Windows an openvmm helper in a job object that
// ends with the daemon. The guest agent makes the file system on the disk,
// receives the layer blobs over vsock (guestproto.OpDiskBuild) and unpacks
// them. The host thus never parses the tar streams of an image.
//
// BuildLayersDisk makes the layers disk of a template in the same way. Its
// VM has the base disk below it as a second disk, read-only.
//
// The work folder of a builder VM is <runtime>/build/<id>. It holds the
// runtime folder of the helper (run) and the boot share (boot). BuildDisk
// removes it at the end.

// Settings of the builder VM.
const (
	// maxBuilderCPUs is the largest number of vCPUs. The guest agent
	// decompresses up to 4 layers at the same time (unpack.ReadAhead).
	maxBuilderCPUs   = 4
	builderMemoryMiB = 1024
	// buildDirName is the folder of the builder VMs in the runtime folder.
	buildDirName = "build"
)

// builderCPUs returns the number of vCPUs of a builder VM: maxBuilderCPUs,
// but not more than the host has.
func builderCPUs() int { return max(1, min(runtime.NumCPU(), maxBuilderCPUs)) }

// Timeouts of a disk build. Variables, so that tests can change them.
var (
	// buildTimeout limits a whole disk build.
	buildTimeout = time.Hour
	// buildAnswerTimeout limits the wait for the answer of the guest after
	// the last layer byte.
	buildAnswerTimeout = 10 * time.Minute
	// buildStopTimeout limits the wait for the power off of the builder VM
	// after the build.
	buildStopTimeout = 30 * time.Second
)

// copyChunk is the size of one write of layer data to the guest.
const copyChunk = 256 << 10

// BuildDisk implements templates.DiskBuilder: it writes an ext4 file
// system with the files of the layers into dst with a builder VM. dst must
// be a regular file. The VM writes into the file; BuildDisk does not change
// the length of dst and does not replace the file. When BuildDisk returns,
// the helper of the builder VM has ended, so nothing writes to dst any
// more.
func (d *driver) BuildDisk(ctx context.Context, layers []templates.Layer, dst string) error {
	return d.buildDisk(ctx, "", layers, dst)
}

// BuildLayersDisk implements templates.LayersDiskBuilder: it writes an ext4
// file system with the changes of the layers to the files of base into dst,
// as BuildDisk does. The VM cannot write to base.
func (d *driver) BuildLayersDisk(ctx context.Context, base string, layers []templates.Layer, dst string) error {
	if err := checkBaseDisk(base); err != nil {
		return err
	}
	return d.buildDisk(ctx, base, layers, dst)
}

// buildDisk makes a base disk, or the layers disk above base when it is not
// empty.
func (d *driver) buildDisk(ctx context.Context, base string, layers []templates.Layer, dst string) (err error) {
	if _, err := checkBuildTarget(dst); err != nil {
		return err
	}
	files, req, err := openLayers(layers)
	if err != nil {
		return err
	}
	defer closeFiles(files)
	t, err := d.findTools()
	if err != nil {
		return err
	}
	vm := &vmmconf.VM{
		CPUs:      builderCPUs(),
		MemoryMiB: builderMemoryMiB,
		Disks:     []vmspec.Disk{{ID: guestproto.DiskSerialRW, Path: dst}},
	}
	bc := &guestproto.BootConfig{Mode: guestproto.BootModeBuild, RWSerial: guestproto.DiskSerialRW}
	if base != "" {
		// A guest agent of an earlier release refuses a builder VM with a
		// base disk, so it never makes a disk with only some of the files.
		bc.BaseSerial = guestproto.DiskSerialBase
		vm.Disks = append(vm.Disks, vmspec.Disk{ID: bc.BaseSerial, Path: base, ReadOnly: true})
	}
	if err := d.setVMM(vm); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, buildTimeout)
	defer cancel()

	id, work, err := d.newBuildDir()
	if err != nil {
		return err
	}
	defer d.removeBuildDir(id, work)
	run, boot := filepath.Join(work, "run"), filepath.Join(work, "boot")
	if err := os.Mkdir(run, 0o700); err != nil {
		return err
	}
	if err := bc.Validate(); err != nil {
		return err
	}
	if err := writeBootShare(boot, bc, t.mke2fs, nil); err != nil {
		return fmt.Errorf("write the boot share of the builder VM: %w", err)
	}
	vm.BootDir = boot
	cfg := helperConfig(id, "", run, work, t.init, vm)
	cfgPath := filepath.Join(run, vmmconf.ConfigFile)
	if err := cfg.Write(cfgPath); err != nil {
		return fmt.Errorf("write %s: %w", cfgPath, err)
	}
	root, err := os.OpenRoot(run)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := vmmconf.MakeDir(root, vmmconf.GuestDir, 0o700); err != nil {
		return err
	}
	logPath := filepath.Join(run, vmmconf.LogFile)
	logf, err := vmmconf.CreateLog(root, vmmconf.LogFile)
	if err != nil {
		return fmt.Errorf("make %s: %w", logPath, err)
	}
	c, err := d.startHelper(id, t.vmm, cfgPath, logf, true, helperJail{memoryMiB: builderMemoryMiB})
	logf.Close()
	if err != nil {
		return fmt.Errorf("start the builder VM: %w%s", err, logTail(logPath))
	}
	// The helper must end before BuildDisk returns: the store then syncs
	// and renames the disk.
	defer func() {
		if !d.stopBuilder(c) && err == nil {
			err = fmt.Errorf("the builder VM (process %d) did not stop", c.pid)
		}
		if err != nil {
			err = fmt.Errorf("%w%s", diskFullError(ctx, dst, err), logTail(logPath))
		}
	}()

	hello, err := d.waitReady(ctx, run, id, c)
	if err != nil {
		return fmt.Errorf("start the builder VM: %w", err)
	}
	if !slices.Contains(hello.Features, guestproto.FeatureDiskBuild) {
		return errors.New("the guest agent of the builder VM cannot build disks; install sandpit-init of the same release as the daemon")
	}
	conn, err := dialSocket(ctx, agentSocket(run))
	if err != nil {
		return fmt.Errorf("connect to the builder VM: %w", err)
	}
	gc, _, err := guestproto.NewClient(conn)
	if err != nil {
		return fmt.Errorf("connect to the builder VM: %s", cleanText(err.Error(), maxGuestText))
	}
	defer gc.Close()
	if err := sendLayers(ctx, gc, req, files); err != nil {
		return err
	}
	// The guest wrote the disk and made the file system read-only. Ask it
	// to power off, and wait for the end of the helper.
	go func() {
		_, _ = gc.Call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 5000})
	}()
	select {
	case <-c.done:
	case <-time.After(buildStopTimeout):
		d.log.Warn("the builder VM did not power off after the build; killing it", "pid", c.pid)
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// minFreeAfterBuild is the free disk space of the host below which a failed
// disk build is the error of a full disk.
const minFreeAfterBuild = 16 << 20

// hostFree tells the free disk space of the host. Tests change it.
var hostFree = diskspace.Free

// diskFullError adds the error of a full disk to the error err of a disk
// build into dst. dst has no blocks at the start of the build. When the disk
// of the host becomes full, the guest sees only an input/output error, so the
// driver looks at the free disk space.
func diskFullError(ctx context.Context, dst string, err error) error {
	if ctx.Err() != nil {
		return err
	}
	if n, ferr := hostFree(filepath.Dir(dst)); ferr != nil || n >= minFreeAfterBuild {
		return err
	}
	return fmt.Errorf("%w: %w", syscall.ENOSPC, err)
}

// answer is the second Response of a disk build.
type answer struct {
	resp guestproto.Response
	err  error
}

// sendLayers runs guestproto.OpDiskBuild on c: it writes the bytes of the
// layer files in sequence, then closes its write side, and reads the
// answer of the guest. The guest can answer before the end of the stream
// after an error. An OK answer before the last layer byte is an error. The
// answer is guest data, so its text is cleaned.
func sendLayers(ctx context.Context, c *guestproto.Client, req []guestproto.Layer, files []*os.File) error {
	st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpDiskBuild, Layers: req})
	if err != nil {
		return fmt.Errorf("the builder VM refused the disk build: %s", cleanText(err.Error(), maxGuestText))
	}
	defer st.Close()
	stop := context.AfterFunc(ctx, func() { st.Close() })
	defer stop()

	ansCh := make(chan answer, 1)
	go func() {
		var a answer
		a.err = guestproto.ReadJSON(st, &a.resp)
		// After the answer, the guest reads no more: end a write that
		// waits for it.
		_ = st.SetWriteDeadline(time.Now())
		ansCh <- a
	}()

	var early *answer
	var total, sent int64
	for _, l := range req {
		total += l.Size
	}
	buf := make([]byte, copyChunk)
copy:
	for i, f := range files {
		r := &io.LimitedReader{R: f, N: req[i].Size}
		for {
			select {
			case a := <-ansCh:
				early = &a
				break copy
			default:
			}
			n, rerr := r.Read(buf)
			if n > 0 {
				w, werr := st.Write(buf[:n])
				sent += int64(w)
				if werr != nil {
					break copy // The answer of the guest tells why.
				}
			}
			if errors.Is(rerr, io.EOF) {
				break
			}
			if rerr != nil {
				return fmt.Errorf("read layer %d: %w", i+1, rerr)
			}
		}
		if r.N > 0 {
			// The guest waits for the missing bytes.
			return fmt.Errorf("layer %d is shorter than %d bytes", i+1, req[i].Size)
		}
	}
	// Close the write side, so that the guest sees the end of the stream.
	_ = st.Close()
	var a answer
	if early != nil {
		a = *early
	} else {
		timer := time.NewTimer(buildAnswerTimeout)
		defer timer.Stop()
		select {
		case a = <-ansCh:
		case <-timer.C:
			return errors.New("the builder VM did not answer after the last layer")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if a.err != nil {
		return fmt.Errorf("the builder VM did not answer: %s", cleanText(a.err.Error(), maxGuestText))
	}
	if !a.resp.OK {
		msg := cleanText(a.resp.Error, maxGuestText)
		if msg == "" {
			msg = "no reason given"
		}
		return fmt.Errorf("the builder VM could not build the disk: %s", msg)
	}
	if sent != total {
		// The guest cannot have all the layers on the disk.
		return fmt.Errorf("the builder VM told that the disk is ready after %d of %d layer bytes", sent, total)
	}
	return nil
}

// stopBuilder kills the helper of a builder VM when it still runs, and
// waits for its end. It tells if the helper ended.
func (d *driver) stopBuilder(c *child) bool { return c.kill() }

// newBuildDir makes the work folder of a new builder VM, and registers
// its ID. It first removes the work folders of builder VMs that no longer
// run, for example after a crash of the daemon.
func (d *driver) newBuildDir() (id, work string, err error) {
	base := filepath.Join(d.opts.Paths.RuntimeDir, buildDirName)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", "", err
	}
	if err := ensureDir(base, 0o700); err != nil {
		return "", "", err
	}
	d.sweepBuildDirs(base)
	var b [6]byte
	for range 8 {
		if _, err := rand.Read(b[:]); err != nil {
			return "", "", err
		}
		id = hex.EncodeToString(b[:])
		work = filepath.Join(base, id)
		d.mu.Lock()
		taken := d.builds[id]
		if !taken {
			d.builds[id] = true
		}
		d.mu.Unlock()
		if taken {
			continue
		}
		if err := os.Mkdir(work, 0o700); err != nil {
			d.mu.Lock()
			delete(d.builds, id)
			d.mu.Unlock()
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return "", "", err
		}
		return id, work, nil
	}
	return "", "", errors.New("cannot make a work folder for the builder VM")
}

// removeBuildDir removes the work folder of a builder VM and its ID.
func (d *driver) removeBuildDir(id, work string) {
	if err := os.RemoveAll(work); err != nil {
		d.log.Warn("cannot remove the folder of a builder VM", "folder", work, "err", err)
	}
	d.mu.Lock()
	delete(d.builds, id)
	d.mu.Unlock()
}

// sweepBuildDirs removes the work folders in base of builder VMs that no
// longer run. It keeps the folders of the builds of this driver, and the
// folder of a helper that still runs.
func (d *driver) sweepBuildDirs(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	for _, e := range entries {
		id := e.Name()
		d.mu.Lock()
		mine := d.builds[id]
		d.mu.Unlock()
		if mine {
			continue
		}
		work := filepath.Join(base, id)
		if vmmconf.ValidID(id) && e.IsDir() {
			run := filepath.Join(work, "run")
			if pid, _, err := helperproc.ReadPIDFile(filepath.Join(run, vmmconf.PIDFile)); err == nil &&
				isHelper(pid, filepath.Join(run, vmmconf.ConfigFile)) {
				continue
			}
		}
		_ = os.RemoveAll(work)
	}
}
