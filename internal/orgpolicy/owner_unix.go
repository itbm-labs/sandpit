//go:build unix

package orgpolicy

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// ownerRule tells who can own the files of a bundle. On Unix, it is root
// and the user ID uid. Production code uses rootOnly. Tests set uid to
// their own user ID, so that they can make bundles.
type ownerRule struct{ uid int }

// rootOnly trusts root only.
var rootOnly = ownerRule{uid: 0}

// trusted tells if the user ID can own the files.
func (r ownerRule) trusted(uid uint32) bool { return uid == 0 || int64(uid) == int64(r.uid) }

// statUID returns the owner of a file.
func statUID(fi fs.FileInfo) (uint32, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}

// maxLinks limits the symbolic links that checkDir follows in one path,
// as the system does.
const maxLinks = 40

// checkDir checks the folder of a bundle and the folders above it (see
// CheckOwner). It follows the path one name at a time, as the system
// does. So it checks each folder that the path goes through and each
// symbolic link that it follows, also a link in the target of another
// link. The folder that holds a link is one of these folders. It returns
// the path of the folder with no symbolic link.
func (r ownerRule) checkDir(dir string) (string, error) {
	checked := map[string]bool{}
	folder := func(p string) error {
		if checked[p] {
			return nil
		}
		if err := r.checkFolder(p, false); err != nil {
			return err
		}
		checked[p] = true
		return nil
	}
	cur := "/"
	if err := folder(cur); err != nil {
		return "", err
	}
	rest := pathNames(dir)
	links := 0
	for len(rest) > 0 {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case ".":
			continue
		case "..":
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, name)
		fi, err := os.Lstat(next)
		if err != nil {
			return "", fmt.Errorf("check the organisation policy folder: %w", err)
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			if links++; links > maxLinks {
				return "", fmt.Errorf("the path %s has more than %d symbolic links", cleanText(dir, 200), maxLinks)
			}
			// The folder that holds the link is safe (cur). The link
			// must belong to a trusted user too, because the owner of
			// a link can replace it in a folder with the sticky bit.
			if uid, ok := statUID(fi); !ok || !r.trusted(uid) {
				return "", fmt.Errorf("the symbolic link %s belongs to user %d; it must belong to root", cleanText(next, 200), uid)
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", fmt.Errorf("check the organisation policy folder: %w", err)
			}
			if filepath.IsAbs(target) {
				cur = "/"
			}
			rest = append(pathNames(target), rest...)
			continue
		}
		if !fi.IsDir() {
			return "", fmt.Errorf("%s is not a folder", cleanText(next, 200))
		}
		if err := folder(next); err != nil {
			return "", err
		}
		cur = next
	}
	// The folder of the bundle itself must not be writable by others,
	// also with the sticky bit.
	if err := r.checkFolder(cur, true); err != nil {
		return "", err
	}
	return cur, nil
}

// pathNames splits a path into its names, with no empty names.
func pathNames(p string) []string {
	return slices.DeleteFunc(strings.Split(p, "/"), func(s string) bool { return s == "" })
}

// checkSubdir checks a folder in the folder of the bundle: the keys
// folder. It must not be a symbolic link. A missing folder gives an error
// that wraps fs.ErrNotExist.
func (r ownerRule) checkSubdir(path string) error { return r.checkFolder(path, true) }

// checkFolder checks one folder: it is a folder (not a link), it belongs to
// a trusted user, and the group and other users cannot write to it. With
// strict false, a folder that has the sticky bit can be writable by
// others.
func (r ownerRule) checkFolder(path string, strict bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("check the folder %s: %w", cleanText(path, 200), err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", cleanText(path, 200))
	}
	uid, ok := statUID(fi)
	if !ok || !r.trusted(uid) {
		return fmt.Errorf("the folder %s belongs to user %d; the organisation policy folder and each folder above it must belong to root", cleanText(path, 200), uid)
	}
	if perm := fi.Mode().Perm(); perm&0o022 != 0 && (strict || fi.Mode()&fs.ModeSticky == 0) {
		return fmt.Errorf("the group or other users can write to the folder %s (mode %04o); remove their write access, for example with: chmod go-w %s", cleanText(path, 200), perm, cleanText(path, 200))
	}
	return nil
}

// openFile opens a file of the bundle for reading. The file must be a
// regular file (not a link) that belongs to a trusted user, and the group
// and other users must not be able to write to it. A missing file gives an
// error that wraps fs.ErrNotExist.
func (r ownerRule) openFile(path string) (*os.File, error) {
	name := cleanText(filepath.Base(path), 100)
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	st, err := f.Stat()
	switch {
	case err != nil:
		f.Close()
		return nil, fmt.Errorf("check %s: %w", name, err)
	case !st.Mode().IsRegular() || !os.SameFile(fi, st):
		f.Close()
		return nil, fmt.Errorf("%s changed while the daemon read it", name)
	}
	uid, ok := statUID(st)
	if !ok || !r.trusted(uid) {
		f.Close()
		return nil, fmt.Errorf("the file %s belongs to user %d; each file of the organisation policy must belong to root", name, uid)
	}
	if perm := st.Mode().Perm(); perm&0o022 != 0 {
		f.Close()
		return nil, fmt.Errorf("the group or other users can write to the file %s (mode %04o); remove their write access", name, perm)
	}
	return f, nil
}
