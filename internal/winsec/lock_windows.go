package winsec

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// lockOffsetHigh is the high 32 bits of the offset of the byte that
// LockFile locks: 2^62. Windows file locks are mandatory: no other handle
// can read or write a locked byte. The locked byte is far after the end of
// each lock file, so that other processes can still read the content, for
// example the PID that the daemon writes into its lock files.
const lockOffsetHigh = 1 << 30

// LockFile takes an exclusive lock on f with LockFileEx. With wait false,
// it returns ErrLocked at once when another handle holds the lock. With
// wait true, it waits for the lock. Windows ends the lock when the handle
// closes or the process ends, so a lock never stays after a crash. Two
// handles of one process also exclude each other.
func LockFile(f *os.File, wait bool) error {
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK)
	if !wait {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	ol := windows.Overlapped{OffsetHigh: lockOffsetHigh}
	err := windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &ol)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrLocked
	}
	return err
}

// UnlockFile drops the lock of LockFile on f.
func UnlockFile(f *os.File) error {
	ol := windows.Overlapped{OffsetHigh: lockOffsetHigh}
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &ol)
}

// OpenLockFile opens the file at path for reading and writing, and makes
// it when it does not exist. It refuses a symbolic link, a junction or a
// folder at path: it never follows a link. A new file takes the access
// list of its folder. Other handles can read, write and remove the file
// while it is open.
func OpenLockFile(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	attrs, err := attributes(h)
	if err == nil && attrs&(AttributeReparsePoint|AttributeDirectory) != 0 {
		err = errors.New("not a regular file")
	}
	if err != nil {
		windows.CloseHandle(h)
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// OpenShared opens the file at path for reading, as os.Open does, and lets
// other handles rename and remove the file while it is open. A handle of
// os.Open blocks both on Windows. A program that reads a log for a long
// time uses OpenShared, so that the log can rotate.
func OpenShared(path string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}
