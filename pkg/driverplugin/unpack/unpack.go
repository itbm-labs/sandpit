// Package unpack extracts OCI image layers into a folder, safely. It is
// the unpacker of the built-in drivers. A driver plug-in can use it in its
// UnpackLayers call.
//
// The layers come from a registry, so they are untrusted. The unpacker
// refuses paths that leave the target folder. It never follows a symbolic
// link in the target while it writes. It applies OCI whiteouts
// (".wh.<name>" and ".wh..wh..opq"). It does all file operations through
// os.Root. These are the rules for tar entries:
//
//   - A name with a NUL byte or a ".." element is refused. A leading "/"
//     is removed, so an absolute name is relative to the target folder.
//   - A parent folder of an entry must be a real folder. The unpacker
//     makes missing parent folders. A parent that is a symbolic link or a
//     file is refused.
//   - An entry replaces an existing file of a different type. A folder
//     entry over an existing folder only changes the metadata.
//   - A hard link must point to a file that exists in the target folder.
//   - Symbolic link targets are kept as they are. The unpacker never
//     follows them.
//   - The unpacker makes character and block devices only when the
//     process may make them. Otherwise it skips them. Options.SkipDevices
//     skips them and FIFOs always.
//   - Only "user.*" extended attributes are applied, and only when the
//     file system accepts them. The unpacker skips "user.overlay.*".
//   - The total size of the extracted files is limited (Options.MaxBytes).
package unpack

import (
	"context"
	"io"

	"github.com/itbm-labs/sandpit/internal/templates/unpack"
)

// DefaultMaxBytes is the default limit of the bytes that one call writes.
const DefaultMaxBytes = unpack.DefaultMaxBytes

// Options configure Layers and Tar.
//
// Chown maps the uid and gid of a tar entry to the owner that the file
// gets. It returns false to keep the current owner. Nil means no chown.
// SkipDevices skips character and block devices and FIFOs. Set it when the
// process cannot make device nodes (no root). MaxBytes limits the total
// size of the regular files that one call writes. Zero means
// DefaultMaxBytes.
type Options = unpack.Options

// Layers extracts each layer blob file into dst, in order. A blob is a
// tar, a gzip tar or a zstd tar. Layers finds the compression from the
// magic bytes. Check the digest of each blob before the call: Layers does
// not check it.
func Layers(ctx context.Context, blobs []string, dst string, opts Options) error {
	return unpack.Layers(ctx, blobs, dst, opts)
}

// Tar extracts one uncompressed tar stream into dst.
func Tar(ctx context.Context, r io.Reader, dst string, opts Options) error {
	return unpack.Tar(ctx, r, dst, opts)
}
