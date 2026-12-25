package backend

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrNoSnapshotPart is the error of ExportSnapshot when the driver cannot
// read a part of the disk on the host.
var ErrNoSnapshotPart = errors.New("the backend cannot read this part of the disk")

// Snapshotter is an optional interface of a Driver. A driver that
// implements it copies the disk state of a sandbox to a folder of the host,
// and puts such a copy in the place of the disk of a sandbox. The manager
// makes checkpoints and forks with it.
//
// The disk state is what the sandbox wrote: the upper layer of the root
// file system, the upper layer of the review overlay, the Docker storage
// and the shadow folders. It has no memory state, and it does not have the
// workspace of a sandbox in direct mode, which is a folder of the host.
//
// The form of the copy is private to the driver. A copy of one driver fits
// only sandboxes of the same driver with the same template.
type Snapshotter interface {
	// SnapshotDisk copies the disk state of the sandbox id to the folder
	// dir, which must be new. A running sandbox needs o.Pause.
	SnapshotDisk(ctx context.Context, id, dir string, o SnapshotOptions) (SnapshotStats, error)
	// CopySnapshot copies the snapshot folder src to the new folder dst.
	CopySnapshot(ctx context.Context, src, dst string, o SnapshotOptions) (SnapshotStats, error)
	// PlaceSnapshot moves the disk state from the snapshot folder dir to
	// the stopped sandbox id. The disk state that the sandbox had goes to
	// the folder old, which is then a snapshot folder too. With no old,
	// the sandbox must have no disk state. After a stop of the daemon in
	// the middle, the same call completes the work.
	PlaceSnapshot(ctx context.Context, id, dir, old string) error
	// RemoveSnapshot removes a snapshot folder, or a folder with snapshot
	// folders in it.
	RemoveSnapshot(ctx context.Context, dir string) error
	// SnapshotUsage returns the bytes that dir uses on the disk. A file
	// system with clones can count blocks that other files share.
	SnapshotUsage(ctx context.Context, dir string) (int64, error)
	// ExportSnapshot writes one part of a snapshot folder dir to w as one
	// OCI layer, as ChangeExporter does. With no dir, it reads the disk of
	// the stopped sandbox id. The error is ErrNoSnapshotPart when the
	// driver cannot read the part.
	ExportSnapshot(ctx context.Context, id, dir string, part SnapshotPart, o ExportOptions, w io.Writer) (ExportStats, error)
}

// SnapshotPart is a part of the disk state.
type SnapshotPart string

// Parts of the disk state that ExportSnapshot reads.
const (
	// SnapshotRoot is the upper layer of the root file system.
	SnapshotRoot SnapshotPart = "root"
	// SnapshotReview is the upper layer of the review overlay. Its paths
	// are relative to the workspace.
	SnapshotReview SnapshotPart = "review"
)

// SnapshotOptions are the options of a copy of a disk.
type SnapshotOptions struct {
	// Pause stops the writes of the guest, writes its data to the disk,
	// and returns the function that lets the guest continue. The driver
	// calls it one time, for the last step of the copy. Nil means that
	// the sandbox does not run.
	Pause func(ctx context.Context) (resume func(), err error)
	// Progress gets the bytes that the driver copied until now.
	Progress func(done int64)
	// LayersOnly leaves out the Docker storage and the shadow folders
	// when the driver keeps them in folders of their own. Such a copy is
	// only for ExportSnapshot.
	LayersOnly bool
}

// SnapshotStats tells what a copy of a disk did.
type SnapshotStats struct {
	// Bytes are the bytes that the driver read or cloned.
	Bytes int64
	// Cloned tells that the copy shares its blocks with the source.
	Cloned bool
	// Paused is the time for which the guest could not write.
	Paused time.Duration
}
