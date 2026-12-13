package helperproc

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// errReparse tells that a path is a symbolic link, a junction or another
// reparse point, for example an AF_UNIX socket.
var errReparse = errors.New("the file is a symbolic link or another reparse point")

// openNoFollow opens p for reading. It refuses a symbolic link, a junction
// and each other reparse point, and it refuses a folder. The caller checks
// the file type. Windows has no FIFO in a folder, so the open does not
// block.
func openNoFollow(p string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	// FILE_FLAG_OPEN_REPARSE_POINT opens a link itself. With no
	// FILE_FLAG_BACKUP_SEMANTICS, a folder does not open.
	h, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		windows.CloseHandle(h)
		return nil, &os.PathError{Op: "open", Path: p, Err: err}
	}
	switch {
	case fi.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0:
		windows.CloseHandle(h)
		return nil, &os.PathError{Op: "open", Path: p, Err: errReparse}
	case fi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0:
		windows.CloseHandle(h)
		return nil, &os.PathError{Op: "open", Path: p, Err: errors.New("the path is a folder")}
	}
	return os.NewFile(uintptr(h), p), nil
}
