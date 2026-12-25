//go:build linux

package agent

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The replay of a host file event has no use when no process in the guest
// watches files, for example during an "npm ci" of the sandbox itself: the
// host cannot tell which changes come from the sandbox, so the daemon sends
// all of them back. fsWatchers looks for a process with an inotify or fanotify
// file descriptor.
//
// The look is after the change on the host. A process that starts to watch
// later reads the new state of the file, and needs no event.

const (
	// fsWatchersKeep is the time that a found watcher counts, so that a
	// guest with a watcher does not look for each batch.
	fsWatchersKeep = 5 * time.Second
	// maxWatcherProcs and maxWatcherFDs limit one look. Above them, the
	// answer is that a process watches files.
	maxWatcherProcs = 4096
	maxWatcherFDs   = 32768
	// maxWatcherInfo limits the bytes of one fdinfo file.
	maxWatcherInfo = 1 << 20
)

type fsWatchers struct {
	// proc is the folder /proc.
	proc string
	// devs are the devices of the roots, as the kernel writes them in the
	// fdinfo file of an inotify instance.
	devs map[uint64]bool
	now  func() time.Time
	// own returns the inotify descriptor of the guest agent itself, which
	// does not count, or -1. It can be nil.
	own func() int
	// until is the time until which the last found watcher counts.
	until time.Time
}

func newFSWatchers(proc string, roots []*os.Root) *fsWatchers {
	w := &fsWatchers{proc: proc, devs: map[uint64]bool{}, now: time.Now}
	for _, r := range roots {
		if r == nil {
			continue
		}
		if fi, err := r.Stat("."); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				w.devs[kernelDev(uint64(st.Dev))] = true
			}
		}
	}
	return w
}

// kernelDev converts a device number of stat to the form in the fdinfo files:
// the major number in the bits from 20 on.
func kernelDev(dev uint64) uint64 {
	return uint64(unix.Major(dev))<<20 | uint64(unix.Minor(dev))
}

// any tells if a process can watch files in the roots. When it cannot find
// out, it returns true.
func (w *fsWatchers) any() bool {
	if w.now().Before(w.until) {
		return true
	}
	if !w.look() {
		return false
	}
	w.until = w.now().Add(fsWatchersKeep)
	return true
}

func (w *fsWatchers) look() bool {
	procs, err := readNames(w.proc, 2*maxWatcherProcs)
	if err != nil {
		return true
	}
	own := ""
	if w.own != nil {
		own = strconv.Itoa(os.Getpid()) + "/fd/" + strconv.Itoa(w.own())
	}
	n, fds := 0, 0
	for _, pid := range procs {
		if _, err := strconv.ParseUint(pid, 10, 32); err != nil {
			continue
		}
		if n++; n > maxWatcherProcs {
			return true
		}
		dir := w.proc + "/" + pid + "/fd"
		names, err := readNames(dir, maxWatcherFDs-fds)
		if err != nil {
			if processGone(err) {
				continue
			}
			return true
		}
		if fds += len(names); fds >= maxWatcherFDs {
			return true
		}
		for _, fd := range names {
			if pid+"/fd/"+fd == own {
				continue
			}
			target, err := os.Readlink(dir + "/" + fd)
			if err != nil {
				if processGone(err) {
					continue
				}
				return true
			}
			switch kind, ok := strings.CutPrefix(target, "anon_inode:"); {
			case !ok:
			case kind == "inotify":
				if w.watchesRoot(w.proc + "/" + pid + "/fdinfo/" + fd) {
					return true
				}
			case strings.Contains(kind, "notify"):
				// "[inotifyfd:N]" of gVisor, whose fdinfo has no watches, and
				// "[fanotify]".
				return true
			}
		}
	}
	return false
}

// watchesRoot tells if the inotify instance of an fdinfo file of Linux has a
// watch on the device of a root. The file has a line for each watch:
//
//	inotify wd:1 ino:16a sdev:2c mask:fce ignored_mask:0 fhandle-bytes:...
func (w *fsWatchers) watchesRoot(file string) bool {
	f, err := os.Open(file)
	if err != nil {
		return !processGone(err)
	}
	defer f.Close()
	r := &io.LimitedReader{R: f, N: maxWatcherInfo}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), "inotify ")
		if !ok {
			continue
		}
		dev, ok := fdinfoDev(rest)
		if !ok || w.devs[dev] {
			return true
		}
	}
	return sc.Err() != nil && !processGone(sc.Err()) || r.N <= 0
}

func fdinfoDev(line string) (uint64, bool) {
	for _, f := range strings.Fields(line) {
		if v, ok := strings.CutPrefix(f, "sdev:"); ok {
			dev, err := strconv.ParseUint(v, 16, 64)
			return dev, err == nil
		}
	}
	return 0, false
}

// processGone tells if err is the error for a process or a file descriptor
// that is not there any more.
func processGone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ESRCH)
}

// readNames returns at most limit names of a folder.
func readNames(dir string, limit int) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(max(limit, 1))
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return names, err
}
