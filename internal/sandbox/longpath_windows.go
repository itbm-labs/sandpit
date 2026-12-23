package sandbox

import "golang.org/x/sys/windows"

// maxLongPath is the longest path of Windows in UTF-16 units.
const maxLongPath = 32767

// longHostPath returns the host path p with each short name (8.3), for
// example RUNNER~1, changed to the long name of the same entry. It does
// not follow a symbolic link or a junction: the name of the link stays in
// the path. When Windows cannot expand p, longHostPath returns p.
func longHostPath(p string) string {
	in, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return p
	}
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetLongPathName(in, &buf[0], uint32(len(buf)))
		switch {
		case err != nil || n == 0 || n > maxLongPath+1:
			return p
		case n < uint32(len(buf)):
			return windows.UTF16ToString(buf[:n])
		}
		// n is the size that the path needs, with its NUL.
		buf = make([]uint16, n+1)
	}
}
