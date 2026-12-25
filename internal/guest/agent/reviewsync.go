//go:build linux

package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Host versions for a running sandbox in review mode.
//
// The daemon sends the host version of an applied file that the host
// changed after the apply (guestproto.OpReviewSync). The guest agent writes
// it in the merged view of the workspace, as another program in the sandbox
// would do. Nobody writes the upper layer below the mounted overlay.
//
// The agent changes a file only when that loses no work of the sandbox:
//
//   - The file has the content that the daemon expects, and it has no other
//     hard link.
//   - No process has the file open for writing. The agent looks one time
//     before the change and one time after it. A process that opened the file
//     between the two gets its file back.
//
// A new version comes with a new file and a rename, so a program that reads
// the file never sees one half of it. A program that keeps the content in
// its memory does not see the new version until it reads the file again. The
// same is true for a host file that the sandbox never wrote.
//
// The daemon treats each answer as untrusted: a wrong answer can only hide or
// show changes of the sandbox itself.

func init() { registerFeature(guestproto.FeatureReviewSync) }

// syncPrefix is the start of the names of the temporary files. They are in the
// folder of the file, because a rename needs one file system.
const syncPrefix = ".sandpit-sync-"

// errSyncBusy and errSyncChanged give the results guestproto.SyncBusy and
// guestproto.SyncChanged.
var (
	errSyncBusy    = errors.New("a process has the file open for writing")
	errSyncChanged = errors.New("the sandbox has another version of the file")
)

// reviewSync handles guestproto.OpReviewSync.
func (a *agent) reviewSync(st net.Conn) {
	s, err := a.openReviewSync()
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	defer s.root.Close()
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	for {
		files, err := guestproto.ReadReviewSyncBatch(st)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				a.log.printf("review.sync: %v", err)
			}
			return
		}
		for _, err := range s.sync(files) {
			res := guestproto.ReviewSynced{Result: guestproto.SyncDone}
			switch {
			case errors.Is(err, errSyncBusy):
				res.Result = guestproto.SyncBusy
			case errors.Is(err, errSyncChanged):
				res.Result = guestproto.SyncChanged
			case err != nil:
				res.Result = guestproto.SyncFailed
				a.log.printf("review.sync: cannot write the host version of a file: %s", replayErrText(err))
			}
			if err := guestproto.WriteJSON(st, res); err != nil {
				return
			}
		}
	}
}

// openReviewSync opens the merged view of the workspace.
func (a *agent) openReviewSync() (*reviewSyncer, error) {
	rc := a.cfg.Review
	if rc == nil {
		return nil, errors.New("this sandbox is not in review mode")
	}
	p, err := cleanGuestPath(rc.Path)
	if err != nil {
		return nil, fmt.Errorf("the review configuration: %w", err)
	}
	root, err := os.OpenRoot(a.sys.path(p))
	if err != nil {
		return nil, fmt.Errorf("the workspace of the review overlay: %w", err)
	}
	return &reviewSyncer{root: root, procRoot: a.opts.procRoot}, nil
}

// reviewSyncer writes host versions in the workspace root.
type reviewSyncer struct {
	root     *os.Root
	procRoot string
	// noLease makes findWriters use procRoot also when the kernel has leases.
	// Only the tests set it.
	noLease bool
	// between runs after the changes and before the second look for writers.
	// Only the tests set it.
	between func()
}

// syncFile is one file of a batch.
type syncFile struct {
	it   guestproto.ReviewSync
	data []byte
	// f is the file of the sandbox, open for reading, and fi its information
	// before the change. f is nil when the agent has no file to change.
	f  *os.File
	fi fs.FileInfo
	// create tells that the sandbox has no entry, and that the host has a
	// file.
	create bool
	// busy tells that a process has f open for writing.
	busy bool
	// old is the second name of f after the change, or empty. now is the
	// information of the new file, or nil after a removal.
	old string
	now fs.FileInfo
	err error
}

// sync makes the entries of the files the host versions, and gives one error
// or nil for each file.
//
// The search for writers can be slow. So sync looks one time for all files,
// changes all, and then looks one time again.
func (s *reviewSyncer) sync(files []guestproto.ReviewSyncFile) []error {
	all := make([]*syncFile, len(files))
	for i, sf := range files {
		c := &syncFile{it: sf.Item, data: sf.Data}
		all[i] = c
		c.err = s.open(c)
		if c.f != nil {
			defer c.f.Close()
		}
	}
	s.findWriters(all)
	for _, c := range all {
		switch {
		case c.err != nil:
		case c.busy:
			c.err = errSyncBusy
		case c.create:
			c.err = s.create(c.it, c.data)
		case c.f != nil && c.it.Remove:
			c.err = s.remove(c)
		case c.f != nil:
			c.err = s.replace(c)
		}
	}
	if s.between != nil {
		s.between()
	}
	s.findWriters(all)
	errs := make([]error, len(all))
	for i, c := range all {
		if c.old != "" {
			c.err = s.finish(c)
		}
		errs[i] = c.err
	}
	return errs
}

// open looks at the entry of c. It opens the file that the agent has to
// change, or sets c.create.
func (s *reviewSyncer) open(c *syncFile) error {
	it := c.it
	if !it.Remove {
		if sum := sha256.Sum256(c.data); hex.EncodeToString(sum[:]) != it.SHA256 {
			return errors.New("the content does not have its SHA-256")
		}
	}
	// os.Root stays in the workspace, but it follows a symbolic link in it.
	for q := path.Dir(it.Path); q != "."; q = path.Dir(q) {
		if fi, err := s.root.Lstat(q); err != nil || !fi.IsDir() {
			return errSyncChanged
		}
	}
	fi, err := s.root.Lstat(it.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !it.Remove && it.Have != "" {
			return errSyncChanged
		}
		c.create = !it.Remove
		return nil
	case err != nil:
		return err
	case !fi.Mode().IsRegular():
		return errSyncChanged
	}
	f, err := s.root.OpenFile(it.Path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	if c.fi, err = check(it, f, fi); err != nil || c.fi == nil {
		f.Close()
		return err
	}
	c.f = f
	return nil
}

// check tells if the agent can change the file f of it, when no process writes
// the file. It gives the information of the file, or nil when the file is the
// host version already.
func check(it guestproto.ReviewSync, f *os.File, want fs.FileInfo) (fs.FileInfo, error) {
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(fi, want) || !fi.Mode().IsRegular() {
		return nil, errSyncChanged
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	switch sum := hex.EncodeToString(h.Sum(nil)); {
	case !it.Remove && sum == it.SHA256 && (it.Mode == 0 || fs.FileMode(it.Mode) == fi.Mode().Perm()):
		return nil, nil
	case sum != it.Have:
		return nil, errSyncChanged
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
		return nil, errSyncChanged
	}
	return fi, nil
}

// replace writes the new version over the file of c, and keeps the file under
// the name c.old.
func (s *reviewSyncer) replace(c *syncFile) error {
	mode := c.fi.Mode().Perm()
	if c.it.Mode != 0 {
		mode = fs.FileMode(c.it.Mode)
	}
	tmp, err := s.write(c.it, c.data, mode, c.fi)
	if err != nil {
		return err
	}
	defer s.root.Remove(tmp)
	if c.now, err = s.root.Lstat(tmp); err != nil {
		return err
	}
	old := syncName(c.it.Path)
	if err := s.root.Link(c.it.Path, old); err != nil {
		return err
	}
	for _, p := range []string{old, c.it.Path} {
		if now, err := s.root.Lstat(p); err != nil || !os.SameFile(now, c.fi) {
			_ = s.root.Remove(old)
			return errSyncChanged
		}
	}
	if err := s.root.Rename(tmp, c.it.Path); err != nil {
		_ = s.root.Remove(old)
		return err
	}
	c.old = old
	return nil
}

// remove takes the file of c away, and keeps it under the name c.old.
func (s *reviewSyncer) remove(c *syncFile) error {
	old := syncName(c.it.Path)
	if err := s.root.Rename(c.it.Path, old); err != nil {
		return err
	}
	if now, err := s.root.Lstat(old); err != nil || !os.SameFile(now, c.fi) {
		return errors.Join(errSyncChanged, s.putBack(old, c.it.Path))
	}
	c.old = old
	return nil
}

// finish ends the change of c. When a process wrote the old file, or can still
// write it, the process gets its file back.
func (s *reviewSyncer) finish(c *syncFile) error {
	err := errSyncBusy
	if !c.busy {
		now, serr := c.f.Stat()
		switch {
		case serr != nil:
			err = serr
		case now.Size() == c.fi.Size() && now.ModTime().Equal(c.fi.ModTime()):
			return s.root.Remove(c.old)
		default:
			err = errSyncChanged
		}
	}
	var rerr error
	if c.it.Remove {
		rerr = s.putBack(c.old, c.it.Path)
	} else if now, lerr := s.root.Lstat(c.it.Path); lerr == nil && os.SameFile(now, c.now) {
		rerr = s.root.Rename(c.old, c.it.Path)
	} else {
		// Another process replaced or removed the new file. That is the last
		// version, as it would be without the agent.
		rerr = s.root.Remove(c.old)
	}
	if rerr != nil {
		return rerr
	}
	return err
}

// putBack gives the file old the name p again. It does not write over a file
// that a process made in the meantime.
func (s *reviewSyncer) putBack(old, p string) error {
	if err := s.root.Link(old, p); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return s.root.Remove(old)
}

// create writes a file where the sandbox has no entry.
func (s *reviewSyncer) create(it guestproto.ReviewSync, data []byte) error {
	dir, err := s.root.Lstat(path.Dir(it.Path))
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if it.Mode != 0 {
		mode = fs.FileMode(it.Mode)
	}
	tmp, err := s.write(it, data, mode, dir)
	if err != nil {
		return err
	}
	defer s.root.Remove(tmp)
	// Link does not write over a file that a process made in this time.
	if err := s.root.Link(tmp, it.Path); errors.Is(err, fs.ErrExist) {
		return errSyncChanged
	} else if err != nil {
		return err
	}
	return nil
}

// write writes a temporary file for it, with the owner of the entry like. It
// gives its name.
func (s *reviewSyncer) write(it guestproto.ReviewSync, data []byte, mode fs.FileMode, like fs.FileInfo) (string, error) {
	tmp := syncName(it.Path)
	f, err := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}
	_, err = f.Write(data)
	if st, ok := like.Sys().(*syscall.Stat_t); ok && err == nil && os.Geteuid() == 0 {
		err = f.Chown(int(st.Uid), int(st.Gid))
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && it.Time > 0 {
		// Build tools compare the times of the files.
		err = s.root.Chtimes(tmp, time.Time{}, time.Unix(0, it.Time))
	}
	if err != nil {
		_ = s.root.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

// syncName gives a new temporary name in the folder of p.
func syncName(p string) string {
	return path.Join(path.Dir(p), syncPrefix+rand.Text())
}

// findWriters sets busy for each file that a process has open for writing. It
// does not find a process that maps the file in its memory and then closes it.
func (s *reviewSyncer) findWriters(files []*syncFile) {
	var rest []*syncFile
	for _, c := range files {
		if c.f == nil || c.err != nil {
			continue
		}
		var ok bool
		if !s.noLease {
			c.busy, ok = leaseBusy(c.f)
		}
		if !ok {
			rest = append(rest, c)
		}
	}
	if len(rest) > 0 {
		s.findInProc(rest)
	}
}

// fileID names a file of the system.
type fileID struct{ dev, ino uint64 }

// fileStamp is the size and the time of the last change of a file.
type fileStamp struct{ size, sec, nsec int64 }

func stampOf(size int64, t unix.Timespec) fileStamp {
	sec, nsec := t.Unix()
	return fileStamp{size, sec, nsec}
}

// findInProc is findWriters for a system with no leases (gVisor). It reads the
// open files of all processes, and a sandbox can have many of them.
//
// When apply writes the host file, the overlay of gVisor gives the name a new
// inode number, also when the sandbox keeps its file. A file that a process
// opened before keeps the old number, and its link in /proc has the text
// "NAME (deleted)". So the number does not find such a process, but the name
// together with the size and the time of the file does. When the process
// writes the file after c.fi, the size or the time is another one, and finish
// sees that.
func (s *reviewSyncer) findInProc(files []*syncFile) {
	byID := make(map[fileID][]*syncFile, len(files))
	byStamp := make(map[fileStamp][]*syncFile, len(files))
	for _, c := range files {
		st, ok := c.fi.Sys().(*syscall.Stat_t)
		// A file that nobody can find counts as busy.
		c.busy = !ok
		if ok {
			id := fileID{uint64(st.Dev), uint64(st.Ino)}
			byID[id] = append(byID[id], c)
			stamp := stampOf(st.Size, unix.Timespec(st.Mtim))
			byStamp[stamp] = append(byStamp[stamp], c)
		}
	}
	procs, err := os.ReadDir(s.procRoot)
	if err != nil {
		for _, c := range files {
			c.busy = true
		}
		return
	}
	var st unix.Stat_t
	for _, p := range procs {
		if _, err := strconv.Atoi(p.Name()); err != nil {
			continue
		}
		dir := filepath.Join(s.procRoot, p.Name())
		// A process that ended has no files.
		fds, _ := os.ReadDir(filepath.Join(dir, "fd"))
		for _, fd := range fds {
			link := filepath.Join(dir, "fd", fd.Name())
			if unix.Stat(link, &st) != nil {
				continue
			}
			open := byID[fileID{uint64(st.Dev), uint64(st.Ino)}]
			if like := byStamp[stampOf(st.Size, st.Mtim)]; len(open) == 0 && len(like) > 0 {
				open = s.withName(like, link)
			}
			if len(open) == 0 {
				continue
			}
			info, err := readLimited(filepath.Join(dir, "fdinfo", fd.Name()), 4096)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if flags, ok := fdFlags(string(info)); !ok || flags&syscall.O_ACCMODE != syscall.O_RDONLY {
				for _, c := range open {
					c.busy = true
				}
			}
		}
	}
}

// withName gives the files that have the name of the open file link, a link in
// a /proc/PID/fd folder.
func (s *reviewSyncer) withName(files []*syncFile, link string) []*syncFile {
	target, err := os.Readlink(link)
	if err != nil {
		return nil
	}
	target = strings.TrimSuffix(target, " (deleted)")
	var out []*syncFile
	for _, c := range files {
		if target == filepath.Join(s.root.Name(), c.it.Path) {
			out = append(out, c)
		}
	}
	return out
}

// leaseBusy asks the kernel for a read lease of the file f, which is open for
// reading. The kernel gives it only when no process has the file open for
// writing. ok is false when the kernel or the file system has no leases.
//
// The agent gives the lease back at once. A process that opens the file for
// writing in that moment waits for it. The kernel then sends SIGIO, which the
// Go runtime ignores.
func leaseBusy(f *os.File) (busy, ok bool) {
	rc, err := f.SyscallConn()
	if err != nil {
		return false, false
	}
	var lerr error
	if err := rc.Control(func(fd uintptr) {
		if _, lerr = unix.FcntlInt(fd, unix.F_SETLEASE, unix.F_RDLCK); lerr == nil {
			_, _ = unix.FcntlInt(fd, unix.F_SETLEASE, unix.F_UNLCK)
		}
	}); err != nil {
		return false, false
	}
	return errors.Is(lerr, unix.EAGAIN), lerr == nil || errors.Is(lerr, unix.EAGAIN)
}

// fdFlags reads the open flags from the text of a /proc/PID/fdinfo file.
func fdFlags(info string) (int, bool) {
	for line := range strings.Lines(info) {
		if v, ok := strings.CutPrefix(line, "flags:"); ok {
			n, err := strconv.ParseUint(strings.TrimSpace(v), 8, 31)
			return int(n), err == nil
		}
	}
	return 0, false
}
