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
		item, data, err := guestproto.ReadReviewSync(st)
		if err != nil {
			if !errors.Is(err, io.EOF) {
				a.log.printf("review.sync: %v", err)
			}
			return
		}
		res := guestproto.ReviewSynced{Result: guestproto.SyncDone}
		switch err := s.sync(item, data); {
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
	// noLease makes openForWrite use procRoot also when the kernel has
	// leases. Only the tests set it.
	noLease bool
	// between runs after a change and before the second check. Only the
	// tests set it.
	between func()
}

// sync makes the entry of it the host version, which has the content data.
func (s *reviewSyncer) sync(it guestproto.ReviewSync, data []byte) error {
	if !it.Remove {
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != it.SHA256 {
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
		switch {
		case it.Remove:
			return nil
		case it.Have != "":
			return errSyncChanged
		}
		return s.create(it, data)
	case err != nil:
		return err
	case !fi.Mode().IsRegular():
		return errSyncChanged
	}
	f, err := s.root.OpenFile(it.Path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if fi, err = s.check(it, f, fi); err != nil || fi == nil {
		return err
	}
	if it.Remove {
		return s.remove(it, f, fi)
	}
	return s.replace(it, data, f, fi)
}

// check tells if the agent can change the file f of it. It gives the
// information of the file, or nil when the file is the host version already.
func (s *reviewSyncer) check(it guestproto.ReviewSync, f *os.File, want fs.FileInfo) (fs.FileInfo, error) {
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
	if s.openForWrite(f, fi) {
		return nil, errSyncBusy
	}
	return fi, nil
}

// touched tells if a process wrote the file f, or can still write it. fi is
// the information of the file before the change.
func (s *reviewSyncer) touched(f *os.File, fi fs.FileInfo) error {
	if s.between != nil {
		s.between()
	}
	if s.openForWrite(f, fi) {
		return errSyncBusy
	}
	now, err := f.Stat()
	if err != nil {
		return err
	}
	if now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
		return errSyncChanged
	}
	return nil
}

// replace writes the new version over the file f.
func (s *reviewSyncer) replace(it guestproto.ReviewSync, data []byte, f *os.File, fi fs.FileInfo) error {
	mode := fi.Mode().Perm()
	if it.Mode != 0 {
		mode = fs.FileMode(it.Mode)
	}
	tmp, err := s.write(it, data, mode, fi)
	if err != nil {
		return err
	}
	defer s.root.Remove(tmp)
	// A second name keeps the old file until the last check.
	old := syncName(it.Path)
	if err := s.root.Link(it.Path, old); err != nil {
		return err
	}
	defer s.root.Remove(old)
	for _, p := range []string{old, it.Path} {
		if now, err := s.root.Lstat(p); err != nil || !os.SameFile(now, fi) {
			return errSyncChanged
		}
	}
	if err := s.root.Rename(tmp, it.Path); err != nil {
		return err
	}
	if err := s.touched(f, fi); err != nil {
		if rerr := s.root.Rename(old, it.Path); rerr != nil {
			return rerr
		}
		return err
	}
	return nil
}

// remove removes the file f.
func (s *reviewSyncer) remove(it guestproto.ReviewSync, f *os.File, fi fs.FileInfo) error {
	old := syncName(it.Path)
	if err := s.root.Rename(it.Path, old); err != nil {
		return err
	}
	defer s.root.Remove(old)
	err := errSyncChanged
	if now, lerr := s.root.Lstat(old); lerr == nil && os.SameFile(now, fi) {
		err = s.touched(f, fi)
	}
	if err != nil {
		// Link does not write over a file that a process made in this time.
		if lerr := s.root.Link(old, it.Path); lerr != nil && !errors.Is(lerr, fs.ErrExist) {
			return lerr
		}
	}
	return err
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

// openForWrite tells if a process has the file f open for writing. fi is the
// information of f, which is open for reading. It does not find a process that
// maps the file in its memory and then closes it.
func (s *reviewSyncer) openForWrite(f *os.File, fi fs.FileInfo) bool {
	if !s.noLease {
		if busy, ok := leaseBusy(f); ok {
			return busy
		}
	}
	// gVisor has no leases. The files of all processes tell it too, but a
	// sandbox can have many of them.
	procs, err := os.ReadDir(s.procRoot)
	if err != nil {
		return true
	}
	for _, p := range procs {
		if _, err := strconv.Atoi(p.Name()); err != nil {
			continue
		}
		dir := filepath.Join(s.procRoot, p.Name())
		// A process that ended has no files.
		fds, _ := os.ReadDir(filepath.Join(dir, "fd"))
		for _, fd := range fds {
			cur, err := os.Stat(filepath.Join(dir, "fd", fd.Name()))
			if err != nil || !os.SameFile(cur, fi) {
				continue
			}
			info, err := readLimited(filepath.Join(dir, "fdinfo", fd.Name()), 4096)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if flags, ok := fdFlags(string(info)); !ok || flags&syscall.O_ACCMODE != syscall.O_RDONLY {
				return true
			}
		}
	}
	return false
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
			n, err := strconv.ParseInt(strings.TrimSpace(v), 8, 64)
			return int(n), err == nil
		}
	}
	return 0, false
}
