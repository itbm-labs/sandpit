//go:build !windows

package atomicfile

// fileInUse tells if a rename failed because a program has the target open.
// Only Windows refuses such a rename.
func fileInUse(error) bool { return false }
