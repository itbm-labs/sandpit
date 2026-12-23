//go:build !linux

package unpack

import (
	"archive/tar"
	"errors"
	"os"
)

// errSkipDevice tells that the process may not make the device node.
var errSkipDevice = errors.New("device node skipped")

// mknodAt skips device nodes on this OS.
func mknodAt(*os.File, string, *tar.Header) error { return errSkipDevice }

// setXattrs does nothing on this OS.
func setXattrs(*os.File, map[string]string) {}
