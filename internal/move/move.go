// Package move reads and writes move bundles in the format "sandpit-move/1".
//
// A move bundle copies a stopped sandbox from one daemon to another daemon.
// It is one tar stream. The members come in this order:
//
//  1. sandpit-move.json: the manifest (Manifest), at most 1 MiB. It has the
//     settings of the sandbox and the names of its secrets. It never has a
//     secret value.
//  2. template/oci-layout, template/index.json and
//     template/blobs/sha256/<64 hex digits>: the template of the sandbox as
//     an OCI image layout. These members are optional.
//  3. The disk of the sandbox, in one of two forms:
//     - rootfs/<path>: the changes of the sandbox as the entries of one OCI
//     layer. Each entry keeps its tar header, with its PAX records,
//     extended attributes and whiteout names. Only the name gets the
//     prefix "rootfs/". The link target of a hard link stays the name in
//     the layer.
//     - disk/<16 hex digits>: one member for each extent of a sparse disk
//     image that can hold data. The hex digits give the offset of the
//     extent in the image. Each extent starts and ends on a 4 KiB
//     boundary. The extents come in rising order and do not overlap. The
//     holes between them read as zeros.
//  4. sandpit-move-end.json: the number of members between the manifest
//     and the end member, the bytes of the template blobs, of the layer
//     entries and of the disk extents, and the form of the disk (End).
//
// A stream with no end member, or with counts that are not the counts of
// the stream, is truncated (ErrTruncated).
//
// The bundle is untrusted data, also when it comes from a daemon of the
// same user, because the layer and the disk come from a guest. The Reader
// checks the order, the names, the types and the sizes of the members, and
// applies Limits. It does not check the content of a member. The caller
// gives the template files to a layoutstage.Stager, which checks each
// digest, and the layer entries to savelayer.Filter. The caller writes the
// disk extents into a new sparse file with WriteSparse. The host never
// reads the file system in a disk image: only the guest kernel mounts it.
//
// Errors never hold a secret value. An error about a layer entry names the
// entry by its number, because the names of layer entries come from the
// guest.
package move

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
)

// Format is the format of a move bundle.
const Format = "sandpit-move/1"

// The names of the members of a bundle.
const (
	// ManifestName is the first member: the manifest.
	ManifestName = "sandpit-move.json"
	// EndName is the last member: the counts of the stream.
	EndName = "sandpit-move-end.json"
	// TemplatePrefix starts the name of each file of the template layout.
	TemplatePrefix = "template/"
	// RootfsPrefix starts the name of each entry of the layer.
	RootfsPrefix = "rootfs/"
	// DiskPrefix starts the name of each extent of the disk image.
	DiskPrefix = "disk/"
)

// The forms of the disk of a sandbox.
const (
	// DiskFormatLayer is the changes of the sandbox as one OCI layer.
	DiskFormatLayer = "rootfs-layer"
	// DiskFormatImage is the read-write disk image of a microVM backend.
	DiskFormatImage = "disk-image"
)

// Limits of the format.
const (
	// MaxManifest is the largest manifest: 1 MiB.
	MaxManifest = 1 << 20
	// MaxDiskBytes is the largest disk image: 2 TiB.
	MaxDiskBytes int64 = 2 << 40
	// ExtentAlign is the alignment of the offset and the size of each
	// extent of a disk image: 4 KiB.
	ExtentAlign = 4096
	// MaxPath is the largest name or link target of a layer entry.
	MaxPath = savelayer.MaxPath
	// maxEnd is the largest end member.
	maxEnd = 4 << 10
)

var (
	// ErrFormat tells that the data is not a valid move bundle, for
	// example because a member has a bad name or comes in the wrong order.
	ErrFormat = errors.New("the data is not a valid move bundle")
	// ErrLimit tells that the bundle is larger than a limit.
	ErrLimit = errors.New("the move bundle is larger than the limit")
	// ErrTruncated tells that the stream ends before the end of the
	// bundle, or that the end member does not count the members of the
	// stream.
	ErrTruncated = errors.New("the move bundle is truncated")
)

// Limits are the limits of a Reader. A field that is zero or less, or more
// than the field of DefaultLimits, gets the value of DefaultLimits.
type Limits struct {
	// MaxManifest limits the size of the manifest member.
	MaxManifest int64
	// MaxTemplateFiles limits the number of template files.
	MaxTemplateFiles int
	// MaxTemplateBytes limits the bytes of the template blobs. The bytes
	// can also not be more than Manifest.TemplateBytes.
	MaxTemplateBytes int64
	// MaxLayerBytes limits the sum of the sizes of the layer entries.
	MaxLayerBytes int64
	// MaxLayerEntries limits the number of layer entries.
	MaxLayerEntries int64
	// MaxDiskBytes limits the size of the disk image (Disk.ImageBytes of
	// the manifest). The extents are always inside the image.
	MaxDiskBytes int64
}

// DefaultLimits returns the default and largest limits: the limits of
// layoutstage for the template, of savelayer for the layer, and
// MaxDiskBytes for the disk.
func DefaultLimits() Limits {
	return Limits{
		MaxManifest:      MaxManifest,
		MaxTemplateFiles: layoutstage.DefaultMaxFiles,
		MaxTemplateBytes: layoutstage.DefaultMaxBytes,
		MaxLayerBytes:    savelayer.DefaultMaxBytes,
		MaxLayerEntries:  savelayer.DefaultMaxEntries,
		MaxDiskBytes:     MaxDiskBytes,
	}
}

// normal gives the limits with the defaults filled in.
func (l Limits) normal() Limits {
	d := DefaultLimits()
	if l.MaxManifest <= 0 || l.MaxManifest > d.MaxManifest {
		l.MaxManifest = d.MaxManifest
	}
	if l.MaxTemplateFiles <= 0 || l.MaxTemplateFiles > d.MaxTemplateFiles {
		l.MaxTemplateFiles = d.MaxTemplateFiles
	}
	if l.MaxTemplateBytes <= 0 || l.MaxTemplateBytes > d.MaxTemplateBytes {
		l.MaxTemplateBytes = d.MaxTemplateBytes
	}
	if l.MaxLayerBytes <= 0 || l.MaxLayerBytes > d.MaxLayerBytes {
		l.MaxLayerBytes = d.MaxLayerBytes
	}
	if l.MaxLayerEntries <= 0 || l.MaxLayerEntries > d.MaxLayerEntries {
		l.MaxLayerEntries = d.MaxLayerEntries
	}
	if l.MaxDiskBytes <= 0 || l.MaxDiskBytes > d.MaxDiskBytes {
		l.MaxDiskBytes = d.MaxDiskBytes
	}
	return l
}

// End is the content of the end member. It counts the stream.
type End struct {
	// Entries is the number of members between the manifest and the end
	// member.
	Entries int64 `json:"entries"`
	// TemplateBytes is the sum of the sizes of the template blobs. It does
	// not count index.json and oci-layout.
	TemplateBytes int64 `json:"template_bytes"`
	// LayerBytes is the sum of the sizes of the layer entries.
	LayerBytes int64 `json:"layer_bytes"`
	// DiskBytes is the sum of the sizes of the disk extents.
	DiskBytes int64 `json:"disk_bytes"`
	// DiskFormat is the form of the disk in the bundle: DiskFormatLayer,
	// DiskFormatImage, or empty when the bundle has no disk. It tells the
	// form also when the bundle has no layer entry or no extent, for
	// example for a layer with no changes. When the end member does not
	// have it, the Reader fills it from the members.
	DiskFormat string `json:"disk_format,omitempty"`
}

// maxShown is the largest number of bytes of untrusted text in an error.
const maxShown = 128

// quote makes untrusted text safe for an error message: it replaces control
// characters, bidi controls and bad UTF-8 with "?", cuts the text to at
// most 128 bytes with "..." at the end, and quotes it.
func quote(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == ' ' || r == ' ' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = '?'
		}
		if b.Len()+utf8.RuneLen(r) > maxShown {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return fmt.Sprintf("%q", b.String())
}
