package sandbox

import (
	"strings"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/diskspace"
)

// isDiskFull tells if err is the error of a disk with no free space.
func isDiskFull(err error) bool { return diskspace.IsFullOn(hostOS, err) }

// isDiskFullText is isDiskFull for the work of a helper process, for example
// the unpack of a template: its error is only text.
func isDiskFullText(err error) bool {
	return isDiskFull(err) || err != nil && strings.Contains(err.Error(), syscall.ENOSPC.Error())
}

// diskFullError returns the error for the full disk err. what tells what
// Sandpit needs the free disk space for, for example "to import an image".
func diskFullError(what string, err error) *Error {
	return newError(CodeUnavailable, diskspace.Hint, "not enough free disk space %s: %s", what, cleanText(err.Error(), maxErrText))
}

// errDiskFull is the error for an operation that failed because the disk of
// the host is full. msg is the text of the error of the operation.
func errDiskFull(msg string) *Error {
	return newError(CodeUnavailable, diskspace.Hint, "%s: %s", diskspace.Message, msg)
}

// hostDiskFull tells if err comes from a full disk of the host. The error
// of a helper process is only text, and other limits of the host have the
// same text (for example the number of file watches), so for such an error
// the disk of the Sandpit folders must also have no free space.
func (m *manager) hostDiskFull(err error) bool {
	if isDiskFull(err) {
		return true
	}
	return err != nil && strings.Contains(err.Error(), syscall.ENOSPC.Error()) && m.noDiskSpace()
}

// noDiskSpace tells if the disk of the data folder or of the runtime folder
// is full.
func (m *manager) noDiskSpace() bool {
	if free, err := m.diskFree(m.paths.DataDir); err == nil && free < diskspace.FullBytes {
		return true
	}
	free, err := m.diskFree(m.paths.RuntimeDir)
	return err == nil && free < diskspace.SmallFullBytes
}
