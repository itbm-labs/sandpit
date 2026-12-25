package ownership

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
)

// overflowID is the ID that the kernel shows for an ID with no mapping, for
// example of a file of another host user. It can also be a subordinate ID.
const overflowID = 65534

// batch is the number of names that the walk reads from a folder in one step.
const batch = 1024

// IDs are the IDs of the outer user namespace. The host user is ID 0 there.
type IDs struct {
	// Root is the UID of guest root.
	Root int
}

// Walk changes the owner of the files at and under each path to the user, ID
// 0. The caller must be root in the outer user namespace. It never follows a
// symbolic link, does not leave a path, and does not enter another mount. A
// path that it cannot open makes the report incomplete.
//
// The sandbox can run and change the folder. So Walk opens an entry before it
// looks at the owner, and changes the owner of the open entry.
func Walk(ctx context.Context, paths []string, ids IDs, o Options) Report {
	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.Timeout)
		defer cancel()
	}
	var rep Report
	for _, p := range paths {
		w := &walker{ctx: ctx, ids: ids, o: o}
		if err := w.path(p); err != nil {
			w.rep.Error, w.rep.Incomplete = err.Error(), true
		}
		rep.add(w.rep)
	}
	return rep
}

type walker struct {
	ctx context.Context
	ids IDs
	o   Options
	rep Report
	n   int
}

// path handles one start path. Its parent folder is trusted: the caller
// resolved the path.
func (w *walker) path(p string) error {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return fmt.Errorf("%q is not a clean absolute path", p)
	}
	fd, err := unix.Open(p, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: p, Err: err}
	}
	defer unix.Close(fd)
	isDir, listed := w.entry(fd, p, false)
	if !isDir {
		return nil
	}
	// The kernel opens the folder of fd again, also when p changed.
	dir, err := openDir(fd, ".")
	if err != nil {
		return &os.PathError{Op: "open", Path: p, Err: err}
	}
	w.dir(dir, p, listed, 0)
	return nil
}

// openDir opens the folder name of the open folder dir.
func openDir(dir int, name string) (int, error) {
	how := unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NOATIME,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	}
	fd, err := unix.Openat2(dir, name, &how)
	if err == unix.EPERM {
		// Only the owner can open with O_NOATIME.
		how.Flags &^= unix.O_NOATIME
		fd, err = unix.Openat2(dir, name, &how)
	}
	return fd, err
}

// done tells if the walk must end. It asks the context only for some calls.
func (w *walker) done() bool {
	if w.n++; w.n%256 == 0 && w.ctx.Err() != nil {
		w.rep.Incomplete = true
	}
	return w.rep.Incomplete && w.ctx.Err() != nil
}

// dir walks the entries of the open folder fd, and closes it. listed tells
// that a path of a report has the folder.
func (w *walker) dir(fd int, name string, listed bool, depth int) {
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	if depth >= maxDepth {
		w.rep.Incomplete = true
		return
	}
	for {
		names, err := f.Readdirnames(batch)
		for _, n := range names {
			if w.done() {
				return
			}
			w.child(int(f.Fd()), n, filepath.Join(name, n), listed, depth)
		}
		if err != nil {
			if err != io.EOF {
				w.rep.Incomplete = true
			}
			return
		}
	}
}

// child handles the entry name of the open folder dir.
func (w *walker) child(dir int, name, full string, listed bool, depth int) {
	if slices.Contains(w.o.Skip, full) {
		return
	}
	// One call is enough for a file of the user, which is the usual case.
	var st unix.Statx_t
	if err := unix.Statx(dir, name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, unix.STATX_TYPE|unix.STATX_UID, &st); err != nil {
		if err != unix.ENOENT {
			w.rep.Incomplete = true
		}
		return
	}
	isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
	if st.Uid != 0 {
		fd, err := unix.Openat2(dir, name, &unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV,
		})
		if err != nil {
			// EXDEV is a mount, and ENOENT a file that is gone.
			if err != unix.ENOENT && err != unix.EXDEV {
				w.rep.Incomplete = true
			}
			return
		}
		isDir, listed = w.entry(fd, full, listed)
		unix.Close(fd)
	}
	if !isDir {
		return
	}
	fd, err := openDir(dir, name)
	if err != nil {
		switch err {
		case unix.ENOENT, unix.EXDEV, unix.ENOTDIR, unix.ELOOP:
		case unix.EACCES, unix.EPERM:
			// A folder of another host user that this user cannot read: no
			// sandbox of the user could read it.
		default:
			w.rep.Incomplete = true
		}
		return
	}
	w.dir(fd, full, listed, depth+1)
}

// entry changes the owner of the open entry fd when the options select it. It
// tells if the entry is a folder, and if a path of the report has it.
func (w *walker) entry(fd int, full string, listed bool) (isDir, inReport bool) {
	var st unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &st); err != nil {
		w.rep.Incomplete = true
		return false, listed
	}
	isDir = st.Mode&unix.S_IFMT == unix.S_IFDIR
	if st.Uid == 0 || !w.newer(&st) {
		return isDir, listed
	}
	root := int(st.Uid) == w.ids.Root
	if w.o.RootOnly && !root {
		if st.Uid != overflowID {
			w.rep.Other++
			if !listed {
				w.rep.OtherPaths = samples(w.rep.OtherPaths, full)
			}
			return isDir, true
		}
		return isDir, listed
	}
	// A group of the user stays: the kernel shows it as ID 0, or refuses the
	// change when it has no mapping.
	if !w.o.DryRun {
		if err := unix.Fchownat(fd, "", 0, 0, unix.AT_EMPTY_PATH|unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if st.Uid == overflowID {
				// A file of another host user.
				return isDir, listed
			}
			w.rep.Failed++
			if w.rep.Error == "" {
				w.rep.Error = err.Error()
			}
			w.rep.FailedPaths = samples(w.rep.FailedPaths, full)
			return isDir, listed
		}
	} else if st.Uid == overflowID {
		return isDir, listed
	}
	w.rep.Given++
	if root {
		w.rep.Root++
	}
	if !listed {
		w.rep.GivenPaths = samples(w.rep.GivenPaths, full)
	}
	return isDir, true
}

// newer tells if the entry is not older than Options.Since. With no time of
// birth, it uses the time of the last change of the inode, which is never
// before the birth.
func (w *walker) newer(st *unix.Statx_t) bool {
	if w.o.Since.IsZero() {
		return true
	}
	t := st.Ctime
	if st.Mask&unix.STATX_BTIME != 0 && st.Btime.Sec > 0 {
		t = st.Btime
	}
	return !time.Unix(t.Sec, int64(t.Nsec)).Before(w.o.Since)
}
