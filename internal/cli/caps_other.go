//go:build !linux

package cli

func hasFileCaps(string) bool { return false }
