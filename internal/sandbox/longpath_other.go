//go:build !windows

package sandbox

// longHostPath returns p: only Windows has short names.
func longHostPath(p string) string { return p }
