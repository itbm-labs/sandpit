package plugin

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// The methods of backend.Driver and of the optional interfaces. Each call
// goes to the running process of the plug-in (Driver.call).

var (
	_ backend.DiskImager      = (*Driver)(nil)
	_ backend.DeviceDiskLimit = (*Driver)(nil)
	_ templates.DiskBuilder   = (*Driver)(nil)
	_ templates.TreeRemover   = (*Driver)(nil)
)

// Name returns the plug-in name of the settings: the backend name.
func (d *Driver) Name() string { return d.p.Name }

// Check asks the plug-in if the backend works. A plug-in that is not
// available gives a result that is not available, with the reason.
func (d *Driver) Check(ctx context.Context) backend.Check {
	var c driverplugin.Check
	err := d.call(ctx, true, func(cl *driverplugin.Client) error {
		c = cl.Check(ctx)
		return nil
	})
	if err != nil {
		return backend.Check{Name: d.p.Name, Reason: cleanText(err.Error(), maxErrText)}
	}
	return checkFromPlugin(d.p.Name, c)
}

// Prepare makes the disk of a new sandbox.
func (d *Driver) Prepare(ctx context.Context, spec *backend.Spec) error {
	ps, err := d.specToPlugin(spec)
	if err != nil {
		return err
	}
	return d.call(ctx, true, func(c *driverplugin.Client) error { return c.Prepare(ctx, ps) })
}

// Start starts the helper and the guest of a sandbox. It does not run
// again after a stop of the plug-in during the call.
func (d *Driver) Start(ctx context.Context, spec *backend.Spec) error {
	ps, err := d.specToPlugin(spec)
	if err != nil {
		return err
	}
	return d.call(ctx, false, func(c *driverplugin.Client) error { return c.Start(ctx, ps) })
}

// Stop stops a sandbox. A timeout above driverplugin.MaxStopTimeout
// becomes that limit.
func (d *Driver) Stop(ctx context.Context, id string, timeout time.Duration) error {
	timeout = min(max(timeout, 0), driverplugin.MaxStopTimeout)
	return d.call(ctx, true, func(c *driverplugin.Client) error { return c.Stop(ctx, id, timeout) })
}

// Remove deletes the disk of a stopped sandbox.
func (d *Driver) Remove(ctx context.Context, id string) error {
	return d.call(ctx, true, func(c *driverplugin.Client) error { return c.Remove(ctx, id) })
}

// Status returns the run status of a sandbox.
func (d *Driver) Status(ctx context.Context, id string) (backend.Status, error) {
	var st driverplugin.Status
	err := d.call(ctx, true, func(c *driverplugin.Client) error {
		var err error
		st, err = c.Status(ctx, id)
		return err
	})
	if err != nil {
		return backend.Status{}, err
	}
	return statusFromPlugin(st)
}

// DialHelper connects to the helper socket of a running sandbox. It
// checks the hello of the helper: the sandbox ID and the backend must be
// the ID and the plug-in name. The returned connection gives the hello
// again to its reader.
func (d *Driver) DialHelper(ctx context.Context, id string) (net.Conn, error) {
	ep, run, err := d.endpoints(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := checkEndpoint(ep.HelperSocket, run); err != nil {
		return nil, d.errorf(driverplugin.ErrInvalid, "the helper socket: %v", err)
	}
	conn, err := dialEndpoint(ctx, run, ep.HelperSocket)
	if err != nil {
		return nil, d.dialError("the helper socket", err)
	}
	return d.checkHello(ctx, conn, id)
}

// DialGuest connects to the guest agent of a running sandbox.
func (d *Driver) DialGuest(ctx context.Context, id string) (net.Conn, error) {
	ep, run, err := d.endpoints(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := checkEndpoint(ep.GuestSocket, run); err != nil {
		return nil, d.errorf(driverplugin.ErrInvalid, "the guest agent socket: %v", err)
	}
	conn, err := dialEndpoint(ctx, run, ep.GuestSocket)
	if err != nil {
		return nil, d.dialError("the guest agent socket", err)
	}
	return conn, nil
}

// dialError returns the error of a failed connection to an endpoint. A
// socket that does not exist or that refuses the connection tells that
// the sandbox does not run (backend.ErrNotRunning). Any other problem, for
// example a symbolic link or a file that is not a socket, is an error of
// the plug-in (driverplugin.ErrInvalid).
func (d *Driver) dialError(what string, err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return d.errorf(backend.ErrNotRunning, "%v: connect to %s: %v", backend.ErrNotRunning, what, err)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return d.errorf(err, "connect to %s: %v", what, err)
	}
	return d.errorf(driverplugin.ErrInvalid, "connect to %s: %v", what, err)
}

// endpoints returns the sockets of a running sandbox and its runtime
// folder.
func (d *Driver) endpoints(ctx context.Context, id string) (driverplugin.Endpoints, string, error) {
	if !driverplugin.ValidID(id) {
		return driverplugin.Endpoints{}, "", d.errorf(driverplugin.ErrInvalid, "the sandbox ID must be 12 lower-case hex digits")
	}
	var ep driverplugin.Endpoints
	err := d.call(ctx, true, func(c *driverplugin.Client) error {
		var err error
		ep, err = c.Endpoints(ctx, id)
		return err
	})
	if err != nil {
		return ep, "", err
	}
	return ep, filepath.Join(d.run, id), nil
}

// DiskUsage returns the bytes that the disk of a sandbox uses.
func (d *Driver) DiskUsage(ctx context.Context, id string) (int64, error) {
	var n int64
	err := d.call(ctx, true, func(c *driverplugin.Client) error {
		var err error
		n, err = c.DiskUsage(ctx, id)
		return err
	})
	return n, err
}

// UnpackLayers unpacks image layers into dst.
func (d *Driver) UnpackLayers(ctx context.Context, layers []string, dst string) error {
	return d.call(ctx, false, func(c *driverplugin.Client) error { return c.UnpackLayers(ctx, layers, dst) })
}

// UsesBaseDisk tells if the plug-in has the capability base_disk
// (backend.DiskImager).
func (d *Driver) UsesBaseDisk() bool { return d.has(driverplugin.CapBaseDisk) }

// DeviceDiskLimit tells if the plug-in has the capability
// device_disk_limit (backend.DeviceDiskLimit).
func (d *Driver) DeviceDiskLimit() bool { return d.has(driverplugin.CapDeviceDiskLimit) }

// BuildDisk makes the base disk of a template (templates.DiskBuilder).
// It fails with driverplugin.ErrUnsupported when the plug-in does not have
// the capability disk_build.
func (d *Driver) BuildDisk(ctx context.Context, layers []templates.Layer, dst string) error {
	if !d.has(driverplugin.CapDiskBuild) {
		return d.errorf(driverplugin.ErrUnsupported, "the plug-in cannot make base disks")
	}
	pl := make([]driverplugin.Layer, 0, len(layers))
	for _, l := range layers {
		pl = append(pl, driverplugin.Layer{Path: l.Path, Digest: l.Digest, MediaType: l.MediaType, Size: l.Size})
	}
	return d.call(ctx, false, func(c *driverplugin.Client) error { return c.BuildDisk(ctx, pl, dst) })
}

// RemoveTree removes a folder that can hold files of subordinate IDs
// (templates.TreeRemover). The plug-in removes it when it has the
// capability tree_remove. Otherwise the daemon removes it, as it does for
// a driver with no RemoveTree.
func (d *Driver) RemoveTree(ctx context.Context, dir string) error {
	if !d.has(driverplugin.CapTreeRemove) {
		return os.RemoveAll(dir)
	}
	return d.call(ctx, true, func(c *driverplugin.Client) error { return c.RemoveTree(ctx, dir) })
}

// exportChanges writes the changes of a stopped sandbox as one layer
// (backend.ChangeExporter).
func (d *Driver) exportChanges(ctx context.Context, id string, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	var st driverplugin.ExportStats
	po := driverplugin.ExportOptions{Exclude: o.Exclude, MaxBytes: o.MaxBytes, MaxEntries: o.MaxEntries}
	err := d.call(ctx, false, func(c *driverplugin.Client) error {
		var err error
		st, err = c.ExportChanges(ctx, id, po, w)
		return err
	})
	return statsFromPlugin(st), err
}

// reviewList writes the entries of the review overlay of a stopped
// sandbox (backend.ReviewReader).
func (d *Driver) reviewList(ctx context.Context, id string, w io.Writer) error {
	return d.call(ctx, false, func(c *driverplugin.Client) error { return c.ReviewList(ctx, id, w) })
}

// reviewGet writes a tar stream of entries of the review overlay of a
// stopped sandbox (backend.ReviewReader).
func (d *Driver) reviewGet(ctx context.Context, id string, paths []string, w io.Writer) error {
	return d.call(ctx, false, func(c *driverplugin.Client) error { return c.ReviewGet(ctx, id, paths, w) })
}

// diskFile returns the disk image file of a sandbox (backend.DiskMover).
// The file must be in the data folder of the sandbox.
func (d *Driver) diskFile(id string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), diskFileTimeout)
	defer cancel()
	if !driverplugin.ValidID(id) {
		return "", d.errorf(driverplugin.ErrInvalid, "the sandbox ID must be 12 lower-case hex digits")
	}
	var p string
	err := d.call(ctx, true, func(c *driverplugin.Client) error {
		var err error
		p, err = c.DiskFile(ctx, id)
		return err
	})
	if err != nil {
		return "", err
	}
	if err := checkEndpoint(p, filepath.Join(d.data, id)); err != nil {
		return "", d.errorf(driverplugin.ErrInvalid, "the disk file: %v", err)
	}
	return p, nil
}

// The optional interfaces that depend on a capability with no method to
// ask: the daemon finds them with a type assertion. variant returns a
// value that has only the methods of the capabilities of the plug-in.

type exportMethods struct{ d *Driver }

func (m exportMethods) ExportChanges(ctx context.Context, id string, o backend.ExportOptions, w io.Writer) (backend.ExportStats, error) {
	return m.d.exportChanges(ctx, id, o, w)
}

type reviewMethods struct{ d *Driver }

func (m reviewMethods) ReviewList(ctx context.Context, id string, w io.Writer) error {
	return m.d.reviewList(ctx, id, w)
}

func (m reviewMethods) ReviewGet(ctx context.Context, id string, paths []string, w io.Writer) error {
	return m.d.reviewGet(ctx, id, paths, w)
}

type moverMethods struct{ d *Driver }

func (m moverMethods) DiskFile(id string) (string, error) { return m.d.diskFile(id) }

// variant returns the backend.Driver of d for the capabilities of info.
func variant(d *Driver, info driverplugin.Info) backend.Driver {
	e := info.Has(driverplugin.CapChangeExport)
	r := info.Has(driverplugin.CapReviewRead)
	m := info.Has(driverplugin.CapDiskFile)
	x, y, z := exportMethods{d}, reviewMethods{d}, moverMethods{d}
	switch {
	case e && r && m:
		return struct {
			*Driver
			exportMethods
			reviewMethods
			moverMethods
		}{d, x, y, z}
	case e && r:
		return struct {
			*Driver
			exportMethods
			reviewMethods
		}{d, x, y}
	case e && m:
		return struct {
			*Driver
			exportMethods
			moverMethods
		}{d, x, z}
	case r && m:
		return struct {
			*Driver
			reviewMethods
			moverMethods
		}{d, y, z}
	case e:
		return struct {
			*Driver
			exportMethods
		}{d, x}
	case r:
		return struct {
			*Driver
			reviewMethods
		}{d, y}
	case m:
		return struct {
			*Driver
			moverMethods
		}{d, z}
	}
	return d
}
