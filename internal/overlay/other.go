//go:build !linux

package overlay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// errUnsupported is the error of each function on a system other than
// Linux.
var errUnsupported = fmt.Errorf("overlayfs on %s: %w", runtime.GOOS, errors.ErrUnsupported)

// Walk lists the entries of an upper layer. It works only on Linux.
func Walk(ctx context.Context, upper string, o WalkOptions, fn func(Entry, func() (*os.File, error)) error) (bool, error) {
	return false, errUnsupported
}

// ReviewList lists the entries of an upper layer for review mode. It
// works only on Linux.
func ReviewList(ctx context.Context, upper string, o ReviewOptions, fn func(guestproto.ReviewEntry) error) (bool, error) {
	return false, errUnsupported
}

// WriteReviewList writes the entries of an upper layer as review batches.
// It works only on Linux.
func WriteReviewList(ctx context.Context, upper string, o ReviewOptions, w io.Writer) (bool, error) {
	return false, errUnsupported
}

// WriteBootList writes the list of an upper layer to a file. It works only
// on Linux.
func WriteBootList(ctx context.Context, upper, dir, name string, userXattr bool) error {
	return errUnsupported
}

// RemoveBootList removes the list of WriteBootList. It works only on Linux.
func RemoveBootList(dir, name string) error { return errUnsupported }

// ReviewTar writes the named entries of an upper layer as a tar stream. It
// works only on Linux.
func ReviewTar(ctx context.Context, upper string, paths []string, userXattr bool, w io.Writer) error {
	return errUnsupported
}

// isWhiteoutFile tells if fi is a whiteout. Only Linux makes them.
func isWhiteoutFile(os.FileInfo) bool { return false }

// isOpaqueFolder tells if the folder p of r is opaque.
func isOpaqueFolder(*os.Root, string) (bool, error) { return false, errUnsupported }

// Prune removes entries of an upper layer before the mount. It works only
// on Linux.
func Prune(upper string, lowerFD int, list []guestproto.ReviewPrune, userXattr bool) (int, error) {
	return 0, errUnsupported
}

// WriteLayer writes an upper layer as an image layer. It works only on
// Linux.
func WriteLayer(ctx context.Context, upper string, o LayerOptions, w io.Writer) (LayerStats, error) {
	return LayerStats{}, errUnsupported
}
