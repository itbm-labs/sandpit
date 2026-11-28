//go:build unix

package diskusage

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"syscall"
)

// checkEvery is the number of entries between two checks of the context.
const checkEvery = 4096

// Measure returns the bytes that the files under dir use on the disk: the
// allocated blocks of each inode, with each hard-linked inode counted one
// time. A dir that does not exist uses 0 bytes. Measure does not follow
// symbolic links.
//
// Measure skips the entries that it cannot read. denied tells if it skipped
// one because of a permission error: then n can be too small. Measure
// returns ctx.Err() when ctx ends.
func Measure(ctx context.Context, dir string) (n int64, denied bool, err error) {
	type key struct{ dev, ino uint64 }
	seen := map[key]bool{}
	count := 0
	err = filepath.WalkDir(dir, func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				denied = true
				if de != nil && de.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if p == dir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			// The entry went away during the walk.
			return nil
		}
		if count++; count%checkEvery == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		fi, err := de.Info()
		if err != nil {
			return nil
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			n += fi.Size()
			return nil
		}
		if st.Nlink > 1 {
			k := key{uint64(st.Dev), st.Ino}
			if seen[k] {
				return nil
			}
			seen[k] = true
		}
		n += st.Blocks * 512
		return nil
	})
	return n, denied, err
}
