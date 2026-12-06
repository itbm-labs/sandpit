//go:build !unix && !windows

package paths

import "os"

// ownerOf cannot read the owner of a file on this system.
func ownerOf(os.FileInfo) (int, bool) { return 0, false }

// othersCanWrite cannot read the access of other users on this system.
func othersCanWrite(os.FileInfo) bool { return false }
