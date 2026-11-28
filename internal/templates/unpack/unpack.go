// Package unpack extracts OCI image layers into a folder, safely.
//
// The layers come from a registry, so they are untrusted. The unpacker
// refuses paths that leave the target folder, never follows a symbolic link
// in the target while it writes, and applies OCI whiteouts (".wh.<name>" and
// ".wh..wh..opq"). It uses os.Root for all file operations.
package unpack

import (
	"context"
	"io"
)

// Options configure Layers.
type Options struct {
	// Chown maps the uid and gid of a tar entry to the owner that the file
	// gets. It returns false to keep the current owner. Nil means no chown.
	Chown func(uid, gid int) (int, int, bool)
	// SkipDevices skips character and block devices and FIFOs. Set it when
	// the process cannot make device nodes (no root).
	SkipDevices bool
}

// Layers extracts each layer blob file into dst, in order. A blob is a tar,
// a gzip tar or a zstd tar; Layers detects the compression from the magic
// bytes.
func Layers(ctx context.Context, blobs []string, dst string, opts Options) error {
	return extractLayers(ctx, blobs, dst, opts)
}

// Tar extracts one uncompressed tar stream into dst.
func Tar(ctx context.Context, r io.Reader, dst string, opts Options) error {
	return extractTar(ctx, r, dst, opts)
}
