package unpacktest

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

// Ent is what a guest sees of one file.
type Ent struct {
	Mode     uint32
	UID, GID uint32
	Rdev     uint64
	Data     string
	MTime    int64
	Xattrs   map[string]string
}

// Tree is what a guest sees of a folder.
type Tree struct {
	// Files are the files by their path relative to the folder.
	Files map[string]Ent
	// First gives for each file that is not a folder the first path of the
	// same file. Two hard links have the same one.
	First map[string]string
}

// Read reads the folder root. It leaves out the paths skip.
func Read(root string, skip ...string) (*Tree, error) {
	out := &Tree{Files: map[string]Ent{}, First: map[string]string{}}
	first := map[[2]uint64]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if slices.Contains(skip, rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		var st unix.Stat_t
		if err := unix.Lstat(p, &st); errors.Is(err, unix.ENOENT) {
			// A device 0/0 of the image is a whiteout for overlayfs. A
			// folder of only one layer can still list its name.
			return nil
		} else if err != nil {
			return err
		}
		e := Ent{Mode: st.Mode, UID: st.Uid, GID: st.Gid, Xattrs: map[string]string{}}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFREG:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			e.Data = string(b)
		case unix.S_IFLNK:
			if e.Data, err = os.Readlink(p); err != nil {
				return err
			}
		case unix.S_IFCHR, unix.S_IFBLK:
			e.Rdev = uint64(st.Rdev)
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			// The time of a folder changes when a later layer adds a file.
			e.MTime = int64(st.Mtim.Sec)
			key := [2]uint64{uint64(st.Dev), uint64(st.Ino)}
			if first[key] == "" {
				first[key] = rel
			}
			out.First[rel] = first[key]
		}
		buf := make([]byte, 4096)
		if n, err := unix.Llistxattr(p, buf); err == nil {
			for _, name := range strings.Split(strings.Trim(string(buf[:n]), "\x00"), "\x00") {
				if !strings.HasPrefix(name, "user.") {
					continue
				}
				v := make([]byte, 4096)
				m, err := unix.Lgetxattr(p, name, v)
				if err != nil {
					return err
				}
				e.Xattrs[name] = string(v[:m])
			}
		}
		out.Files[rel] = e
		return nil
	})
	return out, err
}

// Diff returns how t, the result of several parts, differs from want, the
// result of one pass.
func (t *Tree) Diff(want *Tree) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	for _, p := range slices.Sorted(maps.Keys(want.Files)) {
		if g, ok := t.Files[p]; !ok {
			add("%s is missing", p)
		} else if !reflect.DeepEqual(g, want.Files[p]) {
			add("%s = %+v, want %+v", p, g, want.Files[p])
		}
		// A link to a file of a lower part copies the file, as a write
		// does. Then the other names of the file in the lower part keep
		// the old copy. But two files never become one.
		if l, ok := t.First[p]; ok && l != p && want.First[p] != want.First[l] {
			add("%s and %s are one file", p, l)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(t.Files)) {
		if _, ok := want.Files[p]; !ok {
			add("%s must not exist", p)
		}
	}
	return out
}
