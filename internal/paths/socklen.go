package paths

import (
	"fmt"
	"path/filepath"
	"runtime"
)

// helperSocketRoom is the room that the runtime folder must leave for the
// longest socket of each sandbox: <runtime>/sb/<id>/helper.sock.
const helperSocketRoom = len("/sb/0123456789ab/helper.sock")

// maxSocketPath returns the largest length in bytes of a Unix socket path
// on the system goos, or 0 when Sandpit does not check it. sun_path has 108
// bytes on Linux and 104 bytes on macOS, with the closing zero byte. On
// Windows, the API uses a named pipe, and the OpenVMM driver checks the
// sockets of the sandboxes.
func maxSocketPath(goos string) int {
	switch goos {
	case "windows":
		return 0
	case "linux":
		return 107
	default:
		return 103
	}
}

// LongDirError tells that the path of the runtime folder is too long for
// the sockets in it.
type LongDirError struct {
	Dir string
	// Max is the largest length of the path in bytes.
	Max int
}

func (e *LongDirError) Error() string {
	return fmt.Sprintf("the path of the runtime folder %s is too long: it has %d bytes, and the sockets in the folder allow at most %d",
		e.Dir, len(e.Dir), e.Max)
}

// Hint tells the user what to do.
func (e *LongDirError) Hint() string {
	return "Set SANDPIT_RUNTIME_DIR to a folder with a shorter path, for the daemon and for the CLI."
}

// CheckRuntimeDirLength checks that the path of the runtime folder is short
// enough for the API socket and for the sockets of the sandboxes. The error
// of the system for a path that is too long is only "invalid argument".
func (p Paths) CheckRuntimeDirLength() error { return checkDirLength(runtime.GOOS, p.RuntimeDir) }

func checkDirLength(goos, dir string) error {
	limit := maxSocketPath(goos)
	if dir = filepath.Clean(dir); limit == 0 || len(dir)+helperSocketRoom <= limit {
		return nil
	}
	return &LongDirError{Dir: dir, Max: limit - helperSocketRoom}
}
