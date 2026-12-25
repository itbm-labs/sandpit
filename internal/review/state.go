package review

import (
	"encoding/hex"
	"maps"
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
	// Pending is the number of changes at the last check.
	Pending int `json:"pending"`
	// Folders is the number of the changes in Pending that are only a
	// folder (Change.IsFolder) and that hold another change. A folder with
	// no change in it is a change that the user sees.
	Folders int `json:"folders,omitempty"`
	// CheckedAt is the time of the last check of the changes.
	CheckedAt time.Time `json:"checked_at,omitzero"`
	// AppliedAt is the time of the last apply or discard.
	AppliedAt time.Time `json:"applied_at,omitzero"`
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
	return &c
}

// PruneList gives the prune list for the next start of the sandbox: one
// item for each record of Applied and Discarded, sorted by path, with each
// folder before the entries under it. The backend then removes each upper
// entry that is still the same, so the sandbox sees the host version of the
// path again.
//
// PruneList leaves out a record with RawName, a file record with no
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
	if r.RawName {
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

// Observe updates s after a Compare that gave d, at the time at:
//
//   - When the guest list was complete, it drops each record of Applied
//     and Discarded whose path has no upper entry: the prune removed the
//     entry, or the sandbox removed it.
//   - When the diff has all paths (no CompareOptions.Paths), it sets
//     Pending and Folders to the number of changes and CheckedAt to at.
func (s *State) Observe(d *Diff, at time.Time) {
	if s == nil || d == nil {
		return
	}
	if !d.listTruncated {
		for p := range s.Applied {
			if _, ok := d.entries[p]; !ok {
				delete(s.Applied, p)
			}
		}
		for p := range s.Discarded {
			if _, ok := d.entries[p]; !ok {
				delete(s.Discarded, p)
			}
		}
	}
	if !d.filtered {
		s.Pending, s.Folders = len(d.Changes), countFolders(d.Changes)
		s.CheckedAt = at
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
// that hold another change. The changes are sorted by path (Diff.Changes),
// so the first change in a folder comes directly after the folder.
func countFolders(changes []Change) int {
	n := 0
	for i := range len(changes) - 1 {
		if changes[i].IsFolder() && strings.HasPrefix(changes[i+1].Path, changes[i].Path+"/") {
			n++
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
