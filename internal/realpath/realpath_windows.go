package realpath

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// maxLinks is the most links that walk follows.
const maxLinks = 255

// errFinal wraps an error of GetFinalPathNameByHandle: the file exists, but
// Windows cannot give its path.
type errFinal struct{ err error }

func (e errFinal) Error() string { return e.err.Error() }

// eval asks Windows for the final path of an open handle. Windows follows
// each link and each junction itself, so the result is the file that a
// later open of p gets.
func eval(p string) (string, error) {
	if !filepath.IsAbs(p) || isPipe(p) {
		// A relative path stays relative. An open of a named pipe
		// connects to it.
		return filepath.EvalSymlinks(p)
	}
	p = filepath.Clean(p)
	real, err := finalPath(p)
	var fe errFinal
	switch {
	case err == nil:
		return keepDrive(p, real), nil
	case errors.As(err, &fe):
		// The volume is not known to the mount manager, for example a RAM
		// disk.
		return walk(p)
	case errors.Is(err, windows.ERROR_CANT_ACCESS_FILE) && otherReparse(p):
		// Windows cannot open some reparse points, for example a Unix
		// socket. They are not links, so only the folder can have one.
		dir, err := eval(filepath.Dir(p))
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, filepath.Base(p)), nil
	}
	return "", &fs.PathError{Op: "realpath", Path: p, Err: err}
}

// isPipe tells if p is a path of the named pipe file system.
func isPipe(p string) bool {
	p = strings.ToLower(filepath.FromSlash(p))
	return strings.HasPrefix(p, `\\.\pipe\`) || strings.HasPrefix(p, `\\?\pipe\`)
}

// keepDrive changes the name of the server in the final path real back to
// the letter of the network drive of p, for example \\server\share\a to
// Z:\a. When real is not on that drive, it returns real.
func keepDrive(p, real string) string {
	vol := filepath.VolumeName(p)
	if len(vol) != 2 || !strings.HasPrefix(real, `\\`) {
		return real
	}
	root, err := finalPath(vol + `\`)
	if err != nil {
		return real
	}
	root = strings.TrimSuffix(root, `\`)
	if len(real) < len(root) || !strings.EqualFold(real[:len(root)], root) {
		return real
	}
	rest := real[len(root):]
	switch {
	case rest == "":
		rest = `\`
	case rest[0] != '\\':
		return real
	}
	return strings.ToUpper(vol) + rest
}

// walk resolves the links and the junctions of p one by one.
func walk(p string) (string, error) {
	links := 0
again:
	vol := filepath.VolumeName(p)
	for i := len(vol) + 1; i <= len(p); i++ {
		if i < len(p) && p[i] != '\\' {
			continue
		}
		cur := p[:i]
		fi, err := os.Lstat(cur)
		if err != nil {
			return "", err
		}
		if !MayLink(fi.Mode()) {
			continue
		}
		target, err := os.Readlink(cur)
		if err != nil {
			if otherReparse(cur) {
				continue
			}
			return "", err
		}
		if links++; links > maxLinks {
			return "", &fs.PathError{Op: "realpath", Path: p, Err: errors.New("too many links")}
		}
		switch {
		case filepath.VolumeName(target) != "":
		case strings.HasPrefix(target, `\`):
			target = vol + target
		default:
			target = filepath.Join(filepath.Dir(cur), target)
		}
		p = filepath.Join(target, p[i:])
		goto again
	}
	// EvalSymlinks gives each name the case of the disk.
	return filepath.EvalSymlinks(p)
}

// finalPath returns the final path of p, with no \\?\ prefix.
func finalPath(p string) (string, error) {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return "", err
	}
	// The access 0 reads no data, so a cloud file stays in the cloud.
	// FILE_FLAG_BACKUP_SEMANTICS lets the call open a folder.
	h, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_PATH)
	for {
		// The flags 0 are FILE_NAME_NORMALIZED and VOLUME_NAME_DOS.
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", errFinal{err}
		}
		if n < uint32(len(buf)) {
			return trimPrefix(windows.UTF16ToString(buf[:n])), nil
		}
		// n is the size that the path needs, with its NUL.
		buf = make([]uint16, n+1)
	}
}

// trimPrefix changes \\?\C:\a to C:\a and \\?\UNC\server\share to
// \\server\share. Another path stays the same.
func trimPrefix(s string) string {
	if rest, ok := strings.CutPrefix(s, `\\?\UNC\`); ok {
		return `\\` + rest
	}
	if rest, ok := strings.CutPrefix(s, `\\?\`); ok && len(rest) > 2 && rest[1] == ':' {
		return rest
	}
	return s
}

// otherReparse tells if p is a reparse point that is not a symbolic link or
// a junction.
func otherReparse(p string) bool {
	name, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return false
	}
	var d windows.Win32finddata
	h, err := windows.FindFirstFile(name, &d)
	if err != nil {
		return false
	}
	windows.FindClose(h)
	// Reserved0 is the reparse tag. The bit 0x20000000 (name surrogate)
	// marks a tag that points to another file.
	const nameSurrogate = 0x20000000
	return d.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 && d.Reserved0&nameSurrogate == 0
}
