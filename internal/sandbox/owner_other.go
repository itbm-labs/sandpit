//go:build !unix

package sandbox

// fileOwner returns the owner of a file. Other systems have no UID.
func fileOwner(string) (uid, gid int, ok bool) { return 0, 0, false }
