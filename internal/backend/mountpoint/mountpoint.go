// Package mountpoint makes the mount points of the shadow folders, the
// shadow files and the extra mounts in the host folder of a mount. The
// drivers use it before the start of a sandbox. Otherwise the sandbox would
// make the mount points, and they would have a guest owner on the host.
package mountpoint

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/itbm-labs/sandpit/internal/backend"
)

// Make makes the mount point at the relative path rel, with slashes, in the
// folder base, when it does not exist. With file, the last name is an empty
// file, else it is a folder. The content of base is untrusted, so Make
// refuses an entry on the path that is not a folder, for example a symbolic
// link, and an end of the path with another type.
func Make(base, rel string, file bool) error {
	fi, err := os.Stat(base)
	if err != nil {
		return err
	}
	uid, gid, owned := owner(fi)
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	cur := ""
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		asFile := file && i == len(parts)-1
		err := makeOne(root, cur, asFile)
		switch {
		case err == nil:
			if os.Geteuid() == 0 && owned {
				// A root daemon gives the entry the owner of the folder.
				if err := root.Lchown(cur, uid, gid); err != nil {
					return err
				}
			}
		case errors.Is(err, fs.ErrExist), asFile && isFolder(root, cur):
			fi, err := root.Lstat(cur)
			if err != nil {
				return err
			}
			p := filepath.Join(base, cur)
			switch {
			case !asFile && !fi.IsDir():
				return fmt.Errorf("%s exists and is not a folder", p)
			case asFile && fi.IsDir():
				return fmt.Errorf("%s exists and is a folder, not a file", p)
			case asFile && fi.Mode()&fs.ModeSymlink != 0:
				return fmt.Errorf("%s exists and is a symbolic link, not a file", p)
			}
		default:
			return err
		}
	}
	return nil
}

// isFolder tells if p is a folder. The error for a new file in the place of a
// folder is not fs.ErrExist on Windows.
func isFolder(root *os.Root, p string) bool {
	fi, err := root.Lstat(p)
	return err == nil && fi.IsDir()
}

func makeOne(root *os.Root, p string, file bool) error {
	if !file {
		return root.Mkdir(p, 0o755)
	}
	f, err := root.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// Find returns the index of the mount of mounts that holds the guest path p
// below its destination, or -1. When more than one does, it is the mount
// with the longest destination.
func Find(mounts []backend.Mount, p string) int {
	best := -1
	for i := range mounts {
		if strings.HasPrefix(p, mounts[i].Destination+"/") && (best < 0 || len(mounts[i].Destination) > len(mounts[best].Destination)) {
			best = i
		}
	}
	return best
}
