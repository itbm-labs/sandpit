//go:build !unix && !windows

package cli

import "context"

// lockFile has no file lock on this system: Sandpit runs on Linux, macOS
// and Windows only. Two commands can then build the same template at the
// same time; the second import replaces the first.
func lockFile(context.Context, string, func()) (func(), error) {
	return func() {}, nil
}
