//go:build unix

package client

import "syscall"

// Open flags of WriteTar: a FIFO that replaces a file must not block the
// open, and a link that replaces the file src must not be followed.
const (
	openNonblock = syscall.O_NONBLOCK
	openNoFollow = syscall.O_NOFOLLOW
)

// setupOS sets no extra rules for ExtractTar on this OS.
func setupOS(*extractor) {}
