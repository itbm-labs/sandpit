package mountpoint

import "io/fs"

// owner returns no owner: a file on Windows has no user ID.
func owner(fs.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }
