//go:build !linux && !darwin

package gitsnap

import (
	"io/fs"
	"os"
)

// openNoBlock is zero: Windows has no FIFO in a folder.
const openNoBlock = 0

// owner gives no owner: the new files get the user of the daemon.
func owner(*os.Root) (uid, gid int, ok bool) { return 0, 0, false }

// keyOf returns the state of a file for a check of a later change. The
// host gives no change time, so the key is not strong.
func keyOf(fi fs.FileInfo) (k fileKey, strong bool) {
	return fileKey{mode: fi.Mode(), size: fi.Size(), mtime: fi.ModTime().UnixNano()}, false
}
