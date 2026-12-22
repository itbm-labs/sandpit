//go:build linux || darwin

package fsevents

import (
	"os"
	"syscall"
)

// streamDirFlags are the flags to open a folder in reportTree. O_NOFOLLOW
// refuses a link, and O_DIRECTORY refuses a file that is not a folder.
const streamDirFlags = os.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW

// openStreamDir opens the folder dir of the root for reportTree. It does
// not follow a link.
func openStreamDir(r *os.Root, dir string) (*os.File, error) {
	return r.OpenFile(dir, streamDirFlags, 0)
}
