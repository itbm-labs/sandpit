// Package overlay reads and changes the upper layer of an overlayfs mount.
//
// Review mode puts the workspace of a sandbox in an overlay. The host
// workspace is the lower layer, and the writes of the sandbox go to the
// upper layer. A template save turns the upper layer of the root file
// system into an image layer. Both read the upper layer with Walk:
//
//   - Walk lists the entries of an upper layer. It never follows a
//     symbolic link and never goes into another file system.
//   - ReviewList gives the entries as guestproto.ReviewEntry values, with
//     the SHA-256 of the files.
//   - WriteReviewList writes these values as guestproto.ReviewBatch frames
//     (the stream of guestproto.OpReviewList).
//   - WriteBootList keeps the list of a start in a file, before the overlay
//     is mounted (the stream of guestproto.OpReviewBoot).
//   - ReviewTar writes the named entries as a tar stream (the stream of
//     guestproto.OpReviewGet).
//   - Prune removes the entries that apply copied to the host, or that the
//     user discarded, before the overlay is mounted again.
//   - MountOptions gives the mount options of the review overlay.
//   - WriteLayer writes the upper layer as an uncompressed OCI image layer
//     (a tar stream) for a template save.
//
// The functions that touch files work only on Linux. On other systems they
// return an error.
//
// # Upper layer format
//
// Overlayfs keeps its data in extended attributes. Their prefix is
// "trusted.overlay." for a normal mount, and "user.overlay." for a mount
// with the userxattr option (a mount in a user namespace, and all gVisor
// review overlays). The UserXattr option selects one prefix. The functions
// never read the other prefix, so a sandbox cannot plant "user.overlay."
// attributes that a "trusted.overlay." reader then obeys.
//
//   - A whiteout is a character device 0/0, or a zero-size regular file
//     with the "whiteout" attribute (kernel 6.7 and later). It removes the
//     lower entry of the same path.
//   - A folder is opaque when its "opaque" attribute is "y". An opaque
//     folder hides all lower entries under its path. The value "x" only
//     tells that the folder has whiteouts of the second form, so it is not
//     opaque.
//   - A "redirect" attribute on a folder or a file names another lower
//     path, and a "metacopy" attribute on a file tells that its data is in
//     the lower layer. The review overlay turns both features off
//     (redirect_dir=nofollow, metacopy=off), but an upper layer from
//     another mount can have them.
//
// All data in an upper layer can come from the sandbox, so it is
// untrusted.
package overlay

import (
	"errors"
	"time"
)

// EntryType is the type of an entry of the upper layer. The values are the
// same as the entry types of guestproto.ReviewEntry.
type EntryType string

// The entry types.
const (
	// TypeFile is a regular file.
	TypeFile EntryType = "file"
	// TypeDir is a folder.
	TypeDir EntryType = "dir"
	// TypeSymlink is a symbolic link.
	TypeSymlink EntryType = "symlink"
	// TypeWhiteout is a whiteout of either form.
	TypeWhiteout EntryType = "whiteout"
	// TypeOther is a FIFO, a socket or a device other than a whiteout.
	TypeOther EntryType = "other"
)

// MaxPath is the largest length of an entry path in bytes. Walk refuses an
// upper layer with a longer path.
const MaxPath = 4096

// Entry is one entry of the upper layer.
type Entry struct {
	// Path is relative to the upper layer, with "/" between the names,
	// for example "src/main.go". It holds the names as the file system
	// gives them, so it can have bytes that are not valid UTF-8.
	Path string
	// Type is the type of the entry.
	Type EntryType
	// Mode is the st_mode of the entry: the file type bits and the
	// permission bits (07777).
	Mode uint32
	// UID and GID are the owner of the entry.
	UID, GID int
	// Size is the st_size of the entry. For a file, it is the size of the
	// data.
	Size int64
	// Link is the target of a symbolic link.
	Link string
	// Rdev is the device number of a device.
	Rdev uint64
	// Ino and Nlink are the inode number and the number of hard links.
	Ino, Nlink uint64
	// AccessTime, ModTime and ChangeTime are the times of the entry.
	AccessTime, ModTime, ChangeTime time.Time
	// BirthTime is the time when the entry was made. It is zero when the
	// file system does not give it.
	BirthTime time.Time
	// Opaque tells that a folder hides all lower entries under its path.
	Opaque bool
	// Redirect tells that a folder or a file has a redirect attribute.
	Redirect bool
	// Metacopy tells that a file has a metacopy attribute: its data is in
	// the lower layer.
	Metacopy bool
	// RawName tells that a name of Path, or the link target, is not
	// valid UTF-8 or has a backslash. Review mode cannot show such an
	// entry exactly.
	RawName bool
}

// Perm gives the permission bits of the entry, with the setuid, setgid and
// sticky bits (07777).
func (e Entry) Perm() uint32 { return e.Mode & 0o7777 }

// WalkOptions are the options of Walk.
type WalkOptions struct {
	// UserXattr selects the "user.overlay." attributes. Otherwise Walk
	// reads the "trusted.overlay." attributes.
	UserXattr bool
	// MaxEntries is the largest number of entries that Walk gives. Walk
	// then stops and returns true. Zero or less means no limit.
	MaxEntries int
	// Exclude holds paths that Walk skips, with all entries under them.
	// A path is relative to the upper layer, and a leading "/" is
	// removed, so "/home/agent/.cache" and "home/agent/.cache" are the
	// same.
	Exclude []string
}

// ReviewOptions are the options of ReviewList.
type ReviewOptions struct {
	// UserXattr selects the "user.overlay." attributes, as for Walk.
	UserXattr bool
	// MaxEntries is the largest number of entries. Zero or less, or more
	// than guestproto.MaxReviewEntries, means
	// guestproto.MaxReviewEntries.
	MaxEntries int
	// HashBudget is the largest number of file bytes that ReviewList
	// hashes. A file that is larger than the rest of the budget gets no
	// SHA-256, but a smaller file after it does. Zero means
	// guestproto.MaxReviewHashBytes, and less than zero turns hashing
	// off.
	HashBudget int64
}

// LayerOptions are the options of WriteLayer.
type LayerOptions struct {
	// Exclude holds paths that WriteLayer leaves out, with all entries
	// under them, as for WalkOptions.Exclude. The upper layer of a root
	// file system is the root folder of the guest, so a guest path such
	// as "/home/agent/.cache" works.
	Exclude []string
	// MapOwner maps the owner of an entry to the owner in the layer. When
	// it returns false, WriteLayer stops with an error. Nil keeps the
	// owners of the upper layer.
	MapOwner func(uid, gid int) (int, int, bool)
	// UserXattr selects the "user.overlay." attributes, as for Walk.
	UserXattr bool
	// MaxBytes is the largest size of the tar stream in bytes. Zero or
	// less means no limit.
	MaxBytes int64
	// MaxEntries is the largest number of tar entries. WriteLayer also
	// reads at most this number of entries of the upper layer. Zero or
	// less means no limit.
	MaxEntries int64
}

// LayerStats is the result of WriteLayer.
type LayerStats struct {
	// Entries is the number of tar entries that WriteLayer wrote.
	Entries int64 `json:"entries"`
	// Bytes is the size of the tar stream in bytes.
	Bytes int64 `json:"bytes"`
	// Skipped holds the paths of the entries that an image layer cannot
	// hold, relative to the upper layer: sockets, devices, and names that
	// start with ".wh.". It holds at most MaxSkipped paths. The paths
	// come from the sandbox and are untrusted.
	Skipped []string `json:"skipped,omitempty"`
}

// MaxSkipped is the largest number of paths in LayerStats.Skipped.
const MaxSkipped = 100

var (
	// ErrRedirect tells that the upper layer has a redirect or a metacopy
	// attribute. A layer cannot hold such an entry, because its data or
	// its name is in the lower layer.
	ErrRedirect = errors.New("this kernel renamed a template folder; Sandpit cannot save it")
	// ErrLimit tells that the layer is larger than LayerOptions.MaxBytes
	// or LayerOptions.MaxEntries.
	ErrLimit = errors.New("the changes are larger than the limit of a layer")
)
