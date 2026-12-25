// Package unpack extracts OCI image layers into a folder, safely.
//
// The layers come from a registry, so they are untrusted. The unpacker
// refuses paths that leave the target folder, never follows a symbolic link
// in the target while it writes, and applies OCI whiteouts (".wh.<name>" and
// ".wh..wh..opq"). It uses os.Root for all file operations.
//
// Rules for tar entries:
//
//   - A name with a NUL byte or a ".." element is refused. A leading "/" is
//     removed, so an absolute name is relative to the target folder.
//   - A parent folder of an entry must be a real folder. The unpacker makes
//     missing parent folders. A parent that is a symbolic link or a file is
//     refused.
//   - An entry replaces an existing file of a different type. A folder entry
//     over an existing folder only changes the metadata.
//   - A hard link must point to a file that exists in the target folder.
//   - Symbolic link targets are kept as they are. The unpacker never follows
//     them.
//   - The unpacker makes character and block devices only when the process
//     may make them. Otherwise it skips them. Options.SkipDevices skips them
//     and FIFOs always.
//   - Only "user.*" extended attributes are applied, and only when the file
//     system accepts them. The unpacker skips "user.overlay.*".
//   - The total size of the extracted files is limited (Options.MaxBytes).
package unpack

import (
	"context"
	"errors"
	"io"
)

// DefaultMaxBytes is the default limit of the bytes that one call writes.
const DefaultMaxBytes int64 = 64 << 30

// Options configure Layers.
type Options struct {
	// Chown maps the uid and gid of a tar entry to the owner that the file
	// gets. It returns false to keep the current owner. Nil means no chown.
	Chown func(uid, gid int) (int, int, bool)
	// SkipDevices skips character and block devices and FIFOs. Set it when
	// the process cannot make device nodes (no root).
	SkipDevices bool
	// MaxBytes limits the total size of the regular files that one call
	// writes. Zero means DefaultMaxBytes.
	MaxBytes int64
}

// Layers extracts each layer blob file into dst, in order. A blob is a tar,
// a gzip tar or a zstd tar; Layers detects the compression from the magic
// bytes. It decompresses the next layers while it writes one (ReadAhead).
func Layers(ctx context.Context, blobs []string, dst string, opts Options) error {
	return extractFolders(ctx, []Folder{{Dir: dst, Layers: blobs}}, opts, nil)
}

// Folder is one folder of a root file system that several folders give
// together, each above the one before it, as the layers of overlayfs.
type Folder struct {
	// Dir is the folder.
	Dir string `json:"dir"`
	// Layers are the blob files to extract into the folder, in order. A
	// folder with no layers is complete: it is only below the next ones.
	Layers []string `json:"layers,omitempty"`
}

// ErrNoStack is returned when the host cannot unpack an image into several
// folders, for example because overlayfs does not work there. Then the
// layers can go into one folder.
var ErrNoStack = errors.New("this host cannot unpack the layers into separate folders")

// Folders extracts the layers of each folder, in order. Before the first
// layer of the folder i, it calls target, which gives the folder to write
// to and a function that runs after the last layer. target puts the folder
// above the folders before it, so that the whiteouts and the hard links of
// a layer find the files of the lower layers. The limits of opts apply to
// all the folders together.
func Folders(ctx context.Context, folders []Folder, opts Options, target func(i int) (dir string, done func() error, err error)) error {
	return extractFolders(ctx, folders, opts, target)
}

// Tar extracts one uncompressed tar stream into dst.
func Tar(ctx context.Context, r io.Reader, dst string, opts Options) error {
	return extractTar(ctx, r, dst, opts)
}
