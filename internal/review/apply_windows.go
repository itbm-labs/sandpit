package review

import (
	"io/fs"
	"os"
)

// caseFold tells that the host file system can ignore case in names.
// Windows file systems normally do, so Apply refuses names that such a
// file system cannot tell apart. It is a variable for the tests.
var caseFold = true

// openNoBlock is zero: Windows has no FIFO in a folder.
const openNoBlock = 0

// hostOwner gives no owner: Windows gives each new entry the user of the
// daemon.
func hostOwner(*os.Root) owner { return owner{} }

// statOwner gives no IDs: Windows has no Unix user and group IDs.
func statOwner(fs.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }

// linkCount gives 1. Apply changes no mode of a file on Windows, so it does
// not need the number of hard links.
func linkCount(fs.FileInfo) uint64 { return 1 }
