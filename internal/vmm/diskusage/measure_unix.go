//go:build unix

package diskusage

import (
	"context"
	"errors"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// checkEvery is the number of entries between two checks of the context.
const checkEvery = 4096

// maxDepth limits the depth of the walk, and so the number of open folders.
// A deeper folder is skipped, as a folder that Measure cannot read.
const maxDepth = 4096

// readBatch is the number of names that Measure reads from a folder at a
// time.
const readBatch = 1024

// Measure returns the bytes that the files under dir use on the disk: the
// allocated blocks of each inode, with each hard-linked inode counted one
// time. A dir that does not exist uses 0 bytes. Measure does not follow
// symbolic links.
//
// The guest can change the tree during the walk, for example put a link in
// place of a folder that Measure has seen. So Measure walks through folder
// file descriptors: it opens each subfolder relative to its parent with
// O_NOFOLLOW and O_DIRECTORY, and skips an entry that is not a real folder
// then. It never resolves a path below dir.
//
// Measure skips the entries that it cannot read. denied tells if it skipped
// one because of a permission error (or because the tree is deeper than
// maxDepth or has too many open folders): then n can be too small. Measure
// returns ctx.Err() when ctx ends.
func Measure(ctx context.Context, dir string) (n int64, denied bool, err error) {
	m := &measurer{ctx: ctx, seen: map[key]bool{}}
	var st unix.Stat_t
	if err := unix.Lstat(dir, &st); err != nil {
		switch {
		case errors.Is(err, unix.ENOENT):
			return 0, false, nil
		case isDenied(err):
			return 0, true, nil
		}
		return 0, false, &os.PathError{Op: "lstat", Path: dir, Err: err}
	}
	m.add(&st)
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return m.n, false, nil
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if isDenied(err) {
			return m.n, true, nil
		}
		// dir went away or was replaced.
		return m.n, false, nil
	}
	err = m.walk(fd, 1)
	return m.n, m.denied, err
}

type key struct{ dev, ino uint64 }

type measurer struct {
	ctx    context.Context
	seen   map[key]bool
	count  int
	n      int64
	denied bool
}

// add counts the blocks of one inode.
func (m *measurer) add(st *unix.Stat_t) {
	if st.Nlink > 1 && st.Mode&unix.S_IFMT != unix.S_IFDIR {
		k := key{uint64(st.Dev), uint64(st.Ino)}
		if m.seen[k] {
			return
		}
		m.seen[k] = true
	}
	m.n += int64(st.Blocks) * 512
}

// walk counts the entries of the folder fd, and the trees of its
// subfolders. It closes fd. depth is the depth of fd below the root.
func (m *measurer) walk(fd int, depth int) error {
	f := os.NewFile(uintptr(fd), "")
	defer f.Close()
	for {
		names, rerr := f.Readdirnames(readBatch)
		for _, name := range names {
			if m.count++; m.count%checkEvery == 0 && m.ctx.Err() != nil {
				return m.ctx.Err()
			}
			var st unix.Stat_t
			if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				if isDenied(err) {
					m.denied = true
				}
				continue // The entry went away during the walk.
			}
			m.add(&st)
			if st.Mode&unix.S_IFMT != unix.S_IFDIR {
				continue
			}
			if depth >= maxDepth {
				m.denied = true
				continue
			}
			// The entry can be a link or a file now: then the open
			// fails with ELOOP or ENOTDIR, and the walk skips it.
			sub, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				if isDenied(err) || errors.Is(err, unix.EMFILE) || errors.Is(err, unix.ENFILE) {
					m.denied = true
				}
				continue
			}
			if err := m.walk(sub, depth+1); err != nil {
				return err
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) && isDenied(rerr) {
				m.denied = true
			}
			return nil
		}
		if len(names) == 0 {
			return nil
		}
	}
}

func isDenied(err error) bool {
	return errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM)
}
