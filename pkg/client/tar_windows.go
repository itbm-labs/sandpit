package client

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"syscall"

	"golang.org/x/sys/windows"
)

// Open flags of WriteTar. Windows has no such flags. WriteTar still
// compares each open file with the entry that it checked, and os.Root
// does not follow a link out of the folder.
const (
	openNonblock = 0
	openNoFollow = 0
)

// setupOS turns on the rules of Windows names and links for ExtractTar.
func setupOS(x *extractor) {
	x.winNames = true
	x.linkRefusal = windowsLinkRefusal
	x.fixLinks = x.fixDirLinks
}

// windowsLinkRefusal tells if err is a link that this process or the file
// system cannot make, and gives the reason.
func windowsLinkRefusal(err error) (string, bool) {
	switch {
	case errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD):
		return "Windows lets a program make symbolic links only in Developer Mode or with the right to make symbolic links (SeCreateSymbolicLinkPrivilege)", true
	case errors.Is(err, windows.ERROR_NOT_SUPPORTED), errors.Is(err, windows.ERROR_INVALID_FUNCTION):
		return "the file system of the target folder cannot keep this link", true
	case errors.Is(err, windows.ERROR_TOO_MANY_LINKS):
		return "the file has too many hard links", true
	}
	return "", false
}

// fixDirLinks makes each symbolic link of the stream that points to a
// folder a folder link. Windows makes a link as a file link when its
// target is not there yet, for example a folder that comes later in the
// stream. A file link to a folder does not work.
func (x *extractor) fixDirLinks() error {
	for _, rel := range slices.Sorted(maps.Keys(x.links)) {
		li, err := x.root.Lstat(rel)
		if err != nil || li.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		if d, ok := li.Sys().(*syscall.Win32FileAttributeData); !ok || d.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
			continue
		}
		fi, err := x.root.Stat(rel)
		if err != nil || !fi.IsDir() {
			continue
		}
		target, err := x.root.Readlink(rel)
		if err != nil {
			return fmt.Errorf("read link %s: %w", rel, err)
		}
		if err := x.root.Remove(rel); err != nil {
			return fmt.Errorf("replace link %s: %w", rel, err)
		}
		if err := x.root.Symlink(target, rel); err != nil {
			return fmt.Errorf("make link %s: %w", rel, err)
		}
	}
	return nil
}
