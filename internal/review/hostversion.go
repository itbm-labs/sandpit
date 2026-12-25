package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Host versions for a running sandbox.
//
// The upper entry of an applied file stays until the next start, and it
// hides the host file. HostVersions finds the applied files that the host
// changed after the apply, or that a merge changed. The sandbox manager
// sends them to the guest agent (guestproto.OpReviewSync), and TakeHost
// records each one that the sandbox took. The host and the sandbox then have
// the same file again, and it is the base of the next change.
//
// Only files count. A folder and a symbolic link of an apply show the host
// version after the next start.

// HostVersion is the host version of an applied file.
type HostVersion struct {
	// Item and Data are the item for the guest agent and the content of the
	// file.
	Item guestproto.ReviewSync
	Data []byte
	// Key names the host version and the sandbox entry that it replaces
	// (see HostVersionsOptions.Seen).
	Key HostKey

	base Base
}

// HostKey names a pair of a host version and an applied entry of the sandbox.
type HostKey struct {
	// hostTime, hostSize and hostMode are the change time, the size and the
	// mode of the host file. They are zero when the host has no entry.
	hostTime, hostSize int64
	hostMode           fs.FileMode
	// guest is the digest of the applied entry. guestSize and guestSince are
	// the size and the time of the upper entry now.
	guest                 string
	guestSize, guestSince int64
}

// HostVersionsOptions are the options of State.HostVersions.
type HostVersionsOptions struct {
	// Root is the host workspace. HostVersions needs it.
	Root *os.Root
	// Seen tells that the caller needs no answer for the path p with the key
	// k: the sandbox has this version, or it did not take it. Nil means no.
	Seen func(p string, k HostKey) bool
	// Same gets each path whose host version the sandbox has, or that has no
	// version that the guest agent can write. Nil means that nobody wants it.
	Same func(p string, k HostKey)
	// MaxFiles and MaxBytes limit the result. MaxBytes must be
	// guestproto.MaxReviewSyncBytes or more.
	MaxFiles int
	MaxBytes int64
}

// HostVersions gives the host version of each applied file that is not the
// version of the sandbox, sorted by path. entries is a complete list of the
// upper layer; it needs no SHA-256. more tells that a limit left out files.
//
// The entries come from the guest. HostVersions uses only the paths of
// State.Applied, and it follows no symbolic link on the host.
func (s *State) HostVersions(ctx context.Context, entries []guestproto.ReviewEntry, o HostVersionsOptions) (list []HostVersion, more bool, err error) {
	if s == nil || len(s.Applied) == 0 {
		return nil, false, nil
	}
	if o.Root == nil {
		return nil, false, errors.New("the host versions need the host workspace")
	}
	ents := make(map[string]*guestproto.ReviewEntry, len(s.Applied))
	for i := range entries {
		if _, ok := s.Applied[entries[i].Path]; ok {
			ents[entries[i].Path] = &entries[i]
		}
	}
	h := newHostFS(ctx, o.Root)
	size, removed := int64(0), false
	for _, p := range slices.Sorted(maps.Keys(ents)) {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		rec := s.Applied[p]
		if _, ok := s.Discarded[p]; ok || !rec.syncable(ents[p]) {
			continue
		}
		// An error of one path must not stop the others. A later look can find
		// its version.
		v, fi, err := h.hostVersion(p, rec, ents[p])
		if err != nil {
			continue
		}
		if o.Seen != nil && o.Seen(p, v.Key) {
			continue
		}
		if len(list) >= o.MaxFiles || fi != nil && fi.Mode().IsRegular() && fi.Size() <= guestproto.MaxReviewSyncBytes && size+fi.Size() > o.MaxBytes {
			more = true
			break
		}
		ok, known, err := h.fillVersion(&v, rec, s.Base[p], ents[p], fi)
		switch {
		case err != nil:
		case ok:
			size += int64(len(v.Data))
			removed = removed || v.Item.Remove
			list = append(list, v)
		case known && o.Same != nil:
			o.Same(p, v.Key)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if removed {
		// A workspace with no entry can be the mount point of a volume that
		// is not there now.
		names, _, err := h.readDir("")
		if err != nil {
			return nil, false, err
		}
		if len(names) == 0 {
			list = slices.DeleteFunc(list, func(v HostVersion) bool { return v.Item.Remove })
		}
	}
	return list, more, nil
}

// syncable tells if the guest agent can replace the upper entry e of the
// record: a file or a removed entry that apply copied. An undone change stays
// in the sandbox: the older host version must not replace it.
func (r Record) syncable(e *guestproto.ReviewEntry) bool {
	if r.Undone || r.Type != e.Type || r.RawName || e.RawName || e.Redirect {
		return false
	}
	switch r.Type {
	case guestproto.ReviewWhiteout:
		return true
	case guestproto.ReviewFile:
		return strings.HasPrefix(r.Guest, "sha256:")
	}
	return false
}

// hostVersion starts the HostVersion of p. fi is the host entry, or nil.
func (h *hostFS) hostVersion(p string, rec Record, e *guestproto.ReviewEntry) (HostVersion, fs.FileInfo, error) {
	v := HostVersion{Item: guestproto.ReviewSync{Path: p}, Key: HostKey{guest: rec.Guest, guestSize: e.Size, guestSince: e.Since}}
	if rec.Type == guestproto.ReviewFile {
		v.Item.Have = strings.TrimPrefix(rec.Guest, "sha256:")
	}
	fi, err := h.lstat(p)
	if err != nil {
		return v, nil, err
	}
	if fi != nil {
		v.Key.hostTime, v.Key.hostSize, v.Key.hostMode = changeTime(fi).UnixNano(), fi.Size(), fi.Mode()
	}
	return v, fi, nil
}

// fillVersion reads the host file of v. ok tells that the sandbox needs v.
// known tells that it does not need v, and that this does not change while
// the key of v is the same.
func (h *hostFS) fillVersion(v *HostVersion, rec Record, b Base, e *guestproto.ReviewEntry, fi fs.FileInfo) (ok, known bool, err error) {
	p := v.Item.Path
	if fi == nil {
		if rec.Type != guestproto.ReviewFile {
			return false, true, nil
		}
		// The next start shows the removal of a complete folder.
		dir, err := h.isDir(parentPath(p))
		if err != nil || !dir {
			return false, false, err
		}
		v.Item.Remove = true
		v.base = Base{Digest: DigestAbsent}
		return true, false, nil
	}
	if !fi.Mode().IsRegular() || fi.Size() > guestproto.MaxReviewSyncBytes {
		return false, true, nil
	}
	data, ok, err := h.readHost(p, guestproto.MaxReviewSyncBytes)
	if err != nil || !ok {
		return false, false, err
	}
	now, err := h.lstatIn(p)
	if err != nil {
		return false, false, err
	}
	if now == nil || !os.SameFile(now, fi) || now.Size() != int64(len(data)) || !changeTime(now).Equal(changeTime(fi)) {
		// A program writes the file now. The next look finds the new version.
		return false, false, nil
	}
	sum := sha256.Sum256(data)
	v.Item.SHA256, v.Item.Size, v.Item.Time = hex.EncodeToString(sum[:]), int64(len(data)), fi.ModTime().UnixNano()
	mode := UnixMode(fi.Mode())
	if hostModes {
		v.Item.Mode = mode & 0o777
	}
	v.Data = data
	v.base = Base{Type: TypeFile, Digest: "sha256:" + v.Item.SHA256, Mode: mode, Size: v.Item.Size, Time: v.Key.hostTime}
	if v.base.Digest == rec.Guest && (!hostModes || mode&0o777 == e.Mode&0o777 || mode == b.Mode) {
		return false, true, nil
	}
	return true, false, nil
}

// TakeHost records that the sandbox has the host version v at the time at.
func (s *State) TakeHost(v HostVersion, at time.Time, save SaveFunc) {
	p := v.Item.Path
	rec := s.Applied[p]
	rec.Type, rec.Guest, rec.Host, rec.Link = guestproto.ReviewFile, v.base.Digest, v.base.Digest, ""
	if v.Item.Remove {
		rec.Type = guestproto.ReviewWhiteout
	}
	b := v.base
	// The sandbox has this version now, so the time of the host change must
	// not give NoteHostEdited.
	b.After, b.Time = nanos(at), 0
	if b.Type == TypeFile {
		k := keeper{s: s, save: save}
		b.Saved = k.content(v.Item.SHA256, v.Data)
	}
	if s.Applied == nil {
		s.Applied = map[string]Record{}
	}
	if s.Base == nil {
		s.Base = map[string]Base{}
	}
	s.Applied[p], s.Base[p] = rec, b
	s.rev++
}
