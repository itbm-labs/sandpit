package overlay

import (
	"io/fs"
	"os"
	"syscall"
)

// isWhiteoutFile tells if fi is a whiteout: a character device 0/0.
func isWhiteoutFile(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && fi.Mode()&fs.ModeCharDevice != 0 && st.Rdev == 0
}

// isOpaqueFolder tells if the folder p of r is opaque. It reads both
// attributes: the unpack of an image uses "trusted.overlay." with root and
// "user.overlay." with no root, and it never takes one of them from the
// image.
func isOpaqueFolder(r *os.Root, p string) (bool, error) {
	f, err := r.Open(p)
	if err != nil {
		return false, err
	}
	defer f.Close()
	for _, userXattr := range []bool{false, true} {
		opaque, err := isOpaque(int(f.Fd()), xattrPrefix(userXattr))
		if err != nil || opaque {
			return opaque, err
		}
	}
	return false, nil
}
