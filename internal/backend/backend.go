// Package backend defines the isolation backend interface.
//
// A backend starts one jailed helper process and one guest for each sandbox.
// The backends are gvisor (gVisor on Linux hosts), libkrun (a microVM on
// KVM), vz (a microVM with Virtualization.framework on macOS) and openvmm
// (a microVM with OpenVMM on Windows). Built-in drivers implement Driver;
// other drivers are gRPC plug-ins (package internal/backend/plugin).
//
// A driver can also implement optional interfaces:
//
//   - DiskImager: the guest boots from the read-only base disk of the
//     template (Image.BaseDisk), not from an unpacked root file system.
//   - DiskStacker: the driver can start a sandbox from a base disk and a
//     second disk above it (Image.LayersDisk).
//   - RootfsStacker: the driver can start a sandbox from an unpacked root
//     file system in several folders (Image.RootfsDirs).
//   - DeviceDiskLimit: the size of the disk device is the disk limit. The
//     guest gets ENOSPC at the limit, and the sandbox continues to run.
//   - DiskGrower: a driver with a disk device can make the disk of a
//     sandbox larger.
//   - ChangeExporter: the driver writes the changes of a stopped sandbox
//     to its root file system as one OCI layer.
//   - ReviewReader: the driver reads the upper layer of the review
//     overlay of a stopped sandbox.
//   - LiveReviewReader: a ReviewReader that also reads the upper layer of
//     a running sandbox on the host.
//   - DiskMover: the driver keeps the read-write disk of a sandbox in
//     one file, so that a move to another host can copy the disk image.
//   - Snapshotter: the driver copies the disk state of a sandbox to a
//     folder of the host, and puts such a copy back (snapshot.go).
//
// The microVM driver (package backend/microvm, the backends libkrun, vz
// and openvmm) implements DiskImager, DiskStacker, DeviceDiskLimit,
// DiskGrower and ChangeExporter (with an export VM). It also implements
// templates.DiskBuilder and templates.LayersDiskBuilder: it makes the disks
// of the templates. The gVisor driver implements RootfsStacker,
// ChangeExporter and LiveReviewReader. The two drivers implement
// Snapshotter.
package backend

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/ownership"
)

// ErrNotRunning is returned when the sandbox does not run.
var ErrNotRunning = errors.New("sandbox does not run")

// Mount is a host folder in the guest.
type Mount struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	ReadOnly    bool   `json:"read_only,omitempty"`
	// Review tells that the mount is the lower layer of the review
	// overlay at Destination. Only Mounts[0] of a sandbox in review mode
	// has it, and it is also ReadOnly.
	Review bool `json:"review,omitempty"`
}

// Shadow puts a sandbox-local folder or file over a guest path.
type Shadow struct {
	// Index is the number of the folder of the sandbox: HostDir ends with
	// it. A folder keeps its number for the life of the sandbox.
	Index int `json:"index"`
	// GuestPath is the absolute guest path, for example
	// /home/me/src/app/node_modules.
	GuestPath string `json:"guest_path"`
	// HostDir is the sandbox-local host folder that holds the data. With
	// File, it is the file with the data.
	HostDir string `json:"host_dir"`
	// File tells that the shadow is a file, for example over a .env file.
	File bool `json:"file,omitempty"`
}

// Resources are the limits of a sandbox.
type Resources struct {
	CPUs        int   `json:"cpus"`
	MemoryBytes int64 `json:"memory_bytes"`
	DiskBytes   int64 `json:"disk_bytes"`
}

// Image is the template image of a sandbox.
type Image struct {
	Ref    string `json:"ref"`
	Digest string `json:"digest"`
	// RootfsDir is the unpacked, read-only root file system of the template.
	// All sandboxes of the template share it.
	RootfsDir string `json:"rootfs_dir"`
	// RootfsDirs are the folders of a root file system that has several
	// folders, the lowest first: each folder has only what its layers
	// change, as the layers of overlayfs. The templates share the lower
	// folders. Only a RootfsStacker driver gets them, and then RootfsDir
	// is empty.
	RootfsDirs []string `json:"rootfs_dirs,omitempty"`
	// Env is the image environment, KEY=VALUE.
	Env []string `json:"env,omitempty"`
	// BaseDisk is the read-only base disk of the template: an ext4 image
	// file. All sandboxes of the template share it. Only a DiskImager
	// driver uses it. It is empty for the other drivers.
	BaseDisk string `json:"base_disk,omitempty"`
	// LayersDisk is a second read-only disk above BaseDisk, with the
	// changes of the upper layers of the template. BaseDisk then has only
	// the lower layers, and other templates share it. Only a DiskStacker
	// driver gets it. It is empty when BaseDisk has all the layers.
	LayersDisk string `json:"layers_disk,omitempty"`
}

// Rootfs returns the folders of the unpacked root file system, the lowest
// first. It is empty for an image that has none.
func (i Image) Rootfs() []string {
	if i.RootfsDir != "" {
		return []string{i.RootfsDir}
	}
	return slices.Clone(i.RootfsDirs)
}

// Spec is everything that a backend needs to start a sandbox.
type Spec struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Image Image  `json:"image"`
	// Mounts are the workspace mounts and extra mounts, primary first.
	Mounts  []Mount  `json:"mounts"`
	Shadows []Shadow `json:"shadows,omitempty"`
	// Resources are the limits.
	Resources Resources `json:"resources"`
	// Guest is written to guestproto.ConfigPath.
	Guest guestproto.Config `json:"guest"`
	// CACertPEM is written to guestproto.CACertPath.
	CACertPEM []byte `json:"-"`
	// DataDir is the persistent folder of the sandbox (its disk).
	DataDir string `json:"data_dir"`
	// RuntimeDir is the runtime folder of the sandbox (sockets).
	RuntimeDir string `json:"runtime_dir"`
	// Docker turns on Docker Engine support in the guest.
	Docker bool `json:"docker"`
	// ReviewPrune is the prune list of the review overlay (see
	// guestproto.ReviewPrune). The backend applies it to the upper layer
	// before it mounts the overlay.
	ReviewPrune []guestproto.ReviewPrune `json:"review_prune,omitempty"`
}

// Check is the result of an availability check.
type Check struct {
	Name      string            `json:"name"`
	Available bool              `json:"available"`
	Reason    string            `json:"reason,omitempty"`
	Limited   []string          `json:"limited,omitempty"`
	Details   map[string]string `json:"details,omitempty"`
}

// State is the run state.
type State string

// States.
const (
	StateRunning State = "running"
	StateStopped State = "stopped"
)

// FeatureResourceLimits is the limited feature of a sandbox whose CPU,
// memory and process limits do not apply. The disk limit of the manager
// still applies.
const FeatureResourceLimits = "resource-limits"

// Reasons of the end of a sandbox (Status.StopReason).
const (
	// StopReasonMemoryLimit: the sandbox needed more than its memory limit.
	StopReasonMemoryLimit = "memory-limit"
	// StopReasonHostMemory: the host had no free memory.
	StopReasonHostMemory = "host-memory"
)

// Status is the run status of a sandbox.
type Status struct {
	State     State     `json:"state"`
	HelperPID int       `json:"helper_pid,omitempty"`
	GuestPID  int       `json:"guest_pid,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	Message   string    `json:"message,omitempty"`
	// StopReason tells why a stopped sandbox ended when nobody stopped
	// it. It is empty when the backend does not know.
	StopReason string `json:"stop_reason,omitempty"`
	// LimitsApplied tells if the CPU, memory and process limits apply to
	// this run of a running sandbox. It is nil when the backend does not
	// know, for example for a sandbox that an earlier daemon started.
	LimitsApplied *bool `json:"limits_applied,omitempty"`
	// Unreachable tells that the helper runs, but that its runtime files
	// are gone (the system can remove a temporary folder). Nothing can
	// connect to it again, so the sandbox needs a stop and a start.
	Unreachable bool `json:"unreachable,omitempty"`
}

// Driver is an isolation backend.
type Driver interface {
	// Name is the backend name, for example "gvisor".
	Name() string
	// Check tells if the backend works on this host, and why not.
	Check(ctx context.Context) Check
	// Prepare makes the disk of a new sandbox. It is idempotent.
	Prepare(ctx context.Context, spec *Spec) error
	// Start starts the helper and the guest. It returns when the helper
	// socket accepts connections and the guest agent answers OpHello, or
	// when ctx ends. The helper and the guest keep running when the daemon
	// stops.
	Start(ctx context.Context, spec *Spec) error
	// Stop asks the guest to stop, waits up to timeout, then kills the guest
	// and the helper. With a timeout of 0 or less, the processes in the
	// guest get no time to stop: the guest kills them at once.
	Stop(ctx context.Context, id string, timeout time.Duration) error
	// Remove deletes the disk of a stopped sandbox.
	Remove(ctx context.Context, id string) error
	// Status returns the run status. It finds helpers that an earlier daemon
	// started.
	Status(ctx context.Context, id string) (Status, error)
	// DialHelper connects to the helper socket of a running sandbox.
	DialHelper(ctx context.Context, id string) (net.Conn, error)
	// DialGuest connects to the guest agent of a running sandbox.
	DialGuest(ctx context.Context, id string) (net.Conn, error)
	// DiskUsage returns the bytes that the sandbox disk uses.
	DiskUsage(ctx context.Context, id string) (int64, error)
	// UnpackLayers unpacks image layer blobs (tar, tar+gzip or tar+zstd, in
	// order) into dst, with the file owners that the guest must see. The
	// template store calls it.
	UnpackLayers(ctx context.Context, layers []string, dst string) error
}

// DiskImager is an optional interface of a Driver. A driver that
// implements it starts a sandbox from the base disk of the template
// (Image.BaseDisk), and not from an unpacked root file system
// (Image.RootfsDir). The microVM drivers implement it.
//
// Such a driver also makes the base disks: it implements
// templates.DiskBuilder with a builder VM. Before a start, the daemon
// gives the driver to templates.Store.EnsureDisk, and it sets
// Image.BaseDisk to the disk that EnsureDisk returns. (This package does
// not import package templates, so that the helper binary does not get
// the registry code.)
type DiskImager interface {
	// UsesBaseDisk tells that Start needs Image.BaseDisk. A DiskImager
	// returns true.
	UsesBaseDisk() bool
}

// DiskStacker is an optional interface of a DiskImager. A driver that
// implements it can start a sandbox from two disks of the template:
// Image.BaseDisk with the lower layers, and Image.LayersDisk with the
// changes of the others. It also makes the second disk: it implements
// templates.LayersDiskBuilder. The microVM drivers implement it.
type DiskStacker interface {
	// StacksDisks tells if a sandbox with this number of mounts can have
	// the second disk. A virtual machine can have a limit of devices, and
	// the disk and each mount are a device. When StacksDisks returns
	// false, the sandbox needs one disk with all the layers.
	StacksDisks(mounts int) bool
}

// RootfsStacker is an optional interface of a Driver. A driver that
// implements it can start a sandbox from a root file system in several
// folders (Image.RootfsDirs). The other drivers that start from an unpacked
// root file system need one folder (Image.RootfsDir).
//
// The gVisor driver implements it. It also makes these folders: it
// implements templates.StackUnpacker.
type RootfsStacker interface {
	// StacksRootfs tells that Start accepts Image.RootfsDirs. A
	// RootfsStacker returns true.
	StacksRootfs() bool
}

// ExportOptions are the options of ChangeExporter.ExportChanges.
type ExportOptions struct {
	// Exclude are the guest paths to leave out of the layer, for example
	// the workspace path.
	Exclude []string
	// MaxBytes is the largest size of the tar stream. Zero means no limit.
	MaxBytes int64
	// MaxEntries is the largest number of tar entries. Zero means no
	// limit.
	MaxEntries int64
}

// ExportStats is the result of ChangeExporter.ExportChanges.
type ExportStats struct {
	// Entries is the number of tar entries of the layer.
	Entries int64
	// Bytes is the number of bytes of the tar stream.
	Bytes int64
	// Skipped are the paths that the export left out, for example a
	// socket. They come from the sandbox and are untrusted.
	Skipped []string
}

// ChangeExporter is an optional interface of a Driver. A driver that
// implements it writes the changes of a stopped sandbox to its root file
// system as one OCI layer (an uncompressed tar stream). The daemon parses
// the layer again before it makes a template of it.
type ChangeExporter interface {
	// ExportChanges writes the layer of the sandbox id to w. It refuses a
	// running sandbox.
	ExportChanges(ctx context.Context, id string, o ExportOptions, w io.Writer) (ExportStats, error)
}

// ReviewReader is an optional interface of a Driver. A driver that
// implements it reads the upper layer of the review overlay of a stopped
// sandbox, with the same limits as the guest agent. The data comes from
// the sandbox and is untrusted.
type ReviewReader interface {
	// ReviewList writes the entries of the upper layer to w as
	// guestproto.ReviewBatch frames, as the guest agent does for
	// guestproto.OpReviewList. It refuses a running sandbox.
	ReviewList(ctx context.Context, id string, w io.Writer) error
	// ReviewGet writes a tar stream of the named entries of the upper
	// layer to w, as the guest agent does for guestproto.OpReviewGet. It
	// refuses a running sandbox.
	ReviewGet(ctx context.Context, id string, paths []string, w io.Writer) error
}

// LiveReviewReader is a ReviewReader that keeps the upper layer of the
// review overlay in a host folder. Its ReviewList and ReviewGet also read
// the upper layer of a running sandbox. A read on the host is much faster
// than a read through the guest agent, and works also when the guest does
// not answer. The sandbox can change the upper layer during the read, so
// the caller checks the content against the SHA-256 of the list.
type LiveReviewReader interface {
	ReviewReader
	// ReviewScan writes the entries of the upper layer to w as ReviewList
	// does, but the files have no SHA-256.
	ReviewScan(ctx context.Context, id string, w io.Writer) error
	// ReviewBoot writes the entries that the upper layer had at the last
	// start, after the prune and before the mount of the overlay, as the
	// guest agent does for guestproto.OpReviewBoot. It gives an error
	// that wraps fs.ErrNotExist when the last start made no list.
	ReviewBoot(ctx context.Context, id string, w io.Writer) error
}

// DeviceDiskLimit is an optional interface of a Driver. A driver that
// implements it applies the disk limit itself: the read-write disk of the
// sandbox is a device of Resources.DiskBytes. When the disk is full, the
// guest gets ENOSPC and the sandbox continues to run. The manager thus
// does not stop such a sandbox at the disk limit. DiskUsage still tells
// the disk space that the device uses on the host.
type DeviceDiskLimit interface {
	// DeviceDiskLimit tells that the disk limit is the size of the disk
	// device. A DeviceDiskLimit driver returns true.
	DeviceDiskLimit() bool
}

// OwnerFixer is an optional interface of a Driver. A driver that implements it
// can leave files on the host that belong to subordinate IDs of the user, for
// example files of guest root. GiveBack changes their owner to the user, at
// and under each path. It never follows a symbolic link. With a host that has
// no such files, the report is empty.
type OwnerFixer interface {
	GiveBack(ctx context.Context, paths []string, o ownership.Options) (ownership.Report, error)
}

// DiskGrower is an optional interface of a DeviceDiskLimit driver. Prepare
// of a driver that implements it makes the disk of a stopped sandbox larger
// when Resources.DiskBytes is more than its size, and the guest makes the
// file system larger at the start. No driver makes a disk smaller.
type DiskGrower interface {
	// GrowsDisk tells that the driver makes a disk larger. A DiskGrower
	// driver returns true.
	GrowsDisk() bool
}

// DiskMover is an optional interface of a Driver. A driver that implements
// it keeps the read-write disk of a sandbox in one disk image file. The
// manager moves a stopped sandbox to another host with this file when the
// source and the target driver implement DiskMover. Otherwise it moves the
// changes as one OCI layer (ChangeExporter).
type DiskMover interface {
	// DiskFile returns the path of the disk image file of the sandbox id.
	// The file need not exist: an import writes it before the first
	// start.
	DiskFile(id string) (string, error)
}
