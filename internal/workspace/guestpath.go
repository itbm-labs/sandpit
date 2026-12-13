package workspace

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// MaxGuestPath is the longest guest path that GuestPathFor returns, in
// bytes. It is PATH_MAX of Linux.
const MaxGuestPath = 4096

// GuestPathFor returns the path at which the guest sees the host folder
// hostPath. goos is the operating system of the host (runtime.GOOS).
//
// On Linux and macOS, the guest sees a folder at the same absolute path as
// on the host. hostPath must be an absolute slash path, and GuestPathFor
// returns it clean.
//
// On Windows, a drive path cannot be a Linux path. The guest path is the
// form of Git Bash: C:\Users\me\src\app gives /c/Users/me/src/app. The
// drive letter is in lower case, and the separators are slashes. "." and
// ".." elements are removed as filepath.Clean removes them. GuestPathFor
// refuses these paths:
//
//   - a UNC path (\\server\share\...) and a device path (\\?\... or
//     \\.\...);
//   - a path with no drive (\Users\me) and a path relative to the current
//     folder of a drive (C:Users\me);
//   - a path with a colon after the drive, which names an alternate data
//     stream of a file.
//
// GuestPathFor also refuses an empty path, a path with a NUL character and
// a result longer than MaxGuestPath bytes. The error quotes hostPath.
func GuestPathFor(goos, hostPath string) (string, error) {
	switch {
	case hostPath == "":
		return "", errors.New("the folder path is empty")
	case strings.IndexByte(hostPath, 0) >= 0:
		return "", errors.New("the folder path has a NUL character")
	}
	var g string
	if goos == "windows" {
		var err error
		if g, err = windowsGuestPath(hostPath); err != nil {
			return "", err
		}
	} else {
		if !path.IsAbs(hostPath) {
			return "", fmt.Errorf("the folder path %q is not absolute", hostPath)
		}
		g = path.Clean(hostPath)
	}
	if len(g) > MaxGuestPath {
		return "", fmt.Errorf("the guest path of the folder %q is longer than %d bytes", hostPath, MaxGuestPath)
	}
	return g, nil
}

// windowsGuestPath returns the guest path of the Windows path p (see
// GuestPathFor).
func windowsGuestPath(p string) (string, error) {
	if len(p) >= 2 && isSep(p[0]) && isSep(p[1]) {
		return "", fmt.Errorf("the folder %q is on a network share or is a device path; use a folder on a local drive", p)
	}
	if len(p) < 3 || !isLetter(p[0]) || p[1] != ':' || !isSep(p[2]) {
		return "", fmt.Errorf("the folder path %q is not an absolute path on a drive, for example C:\\Users\\me\\src", p)
	}
	var elems []string
	for _, e := range strings.FieldsFunc(p[3:], func(r rune) bool { return r == '\\' || r == '/' }) {
		switch {
		case e == ".":
		case e == "..":
			// As filepath.Clean, ".." at the root of the drive stays at
			// the root.
			if len(elems) > 0 {
				elems = elems[:len(elems)-1]
			}
		case strings.IndexByte(e, ':') >= 0:
			return "", fmt.Errorf("the folder path %q has a colon after the drive; Sandpit cannot share an alternate data stream", p)
		default:
			elems = append(elems, e)
		}
	}
	g := "/" + string(p[0]|0x20)
	if len(elems) > 0 {
		g += "/" + strings.Join(elems, "/")
	}
	return g, nil
}

func isSep(c byte) bool { return c == '\\' || c == '/' }

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }
