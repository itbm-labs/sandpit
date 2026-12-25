package workspace

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// noBlock is 0, because an open of a file on Windows does not wait (see
// openNoBlock).
const noBlock = 0

// openNoBlock opens a file to read. Windows has no FIFOs in the file
// system, so the open does not wait.
func openNoBlock(name string) (*os.File, error) { return os.Open(name) }

// linkCount returns 1: the os.FileInfo of Windows has no link count. Use
// pathLinkCount, which opens the file.
func linkCount(fs.FileInfo) uint64 { return 1 }

// fileID returns false: the os.FileInfo of Windows has no file ID. Use
// pathFileID or rootFileID, which open the file.
func fileID(fs.FileInfo) ([2]uint64, bool) { return [2]uint64{}, false }

// fileOwner returns false: Windows files have an owner SID, not a user ID.
func fileOwner(fs.FileInfo) (int, int, bool) { return 0, 0, false }

// handleInfo returns the information of the file p from its handle. With
// follow false, a link at p gives the information of the link.
func handleInfo(p string, follow bool) (windows.ByHandleFileInformation, error) {
	var d windows.ByHandleFileInformation
	h, err := openAttributes(p, follow)
	if err != nil {
		return d, err
	}
	defer windows.CloseHandle(h)
	err = windows.GetFileInformationByHandle(h, &d)
	return d, err
}

// openAttributes opens the file or folder p to read its attributes. Other
// programs can still read, write, remove and rename it.
func openAttributes(p string, follow bool) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, err
	}
	flags := uint32(windows.FILE_FLAG_BACKUP_SEMANTICS)
	if !follow {
		flags |= windows.FILE_FLAG_OPEN_REPARSE_POINT
	}
	return windows.CreateFile(name, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, flags, 0)
}

// idOf returns the volume serial number and the file index of a file.
func idOf(d *windows.ByHandleFileInformation) [2]uint64 {
	return [2]uint64{uint64(d.VolumeSerialNumber), uint64(d.FileIndexHigh)<<32 | uint64(d.FileIndexLow)}
}

// pathLinkCount returns the number of hard links of the file p. It does
// not follow a link at p. It returns 1 when it cannot read the file.
func pathLinkCount(p string, _ fs.FileInfo) uint64 {
	d, err := handleInfo(p, false)
	if err != nil {
		return 1
	}
	return uint64(d.NumberOfLinks)
}

// pathFileID returns the volume serial number and the file index of the
// file p. It does not follow a link at p.
func pathFileID(p string, _ fs.FileInfo) ([2]uint64, bool) {
	d, err := handleInfo(p, false)
	if err != nil {
		return [2]uint64{}, false
	}
	return idOf(&d), true
}

// rootFileID returns the volume serial number and the file index of the
// folder of the open root r.
func rootFileID(r *os.Root, _ fs.FileInfo) ([2]uint64, bool) {
	f, err := r.Open(".")
	if err != nil {
		return [2]uint64{}, false
	}
	defer f.Close()
	var d windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &d); err != nil {
		return [2]uint64{}, false
	}
	return idOf(&d), true
}

// deviceOf returns the volume serial number of the volume of p.
func deviceOf(p string) (uint64, bool) {
	d, err := handleInfo(p, true)
	if err != nil {
		return 0, false
	}
	return uint64(d.VolumeSerialNumber), true
}

// Attributes and reparse tags of cloud files (the Cloud Files API of
// OneDrive and other sync tools).
const (
	attrPinned   = 0x00080000 // FILE_ATTRIBUTE_PINNED
	attrUnpinned = 0x00100000 // FILE_ATTRIBUTE_UNPINNED
	attrCloud    = windows.FILE_ATTRIBUTE_RECALL_ON_OPEN | windows.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS | attrPinned | attrUnpinned
	// tagCloud is IO_REPARSE_TAG_CLOUD. The tags IO_REPARSE_TAG_CLOUD_1
	// to IO_REPARSE_TAG_CLOUD_F differ only in the bits of tagCloudMask.
	tagCloud     = 0x9000001A
	tagCloudMask = 0x0000F000
	// maxCloudDepth is the number of parent folders that networkFS
	// checks for cloud files.
	maxCloudDepth = 64
)

// attributeTagInfo is FILE_ATTRIBUTE_TAG_INFO.
type attributeTagInfo struct {
	attributes uint32
	reparseTag uint32
}

// networkFS tells if p is on network or cloud-synced storage, and gives
// a name for the storage: a network path (\\server\share), a WSL path
// (\\wsl.localhost\...), a network drive, or a folder of OneDrive or of
// another sync tool that uses cloud files.
func networkFS(p string) (string, bool) {
	if name, ok := uncStorage(p); ok {
		return name, true
	}
	if vol, ok := volumePath(p); ok {
		if name, ok := uncStorage(vol); ok {
			return name, true
		}
		if v, err := windows.UTF16PtrFromString(vol); err == nil && windows.GetDriveType(v) == windows.DRIVE_REMOTE {
			return "network", true
		}
	}
	dir := filepath.Clean(p)
	for range maxCloudDepth {
		if cloudFile(dir) {
			return "OneDrive or other cloud-synced", true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", false
}

// uncStorage tells if p is a network path. \\?\ and \\.\ paths are not
// network paths, but \\?\UNC\ paths are.
func uncStorage(p string) (string, bool) {
	rest := ""
	switch {
	case len(p) > 8 && strings.EqualFold(p[:8], `\\?\UNC\`):
		rest = p[8:]
	case strings.HasPrefix(p, `\\?\`), strings.HasPrefix(p, `\\.\`):
		return "", false
	case strings.HasPrefix(p, `\\`), strings.HasPrefix(p, `//`):
		rest = p[2:]
	default:
		return "", false
	}
	host, _, _ := strings.Cut(strings.ReplaceAll(rest, "/", `\`), `\`)
	switch strings.ToLower(host) {
	case "":
		return "", false
	case "wsl$", "wsl.localhost":
		return "WSL (9P)", true
	}
	return "network", true
}

// volumePath returns the root of the volume of p, for example C:\ or
// \\server\share\.
func volumePath(p string) (string, bool) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	if err := windows.GetVolumePathName(name, &buf[0], uint32(len(buf))); err != nil {
		return "", false
	}
	return windows.UTF16ToString(buf), true
}

// cloudFile tells if p is a file or folder of a cloud files sync root: it
// has a cloud attribute or a cloud reparse tag.
func cloudFile(p string) bool {
	h, err := openAttributes(p, false)
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var ti attributeTagInfo
	if err := windows.GetFileInformationByHandleEx(h, windows.FileAttributeTagInfo, (*byte)(unsafe.Pointer(&ti)), uint32(unsafe.Sizeof(ti))); err != nil {
		return false
	}
	if ti.attributes&attrCloud != 0 {
		return true
	}
	return ti.attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 && ti.reparseTag&^tagCloudMask == tagCloud
}
