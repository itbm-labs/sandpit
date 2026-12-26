//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// File event replay
//
// gVisor and virtio-fs give no inotify events in the guest for changes
// that the host makes. The daemon watches the host folders and sends the
// host events on an OpFSEvents stream. The guest agent then does an
// operation on each path that makes inotify events in the guest. The
// operation does not change the content or the modification time:
//
//	Host event                     Guest operation                   Guest events
//	create, write, rename (file)   open O_WRONLY, fchmod, close      OPEN, ATTRIB, CLOSE_WRITE
//	the same (program)             open O_RDONLY, fchmod, close      OPEN, ACCESS, ATTRIB, CLOSE_NOWRITE
//	attrib (file)                  open O_RDONLY, fchmod, close      OPEN, ATTRIB, CLOSE_NOWRITE
//	create, rename (folder)        fchmod the folder and its parent  ATTRIB on both
//	write, attrib (folder)         fchmod the folder                 ATTRIB
//	remove, rename (path is gone)  fchmod the parent folder          ATTRIB on the parent
//	overflow                       fchmod each root                  ATTRIB on each root
//
// Each fchmod sets the mode that the file has, so the mode does not
// change. A folder also gives OPEN and CLOSE_NOWRITE, because the replay
// opens it, and os.Root opens each folder on the way to a path. The first batch
// also lists the folders of the roots (fsseen.go), which gives ACCESS. When the
// open with O_WRONLY fails with EACCES, the replay opens the file with
// O_RDONLY. For example, a virtio-fs server that runs as the host user
// cannot open a file of mode 0444 for writing. The guest then gets OPEN,
// ATTRIB and CLOSE_NOWRITE.
//
// The replay never opens a program for writing. While a file is open for
// writing, the kernel refuses to start it (ETXTBSY), so a script that the
// sandbox writes and starts at once could fail. A program is a file with an
// execute bit that starts with "#!" or with the ELF magic number
// (openProgram). The mode alone does not tell: on a Windows host, each file
// that the host makes can have all the execute bits. The replay must read
// the start of the file, which gives the event ACCESS.
//
// The replay cannot make IN_MODIFY, IN_CREATE, IN_DELETE or IN_MOVED_*
// without a change of the data or the names on the host. fallocate gives
// IN_MODIFY, but it also changes the host file, and the host watcher then
// sees the change again.
//
// The replay skips symbolic links, paths that are not local to the root,
// files that are not regular files or folders, and paths that are gone.
// It also skips files on a read-only mount (EROFS) and running programs that
// openProgram does not know (ETXTBSY). The FSAck counts the skipped events.
//
// In a microVM, the shares are virtio-fs. The guest kernel keeps the inode
// that a name leads to for the time that the host side gives with a lookup
// (5 seconds for libkrun). A host program that replaces a file by a rename,
// as most editors do, or that removes a file, thus leaves the old file in
// the guest for this time. So before each event on a FUSE root, the replay
// makes the kernel look up the name again (refresh). The guest then sees
// the host change, and the inotify events come on the new file.
//
// In review mode, the root is the lower layer of the review overlay
// (guestproto.ReviewLowerDir). The guest cannot write it, so the replay
// makes no inotify events there. But the overlay keeps the inode of each
// lower name with no time limit. When the lower name leads to another inode
// later, each access in the overlay fails with ESTALE, and a new host file
// does not show when the guest looked for its name before. So after a batch
// with a create, a rename or a remove, the replay drops the names that the
// overlay keeps (dropNames). A name that a program uses at that time stays,
// for example because the sandbox reads the file. So the replay drops the
// names one more time, fsDropAgain after the last such batch. A name that a
// program holds open for longer, or that is the working folder of a program,
// stays until the next such batch.
//
// When no process in the guest watches files in the roots, the replay does no
// operation on the files (fswatchers.go). It still refreshes the names of the
// FUSE roots and of the review overlay, because each program needs them.
//
// The replay also leaves out a change that the guest already had an event for:
// a change of the sandbox itself, and the echo of a replay (fsseen.go).
//
// Known limit: the replay undoes a host chmod that comes between its
// fstat and its fchmod.

func init() { registerFeature(guestproto.FeatureFSEvents) }

// fsReplayLogEvery is the shortest time between two log lines about
// replays that failed.
const fsReplayLogEvery = time.Minute

// fsDropAgain is the time between the last batch that dropped the names of
// the review overlay and the drop that repeats it. For gVisor, the daemon
// does the same (fsRefreshAgain in internal/sandbox).
const fsDropAgain = 2 * time.Second

// Errors of the events that the replay skips.
var (
	errReplayRoot = errors.New("the root is not known or cannot be opened")
	errReplayPath = errors.New("the path is not local to the root")
	errReplayKind = errors.New("the kind is not known")
	errReplayLink = errors.New("the path is a symbolic link")
	errReplayType = errors.New("the path is not a regular file or a folder")
	errReplayMove = errors.New("the path changed during the replay")
)

// fsEvents handles guestproto.OpFSEvents. It opens the roots and answers
// OK. Then it replays each batch and answers it with an FSAck. It returns
// when the daemon closes the stream.
func (a *agent) fsEvents(req guestproto.Request, st net.Conn) {
	r, err := openFSReplay(a.sys, req.Roots, a.log)
	if err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	defer r.close()
	if rc := a.cfg.Review; rc != nil {
		r.setReview(a.sys, req.Roots, rc.Path)
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		r.end(err)
		return
	}
	for {
		batch, err := guestproto.ReadFSBatch(st)
		if err != nil {
			r.end(err)
			return
		}
		if err := guestproto.WriteJSON(st, r.replay(batch.Events)); err != nil {
			r.end(err)
			return
		}
	}
}

// fsReplay replays host file events in the roots of one OpFSEvents stream.
// It is not safe for concurrent use. Only the repeated drop of the names
// runs on its own (dropLater).
type fsReplay struct {
	// roots has one os.Root for each Request.Roots item. An item is nil
	// when its root cannot be opened.
	roots []*os.Root
	// fuse tells for each root if it is on a FUSE file system.
	fuse []bool
	// lower is the index of the root that is the lower layer of the review
	// overlay, or -1. lowerPath and viewPath are the real paths of the
	// lower layer and of the merged view.
	lower               int
	lowerPath, viewPath string
	log                 *logger
	now                 func() time.Time
	// watched tells if a process in the guest watches files. idle tells
	// that the current batch has no such process.
	watched func() bool
	idle    bool
	// seen knows the changes that need no replay. It is nil while no process
	// watches files. remember makes it.
	seen     *fsSeen
	remember func() *fsSeen

	// dropAgain is the time until the repeated drop of the names. again is
	// its timer, or nil. againLower tells that a batch since the last
	// repeated drop also dropped the names of the lower layer. mu protects
	// again and againLower. dropped, when it is not nil, runs after each
	// repeated drop (tests).
	dropAgain  time.Duration
	dropped    func()
	mu         sync.Mutex
	again      *time.Timer
	againLower bool

	// events and skipped count all the events and the skipped events.
	// unwatched counts the events of the batches that no process watched, and
	// known the events that the guest already had.
	events, skipped, unwatched, known int64

	// failed counts the unexpected failures since the last log line.
	failed  int
	lastErr error
	lastLog time.Time
}

// openFSReplay opens the roots. The roots are guest paths, and sys maps
// them to real paths. It refuses a request with no roots, with more than
// guestproto.MaxFSRoots roots, or with a root that is not an absolute
// path. A root that cannot be opened is not an error: the replay skips
// its events.
func openFSReplay(sys sysRoot, roots []string, log *logger) (*fsReplay, error) {
	if len(roots) == 0 {
		return nil, errors.New("the file event request has no roots")
	}
	if len(roots) > guestproto.MaxFSRoots {
		return nil, fmt.Errorf("the file event request has %d roots, more than %d", len(roots), guestproto.MaxFSRoots)
	}
	for i, p := range roots {
		if len(p) > guestproto.MaxFSPath || !filepath.IsAbs(p) {
			return nil, fmt.Errorf("root %d of the file event request is not an absolute path", i)
		}
	}
	r := &fsReplay{roots: make([]*os.Root, len(roots)), fuse: make([]bool, len(roots)), lower: -1, log: log, now: time.Now, dropAgain: fsDropAgain}
	for i, p := range roots {
		root, err := os.OpenRoot(sys.path(filepath.Clean(p)))
		if err != nil {
			log.printf("file event replay: cannot open root %d: %s", i, replayErrText(err))
			continue
		}
		r.roots[i] = root
		r.fuse[i] = onFileSystem(root, unix.FUSE_SUPER_MAGIC)
	}
	w := newFSWatchers(sys.path("/proc"), r.roots)
	w.own = func() int { return r.seen.descriptor() }
	r.watched = w.any
	r.remember = func() *fsSeen {
		roots := slices.Clone(r.roots)
		if r.lower >= 0 {
			roots[r.lower] = nil // The guest gets no events there.
		}
		return openFSSeen(roots)
	}
	log.printf("file event replay started for %d folders", len(roots))
	return r, nil
}

// onFileSystem tells if the folder root is on a file system of the type
// magic.
func onFileSystem(root *os.Root, magic int64) bool {
	f, err := root.Open(".")
	if err != nil {
		return false
	}
	defer f.Close()
	var st unix.Statfs_t
	return unix.Fstatfs(int(f.Fd()), &st) == nil && int64(st.Type) == magic
}

// setReview finds the root that is the lower layer of the review overlay.
// view is the guest path of the merged view.
func (r *fsReplay) setReview(sys sysRoot, roots []string, view string) {
	for i, p := range roots {
		if filepath.Clean(p) == guestproto.ReviewLowerDir {
			r.lower, r.lowerPath, r.viewPath = i, sys.path(guestproto.ReviewLowerDir), sys.path(filepath.Clean(view))
			return
		}
	}
}

// close closes the roots.
func (r *fsReplay) close() {
	r.seen.close()
	for _, root := range r.roots {
		if root != nil {
			_ = root.Close()
		}
	}
}

// end writes the last log line of the stream. err is the error that ended
// the stream.
func (r *fsReplay) end(err error) {
	msg := fmt.Sprintf("file event replay ended after %d events (%d skipped, %d with no watcher, %d not new)", r.events, r.skipped, r.unwatched, r.known)
	if r.failed > 0 {
		msg += fmt.Sprintf("; %d more events failed, the last with: %s", r.failed, replayErrText(r.lastErr))
	}
	if err != nil && !errors.Is(err, io.EOF) {
		msg += "; the stream ended with: " + err.Error()
	}
	r.log.printf("%s", msg)
}

// replayDirKey names a folder that the replay of a batch touched.
type replayDirKey struct {
	root uint16
	path string
}

// replay replays a batch and returns its FSAck. All the events count as
// handled. An event that the replay cannot do counts as skipped.
func (r *fsReplay) replay(events []guestproto.FSEvent) guestproto.FSAck {
	ack := guestproto.FSAck{N: len(events)}
	// touched keeps the result for each folder. Thus the replay of a batch
	// touches a folder only one time.
	touched := make(map[replayDirKey]error)
	names, all := false, false
	// A review overlay as the only root gets no operation on its files.
	r.idle = (r.lower < 0 || len(r.roots) > 1) && !r.watched()
	switch {
	case r.idle:
		r.unwatched += int64(len(events))
		r.seen.close()
		r.seen = nil
	case r.seen == nil && (r.lower < 0 || len(r.roots) > 1):
		r.seen = r.remember()
	}
	for _, ev := range events {
		if r.lower >= 0 {
			switch ev.Kind {
			case guestproto.FSOverflow:
				names, all = true, true
			case guestproto.FSCreate, guestproto.FSRename, guestproto.FSRemove:
				names = names || int(ev.Root) == r.lower
			}
		}
		if err := r.event(ev, touched); err != nil {
			ack.Skipped++
			if !expectedReplaySkip(err) {
				r.fail(err)
			}
		}
	}
	if names {
		if err := r.dropReviewNames(all); err != nil {
			r.fail(err)
		}
		r.dropLater(all)
	}
	r.events += int64(ack.N)
	r.skipped += int64(ack.Skipped)
	return ack
}

// fail counts an unexpected failure. It writes at most one log line in
// each fsReplayLogEvery.
func (r *fsReplay) fail(err error) {
	r.failed++
	r.lastErr = err
	if now := r.now(); r.lastLog.IsZero() || now.Sub(r.lastLog) >= fsReplayLogEvery {
		r.log.printf("file event replay: %d events failed, the last with: %s", r.failed, replayErrText(err))
		r.failed, r.lastLog = 0, now
	}
}

// expectedReplaySkip tells if err is a normal reason to skip an event. Such an
// event makes no log line.
func expectedReplaySkip(err error) bool {
	for _, e := range []error{errReplayRoot, errReplayPath, errReplayKind, errReplayLink, errReplayType, errReplayMove,
		syscall.ENOENT, syscall.ENOTDIR, syscall.ELOOP, syscall.EROFS, syscall.ETXTBSY} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// replayErrText is the text of err with no path, for a log line.
func replayErrText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Op + ": " + pe.Err.Error()
	}
	return err.Error()
}

// event replays one event. It returns an error when it skips the event.
func (r *fsReplay) event(ev guestproto.FSEvent, touched map[replayDirKey]error) error {
	if ev.Kind == guestproto.FSOverflow {
		if r.idle {
			return nil
		}
		return r.overflow(touched)
	}
	if int(ev.Root) >= len(r.roots) || r.roots[ev.Root] == nil {
		return errReplayRoot
	}
	p := ev.Path
	if p == "" {
		p = "." // the root folder
	}
	if !filepath.IsLocal(p) {
		return errReplayPath
	}
	p = path.Clean(p)
	root := r.roots[ev.Root]
	if r.fuse[ev.Root] {
		refresh(root, p)
	}
	if int(ev.Root) == r.lower {
		return nil // The guest cannot write the lower layer.
	}
	if r.idle {
		return nil
	}
	key := replayDirKey{ev.Root, p}
	switch ev.Kind {
	case guestproto.FSCreate, guestproto.FSWrite, guestproto.FSRename, guestproto.FSAttrib:
		if r.seen.knows(key, ev.Kind) {
			r.known++
			return nil
		}
		fi, err := root.Lstat(p)
		if err != nil {
			if ev.Kind == guestproto.FSRename && errors.Is(err, fs.ErrNotExist) {
				// p is the old name of a rename.
				return r.touchGone(key, touched)
			}
			return err
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			return errReplayLink
		case fi.Mode().IsRegular():
			flag := os.O_WRONLY
			if ev.Kind == guestproto.FSAttrib {
				flag = os.O_RDONLY
			}
			err := replayTouchFile(root, p, fi, flag)
			if err == nil {
				r.seen.replayed(key, newSeenState(fi, nil), ev.Kind != guestproto.FSAttrib)
			}
			return err
		case fi.IsDir():
			err := r.touchDir(ev.Root, p, touched)
			if ev.Kind == guestproto.FSCreate || ev.Kind == guestproto.FSRename {
				// The parent has a new name in it.
				_ = r.touchDir(ev.Root, path.Dir(p), touched)
				if err == nil {
					r.seen.replayed(key, newSeenState(fi, nil), true)
				}
			}
			return err
		default:
			return errReplayType
		}
	case guestproto.FSRemove:
		if r.seen.knows(key, ev.Kind) {
			r.known++
			return nil
		}
		return r.touchGone(key, touched)
	default:
		return errReplayKind
	}
}

// touchGone replays that the path k is gone: it touches the parent folder.
func (r *fsReplay) touchGone(k replayDirKey, touched map[replayDirKey]error) error {
	err := r.touchDir(k.root, path.Dir(k.path), touched)
	if err == nil {
		r.seen.replayed(k, seenState{}, true)
	}
	return err
}

// overflow touches each root, because the host lost events. The watchers
// in the guest then look at their files again. It returns nil when it
// touched at least one root.
func (r *fsReplay) overflow(touched map[replayDirKey]error) error {
	var first error
	ok := false
	for i, root := range r.roots {
		if root == nil {
			continue
		}
		if i == r.lower {
			ok = true // replay drops the names of the review overlay.
			continue
		}
		if err := r.touchDir(uint16(i), ".", touched); err == nil {
			ok = true
		} else if first == nil {
			first = err
		}
	}
	switch {
	case ok:
		return nil
	case first == nil:
		return errReplayRoot
	default:
		return first
	}
}

// refreshSource is the file that refresh tries to link. It is a regular
// file on a file system that is never the file system of a root.
const refreshSource = "/proc/version"

// refresh makes the kernel ask the file server which inode the name p in
// root has now, and get its attributes. The kernel does this for the name of
// a new hard link, also when the time of the name that it keeps has not
// ended (LOOKUP_EXCL). The link never comes: it fails with EEXIST when the
// name exists, and else with EXDEV, because refreshSource is on another file
// system. Thus the file server gets a lookup only, and refresh needs no
// result.
func refresh(root *os.Root, p string) {
	if p == "." {
		return
	}
	dir, err := root.OpenFile(path.Dir(p), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return
	}
	defer dir.Close()
	_ = unix.Linkat(unix.AT_FDCWD, refreshSource, int(dir.Fd()), path.Base(p), 0)
}

// dropReviewNames makes the kernel forget the names that the review overlay
// keeps. With lower, it also forgets the names of the lower layer: after an
// overflow, the replay does not know which names changed. The overlay goes
// first, because its names hold the lower ones.
func (r *fsReplay) dropReviewNames(lower bool) error {
	err := dropNames(r.viewPath, unix.OVERLAYFS_SUPER_MAGIC, unix.MS_NOSUID|unix.MS_NODEV)
	if err == nil && lower {
		// The review share is read-only (mountData in vminit_linux.go).
		err = dropNames(r.lowerPath, unix.FUSE_SUPER_MAGIC, unix.MS_RDONLY)
	}
	return err
}

// dropLater repeats dropReviewNames after r.dropAgain. A later call puts the
// repeated drop off, so that a series of batches gives one repeated drop at
// its end. The repeated drop also comes when the stream ends before it: the
// next stream does not know of the batch. It needs no open root, and it has
// no result, because the first drop reported each error.
func (r *fsReplay) dropLater(lower bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.againLower = r.againLower || lower
	if r.again != nil {
		r.again.Reset(r.dropAgain)
		return
	}
	r.again = time.AfterFunc(r.dropAgain, func() {
		r.mu.Lock()
		lower := r.againLower
		r.againLower = false
		r.mu.Unlock()
		_ = r.dropReviewNames(lower)
		if r.dropped != nil {
			r.dropped()
		}
	})
}

// dropNames remounts the file system of the type magic at the mount point
// p, with the flags that it has. A remount changes nothing else, but the
// kernel then drops each name of the file system that nothing uses. When
// another file system is at p, for example because root in the guest
// unmounted it, dropNames does nothing.
func dropNames(p string, magic int64, flags uintptr) error {
	var st unix.Statfs_t
	if err := unix.Statfs(p, &st); err != nil {
		return &fs.PathError{Op: "statfs", Path: p, Err: err}
	}
	if int64(st.Type) != magic {
		return nil
	}
	if err := unix.Mount("", p, "", unix.MS_REMOUNT|flags, ""); err != nil {
		return &fs.PathError{Op: "remount", Path: p, Err: err}
	}
	return nil
}

// replayTouchFile replays an event on the regular file p. It opens the file
// with flag, sets the mode that the file has, and closes the file. fi is
// the Lstat result of p. The open does not truncate the file and the
// replay writes no data, so the content and the modification time do not
// change. When the file is a program, or when the open with O_WRONLY fails
// with EACCES, it opens the file with O_RDONLY.
func replayTouchFile(root *os.Root, p string, fi fs.FileInfo, flag int) error {
	// os.Root follows a symbolic link that stays in the root, also with
	// O_NOFOLLOW. The Lstat before the open and the check after it find a
	// link that comes between them.
	const extra = syscall.O_NONBLOCK | syscall.O_NOCTTY | syscall.O_NOFOLLOW
	var f *os.File
	if flag == os.O_WRONLY && fi.Mode()&0o111 != 0 {
		f = openProgram(root, p, extra)
	}
	var err error
	if f == nil {
		f, err = root.OpenFile(p, flag|extra, 0)
	}
	if err != nil && flag == os.O_WRONLY && errors.Is(err, syscall.EACCES) {
		f, err = root.OpenFile(p, os.O_RDONLY|extra, 0)
	}
	if err != nil {
		return err
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil {
		return err
	}
	if !got.Mode().IsRegular() || !os.SameFile(got, fi) {
		return errReplayMove
	}
	return f.Chmod(got.Mode())
}

// openProgram opens the file p with O_RDONLY when it starts as a program: a
// script with "#!", or an ELF file. Else it returns nil.
func openProgram(root *os.Root, p string, extra int) *os.File {
	f, err := root.OpenFile(p, os.O_RDONLY|extra, 0)
	if err != nil {
		return nil
	}
	var b [4]byte
	n, _ := io.ReadFull(f, b[:])
	if start := string(b[:n]); strings.HasPrefix(start, "#!") || start == "\x7fELF" {
		return f
	}
	f.Close()
	return nil
}

// touchDir sets the mode that the folder p has. It touches each folder
// only one time in a batch, and gives the first result again.
func (r *fsReplay) touchDir(rootIndex uint16, p string, touched map[replayDirKey]error) error {
	key := replayDirKey{rootIndex, p}
	if err, ok := touched[key]; ok {
		return err
	}
	fi, err := r.roots[rootIndex].Lstat(p)
	if err == nil {
		err = replayTouchDir(r.roots[rootIndex], p)
	}
	if err == nil {
		r.seen.replayed(key, newSeenState(fi, nil), false)
	}
	touched[key] = err
	return err
}

// replayTouchDir sets the mode that the folder p has.
func replayTouchDir(root *os.Root, p string) error {
	fi, err := root.Lstat(p)
	if err != nil {
		return err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		return errReplayLink
	}
	if !fi.IsDir() {
		return errReplayType
	}
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	got, err := f.Stat()
	if err != nil {
		return err
	}
	if !got.IsDir() || !os.SameFile(got, fi) {
		return errReplayMove
	}
	return f.Chmod(got.Mode())
}
