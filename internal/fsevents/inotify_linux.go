package fsevents

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// watchMask is the inotify mask of each folder. IN_ONLYDIR makes the
// kernel refuse a watch on a file that is not a folder. IN_EXCL_UNLINK
// stops the events of a file after the file leaves the folder. The mask
// has no IN_CLOSE_WRITE: the replay in the guest opens and closes a file
// for writing, and on virtio-fs the host would see that as an echo.
//
// The mask has no IN_DONT_FOLLOW. The Source gives the kernel the path
// /proc/self/fd/N, which is a link to the open folder. With
// IN_DONT_FOLLOW the kernel would watch that link and not the folder, and
// IN_ONLYDIR then gives ENOTDIR. The kernel does not look up a name to
// follow this link: it goes to the folder of the open file. Thus a link
// that a guest puts in the workspace cannot change the folder of a watch.
const watchMask = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MODIFY | unix.IN_ATTRIB |
	unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_EXCL_UNLINK | unix.IN_ONLYDIR

// dirFlags are the flags to open a folder. O_NOFOLLOW refuses a link, and
// O_DIRECTORY refuses a file that is not a folder.
const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC

// readBufSize is the size of the read buffer of the inotify instance. It
// holds many events of the largest size (16 bytes and NAME_MAX+1).
const readBufSize = 64 << 10

// readDirBatch is the number of folder entries that a scan reads at a
// time.
const readDirBatch = 256

// maxUserWatchesFile is the host limit of inotify watches for each user.
// Tests change it.
var maxUserWatchesFile = "/proc/sys/fs/inotify/max_user_watches"

// minRescanGap is the shortest time from the end of a rescan to the start
// of the next rescan. A rescan after IN_Q_OVERFLOW reads all folders of
// all Watches, and while it runs, more events can fill the kernel queue
// again. The gap stops the Source from scanning all the time.
const minRescanGap = time.Second

// New returns the Source of this host. On Linux it makes one inotify
// instance. Make one Source for the daemon, because the host limit
// fs.inotify.max_user_instances is 128 by default.
func New() (Source, error) {
	s, err := newInotifySource()
	if err != nil {
		return nil, err
	}
	go s.readLoop()
	return s, nil
}

// newInotifySource makes the inotify instance of a Source. The caller
// starts readLoop. Tests start it later, to control which events the
// Source reads.
func newInotifySource() (*inotifySource, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("file events: make an inotify instance: %w", err)
	}
	return &inotifySource{
		fd:       fd,
		file:     os.NewFile(uintptr(fd), "inotify"),
		wds:      map[int32]*wdEntry{},
		watches:  map[*inotifyWatch]struct{}{},
		readDone: make(chan struct{}),
	}, nil
}

// inotifySource is the Linux Source. One inotify instance serves all
// Watches. The kernel gives one watch descriptor for each folder (inode),
// so Watches that watch the same folder share it. Each wdEntry lists the
// Watches and the paths of its folder.
type inotifySource struct {
	fd   int
	file *os.File

	mu       sync.Mutex
	closed   bool
	wds      map[int32]*wdEntry
	watches  map[*inotifyWatch]struct{}
	readDone chan struct{}

	// nextRescan is the earliest time of the next rescan. rescanWait
	// tells that a rescan waits for that time.
	nextRescan time.Time
	rescanWait bool

	// hookOpen is called before the Source opens the folder rel of a
	// root. Tests use it to change the folder at that time.
	hookOpen func(root uint16, rel string)
}

// wdEntry is one watch descriptor of the inotify instance.
type wdEntry struct {
	dev, ino uint64 // the folder of the watch
	subs     []sub
}

// sub is one path of a watch descriptor in a Watch.
type sub struct {
	iw   *inotifyWatch
	root uint16
	rel  string
}

// inotifyWatch is the state of one Watch in the Source. All fields are
// guarded by inotifySource.mu.
type inotifyWatch struct {
	w     *Watch
	roots []rootSpec
	open  []*os.Root
	max   int
	dirs  map[key]*dirNode // key.path is relative to the root, "" for the root
	gone  bool
	// seen holds the folders that a rescan found. It is nil when no
	// rescan runs.
	seen map[key]bool
}

// count returns the number of folders for the watch cap. During a rescan,
// only the folders that the rescan found count, because the rescan
// removes the others at the end.
func (iw *inotifyWatch) count() int {
	if iw.seen != nil {
		return len(iw.seen)
	}
	return len(iw.dirs)
}

// dirNode is one watched folder of a Watch.
type dirNode struct {
	wd       int32
	children map[string]struct{} // names of the watched subfolders
}

// Watch starts to watch the roots. See Source.
func (s *inotifySource) Watch(opts Options) (*Watch, error) {
	roots, limit, err := checkOptions(opts, readHostLimit())
	if err != nil {
		return nil, err
	}
	iw := &inotifyWatch{roots: roots, max: limit, dirs: map[key]*dirNode{}}
	iw.w = newWatch(len(roots), opts.OnLimit, func() { s.remove(iw) })
	for i, r := range roots {
		rt, err := os.OpenRoot(r.path)
		if err != nil {
			for _, o := range iw.open {
				o.Close()
			}
			return nil, fmt.Errorf("file events: root %d: %w", i, err)
		}
		iw.open = append(iw.open, rt)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		for _, o := range iw.open {
			o.Close()
		}
		return nil, ErrClosed
	}
	s.watches[iw] = struct{}{}
	for i := range roots {
		f, err := iw.open[i].OpenFile(".", dirFlags, 0)
		if err == nil {
			err = s.scan(iw, uint16(i), "", f, false)
		}
		if err != nil {
			s.removeLocked(iw)
			return nil, fmt.Errorf("file events: root %d: %w", i, err)
		}
	}
	return iw.w, nil
}

// scan watches the open folder f at rel, then the folders in it. With
// report, it also gives a create event for each entry, because the entries
// can come before the watch. During a rescan, it also reads a folder that
// has a watch already, and records each folder in iw.seen. scan closes f.
// It returns an error only when the folder itself gets no watch.
func (s *inotifySource) scan(iw *inotifyWatch, root uint16, rel string, f *os.File, report bool) error {
	defer f.Close()
	k := key{root, rel}
	old, had := iw.dirs[k]
	if !had && iw.count() >= iw.max {
		iw.w.setLimited()
		return nil
	}
	fd := int(f.Fd())
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}
	wd, err := unix.InotifyAddWatch(s.fd, "/proc/self/fd/"+strconv.Itoa(fd), watchMask)
	if err != nil {
		if errors.Is(err, unix.ENOSPC) {
			// The host limit max_user_watches is full.
			iw.w.setLimited()
			return nil
		}
		return err
	}
	switch {
	case had && old.wd == int32(wd) && iw.seen == nil:
		// The same folder has a watch already.
		return nil
	case had && old.wd == int32(wd):
		// A rescan: the folder has a watch, but a folder in it can have
		// none. The parent folder can be new, so add k to its list.
		iw.link(k)
	default:
		if had {
			// An older folder of this name, whose IN_IGNORED did not
			// come yet.
			s.dropLocked(iw, k)
		}
		s.register(iw, k, int32(wd), uint64(st.Dev), uint64(st.Ino))
	}
	if iw.seen != nil {
		iw.seen[k] = true
	}
	for {
		ents, rerr := f.ReadDir(readDirBatch)
		for _, e := range ents {
			s.scanEntry(iw, root, rel, fd, e.Name(), e.IsDir(), report)
		}
		if rerr != nil {
			return nil
		}
	}
}

// scanEntry handles one entry of a folder that scan reads. A link is not a
// folder here, so scan never goes into a link.
func (s *inotifySource) scanEntry(iw *inotifyWatch, root uint16, rel string, dirfd int, name string, isDir, report bool) {
	r := &iw.roots[root]
	p, ok := childPath(rel, name)
	if !ok {
		if report {
			iw.w.add(parentEvent(root, rel), false)
		}
		return
	}
	if r.excluded(p) {
		return
	}
	if report {
		iw.w.add(guestproto.FSEvent{Root: root, Path: p, Kind: guestproto.FSCreate, Dir: isDir}, false)
	}
	if !isDir || r.skipDir(p) {
		return
	}
	if s.hookOpen != nil {
		s.hookOpen(root, p)
	}
	// One name and O_NOFOLLOW: the open cannot follow a link that took
	// the place of the folder.
	cfd, err := unix.Openat(dirfd, name, dirFlags, 0)
	if err != nil {
		return
	}
	_ = s.scan(iw, root, p, os.NewFile(uintptr(cfd), p), report)
}

// register adds the path k of iw to the watch descriptor wd.
func (s *inotifySource) register(iw *inotifyWatch, k key, wd int32, dev, ino uint64) {
	e := s.wds[wd]
	if e == nil {
		e = &wdEntry{dev: dev, ino: ino}
		s.wds[wd] = e
	}
	e.subs = append(e.subs, sub{iw: iw, root: k.root, rel: k.path})
	iw.dirs[k] = &dirNode{wd: wd}
	iw.link(k)
	iw.w.watches.Add(1)
}

// link adds the folder k to the list of its parent folder.
func (iw *inotifyWatch) link(k key) {
	if k.path == "" {
		return
	}
	parent, name := splitRel(k.path)
	if pn := iw.dirs[key{k.root, parent}]; pn != nil {
		if pn.children == nil {
			pn.children = map[string]struct{}{}
		}
		pn.children[name] = struct{}{}
	}
}

// unlink removes the folder k from iw, and from the list of its parent.
// It returns the node of k, or nil.
func (iw *inotifyWatch) unlink(k key) *dirNode {
	n := iw.dirs[k]
	if n == nil {
		return nil
	}
	delete(iw.dirs, k)
	if k.path != "" {
		parent, name := splitRel(k.path)
		if pn := iw.dirs[key{k.root, parent}]; pn != nil {
			delete(pn.children, name)
		}
	}
	iw.w.watches.Add(-1)
	return n
}

// dropLocked removes the watch of the folder k from iw. When no other path
// uses the watch descriptor, it removes the descriptor from the kernel.
func (s *inotifySource) dropLocked(iw *inotifyWatch, k key) {
	n := iw.unlink(k)
	if n == nil {
		return
	}
	e := s.wds[n.wd]
	if e == nil {
		return
	}
	e.subs = slices.DeleteFunc(e.subs, func(x sub) bool {
		return x.iw == iw && x.root == k.root && x.rel == k.path
	})
	if len(e.subs) == 0 {
		delete(s.wds, n.wd)
		if !s.closed {
			_, _ = unix.InotifyRmWatch(s.fd, uint32(n.wd))
		}
	}
}

// unwatchTree removes the watches of the folder k and of all folders
// under it.
func (s *inotifySource) unwatchTree(iw *inotifyWatch, k key) {
	n := iw.dirs[k]
	if n == nil {
		return
	}
	for name := range n.children {
		s.unwatchTree(iw, key{k.root, joinRel(k.path, name)})
	}
	s.dropLocked(iw, k)
}

// remove removes all watches of iw. Watch.Close calls it.
func (s *inotifySource) remove(iw *inotifyWatch) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLocked(iw)
}

func (s *inotifySource) removeLocked(iw *inotifyWatch) {
	if iw.gone {
		return
	}
	iw.gone = true
	for k := range iw.dirs {
		s.dropLocked(iw, k)
	}
	for _, o := range iw.open {
		o.Close()
	}
	delete(s.watches, iw)
}

// Close stops all Watches and closes the inotify instance.
func (s *inotifySource) Close() error {
	if !s.shutdown() {
		return nil
	}
	err := s.file.Close()
	<-s.readDone
	s.failAll(ErrClosed)
	return err
}

// shutdown marks the Source closed and removes the state of all Watches.
// It returns false when the Source was closed already.
func (s *inotifySource) shutdown() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.closed = true
	for iw := range s.watches {
		iw.gone = true
		for _, o := range iw.open {
			o.Close()
		}
		clear(iw.dirs)
		iw.w.watches.Store(0)
	}
	clear(s.wds)
	return true
}

// failAll stops all Watches with err.
func (s *inotifySource) failAll(err error) {
	s.mu.Lock()
	ws := make([]*inotifyWatch, 0, len(s.watches))
	for iw := range s.watches {
		ws = append(ws, iw)
	}
	clear(s.watches)
	s.mu.Unlock()
	for _, iw := range ws {
		iw.w.fail(err)
	}
}

// readLoop reads the events of the inotify instance until Close.
func (s *inotifySource) readLoop() {
	defer close(s.readDone)
	buf := make([]byte, readBufSize)
	for {
		n, err := s.file.Read(buf)
		if err != nil {
			if errors.Is(err, os.ErrClosed) {
				return
			}
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			if s.shutdown() {
				_ = s.file.Close()
				s.failAll(fmt.Errorf("file events: read the inotify events: %w", err))
			}
			return
		}
		events := parseEvents(buf[:n])
		s.mu.Lock()
		for _, ev := range events {
			if s.closed {
				break
			}
			s.handle(ev)
		}
		s.mu.Unlock()
	}
}

// rawEvent is one inotify event.
type rawEvent struct {
	wd     int32
	mask   uint32
	cookie uint32
	name   string
}

// parseEvents parses the inotify events in b. The names come from the
// folders, which a guest can change, so the parser checks each length. It
// stops at an event that does not fit in b.
func parseEvents(b []byte) []rawEvent {
	var out []rawEvent
	for len(b) >= unix.SizeofInotifyEvent {
		ev := rawEvent{
			wd:     int32(binary.NativeEndian.Uint32(b[0:4])),
			mask:   binary.NativeEndian.Uint32(b[4:8]),
			cookie: binary.NativeEndian.Uint32(b[8:12]),
		}
		n := binary.NativeEndian.Uint32(b[12:16])
		b = b[unix.SizeofInotifyEvent:]
		if uint64(n) > uint64(len(b)) {
			break
		}
		name := b[:n]
		if i := bytes.IndexByte(name, 0); i >= 0 {
			name = name[:i]
		}
		ev.name = string(name)
		out = append(out, ev)
		b = b[n:]
	}
	return out
}

// handle gives one inotify event to the Watches of its folder. s.mu must
// be held.
func (s *inotifySource) handle(ev rawEvent) {
	if ev.mask&unix.IN_Q_OVERFLOW != 0 {
		// The kernel queue was full, and all Watches lost events.
		for iw := range s.watches {
			iw.w.addOverflow()
		}
		s.rescanAllLocked()
		return
	}
	e := s.wds[ev.wd]
	if e == nil {
		return
	}
	if ev.mask&unix.IN_IGNORED != 0 {
		// The kernel removed the watch: the folder is gone, or its file
		// system was unmounted.
		delete(s.wds, ev.wd)
		for _, x := range e.subs {
			k := key{x.root, x.rel}
			if n := x.iw.dirs[k]; n != nil && n.wd == ev.wd {
				x.iw.unlink(k)
			}
		}
		return
	}
	// A scan can change e.subs, so use a copy.
	for _, x := range slices.Clone(e.subs) {
		if n := x.iw.dirs[key{x.root, x.rel}]; n == nil || n.wd != ev.wd {
			continue
		}
		s.dispatch(x, e, ev)
	}
}

// dispatch gives one event of the folder x to its Watch.
func (s *inotifySource) dispatch(x sub, e *wdEntry, ev rawEvent) {
	iw, root, rel := x.iw, x.root, x.rel
	r := &iw.roots[root]
	if ev.name == "" {
		// An event of the watched folder itself. The other events of the
		// folder (delete and move) come from its parent folder.
		if ev.mask&unix.IN_ATTRIB != 0 {
			iw.w.add(guestproto.FSEvent{Root: root, Path: eventPath(rel), Kind: guestproto.FSAttrib, Dir: true}, true)
		}
		return
	}
	p, ok := childPath(rel, ev.name)
	if !ok {
		iw.w.add(parentEvent(root, rel), false)
		return
	}
	if r.excluded(p) {
		return
	}
	var kind string
	switch {
	case ev.mask&unix.IN_CREATE != 0:
		kind = guestproto.FSCreate
	case ev.mask&unix.IN_MOVED_TO != 0:
		kind = guestproto.FSRename
	case ev.mask&(unix.IN_DELETE|unix.IN_MOVED_FROM) != 0:
		kind = guestproto.FSRemove
	case ev.mask&unix.IN_MODIFY != 0:
		kind = guestproto.FSWrite
	case ev.mask&unix.IN_ATTRIB != 0:
		kind = guestproto.FSAttrib
	default:
		return
	}
	isDir := ev.mask&unix.IN_ISDIR != 0
	iw.w.add(guestproto.FSEvent{Root: root, Path: p, Kind: kind, Dir: isDir}, kind == guestproto.FSAttrib)
	if !isDir {
		return
	}
	switch {
	case ev.mask&unix.IN_MOVED_FROM != 0:
		// The folder and its subfolders have a new path now, or they
		// left the root. The IN_MOVED_TO event of the new path watches
		// them again.
		s.unwatchTree(iw, key{root, p})
	case ev.mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0 && !r.skipDir(p):
		s.watchNew(iw, e, root, rel, ev.name, p)
	}
	// For IN_DELETE, the IN_IGNORED event of the folder removes its watch.
}

// watchNew watches a folder that came after the scan: name in the folder
// rel, which has the watch descriptor e. It opens the folder rel through
// the os.Root of the root, so that the open cannot leave the root. A link
// in the path can still go to another folder in the root. Thus watchNew
// checks that the open folder is the folder of e.
func (s *inotifySource) watchNew(iw *inotifyWatch, e *wdEntry, root uint16, rel, name, p string) {
	if s.hookOpen != nil {
		s.hookOpen(root, rel)
	}
	dir := rel
	if dir == "" {
		dir = "."
	}
	pf, err := iw.open[root].OpenFile(dir, dirFlags, 0)
	if err != nil {
		return
	}
	defer pf.Close()
	pfd := int(pf.Fd())
	var st unix.Stat_t
	if err := unix.Fstat(pfd, &st); err != nil || uint64(st.Dev) != e.dev || uint64(st.Ino) != e.ino {
		return
	}
	if s.hookOpen != nil {
		s.hookOpen(root, p)
	}
	cfd, err := unix.Openat(pfd, name, dirFlags, 0)
	if err != nil {
		return
	}
	_ = s.scan(iw, root, p, os.NewFile(uintptr(cfd), p), true)
}

// rescanAllLocked scans the roots of all Watches again, after the kernel
// lost events (IN_Q_OVERFLOW). The lost events can be the IN_CREATE of a
// folder, which then has no watch, or the IN_IGNORED of a removed folder.
// When the next rescan cannot start yet (see minRescanGap), the rescan
// waits. s.mu must be held.
func (s *inotifySource) rescanAllLocked() {
	if s.rescanWait {
		return
	}
	if wait := time.Until(s.nextRescan); wait > 0 {
		s.rescanWait = true
		time.AfterFunc(wait, s.delayedRescan)
		return
	}
	start := time.Now()
	for iw := range s.watches {
		s.rescanLocked(iw)
	}
	s.nextRescan = time.Now().Add(max(minRescanGap, time.Since(start)))
}

// delayedRescan runs a rescan that waited. While it waited, a folder with
// no watch could change, so each Watch gives one more FSOverflow event.
func (s *inotifySource) delayedRescan() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rescanWait = false
	if s.closed {
		return
	}
	for iw := range s.watches {
		iw.w.addOverflow()
	}
	s.nextRescan = time.Time{}
	s.rescanAllLocked()
}

// rescanLocked scans the roots of iw again, after the kernel lost events
// (IN_Q_OVERFLOW). It watches the folders that came in the lost events,
// and removes the watches of the folders that are not there now. It gives
// no create events, because the FSOverflow event tells the guest to
// replay each root. A folder that has a watch keeps it, so the rescan
// adds no IN_IGNORED events to the kernel queue. s.mu must be held.
func (s *inotifySource) rescanLocked(iw *inotifyWatch) {
	iw.seen = map[key]bool{}
	for i := range iw.roots {
		f, err := iw.open[i].OpenFile(".", dirFlags, 0)
		if err == nil {
			_ = s.scan(iw, uint16(i), "", f, false)
		}
	}
	for k := range iw.dirs {
		if !iw.seen[k] {
			s.dropLocked(iw, k)
		}
	}
	iw.seen = nil
}

// readHostLimit returns the host limit max_user_watches, or 0 when it is
// not known.
func readHostLimit() int {
	b, err := os.ReadFile(maxUserWatchesFile)
	if err != nil {
		return 0
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || v < 1 {
		return 0
	}
	return v
}
