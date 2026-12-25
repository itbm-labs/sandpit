//go:build !unix

package diskcopy

// syncDir does nothing: the system cannot sync a folder.
func syncDir(string) error { return nil }
