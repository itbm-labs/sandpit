package cover

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// maxParts is the largest number of names in the path of a Cover.
const maxParts = 256

// State is the result of a look at a path.
type State int

const (
	// Kept tells that the shadow is over the path.
	Kept State = iota
	// Mounted tells that another file or folder was there, and that the
	// shadow is over it now.
	Mounted
	// Missing tells that nothing is at the path.
	Missing
)

// Item is one shadow.
type Item struct {
	// Path is the path in the root folder, with slashes. It has no "."
	// and no "..".
	Path string
	// File tells that the shadow is a file. Else it is a folder.
	File bool
	// Drop makes the kernel drop the names of the file system that nothing
	// uses. It is only for an overlay on virtio-fs, and else nil. When the
	// host replaces the path, the overlay keeps the old name, because the
	// mount uses it, and each access gives ESTALE. Ensure then removes the
	// mount, calls Drop, and mounts the shadow on the new file.
	Drop func() error
}

// Cover holds one shadow over its path. It is not safe for concurrent use.
type Cover struct {
	item  Item
	parts []string
	root  int
	// spare is a mount of the data that is not in the mount tree, or -1. When
	// it goes into the tree, a new one takes its place.
	spare int
	// placed is the shadow in the mount tree, or -1. When the kernel removed
	// it, placed is a mount that is not in the tree.
	placed int
	id     fileID
}

// fileID identifies a file or a folder.
type fileID struct{ dev, ino uint64 }

func idOf(st *unix.Stat_t) fileID { return fileID{uint64(st.Dev), st.Ino} }

// New returns the Cover of item in the folder root. source is a path of the
// data: the shadow file or the shadow folder. It can also be the path at
// which the shadow is now. New changes nothing in the mount tree. The
// caller keeps root open while it uses the Cover.
func New(root int, item Item, source string) (*Cover, error) {
	if item.Path == "" || path.IsAbs(item.Path) || path.Clean(item.Path) != item.Path || item.Path == "." ||
		item.Path == ".." || strings.HasPrefix(item.Path, "../") || strings.IndexByte(item.Path, 0) >= 0 {
		return nil, fmt.Errorf("bad path %q of a shadow", item.Path)
	}
	parts := strings.Split(item.Path, "/")
	if len(parts) > maxParts {
		return nil, fmt.Errorf("the path of a shadow has more than %d folders", maxParts)
	}
	fd, err := unix.OpenTree(unix.AT_FDCWD, source, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return nil, &fs.PathError{Op: "open_tree", Path: source, Err: err}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, &fs.PathError{Op: "stat", Path: source, Err: err}
	}
	if isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR; isDir == item.File {
		unix.Close(fd)
		return nil, fmt.Errorf("the data %s of the shadow has the wrong type", source)
	}
	return &Cover{item: item, parts: parts, root: root, spare: fd, placed: -1, id: idOf(&st)}, nil
}

// Close closes the files of the Cover. A mount in the tree stays.
func (c *Cover) Close() {
	for _, fd := range []*int{&c.spare, &c.placed} {
		if *fd >= 0 {
			unix.Close(*fd)
			*fd = -1
		}
	}
}

// Path returns the path of the shadow in its root folder.
func (c *Cover) Path() string { return c.item.Path }

// Ensure looks at the path and mounts the shadow when another file or folder
// is there. Before it looks for a name in a folder, it calls visit with a
// file descriptor of the folder. With revalidate, it makes the kernel ask
// the file system for each name, also when it still knows the name.
func (c *Cover) Ensure(revalidate bool, visit func(dir int)) (State, error) {
	// A host program can replace the path again between the look and the
	// mount. The mount then fails, and Ensure looks again.
	var err error
	for range 8 {
		var st State
		if st, err = c.ensure(revalidate, visit); !errors.Is(err, unix.ENOENT) && !errors.Is(err, unix.ESTALE) {
			return st, err
		}
		if errors.Is(err, unix.ESTALE) && c.item.Drop != nil {
			if derr := c.drop(); derr != nil {
				return Missing, derr
			}
		}
	}
	return Missing, err
}

// drop removes the mount of the shadow, which uses an old name of an
// overlay, and makes the kernel drop the name.
func (c *Cover) drop() error {
	if c.placed >= 0 {
		// The path of the mount gives ESTALE, but the file descriptor does
		// not. EINVAL tells that the kernel removed the mount.
		err := unix.Unmount("/proc/self/fd/"+strconv.Itoa(c.placed), unix.MNT_DETACH)
		if err != nil && !errors.Is(err, unix.EINVAL) {
			return &fs.PathError{Op: "unmount", Path: c.item.Path, Err: err}
		}
		unix.Close(c.placed)
		c.placed = -1
	}
	return c.item.Drop()
}

func (c *Cover) ensure(revalidate bool, visit func(dir int)) (State, error) {
	dir := c.root
	defer func() {
		if dir != c.root {
			unix.Close(dir)
		}
	}()
	for i, name := range c.parts {
		last := i == len(c.parts)-1
		if visit != nil {
			visit(dir)
		}
		if revalidate {
			c.revalidate(dir, name)
		}
		flags := unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if !last {
			flags |= unix.O_DIRECTORY
		}
		fd, err := openat(dir, name, flags)
		switch {
		case errors.Is(err, unix.ENOENT):
			return Missing, nil
		case errors.Is(err, unix.ENOTDIR), errors.Is(err, unix.ELOOP):
			return Missing, fmt.Errorf("%s is not a folder now", path.Join(c.parts[:i+1]...))
		case err != nil:
			return Missing, &fs.PathError{Op: "open", Path: path.Join(c.parts[:i+1]...), Err: err}
		}
		if !last {
			if dir != c.root {
				unix.Close(dir)
			}
			dir = fd
			continue
		}
		defer unix.Close(fd)
		return c.mountOn(fd)
	}
	return Missing, nil // Not reached: a path has one name or more.
}

// mountOn mounts the shadow on the file or folder fd, when fd is not the
// shadow.
func (c *Cover) mountOn(fd int) (State, error) {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return Missing, &fs.PathError{Op: "stat", Path: c.item.Path, Err: err}
	}
	if idOf(&st) == c.id {
		if c.placed < 0 {
			// The caller made this mount.
			p, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
			if err != nil {
				return Kept, &fs.PathError{Op: "dup", Path: c.item.Path, Err: err}
			}
			c.placed = p
		}
		return Kept, nil
	}
	if isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR; isDir == c.item.File {
		if c.item.File {
			return Missing, errors.New("a folder is there now, and the shadow is a file")
		}
		return Missing, errors.New("no folder is there now, and the shadow is a folder")
	}
	if c.spare < 0 {
		return Missing, &fs.PathError{Op: "mount", Path: c.item.Path, Err: errors.New("no copy of the mount is left")}
	}
	err := unix.MoveMount(c.spare, "", fd, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH)
	if err != nil {
		return Missing, &fs.PathError{Op: "mount", Path: c.item.Path, Err: err}
	}
	if c.placed >= 0 {
		unix.Close(c.placed)
	}
	c.placed, c.spare = c.spare, -1
	// Make the next mount now, while the shadow is in the tree: the kernel
	// copies no mount that it removed from the tree.
	c.spare, err = unix.OpenTree(c.placed, "", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC|unix.AT_EMPTY_PATH)
	if err != nil {
		c.spare = -1
		return Mounted, &fs.PathError{Op: "open_tree", Path: c.item.Path, Err: err}
	}
	return Mounted, nil
}

// revalidate makes the kernel ask the file system for name in dir. A look-up
// for a new name does this in each case (LOOKUP_EXCL), also in FUSE. The
// call asks for a link from another mount to name, so it always fails: with
// EEXIST when name exists, else with EXDEV. It makes nothing.
func (c *Cover) revalidate(dir int, name string) {
	if c.spare >= 0 {
		_ = unix.Linkat(c.spare, "", dir, name, unix.AT_EMPTY_PATH)
	}
}

// openat is unix.Openat, and starts again after a signal.
func openat(dir int, name string, flags int) (int, error) {
	for {
		fd, err := unix.Openat(dir, name, flags, 0)
		if !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}
