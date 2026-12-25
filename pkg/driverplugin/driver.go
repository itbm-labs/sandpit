package driverplugin

import (
	"context"
	"io"
	"path/filepath"
	"time"
)

// ProtocolVersion is the version of the plug-in protocol. It is also the
// protocol version of the go-plugin handshake.
const ProtocolVersion = 1

// Kind is the type of isolation of a plug-in. The daemon shows it. A kind
// is 1 to 64 lower-case letters, digits, "-", "_" and ".", and starts with
// a letter.
type Kind string

// Common kinds.
const (
	// KindMicroVM is a virtual machine with its own kernel.
	KindMicroVM Kind = "microvm"
	// KindContainer is an isolated process tree on the host kernel, for
	// example gVisor.
	KindContainer Kind = "container"
	// KindRemote is a guest on another computer.
	KindRemote Kind = "remote"
)

// Capability is an optional feature of a plug-in. The words have the same
// form as a Kind.
type Capability string

// Capabilities. The daemon uses an optional feature only when Info lists
// its capability. The SDK adds the capability of each optional interface
// that the driver implements. A driver lists CapBaseDisk,
// CapDeviceDiskLimit and CapShadowFile itself.
const (
	// CapBaseDisk: the guest boots from the read-only base disk of the
	// template (Image.BaseDisk), not from an unpacked root file system.
	// A driver with this capability must also implement DiskBuilder.
	CapBaseDisk Capability = "base_disk"
	// CapDeviceDiskLimit: the read-write disk of the sandbox is a device
	// of Resources.DiskBytes. The guest gets ENOSPC at the limit, and the
	// sandbox continues to run.
	CapDeviceDiskLimit Capability = "device_disk_limit"
	// CapChangeExport: the driver implements ChangeExporter.
	CapChangeExport Capability = "change_export"
	// CapReviewRead: the driver implements ReviewReader.
	CapReviewRead Capability = "review_read"
	// CapDiskBuild: the driver implements DiskBuilder.
	CapDiskBuild Capability = "disk_build"
	// CapTreeRemove: the driver implements TreeRemover.
	CapTreeRemove Capability = "tree_remove"
	// CapDiskFile: the driver implements DiskMover.
	CapDiskFile Capability = "disk_file"
	// CapShadowFile: the driver can put a file over a guest path
	// (Shadow.File).
	CapShadowFile Capability = "shadow_file"
)

// Host tells a plug-in about the daemon that runs it. The daemon gives it
// with Driver.Info each time that it starts the plug-in.
type Host struct {
	// Name is the backend name of the plug-in in the settings of the
	// daemon (drivers.plugins). The helper of each sandbox sends it as
	// the backend of its hello (helperkit.Options.Backend). The daemon
	// refuses a helper with another backend.
	Name string
	// Version is the Sandpit version of the daemon.
	Version string
	// Protocol is the plug-in protocol version of the daemon.
	Protocol int
	// SandboxesDir is the folder that holds the data folders of the
	// sandboxes.
	SandboxesDir string
	// RuntimeDir is the folder that holds the runtime folders of the
	// sandboxes.
	RuntimeDir string
	// StateDir is a folder for the files of the plug-in itself. It can be
	// empty.
	StateDir string
}

// SandboxDataDir returns the data folder of the sandbox id. Spec.DataDir
// has this value. It returns false for a bad ID or with no SandboxesDir.
func (h Host) SandboxDataDir(id string) (string, bool) {
	if !ValidID(id) || h.SandboxesDir == "" {
		return "", false
	}
	return filepath.Join(h.SandboxesDir, id), true
}

// SandboxRuntimeDir returns the runtime folder of the sandbox id.
// Spec.RuntimeDir has this value. It returns false for a bad ID or with no
// RuntimeDir.
func (h Host) SandboxRuntimeDir(id string) (string, bool) {
	if !ValidID(id) || h.RuntimeDir == "" {
		return "", false
	}
	return filepath.Join(h.RuntimeDir, id), true
}

// Info describes a plug-in.
type Info struct {
	// Protocol is the plug-in protocol version. The SDK sets it to
	// ProtocolVersion.
	Protocol int
	// Kind is the type of isolation. It must be set.
	Kind Kind
	// Capabilities are the optional features of the plug-in.
	Capabilities []Capability
	// Version is the version of the plug-in program, at most 128 bytes.
	Version string
}

// Has tells if the plug-in has the capability c.
func (i Info) Has(c Capability) bool {
	for _, x := range i.Capabilities {
		if x == c {
			return true
		}
	}
	return false
}

// Driver is an isolation backend in a plug-in. It mirrors the interface of
// the built-in drivers. The methods must be safe for concurrent use. An
// error that wraps ErrNotRunning tells that the sandbox does not run. A
// method that the driver does not support returns an error that wraps
// ErrUnsupported.
type Driver interface {
	// Info gets the host information and returns the kind, the
	// capabilities and the version of the plug-in. The daemon calls it
	// first, each time that it starts the plug-in.
	Info(ctx context.Context, host Host) (Info, error)
	// Check tells if the backend works on this host, and why not.
	Check(ctx context.Context) Check
	// Prepare makes the disk of a new sandbox. It is idempotent.
	Prepare(ctx context.Context, spec *Spec) error
	// Start starts the helper and the guest. It returns when the helper
	// socket accepts connections and the guest agent answers OpHello, or
	// when ctx ends. The helper and the guest keep running when the
	// plug-in or the daemon stops.
	Start(ctx context.Context, spec *Spec) error
	// Stop asks the guest to stop, waits up to timeout, then kills the
	// guest and the helper. With a timeout of 0, the processes in the guest
	// get no time to stop. In a shutdown request to a helper or to the
	// guest agent, 0 means the default time, so send 1 millisecond.
	Stop(ctx context.Context, id string, timeout time.Duration) error
	// Remove deletes the disk of a stopped sandbox.
	Remove(ctx context.Context, id string) error
	// Status returns the run status. It finds helpers that an earlier
	// plug-in process started.
	Status(ctx context.Context, id string) (Status, error)
	// Endpoints returns the sockets of a running sandbox. Each one is an
	// absolute path in the runtime folder of the sandbox, with no control
	// character. It returns an error that wraps ErrNotRunning for a
	// sandbox that does not run.
	Endpoints(ctx context.Context, id string) (Endpoints, error)
	// DiskUsage returns the bytes that the sandbox disk uses on the host.
	DiskUsage(ctx context.Context, id string) (int64, error)
	// UnpackLayers unpacks image layer blobs (tar, tar+gzip or tar+zstd,
	// in order) into dst, with the file owners that the guest must see.
	// Package unpack does this safely.
	UnpackLayers(ctx context.Context, layers []string, dst string) error
}

// ChangeExporter is an optional interface of a Driver (CapChangeExport).
type ChangeExporter interface {
	// ExportChanges writes the changes of the stopped sandbox id to its
	// root file system to w as one OCI layer (an uncompressed tar
	// stream). It refuses a running sandbox.
	ExportChanges(ctx context.Context, id string, o ExportOptions, w io.Writer) (ExportStats, error)
}

// ReviewReader is an optional interface of a Driver (CapReviewRead).
type ReviewReader interface {
	// ReviewList writes the entries of the upper layer of the review
	// overlay of the stopped sandbox id to w, as review batch frames of
	// the guest protocol. It refuses a running sandbox.
	ReviewList(ctx context.Context, id string, w io.Writer) error
	// ReviewGet writes a tar stream of the named entries of the upper
	// layer to w, as the guest agent does. It refuses a running sandbox.
	ReviewGet(ctx context.Context, id string, paths []string, w io.Writer) error
}

// DiskBuilder is an optional interface of a Driver (CapDiskBuild). A
// driver with CapBaseDisk must implement it.
type DiskBuilder interface {
	// BuildDisk writes an ext4 file system with the files of the layers
	// into the sparse file dst. It must not change the length of dst, and
	// it must not replace the file.
	BuildDisk(ctx context.Context, layers []Layer, dst string) error
}

// TreeRemover is an optional interface of a Driver (CapTreeRemove).
type TreeRemover interface {
	// RemoveTree removes a folder that can hold files of subordinate IDs,
	// for example a root file system that UnpackLayers made.
	RemoveTree(ctx context.Context, dir string) error
}

// DiskMover is an optional interface of a Driver (CapDiskFile).
type DiskMover interface {
	// DiskFile returns the path of the disk image file of the sandbox id:
	// an absolute path with no control character. The file need not
	// exist.
	DiskFile(ctx context.Context, id string) (string, error)
}

// interfaceCaps are the capabilities of the optional interfaces.
var interfaceCaps = []struct {
	c  Capability
	ok func(Driver) bool
}{
	{CapChangeExport, func(d Driver) bool { _, ok := d.(ChangeExporter); return ok }},
	{CapReviewRead, func(d Driver) bool { _, ok := d.(ReviewReader); return ok }},
	{CapDiskBuild, func(d Driver) bool { _, ok := d.(DiskBuilder); return ok }},
	{CapTreeRemove, func(d Driver) bool { _, ok := d.(TreeRemover); return ok }},
	{CapDiskFile, func(d Driver) bool { _, ok := d.(DiskMover); return ok }},
}
