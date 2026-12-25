package review

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The base records.
//
// The conflict check must know which version of a host entry the sandbox
// started from. The upper layer does not tell it: its times come from the
// guest, and a program that saves a file with a new file and a rename gives
// the upper entry a new birth time each time. So the daemon scans the upper
// layer while the sandbox runs, and State.Record keeps a Base for each path
// when the path first appears in a list. The base never changes when the
// sandbox writes the path again.
//
// Between two scans, the host can change a path that the sandbox wrote
// first. Record compares the change time of the host entry with the start
// of the last complete scan that did not have the path (State.ScannedAt).
// When the host changed later, Record cannot tell which change was first,
// and marks the base as not known (Base.Changed). The change is then in
// conflict: a question too much is better than lost work.

// Base is the version of a host entry when a scan first found the path in
// the upper layer.
type Base struct {
	// Type is the type of the host entry (TypeFile and the others). It is
	// empty when the host had no entry.
	Type string `json:"type,omitempty"`
	// Digest is the digest of the host entry in the form of
	// Change.OldDigest: DigestAbsent when the host had no entry. It is empty
	// for a file that Record did not hash; Size and Time then identify it.
	Digest string `json:"digest,omitempty"`
	// Mode holds the permission bits in the Unix form (07777).
	Mode uint32 `json:"mode,omitempty"`
	// Size is the size of a file in bytes.
	Size int64 `json:"size,omitempty"`
	// Time is the change time of the host entry in Unix nanoseconds. It is zero
	// when the sandbox and the host have the same version, for example after an
	// apply.
	Time int64 `json:"time,omitempty"`
	// After is the start of the last complete scan that did not find the
	// path, in Unix nanoseconds. For a folder that hides the host entries
	// under it (Hides), it is the last scan in which the folder did not.
	After int64 `json:"after,omitempty"`
	// Changed tells that the host entry, or a folder above it, changed after
	// After, so nobody knows if the sandbox wrote the path before or after that
	// change.
	Changed bool `json:"changed,omitempty"`
	// Hides tells that the upper entry hides the host entries under the
	// path: a whiteout, an opaque folder, or an entry of another type.
	Hides bool `json:"hides,omitempty"`
	// Stale tells that the host changed an entry under the path after the
	// sandbox hid it. Only the state that goes with a copy of the host folder
	// has it (CheckHidden).
	Stale bool `json:"stale,omitempty"`
	// Made tells that the sandbox made the folder at the path: the host had
	// no folder there. The folder then hides no host entry that the sandbox
	// knew.
	Made bool `json:"made,omitempty"`
	// Saved tells that the content of the file is in the store of the
	// caller, under the SHA-256 of Digest. A three-way merge needs it.
	Saved bool `json:"saved,omitempty"`
	// Guest is the digest of the sandbox file that the last merge took into
	// the host file. The host file (Digest) then has changes that the sandbox
	// file does not have, and the next merge starts from the sandbox file. It
	// is empty when the sandbox started from the host file.
	Guest string `json:"guest,omitempty"`
	// GuestMode and GuestSize are the mode and the size of the file of Guest.
	GuestMode uint32 `json:"guest_mode,omitempty"`
	GuestSize int64  `json:"guest_size,omitempty"`
	// GuestSaved tells that the content of Guest is in the store of the
	// caller.
	GuestSaved bool `json:"guest_saved,omitempty"`
}

// Limits of the base records.
const (
	// MaxBaseFileBytes is the largest size of a file whose content Record
	// saves for a merge.
	MaxBaseFileBytes int64 = 1 << 20
	// MaxBaseBytes is the largest sum of the sizes of the saved files of one
	// sandbox.
	MaxBaseBytes int64 = 128 << 20
	// maxBaseHashFile is the largest size of a host file that Record
	// hashes. The size and the change time identify a larger file.
	maxBaseHashFile int64 = 256 << 20
	// maxBaseHashBytes is the largest number of bytes that one call of
	// Record hashes.
	maxBaseHashBytes int64 = 4 << 30
	// maxBaseRecordBytes limits the sum of the sizes of the records in the
	// state file (recordBytes). The paths come from the guest, and a state file
	// that is too large would lose all records.
	maxBaseRecordBytes int64 = 128 << 20
	// baseRecordBytes is the size of a record in the state file with no path:
	// all the fields, two digests, and the quotes.
	baseRecordBytes = 512
	// baseSlack allows for the clock of the file times, which is a few
	// milliseconds behind the clock of the daemon.
	baseSlack = 50 * time.Millisecond
)

// RecordOptions are the options of State.Record.
type RecordOptions struct {
	// Root is the host workspace. Record needs it.
	Root *os.Root
	// Skip holds the paths of CompareOptions.Skip. They get no record.
	Skip []string
	// Started is the time before the list was made. It becomes ScannedAt.
	Started time.Time
	// Truncated tells that the list is not complete. Record then only adds
	// records.
	Truncated bool
	// Save keeps the content of small text files. Nil means that Record saves
	// no content.
	Save SaveFunc
	// maxBytes is maxBaseRecordBytes of a test, or 0.
	maxBytes int64
}

// SaveFunc keeps the content data of a file under sum, its hex SHA-256. It
// gives false when it cannot keep it: a change of the path then has no
// merge.
type SaveFunc func(sum string, data []byte) bool

// Record updates the base records of s from a list of the upper layer. It
// adds a record for each path that has none, and reads the host entry for
// it. After a complete list, it removes the records of the paths that are
// not in the upper layer any more, and sets ScannedAt to o.Started. A list
// that is older than ScannedAt only adds records.
//
// The entries come from the guest, in any order; each entry must pass
// guestproto.CheckReviewEntry. They need no SHA-256. Record keeps no record
// for a path that apply never writes: a path of o.Skip, a path in .git, and
// a name that the host cannot have. A path under a folder that the sandbox
// made needs no record of its own: the record of the folder tells that the
// host had no entry there.
//
// Record tells if the records changed. ScannedAt alone is no change.
func (s *State) Record(ctx context.Context, entries []guestproto.ReviewEntry, o RecordOptions) (bool, error) {
	if o.Root == nil {
		return false, errors.New("record needs the host workspace")
	}
	skip, err := cleanPaths(o.Skip, true)
	if err != nil {
		return false, fmt.Errorf("skip path: %w", err)
	}
	r := &recorder{s: s, keep: &keeper{s: s, save: o.Save}, skip: skip, h: newHostFS(ctx, o.Root), ents: make(map[string]*guestproto.ReviewEntry, len(entries))}
	r.h.budget = maxBaseHashBytes
	if r.limit = o.maxBytes; r.limit == 0 {
		r.limit = maxBaseRecordBytes
	}
	order := make([]*guestproto.ReviewEntry, len(entries))
	for i := range entries {
		order[i] = &entries[i]
		r.ents[entries[i].Path] = &entries[i]
	}
	byPath := func(a, b *guestproto.ReviewEntry) int { return comparePaths(a.Path, b.Path) }
	if !slices.IsSortedFunc(order, byPath) {
		slices.SortFunc(order, byPath)
	}
	for i, e := range order {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return r.changed, err
			}
		}
		if err := r.entry(e); err != nil {
			return r.changed, err
		}
	}
	if !o.Truncated && !o.Started.Before(s.ScannedAt) {
		if s.dropGone(r.ents, r.h) {
			r.changed = true
		}
		s.ScannedAt = o.Started
		if !r.full && !s.Unrecorded.IsZero() {
			s.Unrecorded = time.Time{}
			s.rev++
			r.changed = true
		}
	}
	return r.changed, nil
}

// recorder is the state of one Record call.
type recorder struct {
	s       *State
	keep    *keeper
	skip    []string
	h       *hostFS
	ents    map[string]*guestproto.ReviewEntry
	changed bool
	// size is the sum of recordBytes of the records, when it is not 0, and limit
	// its maximum. full tells that an entry of the list has no record, because there was no room.
	size, limit int64
	full        bool
	// moved has the results of folderChanged.
	moved map[string]bool
	// under is the folder whose entries need no record, or "". opaque is
	// the opaque folder that hides the host entries under the paths now, or
	// "".
	under, opaque string
}

// entry makes or updates the record of one upper entry. The entries come
// with each folder before the entries under it.
func (r *recorder) entry(e *guestproto.ReviewEntry) error {
	p := e.Path
	if r.under != "" && under(p, r.under) {
		return nil
	}
	if e.RawName || gitName(baseName(p)) || windowsNames && badWindowsName(baseName(p)) || slices.Contains(r.skip, p) {
		r.under = p
		return nil
	}
	if r.opaque != "" && !under(p, r.opaque) {
		r.opaque = ""
	}
	if r.opaque == "" && e.Type == guestproto.ReviewDirectory && e.Opaque {
		r.opaque = p
	}
	old, ok := r.s.Base[p]
	b := old
	if !ok {
		if !r.room(p) {
			return nil
		}
		var err error
		if b, err = r.read(e); err != nil {
			return err
		}
	} else {
		if h := hides(e, b); h != b.Hides {
			if b.Hides = h; h {
				b.After = nanos(r.s.ScannedAt)
			}
		}
		if b.Digest != DigestAbsent && r.opaque == "" {
			// The host has the folder now, because of an apply, and a new
			// start of the sandbox showed its host entries.
			b.Made = false
		}
	}
	if !ok || b != old {
		r.put(p, b)
	}
	if b.made() && e.Type == guestproto.ReviewDirectory {
		r.under = p
	}
	return nil
}

// recordBytes gives an upper bound of the size of the record of p in the state
// file. Each byte of the path takes at most 6 bytes in JSON.
func recordBytes(p string) int64 {
	n := int64(baseRecordBytes)
	for i := range len(p) {
		if c := p[i]; c < 0x20 || c >= 0x7f || strings.IndexByte(`"\<>&`, c) >= 0 {
			n += 6
		} else {
			n++
		}
	}
	return n
}

// room tells if the state has room for the record of p. When it has none, it
// notes the time from which paths have no record (State.Unrecorded).
func (r *recorder) room(p string) bool {
	if r.size == 0 {
		for q := range r.s.Base {
			r.size += recordBytes(q)
		}
	}
	if n := recordBytes(p); r.size+n <= r.limit {
		r.size += n
		return true
	}
	r.full = true
	if r.s.Unrecorded.IsZero() {
		r.s.Unrecorded = r.s.ScannedAt
		r.s.rev++
		r.changed = true
	}
	return false
}

// put stores the record of p.
func (r *recorder) put(p string, b Base) {
	if r.s.Base == nil {
		r.s.Base = map[string]Base{}
	}
	r.s.Base[p] = b
	r.s.rev++
	r.changed = true
}

// hides tells if the upper entry e hides the host entries under its path.
// b is the record of the path.
func hides(e *guestproto.ReviewEntry, b Base) bool {
	if e.Type != guestproto.ReviewDirectory {
		return b.Type == TypeDir
	}
	return e.Opaque
}

// made tells that the host had no folder at the path of the record, so a
// folder of the sandbox at the path hides nothing that the sandbox knew.
func (b Base) made() bool { return b.Digest == DigestAbsent || b.Made }

// read makes the record of the upper entry e from the host entry now.
func (r *recorder) read(e *guestproto.ReviewEntry) (Base, error) {
	after := r.s.ScannedAt
	fi, err := r.h.lstat(e.Path)
	if err != nil {
		if r.h.ctx.Err() != nil {
			return Base{}, r.h.ctx.Err()
		}
		// The daemon cannot see the host entry, so the base is not known.
		return Base{After: nanos(after), Changed: true}, nil
	}
	if a, ok := r.s.Applied[e.Path]; ok {
		// A state file from before the base records: apply knew the host
		// entry that it wrote.
		b := Base{Type: a.Type, Digest: a.Host, After: nanos(after)}
		if a.Host == DigestAbsent {
			b.Type = ""
		}
		if fi != nil {
			b.Mode, b.Size, b.Time = UnixMode(fi.Mode()), fi.Size(), changeTime(fi).UnixNano()
		}
		b.Hides = hides(e, b)
		return b, nil
	}
	b, err := r.hostBase(e.Path, fi)
	if err != nil {
		return Base{}, err
	}
	b.After = nanos(after)
	b.Hides = hides(e, b)
	b.Made = e.Type == guestproto.ReviewDirectory && b.Type != TypeDir
	// The change time of a folder changes with each entry in it, so only
	// its type and its mode count.
	if fi != nil && !fi.IsDir() && (!changeTime(fi).Before(after.Add(-baseSlack)) || r.folderChanged(e.Path, after)) {
		b.Changed = true
	}
	return b, nil
}

// folderChanged tells if a host folder above p changed after the time after.
// With "mv src.new src", the files in src are other files with an old change
// time. The workspace itself does not count: nobody can replace it. A new entry
// in a folder also gives true.
func (r *recorder) folderChanged(p string, after time.Time) bool {
	if !hostChangeTime {
		return false
	}
	q := parentPath(p)
	if q == "" {
		return false
	}
	changed, ok := r.moved[q]
	if !ok {
		fi, err := r.h.lstatIn(q)
		changed = err != nil || fi == nil || !changeTime(fi).Before(after.Add(-baseSlack)) || r.folderChanged(q, after)
		if r.moved == nil {
			r.moved = map[string]bool{}
		}
		r.moved[q] = changed
	}
	return changed
}

// hostBase reads the version of the host entry fi at p. fi is nil when the
// host has no entry.
func (r *recorder) hostBase(p string, fi fs.FileInfo) (Base, error) {
	if fi == nil {
		return Base{Digest: DigestAbsent}, nil
	}
	b := Base{Mode: UnixMode(fi.Mode()), Time: changeTime(fi).UnixNano()}
	switch m := fi.Mode(); {
	case m.IsRegular():
		b.Type, b.Size = TypeFile, fi.Size()
		if fi.Size() > maxBaseHashFile || fi.Size() > r.h.budget {
			return b, nil
		}
		return r.fileBase(p, fi, b)
	case m.IsDir():
		b.Type = TypeDir
		b.Digest = sideDigest(&Side{Type: TypeDir})
	case m&fs.ModeSymlink != 0:
		link, err := r.h.readlink(p)
		if err != nil {
			return Base{}, err
		}
		b.Type = TypeSymlink
		b.Digest = sideDigest(&Side{Type: TypeSymlink, Link: link})
	default:
		b.Type = TypeOther
		b.Digest = sideDigest(&Side{Type: TypeOther})
	}
	return b, nil
}

// fileBase adds the digest of the host file p to the record b, and saves
// the content of a small text file. When the file changes during the read,
// or the daemon cannot read it, the record has no digest.
func (r *recorder) fileBase(p string, fi fs.FileInfo, b Base) (Base, error) {
	sum := ""
	saved := false
	if r.keep.save != nil && fi.Size() <= MaxBaseFileBytes {
		data, ok, err := r.h.readHost(p, MaxBaseFileBytes)
		if err != nil {
			return Base{}, err
		}
		if !ok || int64(len(data)) != fi.Size() {
			return b, nil
		}
		h := sha256.Sum256(data)
		sum = hex.EncodeToString(h[:])
		saved = r.keep.content(sum, data)
	} else {
		var err error
		if sum, err = r.h.hash(p, fi); err != nil && !errors.Is(err, fs.ErrPermission) {
			return Base{}, err
		}
		if sum == "" {
			return b, nil
		}
	}
	now, err := r.h.lstat(p)
	if err != nil {
		return Base{}, err
	}
	if now == nil || now.Size() != fi.Size() || !changeTime(now).Equal(changeTime(fi)) {
		return b, nil
	}
	b.Digest, b.Saved = "sha256:"+sum, saved
	return b, nil
}

// keeper keeps the content of the files of base records, within
// MaxBaseBytes.
type keeper struct {
	s    *State
	save SaveFunc
	// used is the sum of the sizes of the saved files, when known is true.
	used  int64
	known bool
}

// content keeps the content of a text file. It gives false for a binary or
// large file, after the limit of the sandbox, and with no SaveFunc.
func (k *keeper) content(sum string, data []byte) bool {
	if k.save == nil || int64(len(data)) > MaxBaseFileBytes || isBinary(data) {
		return false
	}
	if !k.known {
		k.known = true
		for _, b := range k.s.Base {
			if b.Saved {
				k.used += b.Size
			}
			if b.GuestSaved {
				k.used += b.GuestSize
			}
		}
	}
	if k.used+int64(len(data)) > MaxBaseBytes || !k.save(sum, data) {
		return false
	}
	k.used += int64(len(data))
	return true
}

// isBinary tells if data is the content of a binary file, as Git does.
func isBinary(data []byte) bool {
	return bytes.IndexByte(data[:min(len(data), BinaryProbeBytes)], 0) >= 0
}

// dropGone removes the records of Applied, Discarded and Base whose path has
// no upper entry in ents, the entries of a complete list: the prune of a
// start or the sandbox removed the entry. It keeps the records under an
// upper entry that hides the host entries under it, because the sandbox can
// have removed these paths. With the host files h, it does not keep such a base
// record when the host had no entry at the path and has none now: a build that
// makes its folder again and again would else add records for ever. It tells if
// it removed a record.
func (s *State) dropGone(ents map[string]*guestproto.ReviewEntry, h *hostFS) bool {
	n := len(s.Applied) + len(s.Discarded) + len(s.Base)
	hidden := func(p string) bool {
		if s.Base[p].Digest != DigestAbsent || h == nil {
			return true
		}
		fi, err := h.lstat(p)
		return err != nil || fi != nil
	}
	gone := func(p string) bool {
		if _, ok := ents[p]; ok {
			return false
		}
		for q := parentPath(p); q != ""; q = parentPath(q) {
			if e, ok := ents[q]; ok && (e.Type != guestproto.ReviewDirectory || e.Opaque) {
				return false
			}
		}
		return true
	}
	maps.DeleteFunc(s.Applied, func(p string, _ Record) bool { return gone(p) })
	maps.DeleteFunc(s.Discarded, func(p string, _ Record) bool { return gone(p) })
	maps.DeleteFunc(s.Base, func(p string, _ Base) bool { return gone(p) || ents[p] == nil && !hidden(p) })
	if n == len(s.Applied)+len(s.Discarded)+len(s.Base) {
		return false
	}
	s.rev++
	return true
}

// Contents gives the hex SHA-256 of each saved content that s uses.
func (s *State) Contents() map[string]bool {
	out := map[string]bool{}
	if s == nil {
		return out
	}
	for _, b := range s.Base {
		if sum, ok := strings.CutPrefix(b.Digest, "sha256:"); ok && b.Saved {
			out[sum] = true
		}
		if sum, ok := strings.CutPrefix(b.Guest, "sha256:"); ok && b.GuestSaved {
			out[sum] = true
		}
	}
	return out
}

// CheckBase checks a base record from a state file.
func CheckBase(b Base) error {
	switch b.Type {
	case "", TypeFile, TypeDir, TypeSymlink, TypeOther:
	default:
		return errors.New("the type is not valid")
	}
	if !validDigest(b.Digest) || !validDigest(b.Guest) {
		return errors.New("the digest is not valid")
	}
	if b.Size < 0 || b.GuestSize < 0 {
		return errors.New("the size is negative")
	}
	return nil
}

// nanos gives t in Unix nanoseconds, or zero for the zero time.
func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

// base gives the record of p. With no such record, it gives the record of the
// nearest folder above p that hides the host entries under it, or that the
// sandbox made; own is then false.
func (s *State) base(p string) (b Base, own, ok bool) {
	if s == nil || len(s.Base) == 0 {
		return Base{}, false, false
	}
	if b, ok := s.Base[p]; ok {
		return b, true, true
	}
	for q := parentPath(p); q != ""; q = parentPath(q) {
		if b, ok := s.Base[q]; ok && (b.Hides || b.made()) {
			return b, false, true
		}
	}
	return Base{}, false, false
}

// hostOnly tells that the host entry p under an upper folder that hides it
// is an entry that the sandbox never knew: the sandbox made the folder, and
// the host entry came later. Then its absence in the upper layer is no
// removal.
func (s *State) hostOnly(p string) bool {
	b, own, ok := s.base(p)
	return ok && !own && b.made()
}

// conflict gives the conflict reason of a change of the path p from the base
// records, or "". host is the host entry, or nil. old and new are the sides
// of the change. known is false when s has no record that tells about p.
func (s *State) conflict(p string, host fs.FileInfo, old, new *Side) (reason string, known bool) {
	b, own, ok := s.base(p)
	if !ok {
		return "", false
	}
	changed := conflictHostChanged
	if _, ok := s.Applied[p]; ok {
		changed = conflictAfterApply
	}
	if !own {
		switch {
		case old == nil:
			return "", true
		case b.made():
			return conflictHostNew, true
		case host != nil && !host.IsDir() && !changeTime(host).Before(time.Unix(0, b.After).Add(-baseSlack)):
			return changed, true
		}
		return "", true
	}
	switch {
	case b.Digest == DigestAbsent:
		if old != nil {
			return conflictHostNew, true
		}
		return "", true
	case b.Changed:
		return conflictHostMaybe, true
	case old == nil:
		return conflictHostGone, true
	case b.Type != old.Type, !b.sameContent(host, old):
		return changed, true
	case hostModes && new != nil && old.Type != TypeSymlink && b.Mode != UnixMode(old.Mode) && old.Mode != new.Mode:
		return changed, true
	case b.Guest != "":
		return conflictMerged, true
	}
	return "", true
}

// sameContent tells if the host side old is still the version of the record.
// Both have the same type.
func (b Base) sameContent(host fs.FileInfo, old *Side) bool {
	if d := sideDigest(old); b.Digest != "" && d != "" {
		return b.Digest == d
	}
	// Nobody hashed one of the versions.
	return host != nil && b.Size == host.Size() && b.Time == changeTime(host).UnixNano()
}

// converge gives the record of a path whose upper entry is the same as the
// host entry now: the version that both have is the new base. old is the host
// side, or nil for a removed entry. It gives false when the record does not
// change.
func (b Base) converge(host fs.FileInfo, old *Side, at time.Time) (Base, bool) {
	n := Base{Digest: sideDigest(old), After: nanos(at), Hides: b.Hides}
	if old != nil {
		if !b.Changed && b.Guest == "" && b.Type == old.Type && b.Mode == UnixMode(old.Mode) && b.sameContent(host, old) {
			return b, false
		}
		n.Type, n.Mode, n.Size = old.Type, UnixMode(old.Mode), old.Size
		n.Made = b.made() && old.Type == TypeDir
	} else if b.Digest == DigestAbsent {
		return b, false
	}
	n.Saved = b.Saved && n.Digest == b.Digest
	return n, true
}

// converged is a record that Observe replaces: Compare found that the host
// and the sandbox have the same entry now.
type converged struct{ old, new Base }

// comparePaths compares two relative paths in the order of pathKey: each
// folder comes before the entries under it.
func comparePaths(a, b string) int {
	for i := range min(len(a), len(b)) {
		if a[i] == b[i] {
			continue
		}
		switch {
		case a[i] == '/':
			return -1
		case b[i] == '/':
			return 1
		}
		return cmp.Compare(a[i], b[i])
	}
	return cmp.Compare(len(a), len(b))
}
