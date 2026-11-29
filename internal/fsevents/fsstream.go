//go:build linux || darwin

package fsevents

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/itbm/sandpit/internal/guestproto"
)

// The FSEvents stream of macOS
//
// The macOS Source (fsevents_darwin.go) makes one FSEvents stream for each
// Watch. The stream watches the roots and all folders under them. For each
// changed item, it gives the absolute path and the flags. This file maps a
// stream event to the FSEvent of a Watch. It has no cgo, so that its tests
// also run on Linux.
//
// The flags of an item can also tell the older changes of the same path,
// because the system merges the events of a path. Thus the kind does not
// come from the flags only. The Source looks at the path through the
// os.Root of the root: a path that is gone gives FSRemove. A path that is
// there gives FSCreate, FSRename, FSWrite or FSAttrib, from the flags.

// The flags of an FSEvents stream event (FSEventStreamEventFlags).
const (
	fseMustScanSubDirs   = 0x00000001
	fseUserDropped       = 0x00000002
	fseKernelDropped     = 0x00000004
	fseEventIDsWrapped   = 0x00000008
	fseHistoryDone       = 0x00000010
	fseRootChanged       = 0x00000020
	fseMount             = 0x00000040
	fseUnmount           = 0x00000080
	fseItemCreated       = 0x00000100
	fseItemRemoved       = 0x00000200
	fseItemInodeMetaMod  = 0x00000400
	fseItemRenamed       = 0x00000800
	fseItemModified      = 0x00001000
	fseItemFinderInfoMod = 0x00002000
	fseItemChangeOwner   = 0x00004000
	fseItemXattrMod      = 0x00008000
	fseItemIsFile        = 0x00010000
	fseItemIsDir         = 0x00020000
	fseItemCloned        = 0x00400000
)

// Groups of stream flags.
const (
	// fseLost tells that the stream lost events, or that the folders of
	// the root changed. The Watch then gives an FSOverflow event.
	fseLost = fseMustScanSubDirs | fseUserDropped | fseKernelDropped | fseRootChanged | fseMount | fseUnmount
	// fseInfo are the flags that tell nothing about an item.
	fseInfo = fseEventIDsWrapped | fseHistoryDone
	// fseMeta are the flags of a change of the metadata.
	fseMeta = fseItemInodeMetaMod | fseItemFinderInfoMod | fseItemChangeOwner | fseItemXattrMod
	// fseNew are the flags of an item that is new at its path. A path
	// that was removed and is there again is new.
	fseNew = fseItemCreated | fseItemRemoved | fseItemCloned
)

// Limits of the stream events.
const (
	// maxStreamPath is the largest length of a stream path that the
	// Source reads. A longer path gives an FSOverflow event.
	maxStreamPath = 64 << 10
	// streamReadBatch is the number of folder entries that reportTree
	// reads at a time.
	streamReadBatch = 256
)

// streamDirFlags are the flags to open a folder in reportTree. O_NOFOLLOW
// refuses a link, and O_DIRECTORY refuses a file that is not a folder.
const streamDirFlags = os.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW

// streamWatch maps the events of the stream of one Watch.
type streamWatch struct {
	w     *Watch
	roots []streamRoot
}

// streamRoot is one root of a streamWatch.
type streamRoot struct {
	spec rootSpec
	open *os.Root
	// prefixes are the absolute paths of the folder of the root that a
	// stream event can have. The first is the path for the stream.
	prefixes []string
}

// openStreamRoots opens the roots. kernelPath returns the path of an open
// folder, as the kernel gives it to the stream. It can be nil.
//
// The prefixes of a root are the kernel path, the path with no links, and
// the path of the Options. A prefix that names another folder than the
// open root is not used.
func openStreamRoots(roots []rootSpec, kernelPath func(*os.File) (string, error)) ([]streamRoot, error) {
	out := make([]streamRoot, 0, len(roots))
	fail := func(i int, err error) ([]streamRoot, error) {
		closeStreamRoots(out)
		return nil, fmt.Errorf("file events: root %d: %w", i, err)
	}
	for i, r := range roots {
		rt, err := os.OpenRoot(r.path)
		if err != nil {
			return fail(i, err)
		}
		sr := streamRoot{spec: r, open: rt}
		out = append(out, sr)
		f, err := rt.Open(".")
		if err != nil {
			return fail(i, err)
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return fail(i, err)
		}
		var cand []string
		if kernelPath != nil {
			if p, err := kernelPath(f); err == nil {
				cand = append(cand, p)
			}
		}
		f.Close()
		if p, err := filepath.EvalSymlinks(r.path); err == nil {
			cand = append(cand, p)
		}
		cand = append(cand, r.path)
		for _, p := range cand {
			p = filepath.Clean(p)
			if !filepath.IsAbs(p) || containsString(out[i].prefixes, p) {
				continue
			}
			if pst, err := os.Stat(p); err == nil && os.SameFile(st, pst) {
				out[i].prefixes = append(out[i].prefixes, p)
			}
		}
		if len(out[i].prefixes) == 0 {
			return fail(i, errors.New("no path names the folder of the root"))
		}
	}
	return out, nil
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// closeStreamRoots closes the open roots.
func closeStreamRoots(roots []streamRoot) {
	for _, r := range roots {
		if r.open != nil {
			r.open.Close()
		}
	}
}

// streamPaths returns the paths of the roots for the stream.
func streamPaths(roots []streamRoot) []string {
	out := make([]string, len(roots))
	for i, r := range roots {
		out[i] = r.prefixes[0]
	}
	return out
}

// relPath returns the path of p relative to the folder prefix, with "" for
// the folder itself. ok is false when p is not in the folder.
func relPath(prefix, p string) (string, bool) {
	switch {
	case p == prefix:
		return "", true
	case prefix == "/":
		if len(p) > 1 && p[0] == '/' {
			return p[1:], true
		}
	case len(p) > len(prefix) && p[len(prefix)] == '/' && p[:len(prefix)] == prefix:
		return p[len(prefix)+1:], true
	}
	return "", false
}

// relResult tells what to do with the path of a stream event.
type relResult int

const (
	// relDrop: the Watch gives no event.
	relDrop relResult = iota
	// relEvent: the path can have its own event.
	relEvent
	// relParent: the last name cannot have its own event. The Watch gives
	// an event for the folder of the name.
	relParent
)

// streamRel checks the path rel of a stream event, relative to the root.
// For relEvent, it returns rel. For relParent, it returns the folder of the
// last name. A name in the path that is not valid, a path in an excluded
// folder, and a path in a folder that the Watch does not watch (see
// skipDir) give relDrop. The rules are the same as for the folders that
// the Linux Source watches.
func (r *rootSpec) streamRel(rel string) (string, relResult) {
	if rel == "" {
		return "", relEvent
	}
	cur := ""
	for rest := rel; ; {
		name, tail, more := strings.Cut(rest, "/")
		p, ok := childPath(cur, name)
		switch {
		case !ok && more:
			return "", relDrop
		case !ok:
			return cur, relParent
		case !more && r.excluded(p):
			return "", relDrop
		case !more:
			return p, relEvent
		case r.skipDir(p):
			return "", relDrop
		}
		cur, rest = p, tail
	}
}

// streamKind returns the kind of an event with the flags. exists tells if
// the path is there now.
func streamKind(flags uint32, exists bool) string {
	switch {
	case !exists:
		return guestproto.FSRemove
	case flags&fseNew != 0:
		return guestproto.FSCreate
	case flags&fseItemRenamed != 0:
		return guestproto.FSRename
	case flags&fseItemModified != 0:
		return guestproto.FSWrite
	case flags&fseMeta != 0:
		return guestproto.FSAttrib
	}
	// An event with no item flags: something in the folder changed.
	return guestproto.FSWrite
}

// handle maps one stream event: the absolute path p and its flags.
func (sw *streamWatch) handle(p string, flags uint32) {
	if flags&fseLost != 0 {
		sw.w.addOverflow()
		return
	}
	if flags != 0 && flags&^fseInfo == 0 {
		return
	}
	if sw.w.overflowing() {
		// The guest replays each root, so a path event adds nothing.
		return
	}
	for len(p) > 1 && p[len(p)-1] == '/' {
		p = p[:len(p)-1]
	}
	for i := range sw.roots {
		for _, prefix := range sw.roots[i].prefixes {
			if rel, ok := relPath(prefix, p); ok {
				sw.handleRoot(uint16(i), rel, flags)
				break
			}
		}
	}
}

// handleRoot maps one stream event in the root: rel is relative to the
// root, with "" for the root itself.
func (sw *streamWatch) handleRoot(root uint16, rel string, flags uint32) {
	sr := &sw.roots[root]
	rel, res := sr.spec.streamRel(rel)
	switch res {
	case relDrop:
		return
	case relParent:
		sw.w.add(parentEvent(root, rel), false)
		return
	}
	name := rel
	if name == "" {
		name = "."
	}
	info, err := sr.open.Lstat(name)
	exists := err == nil
	if rel == "" && !exists {
		// The root is gone. The stream then gives fseRootChanged.
		return
	}
	isDir := flags&fseItemIsDir != 0
	if exists {
		isDir = info.IsDir()
	}
	evPath := eventPath(rel)
	if exists && flags&fseMeta != 0 {
		// The replay in the guest changes the mode of the path to the
		// same mode. The flags of that echo can also have the older
		// flags of the path. When the data did not change after the
		// replay, the event is an echo.
		if t, ok := sw.w.replayTime(key{root, evPath}); ok && !info.ModTime().After(t) {
			return
		}
	}
	kind := streamKind(flags, exists)
	if rel == "" {
		// The root itself can only change its metadata or its entries.
		isDir = true
		if kind != guestproto.FSAttrib {
			kind = guestproto.FSWrite
		}
	}
	sw.w.add(guestproto.FSEvent{Root: root, Path: evPath, Kind: kind, Dir: isDir}, kind == guestproto.FSAttrib)
	if exists && isDir && rel != "" && (kind == guestproto.FSCreate || kind == guestproto.FSRename) && !sr.spec.skipDir(rel) {
		sw.reportTree(root, rel)
	}
}

// reportTree gives an FSCreate event for each entry in the folder rel and
// in its subfolders, as the Linux Source does for a folder that comes
// later. The stream gives no events for the entries of a folder that
// moves into the root. reportTree does not go into a link. It stops after
// MaxPending entries, because the Watch then gives an FSOverflow event.
func (sw *streamWatch) reportTree(root uint16, rel string) {
	sr := &sw.roots[root]
	n := 0
	dirs := []string{rel}
	for len(dirs) > 0 && n <= MaxPending {
		dir := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		f, err := sr.open.OpenFile(dir, streamDirFlags, 0)
		if err != nil {
			continue
		}
		for n <= MaxPending {
			ents, rerr := f.ReadDir(streamReadBatch)
			for _, e := range ents {
				n++
				p, ok := childPath(dir, e.Name())
				if !ok {
					sw.w.add(parentEvent(root, dir), false)
					continue
				}
				if sr.spec.excluded(p) {
					continue
				}
				sw.w.add(guestproto.FSEvent{Root: root, Path: p, Kind: guestproto.FSCreate, Dir: e.IsDir()}, false)
				if e.IsDir() && !sr.spec.skipDir(p) {
					dirs = append(dirs, p)
				}
			}
			if rerr != nil {
				break
			}
		}
		f.Close()
	}
}

// overflowing tells if the waiting events are one FSOverflow event.
func (w *Watch) overflowing() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.overflow
}

// replayTime returns the time of the last Replayed of the path k, when
// that time is in EchoWindow.
func (w *Watch) replayTime(k key) (time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t, ok := w.echo[k]
	if !ok || w.now().Sub(t) > EchoWindow {
		return time.Time{}, false
	}
	return t, true
}
