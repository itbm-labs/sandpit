package sandbox

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// maxLongPath is the longest path of Windows in UTF-16 units.
const maxLongPath = 32767

// longHostPath returns the host path p with each short name (8.3), for
// example RUNNER~1, changed to the long name of the same entry, and with the
// folder behind the drive letter when the letter is from subst. It does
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
			return substPath(windows.UTF16ToString(buf[:n]))
		}
		// n is the size that the path needs, with its NUL.
		buf = make([]uint16, n+1)
	}
}

// substPath changes the drive letter of subst in p to the folder behind it.
func substPath(p string) string {
	vol := filepath.VolumeName(p)
	if len(vol) != 2 {
		return p
	}
	root, err := realpath.Eval(vol + `\`)
	if err != nil {
		return p
	}
	return strings.TrimSuffix(root, `\`) + p[2:]
}
