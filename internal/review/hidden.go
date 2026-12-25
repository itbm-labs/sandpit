package review

import (
	"context"
	"os"
)

// Host entries that the sandbox hides.
//
// A host entry under a folder that the sandbox removed or replaced
// (Base.Hides) has no record of its own. For the conflict check, only its
// change time tells if the host changed it after Base.After. When the daemon
// writes these entries again, for example in a restore of a checkpoint or in
// the new folder of a fork, they get a new change time, but their content is
// the content that the sandbox knew. Without a new Base.After, each of them
// would then be in conflict.

// CheckHidden notes, in the records of the folders that hide host entries, if
// the host changed one of these entries after the sandbox hid them
// (Base.Stale). Call it on the state that goes with a copy of the host folder
// root, after the copy: Undo and Rehost then know if the files of the copy are
// the files that the sandbox knew. It tells if a record changed.
func (s *State) CheckHidden(ctx context.Context, root *os.Root) bool {
	if s == nil {
		return false
	}
	h, changed := newHostFS(ctx, root), false
	for p, b := range s.Base {
		if !b.Hides || b.made() {
			continue
		}
		w := hiddenWalk{h: h, after: b.After - int64(baseSlack), foreign: func(string) bool { return true }}
		if stale := !w.folder(p) || w.above(p); stale != b.Stale {
			b.Stale = stale
			s.Base[p] = b
			s.rev++
			changed = true
		}
	}
	return changed
}

// Rehost updates the base records after the daemon filled the new host folder
// root of a sandbox with a copy of its earlier host folder, for a fork. The
// entries that the sandbox hides are then again the entries that it knew,
// when CheckHidden found no change of them. leftOut tells if the copy does not
// have a path of the earlier folder, for example an ignored file: the sandbox
// then starts from a host with no entry there.
func (s *State) Rehost(ctx context.Context, root *os.Root, leftOut func(p string) bool) {
	if s == nil {
		return
	}
	h := newHostFS(ctx, root)
	for p, b := range s.Base {
		if b.Digest == DigestAbsent {
			continue
		}
		if fi, err := h.lstat(p); err == nil && fi == nil && leftOut(p) {
			s.Base[p] = Base{Digest: DigestAbsent, After: b.After}
			s.rev++
		}
	}
	s.rehide(h, nil, nil, nil)
}

// rehide moves Base.After of the folders whose hidden host entries the daemon
// wrote again. written are the paths that it wrote, and touched are these
// paths and the folders above them; nil means that it wrote all entries of the
// host folder. A folder keeps its record when a program other than the daemon
// changed an entry in it, or when its record in the state was, or in s, tells
// that the entries were already in conflict. It returns the number of the
// changed records.
func (s *State) rehide(h *hostFS, written, touched map[string]bool, was *State) int {
	n := 0
	for p, b := range s.Base {
		if !b.Hides || b.made() || written != nil && !touched[p] {
			continue
		}
		stale := b.Stale
		if was != nil {
			stale = was.Base[p].Stale
		}
		if stale {
			continue
		}
		w := hiddenWalk{h: h, after: b.After - int64(baseSlack), foreign: func(q string) bool { return written != nil && !written[q] }}
		if !w.folder(p) || w.above(p) && written != nil || w.newest == 0 {
			continue
		}
		b.After = w.newest + int64(baseSlack) + 1
		s.Base[p] = b
		s.rev++
		n++
	}
	return n
}

// hiddenWalk looks for the entries of a host folder that changed at or after
// the time after, in Unix nanoseconds.
type hiddenWalk struct {
	h     *hostFS
	after int64
	// foreign tells if a changed entry stops the walk.
	foreign func(p string) bool
	// newest is the newest change time that the walk found, or 0 when no
	// entry changed.
	newest int64
}

// changed notes the time at of the entry p. It gives false when the walk stops.
func (w *hiddenWalk) changed(p string, at int64) bool {
	if at < w.after {
		return true
	}
	w.newest = max(w.newest, at)
	return !w.foreign(p)
}

// folder looks at the entries under the host folder p. It gives false when the
// walk stopped at an entry, or cannot see one.
func (w *hiddenWalk) folder(p string) bool {
	if ok, err := w.h.isDir(p); err != nil || !ok {
		return err == nil
	}
	names, truncated, err := w.h.readDir(p)
	if err != nil || truncated {
		return false
	}
	for _, name := range names {
		q := joinPath(p, name)
		fi, err := w.h.lstatIn(q)
		switch {
		case err != nil:
			return false
		case fi == nil:
		case fi.IsDir():
			if at := folderMovedAt(fi); at != 0 && !w.changed(q, at) || !w.folder(q) {
				return false
			}
		case !w.changed(q, changeTime(fi).UnixNano()):
			return false
		}
	}
	return true
}

// above tells if the host moved the folder p, or a folder above it, to its
// place at or after the time after.
func (w *hiddenWalk) above(p string) bool {
	moved := false
	for q := p; q != ""; q = parentPath(q) {
		if fi, err := w.h.lstat(q); err == nil && fi != nil && fi.IsDir() {
			if at := folderMovedAt(fi); at != 0 && at >= w.after {
				w.newest = max(w.newest, at)
				moved = true
			}
		}
	}
	return moved
}

// writtenPaths gives the set of the paths, and the set of the paths and all
// folders above them.
func writtenPaths(paths []string) (written, touched map[string]bool) {
	written, touched = make(map[string]bool, len(paths)), map[string]bool{}
	for _, p := range paths {
		written[p] = true
		for ; p != "" && !touched[p]; p = parentPath(p) {
			touched[p] = true
		}
	}
	return written, touched
}
