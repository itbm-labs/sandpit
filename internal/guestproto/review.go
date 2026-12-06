package guestproto

// Review mode.
//
// In review mode, the workspace of a sandbox is an overlay. The host
// workspace is the lower layer, and the guest cannot write to it. The
// writes of the guest go to the upper layer. The guest agent reads the
// upper layer, and the daemon compares it with the host workspace. Only
// "sandpit apply" copies changes to the host.
//
// The guest agent shows the upper layer read-only at ReviewUpperDir, for
// root only. The microVM backends mount the host workspace at
// ReviewLowerDir, and stage 0 of sandpit-init mounts the overlay at
// BootReview.Path. The gVisor backend mounts the overlay on the host, in
// the helper.
//
// The streams of the review operations:
//
//   - OpReviewList: an OK Response frame, then ReviewBatch frames until a
//     batch has Done set.
//   - OpReviewGet: Request.Paths names the entries. An OK Response frame,
//     then a tar stream of the named entries of the upper layer, in the
//     sequence of the request, then EOF.
//
// All data from the guest is untrusted. A path in a ReviewEntry or in the
// tar stream can name any file, and a link target can point anywhere.

// Operations and feature of review mode.
const (
	// OpReviewList lists the entries of the upper layer. Feature:
	// FeatureReview.
	OpReviewList = "review.list"
	// OpReviewGet sends the named entries of the upper layer as a tar
	// stream. Feature: FeatureReview.
	OpReviewGet = "review.get"
	// FeatureReview is the feature of OpReviewList and OpReviewGet.
	FeatureReview = "review"
)

// Guest paths of review mode.
const (
	// ReviewDir is the guest folder of review mode. Sandpit makes it, so
	// a mount or a shadow folder must not cover it. ReviewDir is a guest
	// path. It is not an entry type: the entry type of a folder is
	// ReviewDirectory.
	ReviewDir = "/run/sandpit-review"
	// ReviewUpperDir is a read-only view of the upper layer. Only root
	// can read it.
	ReviewUpperDir = ReviewDir + "/upper"
	// ReviewLowerDir is the mount point of the host workspace, the lower
	// layer, in a microVM. The gVisor backend does not use it.
	ReviewLowerDir = ReviewDir + "/lower"
	// ReviewPruneName is the name of the prune list in the guest-files
	// folder of the sandbox and in the boot share. It is a JSON array of
	// ReviewPrune items.
	ReviewPruneName = "review-prune.json"
)

// Limits of review mode.
const (
	// MaxReviewEntries is the largest number of entries of one list. The
	// guest agent then stops and sets ReviewBatch.Truncated.
	MaxReviewEntries = 200000
	// MaxReviewBatch is the largest number of entries in one ReviewBatch.
	// Its JSON frame also has at most MaxFrame bytes, so a batch of long
	// paths has fewer entries.
	MaxReviewBatch = 1024
	// MaxReviewPath is the largest length of a path in bytes.
	MaxReviewPath = 4096
	// MaxReviewName is the largest length of one name of a path in bytes.
	MaxReviewName = 255
	// MaxReviewGetPaths is the largest number of paths of an OpReviewGet
	// request.
	MaxReviewGetPaths = 4096
	// MaxReviewPrune is the largest number of items in the prune list.
	MaxReviewPrune = 200000
	// MaxReviewHashBytes is the largest number of file bytes that the
	// guest agent hashes for one list. Files after this limit have no
	// SHA256.
	MaxReviewHashBytes int64 = 16 << 30
)

// Entry types of ReviewEntry.Type and ReviewPrune.Type.
const (
	// ReviewFile is a regular file.
	ReviewFile = "file"
	// ReviewDirectory is a folder. (The name ReviewDir is the guest
	// folder of review mode.)
	ReviewDirectory = "dir"
	// ReviewSymlink is a symbolic link.
	ReviewSymlink = "symlink"
	// ReviewWhiteout removes the lower entry of the same path.
	ReviewWhiteout = "whiteout"
	// ReviewOther is a FIFO, a socket or a device. Apply never copies it.
	ReviewOther = "other"
)

// ReviewEntry is one entry of the upper layer. The data comes from the
// guest and is untrusted.
type ReviewEntry struct {
	// Path is relative to the workspace, with "/" between the names, for
	// example "src/main.go".
	Path string `json:"path"`
	// Type is ReviewFile, ReviewDirectory, ReviewSymlink, ReviewWhiteout or
	// ReviewOther.
	Type string `json:"type"`
	// Mode holds the permission bits, the setuid, setgid and sticky bits
	// (07777).
	Mode uint32 `json:"mode,omitempty"`
	// Size is the size of a file in bytes.
	Size int64 `json:"size,omitempty"`
	// Link is the target of a symbolic link.
	Link string `json:"link,omitempty"`
	// Opaque tells that a folder hides all lower entries under its path.
	Opaque bool `json:"opaque,omitempty"`
	// Redirect tells that a folder has a redirect attribute of the
	// overlay. Apply refuses such a folder.
	Redirect bool `json:"redirect,omitempty"`
	// SHA256 is the hex SHA-256 of the content of a file. It is empty
	// for other types, and for files after MaxReviewHashBytes.
	SHA256 string `json:"sha256,omitempty"`
	// Since is the time in Unix nanoseconds when the entry came into the
	// upper layer: the birth time of the inode, else its change time.
	Since int64 `json:"since,omitempty"`
	// RawName tells that a name of the path is not valid UTF-8. Path then
	// has an escaped form, and apply refuses the entry.
	RawName bool `json:"raw_name,omitempty"`
}

// ReviewBatch is a frame of an OpReviewList stream. It has at most
// MaxReviewBatch entries.
type ReviewBatch struct {
	Entries []ReviewEntry `json:"entries"`
	// Done tells that this is the last batch of the list.
	Done bool `json:"done,omitempty"`
	// Truncated tells that the list stopped at MaxReviewEntries.
	Truncated bool `json:"truncated,omitempty"`
}

// ReviewConfig is Config.Review: the review overlay of the workspace.
type ReviewConfig struct {
	// Path is the guest path of the workspace, the merged view of the
	// overlay.
	Path string `json:"path"`
	// Upper is the guest folder that shows the upper layer, normally
	// ReviewUpperDir.
	Upper string `json:"upper"`
	// UserXattr tells that the overlay keeps its attributes in the
	// "user.overlay." namespace. Otherwise it uses "trusted.overlay.".
	UserXattr bool `json:"user_xattr,omitempty"`
}

// ReviewPrune is one item of the prune list. Before it mounts the overlay,
// the backend removes the upper entry of Path when its type, its SHA256 or
// its link target is still the same. Thus the entries that apply copied to
// the host, or that the user discarded, leave the upper layer.
type ReviewPrune struct {
	Path   string `json:"path"`
	Type   string `json:"type"`
	SHA256 string `json:"sha256,omitempty"`
	Link   string `json:"link,omitempty"`
}

// BootReview is BootConfig.Review: the review overlay of a microVM.
type BootReview struct {
	// Share is the tag of the share with the host workspace. The share is
	// read-only, and its path is ReviewLowerDir.
	Share string `json:"share"`
	// Path is the guest path of the merged view, the workspace path.
	Path string `json:"path"`
}
