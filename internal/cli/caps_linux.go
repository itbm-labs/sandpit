//go:build linux

package cli

import "golang.org/x/sys/unix"

// hasFileCaps tells if a file has the security.capability attribute.
func hasFileCaps(path string) bool {
	n, err := unix.Getxattr(path, "security.capability", nil)
	return err == nil && n > 0
}
