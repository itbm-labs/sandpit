//go:build !unix

package templates

import "io/fs"

// fileUsage returns the size of a file.
func fileUsage(fi fs.FileInfo) (int64, [2]uint64, bool) {
	return fi.Size(), [2]uint64{}, false
}
