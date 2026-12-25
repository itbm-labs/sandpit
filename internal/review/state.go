package review

import (
	"context"
	"encoding/hex"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// State is the review state of a sandbox. The sandbox manager keeps it in
// the state file of the sandbox.
type State struct {
	// Applied holds the upper entries that apply copied to the host, by
	// path. The conflict check of these paths compares host digests, and
	// the next start removes the entries from the upper layer.
	Applied map[string]Record `json:"applied,omitempty"`
	// Discarded holds the upper entries that the user discarded, by path.
	// Compare hides their changes, and the next start removes the entries
	// from the upper layer.
	Discarded map[string]Record `json:"discarded,omitempty"`
	// Base holds the version of the host entry that the sandbox started
	// from, for each path in the upper layer (see Record). The conflict
	// check compares the host with it.
	Base map[string]Base `json:"base,omitempty"`
	// ScannedAt is the start of the last complete scan of the upper layer
	// that Record used. Before the first scan, it is the time when the
	// sandbox was made.
	ScannedAt time.Time `json:"scanned_at,omitzero"`
	// Boot is the time before the last start of the sandbox, when nobody
	// read the list of the upper layer of that start yet
	// (guestproto.OpReviewBoot). The start pruned the upper layer, so the
	// records of the pruned paths must go before the next Compare.
	Boot time.Time `json:"boot,omitzero"`
	// Unrecorded is the start of the last complete scan before Base had no room
	// for the record of a path. It is zero while each path has a record.
	Unrecorded time.Time `json:"unrecorded,omitzero"`
	// Pending is the number of changes at the last check, with no Git data
	// and no ignored paths.
	Pending int `json:"pending"`
	// Folders is the number of the changes in Pending that are only a
	// folder (Change.IsFolder) and that hold another change. A folder with
	// no change in it is a change that the user sees.
	Folders int `json:"folders,omitempty"`
	// CheckedAt is the time of the last check of the changes.
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// AppliedAt is the time of the last apply or discard.
	AppliedAt time.Time `json:"applied_at,omitzero"`
	// Unchecked tells that the sandbox could write files after the last check,
	// so Pending can be too small. The caller sets it at a start.
	Unchecked bool `json:"unchecked,omitempty"`

	// rev counts the changes of the records (see Rev).
	rev uint64
}

// Rev gives a number that changes with each change of the records of s. Clone
// keeps it, so the caller can tell if a copy still has the same records. It
// is not in the JSON form.
func (s *State) Rev() uint64 {
	if s == nil {
		return 0
	}
	return s.rev
}

// Record tells what apply or discard did with one upper entry.
type Record struct {
	// Type is the type of the upper entry (a guestproto.ReviewEntry type).
	Type string `json:"type"`
	// Guest is the digest of the upper entry at that time, in the form of
	// Change.NewDigest. A whiteout has DigestAbsent.
	Guest string `json:"guest,omitempty"`
	// Host is the digest of the host entry after the apply, in the form of
	// Change.OldDigest.
	Host string `json:"host,omitempty"`
	// Link is the target of an upper symbolic link. The prune list needs
	// it.
	Link string `json:"link,omitempty"`
	// RawName tells that the upper entry had RawName set. The prune list
	// leaves such a record out, because its path is not the real name.
	RawName bool `json:"raw_name,omitempty"`
	// Undone tells that Undo put an older version of the host entry back
	// after the apply. The prune list leaves such a record out, so the
	// change stays in the sandbox. A new apply makes a new record.
	Undone bool `json:"undone,omitempty"`
	// At is the time of the apply or the discard.
	At time.Time `json:"at,omitzero"`
}

// Clone gives a deep copy of s. It gives nil for a nil s.
func (s *State) Clone() *State {
	if s == nil {
		return nil
	}
	c := *s
	c.Applied = maps.Clone(s.Applied)
	c.Discarded = maps.Clone(s.Discarded)
	c.Base = maps.Clone(s.Base)
	return &c
}

// PruneList gives the prune list for the next start of the sandbox: one
// item for each record of Applied and Discarded, sorted by path, with each
// folder before the entries under it. The backend then removes each upper
// entry that is still the same, so the sandbox sees the host version of the
// path again.
//
// PruneList leaves out a record with RawName or Undone, a file record with no
// SHA-256 (the prune never removes it), and a record that
// guestproto.CheckReviewPrune refuses. It keeps the list within
// guestproto.MaxReviewPrune items and guestproto.MaxReviewPruneFile bytes,
// so guestproto.MarshalReviewPrune accepts it. When a path is in Applied
// and in Discarded, Discarded wins.
func (s *State) PruneList() []guestproto.ReviewPrune {
	if s == nil {
		return nil
	}
	all := make(map[string]Record, len(s.Applied)+len(s.Discarded))
	maps.Copy(all, s.Applied)
	maps.Copy(all, s.Discarded)
	paths := slices.Collect(maps.Keys(all))
	slices.SortFunc(paths, func(a, b string) int { return strings.Compare(pathKey(a), pathKey(b)) })
	var list []guestproto.ReviewPrune
	size := 2 // the brackets of the JSON array
	for _, p := range paths {
		if len(list) == guestproto.MaxReviewPrune {
			break
		}
		r := all[p]
		item, ok := pruneItem(p, r)
		if !ok {
			continue
		}
		// An upper bound of the JSON size of the item: each byte of the
		// path and of the link takes at most 6 bytes in JSON.
		n := 64 + 6*(len(item.Path)+len(item.Link)) + len(item.SHA256)
		if size+n > guestproto.MaxReviewPruneFile {
			break
		}
		size += n
		list = append(list, item)
	}
	return list
}

// pruneItem gives the prune item of the record r at path p. It gives false
// when the prune list must leave the record out.
func pruneItem(p string, r Record) (guestproto.ReviewPrune, bool) {
	if r.RawName || r.Undone {
		return guestproto.ReviewPrune{}, false
	}
	item := guestproto.ReviewPrune{Path: p, Type: r.Type}
	switch r.Type {
	case guestproto.ReviewFile:
		sum, ok := strings.CutPrefix(r.Guest, "sha256:")
		if !ok {
			return guestproto.ReviewPrune{}, false
		}
		if b, err := hex.DecodeString(sum); err != nil || len(b) != 32 {
			return guestproto.ReviewPrune{}, false
		}
		item.SHA256 = sum
	case guestproto.ReviewSymlink:
		item.Link = r.Link
	}
	if guestproto.CheckReviewPrune(item) != nil {
		return guestproto.ReviewPrune{}, false
	}
	return item, true
}

// PrunedState gives the state of a sandbox whose upper layer still has the
// entries of list. Each item becomes a record of Discarded with the time
// at: Compare hides the entry while it is the same, and the next start
// removes it. The import of a moved disk uses it with the PruneList of the
// source. PrunedState leaves out an item that guestproto.CheckReviewPrune
// refuses, and a file with no SHA-256.
func PrunedState(list []guestproto.ReviewPrune, at time.Time) *State {
	s := &State{AppliedAt: at}
	for _, p := range list {
		if guestproto.CheckReviewPrune(p) != nil {
			continue
		}
		r := Record{Type: p.Type, Link: p.Link, At: at}
		if p.Type == guestproto.ReviewFile {
			if p.SHA256 == "" {
				continue
			}
			r.Guest = "sha256:" + p.SHA256
		} else {
			r.Guest = entryDigest(&guestproto.ReviewEntry{Path: p.Path, Type: p.Type, Link: p.Link})
		}
		if s.Discarded == nil {
			s.Discarded = map[string]Record{}
		}
		s.Discarded[p.Path] = r
	}
	if s.Discarded == nil {
		return &State{}
	}
	return s
}

// Undo gives a copy of s after a program of the daemon put older versions of
// the host entries changed back in the folder root, for example a restore of
// a checkpoint. The changes that an apply copied to these paths are then
// changes that wait for an apply again, and the next start keeps them in the
// upper layer. changed are relative slash paths. A folder above a changed
// path counts too. n is the number of the records that changed.
//
// was is the state that belongs to the older versions, or nil. Its base
// records tell which host version the sandbox started from, so the changes
// have the conflicts and the merges of before the apply. For a path with no
// such record, the host version now is the base: the change has no conflict.
// The same is true for the entries of changed that the sandbox hides, when
// CheckHidden found no change of them in was.
func (s *State) Undo(ctx context.Context, root *os.Root, changed []string, was *State) (st *State, n int, err error) {
	st = s.Clone()
	if st == nil {
		return nil, 0, nil
	}
	written, touched := writtenPaths(changed)
	h := newHostFS(ctx, root)
	a := &applier{h: h}
	for p, r := range st.Applied {
		if !touched[p] {
			continue
		}
		fi, err := h.lstat(p)
		if err != nil {
			return nil, 0, err
		}
		now := DigestAbsent
		switch {
		case fi == nil:
		case fi.IsDir():
			now = "dir"
		default:
			side, err := a.hostSide(p, fi)
			if err != nil {
				return nil, 0, err
			}
			now = sideDigest(side)
		}
		if now != r.Host {
			// With the version of the sandbox, the change is applied again.
			r.Host, r.Undone = now, now != r.Guest
			st.Applied[p] = r
			st.undoBase(p, r, fi, now, was)
			n++
		}
	}
	return st, n + st.rehide(h, written, touched, was), nil
}

// undoBase replaces the base record of the path p after an undo. r is its new
// record of Applied, and fi and now are the host entry and its digest.
func (s *State) undoBase(p string, r Record, fi fs.FileInfo, now string, was *State) {
	b, ok := Base{}, false
	if was != nil {
		b, ok = was.Base[p]
	}
	if !ok {
		b = Base{Digest: now, After: nanos(s.ScannedAt)}
		if fi != nil {
			b.Mode, b.Time = UnixMode(fi.Mode()), changeTime(fi).UnixNano()
			switch m := fi.Mode(); {
			case m.IsRegular():
				b.Type, b.Size = TypeFile, fi.Size()
			case m.IsDir():
				b.Type = TypeDir
			case m&fs.ModeSymlink != 0:
				b.Type = TypeSymlink
			default:
				b.Type = TypeOther
			}
		}
		if r.Type == guestproto.ReviewDirectory {
			b.Hides, b.Made = s.Base[p].Hides, b.Type != TypeDir
		} else {
			b.Hides = b.Type == TypeDir
		}
	}
	if s.Base == nil {
		s.Base = map[string]Base{}
	}
	s.Base[p] = b
	s.rev++
}

// Observe updates s after a Compare that gave d, at the time at:
//
//   - When the guest list was complete, it drops each record of Applied,
//     Discarded and Base whose path has no upper entry: the prune removed
//     the entry, or the sandbox removed it. It keeps the records under a
//     removed folder.
//   - When the host and the sandbox have the same entry at a path now, that
//     entry is the new Base.
//   - When the diff has all paths (no CompareOptions.Paths), it sets
//     Pending and Folders to the number of changes and CheckedAt to at. The
//     Git data and the ignored paths do not count, also when the diff shows
//     them. It also clears Unchecked: while the sandbox runs, the caller must
//     set it again.
func (s *State) Observe(d *Diff, at time.Time) {
	if s == nil || d == nil {
		return
	}
	if !d.listTruncated {
		s.dropGone(d.entries, nil)
	}
	for p, c := range d.converged {
		if b, ok := s.Base[p]; ok && b == c.old {
			c.new.After = at.UnixNano()
			s.Base[p] = c.new
			s.rev++
		}
	}
	if !d.filtered {
		s.Pending, s.Folders = d.pending, countFolders(d.Changes)
		s.CheckedAt = at
		s.Unchecked = false
	}
}

// Files gives the number of the changes in Pending without the folders that
// only hold other changes.
func (s *State) Files() int {
	if s == nil {
		return 0
	}
	return max(0, s.Pending-max(0, s.Folders))
}

// countFolders gives the number of the changes that are only a folder and
// that hold another change. It does not look at the Git data and the ignored
// paths. The changes are sorted by path (Diff.Changes), so the first change in
// a folder comes directly after the folder.
func countFolders(changes []Change) int {
	n, last := 0, ""
	for i := range changes {
		c := &changes[i]
		if c.extra {
			continue
		}
		if last != "" && strings.HasPrefix(c.Path, last+"/") {
			n++
		}
		if last = ""; c.IsFolder() {
			last = c.Path
		}
	}
	return n
}

// matches tells if the record r describes the upper entry e now: the same
// type and the same digest.
func (r Record) matches(e *guestproto.ReviewEntry) bool {
	if e == nil || r.Type != e.Type || r.RawName != e.RawName {
		return false
	}
	g := entryDigest(e)
	return g != "" && g == r.Guest
}
