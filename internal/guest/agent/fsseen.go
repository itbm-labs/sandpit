//go:build linux

package agent

import (
	"encoding/binary"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The daemon cannot tell the changes of the sandbox from the changes of the
// host, so it sends both. For a change that a program in the guest made, the
// guest kernel already gave the inotify events, and a replay would be a second
// event for one change.
//
// fsSeen thus has an inotify instance of its own. For each event of the guest,
// it keeps the state of the path at that time: the inode, the mode, the size
// and the times, or that the path is gone. When a host event comes and the path
// still has this state, no other change came after the event, and there is
// nothing to replay. The state of a path after a replay counts in the same way,
// so the echo of a replay is not a new change, also when it comes late.
//
// A missing state is never a problem: the replay then gives a second event, as
// for a change of the host. This is so for the first change in a folder that
// has no watch yet, and for a write through a memory map, which gives no event
// in the guest.
//
// Known limit: a host change that comes between the change of the guest and the
// read of its event looks like a part of it. This time is about a millisecond.

const (
	// maxSeenDirs is the largest number of folders with a watch. One more
	// takes the place of another one.
	maxSeenDirs = 1024
	// maxSeenWalk is the largest number of folders that get a watch
	// together, at the start or for a new folder tree.
	maxSeenWalk = maxSeenDirs / 2
	// maxSeenPaths is the largest number of states in each of the two maps.
	maxSeenPaths = 8192
	// seenData are the events for a change of the data or of the names.
	seenData = unix.IN_CREATE | unix.IN_MODIFY | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO
	seenMask = seenData | unix.IN_ATTRIB | unix.IN_ONLYDIR
)

// seenState is the state of a path. The zero value is a path that is gone.
type seenState struct {
	dev, ino     uint64
	mode         uint32
	size         int64
	mtime, ctime syscall.Timespec
	// data tells that the guest had an event for the data or the name in
	// this state, and not only for the attributes.
	data bool
}

func newSeenState(fi fs.FileInfo, err error) seenState {
	if err != nil {
		return seenState{}
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return seenState{}
	}
	return seenState{dev: uint64(st.Dev), ino: st.Ino, mode: st.Mode, size: st.Size, mtime: st.Mtim, ctime: st.Ctim}
}

func (s seenState) isDir() bool { return s.mode&unix.S_IFMT == unix.S_IFDIR }

// sameData tells if s and o are the same file with the same data. The entries
// of a folder do not count, because they have their own events.
func (s seenState) sameData(o seenState) bool {
	return s.dev == o.dev && s.ino == o.ino && (s.isDir() && o.isDir() || s.size == o.size && s.mtime == o.mtime)
}

// covers tells if the guest had an event for a host event of the kind, when now
// is the state of the path.
func (s seenState) covers(now seenState, kind string) bool {
	if kind != guestproto.FSAttrib {
		if !s.data {
			return false
		}
		if s.isDir() && now.isDir() {
			return s.sameData(now) && s.mode == now.mode
		}
	}
	// On a file system with whole seconds, two changes can have one time.
	if now.ino != 0 && now.mtime.Nsec == 0 && now.ctime.Nsec == 0 {
		return false
	}
	now.data = s.data
	return s == now
}

// fsSeen keeps the states. A nil fsSeen knows no state. The methods are safe
// for concurrent use.
type fsSeen struct {
	roots []*os.Root
	f     *os.File // the inotify instance, or nil
	fd    int      // the descriptor of f, also after close

	mu     sync.Mutex
	closed bool
	buf    []byte
	wds    map[int32]replayDirKey
	dirs   map[replayDirKey]int32
	// states are the last states, and older the ones before them.
	states, older map[replayDirKey]seenState
}

// openFSSeen starts to watch the folders of the roots. Without an inotify
// instance, it only keeps the states after the replays.
func openFSSeen(roots []*os.Root) *fsSeen {
	s := &fsSeen{roots: roots, fd: -1, buf: make([]byte, 64<<10), wds: map[int32]replayDirKey{},
		dirs: map[replayDirKey]int32{}, states: map[replayDirKey]seenState{}}
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return s
	}
	s.f, s.fd = os.NewFile(uintptr(fd), "inotify"), fd
	go s.run()
	return s
}

// close ends the watches.
func (s *fsSeen) close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	if s.f != nil {
		_ = s.f.Close() // It waits for run, which can wait for s.mu.
	}
}

// descriptor returns the descriptor of the inotify instance, or -1.
func (s *fsSeen) descriptor() int {
	if s == nil {
		return -1
	}
	return s.fd
}

// run watches the folders of the roots and reads the events until close.
func (s *fsSeen) run() {
	for i, root := range s.roots {
		if root != nil {
			s.mu.Lock()
			s.watchTree(replayDirKey{uint16(i), "."}, false)
			s.mu.Unlock()
		}
	}
	rc, err := s.f.SyscallConn()
	for err == nil {
		// The function returns false when no event waits. Read then calls it
		// again after the next event.
		err = rc.Read(func(uintptr) bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.drain() || s.closed
		})
	}
}

// drain handles the events that wait. It stops after some reads, so that a
// program that writes all the time does not hold s.mu, and then returns true.
// s.mu must be held.
func (s *fsSeen) drain() bool {
	for range 16 {
		if s.f == nil || s.closed {
			return false
		}
		n, err := unix.Read(s.fd, s.buf)
		if err != nil || n <= 0 {
			return false
		}
		hits := map[replayDirKey]uint32{}
		for b := s.buf[:n]; len(b) >= unix.SizeofInotifyEvent; {
			wd, mask := int32(binary.NativeEndian.Uint32(b)), binary.NativeEndian.Uint32(b[4:])
			size := int(binary.NativeEndian.Uint32(b[12:]))
			b = b[unix.SizeofInotifyEvent:]
			if size > len(b) {
				break
			}
			name := strings.TrimRight(string(b[:size]), "\x00")
			b = b[size:]
			dir, ok := s.wds[wd]
			switch {
			case !ok:
			case mask&unix.IN_IGNORED != 0:
				delete(s.wds, wd)
				delete(s.dirs, dir)
			case name != "":
				hits[replayDirKey{dir.root, path.Join(dir.path, name)}] |= mask
			}
		}
		for k, mask := range hits {
			st := s.now(k)
			s.put(k, st, mask&seenData != 0)
			if mask&unix.IN_ISDIR == 0 {
				continue
			}
			if mask&(unix.IN_DELETE|unix.IN_MOVED_FROM) != 0 {
				s.unwatchTree(k)
			}
			if mask&(unix.IN_CREATE|unix.IN_MOVED_TO) != 0 && st.isDir() {
				s.watchTree(k, true)
			}
		}
	}
	return true
}

// now returns the present state of a path.
func (s *fsSeen) now(k replayDirKey) seenState {
	fi, err := s.roots[k.root].Lstat(k.path)
	return newSeenState(fi, err)
}

// put keeps the state of a path. s.mu must be held.
func (s *fsSeen) put(k replayDirKey, st seenState, data bool) {
	old, ok := s.get(k)
	st.data = data || ok && old.data && old.sameData(st)
	if len(s.states) >= maxSeenPaths {
		s.older, s.states = s.states, map[replayDirKey]seenState{}
	}
	s.states[k] = st
}

func (s *fsSeen) get(k replayDirKey) (seenState, bool) {
	st, ok := s.states[k]
	if !ok {
		st, ok = s.older[k]
	}
	return st, ok
}

// watchTree watches the folder k and its subfolders, the upper ones first. With
// entries, it keeps the state of each entry: a program that sees the new folder
// also looks at its entries. Else it leaves out the folders with many files that
// a watcher usually ignores. s.mu must be held.
func (s *fsSeen) watchTree(k replayDirKey, entries bool) {
	queue := []replayDirKey{k}
	for n := 0; n < len(queue) && n < maxSeenWalk; n++ {
		for _, e := range s.watchDir(queue[n], true) {
			sub := replayDirKey{k.root, path.Join(queue[n].path, e.Name())}
			if entries {
				s.put(sub, s.now(sub), true)
			}
			if e.IsDir() && (entries || e.Name() != ".git" && e.Name() != "node_modules") {
				queue = append(queue, sub)
			}
		}
	}
}

// watchDir watches a folder, if it has no watch. With list, it returns its
// entries. s.mu must be held.
func (s *fsSeen) watchDir(k replayDirKey, list bool) []fs.DirEntry {
	if _, ok := s.dirs[k]; s.f == nil || s.closed || ok && !list {
		return nil
	}
	dir, err := s.roots[k.root].OpenFile(k.path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer dir.Close()
	if _, ok := s.dirs[k]; !ok {
		for wd := range s.wds {
			if len(s.wds) < maxSeenDirs {
				break
			}
			s.unwatch(wd)
		}
		wd, err := unix.InotifyAddWatch(s.fd, "/proc/self/fd/"+strconv.Itoa(int(dir.Fd())), seenMask)
		if err != nil {
			return nil
		}
		// The folder can have a watch with the name that it had before.
		if old, ok := s.wds[int32(wd)]; ok {
			delete(s.dirs, old)
		}
		s.wds[int32(wd)], s.dirs[k] = k, int32(wd)
	}
	if !list {
		return nil
	}
	ents, _ := dir.ReadDir(maxSeenPaths / 2)
	return ents
}

func (s *fsSeen) unwatch(wd int32) {
	_, _ = unix.InotifyRmWatch(s.fd, uint32(wd))
	delete(s.dirs, s.wds[wd])
	delete(s.wds, wd)
}

// unwatchTree ends the watches of a folder that has another name now, and of
// its subfolders. s.mu must be held.
func (s *fsSeen) unwatchTree(k replayDirKey) {
	for d, wd := range s.dirs {
		if d.root == k.root && (d.path == k.path || strings.HasPrefix(d.path, k.path+"/")) {
			s.unwatch(wd)
		}
	}
}

// knows tells if the guest already had an event for the change of a host
// event. It also watches the folder of the path from now on.
func (s *fsSeen) knows(k replayDirKey, kind string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drain()
	s.watchDir(replayDirKey{k.root, path.Dir(k.path)}, false)
	st, ok := s.get(k)
	return ok && st.covers(s.now(k), kind)
}

// replayed keeps the state of a path after a replay. before is the state before
// it. When the data changed in this time, a new host event comes, and replayed
// keeps nothing. data tells that the replay was for a change of the data.
func (s *fsSeen) replayed(k replayDirKey, before seenState, data bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.now(k); st.sameData(before) {
		s.put(k, st, data)
	}
}
