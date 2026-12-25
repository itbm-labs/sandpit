//go:build !windows

package realpath

func long(p string) string { return p }
