package diskusage

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// checkEvery is the number of entries between two checks of the context.
const checkEvery = 4096

// maxDepth limits the depth of the walk, and so the number of open folders.
// A deeper folder is skipped, as a folder that Measure cannot read.
const maxDepth = 4096

// dirBufSize is the size of the buffer for one read of folder entries.
const dirBufSize = 64 << 10

// Information classes of GetFileInformationByHandleEx.
const (
	fileStandardInfo      = windows.FileStandardInfo
	fileCompressionInfo   = windows.FileCompressionInfo
	fileFullDirectoryInfo = windows.FileFullDirectoryInfo
)

// fileStandardInformation is FILE_STANDARD_INFO.
type fileStandardInformation struct {
	AllocationSize int64
	EndOfFile      int64
	NumberOfLinks  uint32
	DeletePending  byte
	Directory      byte
}

// fileCompressionInformation is FILE_COMPRESSION_INFO.
type fileCompressionInformation struct {
	CompressedFileSize   int64
	CompressionFormat    uint16
	CompressionUnitShift uint8
	ChunkShift           uint8
	ClusterShift         uint8
	Reserved             [3]uint8
}

// Offsets in FILE_FULL_DIR_INFO.
const (
	fullDirNextEntry  = 0
	fullDirAttributes = 56
	fullDirNameLength = 60
	fullDirName       = 68
)

// Measure returns the bytes that the files under dir use on the disk: the
// allocated clusters of each file, with each hard-linked file counted one
// time. A dir that does not exist uses 0 bytes. dir can also be one file,
// for example the sparse disk image of a microVM: Measure then returns the
// allocated bytes of that file. A compressed file counts with its
// compressed size.
//
// Measure does not follow symbolic links, junctions or other reparse
// points: it counts the entry itself, and it does not go into it. The tree
// can change during the walk, so Measure opens each entry relative to the
// handle of its parent folder (NtCreateFile with FILE_OPEN_REPARSE_POINT),
// and checks the attributes of the open handle before it goes into a
// folder. It never resolves a path below dir.
//
// Measure skips the entries that it cannot read. denied tells if it skipped
// one because of a permission error (or because the tree is deeper than
// maxDepth): then n can be too small. Measure returns ctx.Err() when ctx
// ends.
func Measure(ctx context.Context, dir string) (n int64, denied bool, err error) {
	m := &measurer{ctx: ctx, seen: map[key]bool{}}
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	const flags = windows.FILE_FLAG_OPEN_REPARSE_POINT | windows.FILE_FLAG_BACKUP_SEMANTICS
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, share, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		switch {
		case notFound(err):
			return 0, false, nil
		case isDenied(err):
			return 0, true, nil
		}
		return 0, false, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	info, err := m.add(h)
	windows.CloseHandle(h)
	if err != nil {
		return 0, false, &os.PathError{Op: "stat", Path: dir, Err: err}
	}
	if !descend(info.FileAttributes) {
		return m.n, false, nil
	}
	// Open the folder again with list access, and check that it is still
	// the same folder.
	h, err = windows.CreateFile(p, windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, share, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		if isDenied(err) {
			return m.n, true, nil
		}
		return m.n, false, nil // dir went away or was replaced.
	}
	defer windows.CloseHandle(h)
	var again windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &again); err != nil || !descend(again.FileAttributes) || fileKey(&again) != fileKey(&info) {
		return m.n, false, nil
	}
	err = m.walk(h, 1)
	return m.n, m.denied, err
}

// key names one file: the serial number of its volume and its file index.
type key struct {
	volume uint32
	index  uint64
}

func fileKey(fi *windows.ByHandleFileInformation) key {
	return key{fi.VolumeSerialNumber, uint64(fi.FileIndexHigh)<<32 | uint64(fi.FileIndexLow)}
}

type measurer struct {
	ctx    context.Context
	seen   map[key]bool
	count  int
	n      int64
	denied bool
}

// descend tells if Measure goes into an entry with the attributes attrs: a
// folder that is not a reparse point.
func descend(attrs uint32) bool {
	return attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 && attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0
}

// add counts the allocated bytes of the open file h, and returns its
// information. A file with more than one hard link counts one time.
func (m *measurer) add(h windows.Handle) (windows.ByHandleFileInformation, error) {
	var fi windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &fi); err != nil {
		return fi, err
	}
	if fi.NumberOfLinks > 1 && fi.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		k := fileKey(&fi)
		if m.seen[k] {
			return fi, nil
		}
		m.seen[k] = true
	}
	m.n += allocated(h, fi.FileAttributes)
	return fi, nil
}

// allocated returns the bytes that the open file h uses on the disk: the
// compressed size of a compressed file, else the allocation size. The
// allocation size of a sparse file counts only its allocated clusters.
func allocated(h windows.Handle, attrs uint32) int64 {
	if attrs&windows.FILE_ATTRIBUTE_COMPRESSED != 0 {
		var ci fileCompressionInformation
		if windows.GetFileInformationByHandleEx(h, fileCompressionInfo, (*byte)(unsafe.Pointer(&ci)), uint32(unsafe.Sizeof(ci))) == nil {
			return max(ci.CompressedFileSize, 0)
		}
	}
	var si fileStandardInformation
	if windows.GetFileInformationByHandleEx(h, fileStandardInfo, (*byte)(unsafe.Pointer(&si)), uint32(unsafe.Sizeof(si))) != nil {
		return 0
	}
	return max(si.AllocationSize, 0)
}

// walk counts the entries of the folder h. depth is the depth of h below
// the folder of Measure.
func (m *measurer) walk(h windows.Handle, depth int) error {
	// The buffer must be aligned for FILE_FULL_DIR_INFO.
	words := make([]uint64, dirBufSize/8)
	buf := unsafe.Slice((*byte)(unsafe.Pointer(&words[0])), dirBufSize)
	for {
		err := windows.GetFileInformationByHandleEx(h, fileFullDirectoryInfo, &buf[0], uint32(len(buf)))
		switch {
		case errors.Is(err, windows.ERROR_NO_MORE_FILES):
			return nil
		case err != nil:
			if isDenied(err) {
				m.denied = true
			}
			return nil // The folder went away, or cannot be read.
		}
		for off := 0; ; {
			if off+fullDirName > len(buf) {
				break
			}
			e := buf[off:]
			next := int(binary.LittleEndian.Uint32(e[fullDirNextEntry:]))
			attrs := binary.LittleEndian.Uint32(e[fullDirAttributes:])
			nameLen := int(binary.LittleEndian.Uint32(e[fullDirNameLength:]))
			if nameLen%2 != 0 || fullDirName+nameLen > len(e) {
				return nil // A bad entry: stop the walk of this folder.
			}
			name := windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&e[fullDirName])), nameLen/2))
			if err := m.entry(h, name, attrs, depth); err != nil {
				return err
			}
			if next <= 0 {
				break
			}
			off += next
		}
	}
}

// entry counts the entry name of the folder parent, and walks it when it
// is a folder.
func (m *measurer) entry(parent windows.Handle, name string, attrs uint32, depth int) error {
	if name == "." || name == ".." || name == "" || strings.ContainsAny(name, `\/`) {
		return nil
	}
	m.count++
	if m.count%checkEvery == 0 {
		if err := m.ctx.Err(); err != nil {
			return err
		}
	}
	dir := descend(attrs)
	access := uint32(windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE)
	options := uint32(windows.FILE_OPEN_REPARSE_POINT | windows.FILE_SYNCHRONOUS_IO_NONALERT | windows.FILE_OPEN_FOR_BACKUP_INTENT)
	if dir {
		access |= windows.FILE_LIST_DIRECTORY
		options |= windows.FILE_DIRECTORY_FILE
	}
	h, err := openRelative(parent, name, access, options)
	if err != nil {
		if isDenied(err) {
			m.denied = true
		}
		return nil // The entry went away, or cannot be read.
	}
	defer windows.CloseHandle(h)
	fi, err := m.add(h)
	if err != nil || !dir || !descend(fi.FileAttributes) {
		return nil
	}
	if depth >= maxDepth {
		m.denied = true
		return nil
	}
	return m.walk(h, depth+1)
}

// openRelative opens the entry name of the folder parent. With
// FILE_OPEN_REPARSE_POINT, a reparse point opens as itself.
func openRelative(parent windows.Handle, name string, access, options uint32) (windows.Handle, error) {
	u, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	oa := windows.OBJECT_ATTRIBUTES{RootDirectory: parent, ObjectName: u}
	oa.Length = uint32(unsafe.Sizeof(oa))
	var iosb windows.IO_STATUS_BLOCK
	var h windows.Handle
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	if err := windows.NtCreateFile(&h, access, &oa, &iosb, nil, 0, share, windows.FILE_OPEN, options, 0, 0); err != nil {
		return 0, err
	}
	return h, nil
}

// isDenied tells if err is a permission error.
func isDenied(err error) bool {
	var st windows.NTStatus
	if errors.As(err, &st) {
		return st == windows.STATUS_ACCESS_DENIED
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD)
}

// notFound tells if err tells that the file does not exist.
func notFound(err error) bool {
	return errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}
