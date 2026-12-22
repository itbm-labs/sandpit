//go:build linux

package overlay

import (
	"container/heap"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Names of the overlayfs attributes, after the prefix.
const (
	xattrOpaque   = "opaque"
	xattrRedirect = "redirect"
	xattrMetacopy = "metacopy"
	xattrWhiteout = "whiteout"
)

// xattrPrefix gives the attribute prefix of a mount with or without the
// userxattr option.
func xattrPrefix(userXattr bool) string {
	if userXattr {
		return "user.overlay."
	}
	return "trusted.overlay."
}

// errGone tells that an entry went away while Walk read its folder. A
// running sandbox can change its upper layer, so Walk skips such an entry.
var errGone = errors.New("the entry went away")

// errChanged tells that an entry changed type or inode while a function
// read it.
var errChanged = errors.New("the entry changed while Sandpit read it")

// changedError is the error of an entry that changed while a function read
// it. It matches errChanged.
type changedError struct{ path string }

func (e *changedError) Error() string {
	return quotePath(e.path) + " in the upper layer changed while Sandpit read it; try again"
}

func (e *changedError) Is(target error) bool { return target == errChanged }

// errMount tells that a path crosses into another file system.
var errMount = errors.New("the path crosses into another file system")

// errTruncated stops a walk at WalkOptions.MaxEntries.
var errTruncated = errors.New("the walk reached its entry limit")

// errSkipAll stops a walk when the walk function returns fs.SkipAll.
var errSkipAll = errors.New("the walk function stopped the walk")

// maxEntryTries is the largest number of times that Walk reads an entry
// that changes while Walk reads it. Walk then returns the error.
const maxEntryTries = 3

// Walk lists the entries of the upper layer at upper. It calls fn for each
// entry. A folder comes before the entries in it, and the entries of a
// folder come in the byte order of their names.
//
// Walk opens each folder with openat and O_NOFOLLOW, relative to its
// parent. It never follows a symbolic link: a link is an entry of type
// TypeSymlink, and Walk does not go into it. Walk refuses an entry on
// another file system (a mount in the upper layer), and a path of more
// than MaxPath bytes. It skips an entry that goes away while it reads the
// folder. When an entry changes type or inode while Walk reads it, Walk
// reads it again, at most maxEntryTries times.
//
// For an entry of type TypeFile, the second argument of fn opens the file
// for reading, with O_NOFOLLOW. It checks that the file is still the same
// inode. Call it only before fn returns.
//
// When fn returns fs.SkipDir for a folder, Walk skips the entries in that
// folder. When fn returns fs.SkipDir for another entry, Walk skips the
// remaining entries of its folder. When fn returns fs.SkipAll, Walk stops
// and returns false and nil. Another error stops the walk, and Walk
// returns it.
//
// When Walk gave o.MaxEntries entries and the upper layer has more, it
// stops and returns true.
func Walk(ctx context.Context, upper string, o WalkOptions, fn func(Entry, func() (*os.File, error)) error) (bool, error) {
	exclude, err := cleanExclude(o.Exclude)
	if err != nil {
		return false, err
	}
	rootfd, err := openRoot(upper)
	if err != nil {
		return false, err
	}
	defer unix.Close(rootfd)
	st, err := statAt(rootfd, "")
	if err != nil {
		return false, &os.PathError{Op: "stat", Path: upper, Err: err}
	}
	w := &walker{
		ctx:     ctx,
		prefix:  xattrPrefix(o.UserXattr),
		dev:     st.dev,
		max:     o.MaxEntries,
		exclude: exclude,
		fn:      fn,
	}
	err = w.walkDir(rootfd, "", false)
	switch {
	case errors.Is(err, errTruncated):
		return true, nil
	case errors.Is(err, errSkipAll):
		return false, nil
	}
	return false, err
}

// walker is the state of one Walk call.
type walker struct {
	ctx     context.Context
	prefix  string
	dev     devID
	max     int
	count   int
	exclude map[string]bool
	fn      func(Entry, func() (*os.File, error)) error
}

// walkDir gives the entries of the folder dirfd at path rel. raw tells
// that rel has a name that review mode cannot show exactly.
func (w *walker) walkDir(dirfd int, rel string, raw bool) error {
	limit := 0
	if w.max > 0 {
		// One more name than the walk can give tells if it is truncated.
		limit = w.max - w.count + 1
	}
	var skip func(string) bool
	if len(w.exclude) > 0 {
		skip = func(name string) bool { return w.exclude[joinPath(rel, name)] }
	}
	names, dropped, err := readNames(dirfd, limit, skip)
	if err != nil {
		return fmt.Errorf("read the folder %s of the upper layer: %w", quotePath(rel), err)
	}
	for _, name := range names {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		p := joinPath(rel, name)
		if len(p) > MaxPath {
			return fmt.Errorf("the folder %s of the upper layer has a path of more than %d bytes", quotePath(rel), MaxPath)
		}
		if w.max > 0 && w.count >= w.max {
			return errTruncated
		}
		e, fd, err := w.entry(dirfd, name, p)
		// A running sandbox can replace an entry between the stat and the
		// open, for example with a rename. Read the new entry again.
		for try := 1; try < maxEntryTries && errors.Is(err, errChanged); try++ {
			e, fd, err = w.entry(dirfd, name, p)
		}
		if errors.Is(err, errGone) {
			continue
		}
		if err != nil {
			return err
		}
		e.RawName = e.RawName || raw || !reviewSafe(name)
		w.count++
		err = w.call(dirfd, name, e)
		if errors.Is(err, fs.SkipDir) {
			closeFD(fd)
			if e.Type == TypeDir {
				continue
			}
			return nil
		}
		if errors.Is(err, fs.SkipAll) {
			err = errSkipAll
		}
		if err != nil {
			closeFD(fd)
			return err
		}
		if fd >= 0 {
			err = w.walkDir(fd, p, e.RawName)
			unix.Close(fd)
			if err != nil {
				return err
			}
		}
	}
	if dropped {
		// The folder has more names than the limit kept, but some
		// entries went away: the walk cannot give the names after them.
		return errTruncated
	}
	return nil
}

// call calls the walk function for e, with an open function that works
// only during the call.
func (w *walker) call(dirfd int, name string, e Entry) error {
	done := false
	open := func() (*os.File, error) {
		if done {
			return nil, errors.New("the open function of an entry works only during the walk function")
		}
		if e.Type != TypeFile {
			return nil, fmt.Errorf("%s in the upper layer is not a regular file", quotePath(e.Path))
		}
		return openFileAt(dirfd, name, e.Path, e.Ino, w.dev)
	}
	err := w.fn(e, open)
	done = true
	return err
}

// entry reads the entry name of the folder dirfd. For a folder, it also
// returns an open file descriptor of the folder; else it returns -1.
func (w *walker) entry(dirfd int, name, p string) (Entry, int, error) {
	st, err := statAt(dirfd, name)
	if err != nil {
		return Entry{}, -1, statError(p, err)
	}
	fd := -1
	if st.mode&unix.S_IFMT == unix.S_IFDIR {
		fd, err = openDirAt(dirfd, name)
		if err != nil {
			return Entry{}, -1, openError(p, err)
		}
		if st, err = statAt(fd, ""); err != nil {
			unix.Close(fd)
			return Entry{}, -1, statError(p, err)
		}
	}
	if st.dev != w.dev {
		closeFD(fd)
		return Entry{}, -1, fmt.Errorf("the upper layer has another file system at %s", quotePath(p))
	}
	e := st.entry(p)
	switch st.mode & unix.S_IFMT {
	case unix.S_IFDIR:
		e.Type = TypeDir
		if e.Opaque, err = isOpaque(fd, w.prefix); err == nil {
			e.Redirect, err = hasXattr(fd, w.prefix+xattrRedirect)
		}
		if err != nil {
			unix.Close(fd)
			return Entry{}, -1, fmt.Errorf("read the attributes of %s: %w", quotePath(p), err)
		}
	case unix.S_IFREG:
		e.Type = TypeFile
		if err := w.fileAttrs(dirfd, name, &e); err != nil {
			return Entry{}, -1, err
		}
	case unix.S_IFLNK:
		e.Type = TypeSymlink
		link, err := readlinkAt(dirfd, name)
		if err != nil {
			return Entry{}, -1, linkError(p, err)
		}
		e.Link = link
		e.RawName = !reviewSafe(link)
	case unix.S_IFCHR:
		e.Type = TypeOther
		if st.rdev == (devID{}) {
			e.Type = TypeWhiteout
		}
	default:
		e.Type = TypeOther
	}
	return e, fd, nil
}

// fileAttrs reads the overlayfs attributes of the regular file name in the
// folder dirfd. A zero-size file with the whiteout attribute becomes a
// whiteout.
func (w *walker) fileAttrs(dirfd int, name string, e *Entry) error {
	fd, err := openFileFD(dirfd, name, e.Path, e.Ino, w.dev)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	// One call for the list of names costs less than one call for each
	// attribute, also on the gofer file system of gVisor.
	names, err := xattrNames(fd)
	if err != nil {
		return fmt.Errorf("read the attributes of %s: %w", quotePath(e.Path), err)
	}
	if e.Size == 0 && names[w.prefix+xattrWhiteout] {
		e.Type = TypeWhiteout
		return nil
	}
	e.Metacopy = names[w.prefix+xattrMetacopy]
	e.Redirect = names[w.prefix+xattrRedirect]
	return nil
}

// maxXattrList is the largest list of attribute names that xattrNames
// reads. It is the limit of the kernel (XATTR_LIST_MAX).
const maxXattrList = 64 << 10

// xattrNames gives the names of the extended attributes of the file fd. A
// file system with no extended attributes gives none.
func xattrNames(fd int) (map[string]bool, error) {
	buf := make([]byte, 256)
	for {
		n, err := unix.Flistxattr(fd, buf)
		switch {
		case errors.Is(err, unix.ERANGE) && len(buf) < maxXattrList:
			size, err := unix.Flistxattr(fd, nil)
			if err != nil {
				return nil, err
			}
			buf = make([]byte, min(max(size, 2*len(buf)), maxXattrList))
			continue
		case errors.Is(err, unix.ENOTSUP):
			return nil, nil
		case err != nil:
			return nil, err
		}
		names := map[string]bool{}
		for _, name := range strings.Split(string(buf[:n]), "\x00") {
			if name != "" {
				names[name] = true
			}
		}
		return names, nil
	}
}

// cleanExclude turns the exclusions of WalkOptions into a set of relative
// paths.
func cleanExclude(list []string) (map[string]bool, error) {
	if len(list) == 0 {
		return nil, nil
	}
	m := make(map[string]bool, len(list))
	for _, p := range list {
		c := path.Clean("/" + p)
		if c == "/" {
			return nil, errors.New("an exclusion must name a path in the upper layer, not the whole layer")
		}
		m[c[1:]] = true
	}
	return m, nil
}

// reviewSafe tells if review mode can show the name exactly: it is valid
// UTF-8 and has no backslash.
func reviewSafe(name string) bool {
	return utf8.ValidString(name) && strings.IndexByte(name, '\\') < 0
}

// joinPath joins a relative folder path and a name.
func joinPath(rel, name string) string {
	if rel == "" {
		return name
	}
	return rel + "/" + name
}

// quotePath quotes a path of the upper layer for an error message. Go
// quoting escapes control characters and bytes that are not valid UTF-8.
func quotePath(rel string) string {
	if rel == "" {
		return "/"
	}
	return strconv.Quote(rel)
}

// statError gives the error of a failed stat of the entry p. A missing
// entry gives errGone.
func statError(p string, err error) error {
	if errors.Is(err, unix.ENOENT) {
		return errGone
	}
	return fmt.Errorf("stat %s in the upper layer: %w", quotePath(p), err)
}

// openError gives the error of a failed open of the entry p. A missing
// entry gives errGone.
func openError(p string, err error) error {
	switch {
	case errors.Is(err, unix.ENOENT):
		return errGone
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		return &changedError{p}
	}
	return fmt.Errorf("open %s in the upper layer: %w", quotePath(p), err)
}

// linkError gives the error of a failed readlink of the entry p. It does
// not show the link target.
func linkError(p string, err error) error {
	switch {
	case errors.Is(err, unix.ENOENT):
		return errGone
	case errors.Is(err, unix.EINVAL):
		return &changedError{p}
	}
	return fmt.Errorf("read the symbolic link %s in the upper layer: %w", quotePath(p), err)
}

// closeFD closes fd when it is an open file descriptor.
func closeFD(fd int) {
	if fd >= 0 {
		unix.Close(fd)
	}
}

// openRoot opens the folder upper. The caller gives this path, so a
// symbolic link at it is followed.
func openRoot(upper string) (int, error) {
	fd, err := unix.Open(upper, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: upper, Err: err}
	}
	return fd, nil
}

// openDirAt opens the folder name in the folder dirfd. It never follows a
// symbolic link at name.
func openDirAt(dirfd int, name string) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return fd, err
	}
}

// openFileFD opens the regular file name in the folder dirfd for reading.
// It never follows a symbolic link and never blocks on a FIFO. It checks
// that the file is the regular file ino on the device dev.
func openFileFD(dirfd int, name, p string, ino uint64, dev devID) (int, error) {
	var fd int
	var err error
	for {
		fd, err = unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		return -1, openError(p, err)
	}
	st, err := statAt(fd, "")
	if err != nil {
		unix.Close(fd)
		return -1, statError(p, err)
	}
	if st.mode&unix.S_IFMT != unix.S_IFREG || st.ino != ino || st.dev != dev {
		unix.Close(fd)
		return -1, &changedError{p}
	}
	return fd, nil
}

// openFileAt is openFileFD that returns an *os.File in blocking mode.
func openFileAt(dirfd int, name, p string, ino uint64, dev devID) (*os.File, error) {
	fd, err := openFileFD(dirfd, name, p, ino, dev)
	if err != nil {
		return nil, err
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), p), nil
}

// readlinkAt reads the target of the symbolic link name in the folder
// dirfd.
func readlinkAt(dirfd int, name string) (string, error) {
	buf := make([]byte, MaxPath+1)
	n, err := unix.Readlinkat(dirfd, name, buf)
	if err != nil {
		return "", err
	}
	if n > MaxPath {
		return "", fmt.Errorf("the link target has more than %d bytes", MaxPath)
	}
	return string(buf[:n]), nil
}

// hasXattr tells if the file fd has the extended attribute attr. A file
// system with no extended attributes has none.
func hasXattr(fd int, attr string) (bool, error) {
	_, err := unix.Fgetxattr(fd, attr, nil)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, unix.ENODATA), errors.Is(err, unix.ENOTSUP):
		return false, nil
	}
	return false, err
}

// isOpaque tells if the opaque attribute of the folder fd is "y". The
// value "x" and all other values are not opaque, as for the kernel.
func isOpaque(fd int, prefix string) (bool, error) {
	var buf [1]byte
	n, err := unix.Fgetxattr(fd, prefix+xattrOpaque, buf[:])
	switch {
	case err == nil:
		return n == 1 && buf[0] == 'y', nil
	case errors.Is(err, unix.ENODATA), errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.ERANGE):
		return false, nil
	}
	return false, err
}

// readNames reads the names of the folder dirfd and sorts them in byte
// order. It leaves out "." and ".." and each name for which skip returns
// true. With limit > 0 it keeps only the limit smallest names, so that a
// folder with very many entries cannot use much memory, and it tells if it
// dropped names.
func readNames(dirfd int, limit int, skip func(string) bool) ([]string, bool, error) {
	buf := make([]byte, 32<<10)
	var names nameHeap
	var batch []string
	dropped := false
	for {
		n, err := unix.ReadDirent(dirfd, buf)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		if n <= 0 {
			break
		}
		_, _, batch = unix.ParseDirent(buf[:n], -1, batch[:0])
		for _, name := range batch {
			if skip != nil && skip(name) {
				continue
			}
			switch {
			case limit <= 0:
				names = append(names, name)
			case len(names) < limit:
				heap.Push(&names, name)
			default:
				dropped = true
				if name < names[0] {
					names[0] = name
					heap.Fix(&names, 0)
				}
			}
		}
	}
	sort.Strings(names)
	return names, dropped, nil
}

// dirEmpty tells if the folder dirfd has no entries.
func dirEmpty(dirfd int) (bool, error) {
	buf := make([]byte, 4096)
	var batch []string
	for {
		n, err := unix.ReadDirent(dirfd, buf)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return false, err
		}
		if n <= 0 {
			return true, nil
		}
		if _, _, batch = unix.ParseDirent(buf[:n], 1, batch[:0]); len(batch) > 0 {
			return false, nil
		}
	}
}

// nameHeap is a max-heap of names: names[0] is the largest name.
type nameHeap []string

func (h nameHeap) Len() int           { return len(h) }
func (h nameHeap) Less(i, j int) bool { return h[i] > h[j] }
func (h nameHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *nameHeap) Push(x any)        { *h = append(*h, x.(string)) }
func (h *nameHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// devID is a device number.
type devID struct{ major, minor uint32 }

// fileStat holds the stat data of an entry.
type fileStat struct {
	mode                       uint32
	uid, gid                   uint32
	size                       int64
	ino, nlink                 uint64
	dev, rdev                  devID
	atime, mtime, ctime, btime time.Time
}

// entry gives an Entry with the stat data, for the path p.
func (st fileStat) entry(p string) Entry {
	return Entry{
		Path:       p,
		Mode:       st.mode,
		UID:        int(st.uid),
		GID:        int(st.gid),
		Size:       st.size,
		Rdev:       unix.Mkdev(st.rdev.major, st.rdev.minor),
		Ino:        st.ino,
		Nlink:      st.nlink,
		AccessTime: st.atime,
		ModTime:    st.mtime,
		ChangeTime: st.ctime,
		BirthTime:  st.btime,
	}
}

// noStatx tells that the kernel has no statx system call.
var noStatx atomic.Bool

// statAt gives the stat data of the entry name in the folder dirfd. It
// never follows a symbolic link at name. With an empty name, it gives the
// stat data of dirfd itself.
func statAt(dirfd int, name string) (fileStat, error) {
	flags := unix.AT_SYMLINK_NOFOLLOW
	if name == "" {
		flags |= unix.AT_EMPTY_PATH
	}
	if !noStatx.Load() {
		var sx unix.Statx_t
		err := unix.Statx(dirfd, name, flags|unix.AT_STATX_SYNC_AS_STAT, unix.STATX_BASIC_STATS|unix.STATX_BTIME, &sx)
		if err == nil {
			return fromStatx(&sx), nil
		}
		if !errors.Is(err, unix.ENOSYS) {
			return fileStat{}, err
		}
		noStatx.Store(true)
	}
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, flags); err != nil {
		return fileStat{}, err
	}
	return fromStat(&st), nil
}

func fromStatx(sx *unix.Statx_t) fileStat {
	st := fileStat{
		mode:  uint32(sx.Mode),
		uid:   sx.Uid,
		gid:   sx.Gid,
		size:  int64(sx.Size),
		ino:   sx.Ino,
		nlink: uint64(sx.Nlink),
		dev:   devID{sx.Dev_major, sx.Dev_minor},
		rdev:  devID{sx.Rdev_major, sx.Rdev_minor},
		atime: time.Unix(sx.Atime.Sec, int64(sx.Atime.Nsec)),
		mtime: time.Unix(sx.Mtime.Sec, int64(sx.Mtime.Nsec)),
		ctime: time.Unix(sx.Ctime.Sec, int64(sx.Ctime.Nsec)),
	}
	if sx.Mask&unix.STATX_BTIME != 0 && (sx.Btime.Sec != 0 || sx.Btime.Nsec != 0) {
		st.btime = time.Unix(sx.Btime.Sec, int64(sx.Btime.Nsec))
	}
	return st
}

func fromStat(s *unix.Stat_t) fileStat {
	return fileStat{
		mode:  s.Mode,
		uid:   s.Uid,
		gid:   s.Gid,
		size:  s.Size,
		ino:   s.Ino,
		nlink: uint64(s.Nlink),
		dev:   devID{unix.Major(uint64(s.Dev)), unix.Minor(uint64(s.Dev))},
		rdev:  devID{unix.Major(uint64(s.Rdev)), unix.Minor(uint64(s.Rdev))},
		atime: time.Unix(s.Atim.Unix()),
		mtime: time.Unix(s.Mtim.Unix()),
		ctime: time.Unix(s.Ctim.Unix()),
	}
}
