package review

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The merge of a conflict.
//
// With ApplyRequest.Merge, Apply merges a text file that the host and the
// sandbox changed. The merge starts from the content of the base record
// (Base), which ApplyOptions.Load gives. The host then has the changes of
// both, but the sandbox file has only its own changes: Base.Guest keeps the
// digest of that sandbox file. While the sandbox does not write the file
// again, there is no change. When it does, the change is in conflict, and
// the next merge starts from the sandbox file of the last merge.

// LoadFunc gives the content of the hex SHA-256 sum that a SaveFunc kept. It
// gives false when there is no such content.
type LoadFunc func(sum string) ([]byte, bool)

// maxMergeTotal is the largest number of bytes that the merges of one Apply
// call hold in memory.
const maxMergeTotal int64 = 256 << 20

// The reasons of a conflict with no merge, and of a merged item.
const (
	noMerge          = "; no merge: "
	noMergeFile      = "a merge needs a file on the host and in the sandbox"
	noMergeBinary    = "the file is not a text file"
	noMergeLarge     = "the file is too large for a merge"
	noMergeTotal     = "the files to merge have too much data; name fewer paths"
	noMergeRead      = "the daemon cannot read the host file"
	noMergeHash      = "the sandbox did not give the SHA-256 of the file"
	noMergeBase      = "Sandpit does not have the version that the sandbox started from"
	noMergeLines     = "the host and the sandbox changed the same lines (%s)"
	reasonMerged     = "the host version has the changes of the host and of the sandbox"
	reasonMergedSame = "the host version has the changes of the sandbox already"
	reasonMarkers    = "the file has %s with conflict markers; correct the file on the host"
)

// merged is the result of the merge of one item.
type merged struct {
	// data is the merged content, and mode its permission bits.
	data []byte
	mode fs.FileMode
	// conflicts is the number of conflicts with markers in data.
	conflicts int
	// same tells that data and mode are those of the host file, so Apply
	// writes nothing.
	same bool
	// guest is the content of the sandbox file, when it can be the start of
	// the next merge.
	guest []byte
}

// merge merges the files of the items that are in conflict with the host. An
// item with a merge is planned again, with ActionMerge. The other items stay
// in conflict, and tell why.
func (a *applier) merge() error {
	var files []*item
	var size int64
	for _, it := range a.items {
		if it.status != StatusConflict || it.hard {
			continue
		}
		if why := mergeable(it.c); why != "" {
			it.reason += noMerge + why
			continue
		}
		// The result has at most the lines of both files. For the check,
		// phase 2 needs the host entry from before the read.
		n := it.c.Old.Size + 2*it.c.New.Size
		if size+n > maxMergeTotal {
			it.reason += noMerge + noMergeTotal
			continue
		}
		size += n
		fi, err := a.h.lstat(it.path)
		if err != nil {
			return err
		}
		it.host = fi
		files = append(files, it)
	}
	if len(files) == 0 {
		return nil
	}
	_, err := a.eachFile(files, MaxMergeBytes, func(it *item, data io.Reader) error {
		var guest bytes.Buffer
		if _, err := guest.ReadFrom(data); err != nil {
			if errors.Is(err, ErrChanged) {
				a.changed(it, conflictGuestDuring)
				return errItemChanged
			}
			return fmt.Errorf("%s: %w", quote(it.path), err)
		}
		return a.mergeItem(it, guest.Bytes())
	})
	return err
}

// mergeable tells why the change c has no merge, or gives "".
func mergeable(c *Change) string {
	switch {
	case c == nil || c.Old == nil || c.New == nil || c.Old.Type != TypeFile || c.New.Type != TypeFile:
		return noMergeFile
	case c.Old.Size > MaxMergeBytes || c.New.Size > MaxMergeBytes:
		return noMergeLarge
	case c.NewDigest == "":
		return noMergeHash
	case c.OldDigest == "":
		return noMergeRead
	}
	return ""
}

// mergeItem merges the file of one item. guest is the content of the sandbox
// file.
func (a *applier) mergeItem(it *item, guest []byte) error {
	host, ok, err := a.h.readHost(it.path, MaxMergeBytes)
	if err != nil {
		return err
	}
	if !ok || it.host == nil || "sha256:"+hexSum(host) != it.c.OldDigest {
		a.changed(it, conflictDuring)
		return nil
	}
	if isBinary(host) || isBinary(guest) {
		it.reason += noMerge + noMergeBinary
		return nil
	}
	if lineCount(host) > maxMergeLines || lineCount(guest) > maxMergeLines {
		it.reason += noMerge + noMergeLarge
		return nil
	}
	base, mode, known := a.mergeBase(it.c)
	data, conflicts := mergeText(base, host, guest, known, a.req.ConflictMarkers)
	if conflicts > 0 && !a.req.ConflictMarkers {
		if known {
			it.reason += noMerge + fmt.Sprintf(noMergeLines, countText(conflicts, "conflict"))
		} else {
			it.reason += noMerge + noMergeBase
		}
		return nil
	}
	m := &merged{data: data, mode: it.c.Old.Mode.Perm(), conflicts: conflicts}
	if hostModes && known {
		m.mode = mergeMode(mode, m.mode, it.c.New.Mode.Perm())
	}
	m.same = bytes.Equal(data, host) && m.mode == it.c.Old.Mode.Perm()
	if int64(len(guest)) <= MaxBaseFileBytes {
		m.guest = guest
	}
	it.merged, it.action, it.status = m, ActionMerge, StatusPlanned
	switch {
	case conflicts > 0:
		it.reason = fmt.Sprintf(reasonMarkers, countText(conflicts, "conflict"))
	case m.same:
		it.reason = reasonMergedSame
	default:
		it.reason = reasonMerged
	}
	return nil
}

// mergeBase gives the version that the merge of c starts from, and its
// permission bits. known is false when nobody knows that version.
func (a *applier) mergeBase(c *Change) (data []byte, mode fs.FileMode, known bool) {
	b, own, ok := a.st.base(c.Path)
	if !ok || !own || b.Changed || a.load == nil {
		return nil, 0, false
	}
	digest, bits, saved := b.Digest, b.Mode, b.Saved
	if b.Guest != "" {
		digest, bits, saved = b.Guest, b.GuestMode, b.GuestSaved
	}
	sum, isFile := strings.CutPrefix(digest, "sha256:")
	if !saved || !isFile {
		return nil, 0, false
	}
	data, ok = a.load(sum)
	if !ok || hexSum(data) != sum {
		return nil, 0, false
	}
	return data, fs.FileMode(bits) & fs.ModePerm, true
}

// mergeMode merges the permission bits: each bit that one side changed from
// the base has the value of that side.
func mergeMode(base, host, guest fs.FileMode) fs.FileMode {
	return base&host&guest | ^base&(host|guest)
}

// writeMerged writes the merged file of the item (step 4).
func (a *applier) writeMerged(it *item) error {
	if it.merged.same {
		_, _, fi, ok, err := a.lstatParent(it)
		if err != nil || !ok {
			return err
		}
		if fi == nil || !sameHost(it, fi, false) {
			a.changed(it, conflictDuring)
			return nil
		}
		it.sum = hexSum(it.merged.data)
		a.done(it)
		return nil
	}
	return a.writeFile(it, bytes.NewReader(it.merged.data))
}

// recordMerge changes the base record b of a merged item, whose host file has
// the changes of both sides.
func (a *applier) recordMerge(it *item, b *Base) {
	m := it.merged
	b.Mode, b.Size = UnixMode(m.mode), int64(len(m.data))
	if b.Digest == it.c.NewDigest && (!hostModes || m.mode == it.c.New.Mode.Perm()) {
		// The host changes were in the sandbox file already.
		return
	}
	b.Guest, b.GuestMode, b.GuestSize = it.c.NewDigest, UnixMode(it.c.New.Mode), it.c.New.Size
	b.GuestSaved = m.guest != nil && a.keep != nil && a.keep.content(strings.TrimPrefix(b.Guest, "sha256:"), m.guest)
}

// taken tells that the sandbox file with the side new is the file of the last
// merge, and that the host has the result of that merge. The sandbox then has
// no change that the host does not have.
func (b Base) taken(old, new *Side) bool {
	return b.Guest != "" && new != nil && old.Type == TypeFile && new.Type == TypeFile &&
		b.Guest == sideDigest(new) && b.Digest == sideDigest(old) &&
		(!hostModes || b.GuestMode == UnixMode(new.Mode) && b.Mode == UnixMode(old.Mode))
}

// eachFile gets the sandbox files of the items, in batches of at most
// guestproto.MaxReviewGetPaths files, and calls fn with the content of each
// file. When the sandbox changed a file, the item is in conflict, and
// eachFile gets the remaining files again. fn gives errItemChanged for such an
// item. With an error, eachFile gives the item of the error.
func (a *applier) eachFile(files []*item, max int64, fn func(*item, io.Reader) error) (*item, error) {
	if len(files) > 0 && a.f == nil {
		return files[0], errors.New("the apply needs the content of sandbox files, but there is no fetcher")
	}
	for len(files) > 0 {
		batch := files[:min(len(files), guestproto.MaxReviewGetPaths)]
		want := make([]guestproto.ReviewEntry, len(batch))
		paths := make([]string, len(batch))
		for i, it := range batch {
			want[i] = *it.c.entry
			paths[i] = it.path
		}
		if err := a.ctx.Err(); err != nil {
			return batch[0], err
		}
		rc, err := a.f.Fetch(a.ctx, paths)
		if err != nil {
			return batch[0], cleanErr("get the files of the sandbox", err)
		}
		pos := 0
		err = readGuestTar(a.ctx, rc, want, max, func(_ *guestproto.ReviewEntry, data io.Reader) error {
			it := batch[pos]
			pos++
			return fn(it, data)
		})
		rc.Close()
		switch {
		case err == nil:
			files = files[len(batch):]
		case errors.Is(err, errItemChanged):
			files = files[pos:]
		case errors.Is(err, ErrChanged) && pos < len(batch):
			// The tar header of the next file is not the header of the
			// list.
			a.changed(batch[pos], conflictGuestDuring)
			files = files[pos+1:]
		default:
			at := batch[min(pos, len(batch)-1)]
			if pos > 0 && batch[pos-1].status == StatusPlanned {
				at = batch[pos-1]
			}
			return at, err
		}
	}
	return nil, nil
}

// hexSum gives the hex SHA-256 of data.
func hexSum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// lineCount gives the number of lines of data.
func lineCount(data []byte) int {
	return bytes.Count(data, []byte("\n")) + 1
}

// countText gives a count with its noun, for example "2 conflicts".
func countText(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
