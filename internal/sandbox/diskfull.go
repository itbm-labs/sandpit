package sandbox

import "github.com/itbm-labs/sandpit/internal/diskspace"

// isDiskFull tells if err is the error of a disk with no free space on the
// host.
func isDiskFull(err error) bool { return diskspace.IsFull(hostOS, err) }

// diskFullError returns the error for the full disk err. what tells what
// Sandpit needs the free disk space for, for example "to pull an image".
func diskFullError(what string, err error) *Error {
	return newError(CodeUnavailable, "Free some disk space, or remove the templates that no sandbox uses with: sandpit template rm",
		"not enough free disk space %s: %s", what, cleanText(err.Error(), maxErrText))
}
