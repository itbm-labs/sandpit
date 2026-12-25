// Package review compares the changes of a sandbox in review mode with the
// host workspace, and writes them as a patch.
//
// In review mode, the host workspace is the lower layer of an overlay, and
// the writes of the sandbox go to the upper layer. The guest agent lists the
// entries of the upper layer (guestproto.OpReviewList), and sends their
// content as a tar stream (guestproto.OpReviewGet). This package runs in the
// daemon, on each host system:
//
//   - Compare compares the entries of the upper layer with the host
//     workspace. It gives a Diff: one Change for each path that is not the
//     same in the sandbox and on the host.
//   - WritePatch writes a Diff as a patch in the format of "git diff".
//   - Stat counts the added and deleted lines of each change.
//   - State keeps what apply and discard did. Its PruneList tells the
//     backend which upper entries to remove at the next start.
//
// # Changes
//
// A change is an upper entry that is not the same as the host entry now. An
// upper entry that is the same (for example a copy of a file with no
// change) is not a change; Diff.Hidden counts these entries. A whiteout of a
// host file removes the file. A whiteout of a host folder removes the folder
// and each entry under it. An opaque folder removes each host entry under it
// that the upper layer does not have.
//
// # Conflicts
//
// A change is in conflict with the host when the host entry is not the
// version that the sandbox started from. State.Base holds that version for
// each path: the daemon scans the upper layer while the sandbox runs, and
// State.Record reads the host entry when a path first appears. After an apply,
// the base is the entry that apply wrote. When the host changed a path
// between two scans, nobody knows if the sandbox wrote the path before or
// after the change, so the change is in conflict.
//
// With no record, the change time of the host entry (the modification time on
// Windows) must not be later than ReviewEntry.Since plus a skew of 2 seconds.
// Since comes from the guest, and it is the birth time of the last file at the
// path, so this rule can miss a conflict. Only a caller that keeps no base
// records gets it. The patch always shows the real host content.
//
// # Git data and ignored paths
//
// Two kinds of changes are not in Diff.Changes, and Compare only counts them:
//
//   - The changes in a .git folder (Diff.Git). They are private to the
//     sandbox, because apply never copies them. CountCommits counts the
//     commits of the sandbox.
//   - The changes of the paths that .gitignore ignores (Diff.Ignored), for
//     example the packages of a package manager. The rules are those of Git:
//     a path that the host repository tracks is not ignored. The .gitignore
//     files of the sandbox count when the sandbox changed them.
//
// CompareOptions.Git and CompareOptions.Ignored put them in Diff.Changes. So
// does a path of CompareOptions.Paths that is in a .git folder or that is
// ignored. Apply copies only the changes in Diff.Changes.
//
// # Refused changes
//
// Apply never copies a refused change to the host. Compare refuses:
//
//   - a symbolic link with an absolute target, with a target that leaves the
//     workspace, or with a target that goes through a symbolic link that
//     points out of the workspace;
//   - an entry that is not a file, a folder or a symbolic link;
//   - an entry with an overlay redirect or metacopy attribute, and each
//     change under a folder with a redirect;
//   - an entry with a name that is not valid UTF-8 or has a backslash
//     (guestproto.ReviewEntry.RawName);
//   - on a Windows host, an entry with a name that Windows does not allow,
//     for example a name with ":" or "?", or the name "NUL";
//   - each path with a ".git" name, in any case, also "git~1" and names
//     that Windows reads as ".git". Thus apply never writes Git metadata,
//     hooks or configuration.
//
// # Applied and discarded changes
//
// State records the upper entries that apply copied to the host
// (State.Applied), and the upper entries that the user discarded
// (State.Discarded). Compare hides a discarded change while its upper entry
// is still the same. The removal of a host entry under a whiteout folder or
// under an opaque folder comes from the upper entry of that folder, so a
// record of the folder covers all these removals. At the next start, the
// backend removes the recorded upper entries (State.PruneList).
//
// # Untrusted data
//
// The entries, the tar stream, the paths and the link targets come from
// the guest. Compare checks each entry with guestproto.CheckReviewEntry, and
// a bad entry fails the whole diff. readGuestTar checks the order, the
// names, the types, the sizes and the SHA-256 of the tar stream against the
// list. All host access goes through an os.Root of the workspace, and never
// follows a symbolic link in a parent folder. The errors of this package
// quote paths in an escaped form, and never hold file content or link
// targets.
package review

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Kind is the kind of a change.
type Kind string

// The kinds of a change.
const (
	// KindAdded is a new entry: the host has no entry at the path.
	KindAdded Kind = "added"
	// KindModified is a change of the content or of the mode of an entry
	// of the same type.
	KindModified Kind = "modified"
	// KindDeleted is an entry that the sandbox removed.
	KindDeleted Kind = "deleted"
	// KindTypeChanged is an entry of another type, for example a file that
	// became a folder or a symbolic link.
	KindTypeChanged Kind = "type_changed"
)

// The types of a Side. The values are the same as the entry types of
// guestproto.ReviewEntry.
const (
	// TypeFile is a regular file.
	TypeFile = guestproto.ReviewFile
	// TypeDir is a folder.
	TypeDir = guestproto.ReviewDirectory
	// TypeSymlink is a symbolic link.
	TypeSymlink = guestproto.ReviewSymlink
	// TypeOther is a FIFO, a socket or a device.
	TypeOther = guestproto.ReviewOther
)

// The notes of a change: things to check before you apply it.
const (
	// NoteMode tells that the permission bits changed.
	NoteMode = "mode"
	// NoteExecutable tells that the change adds an execute bit to a file.
	NoteExecutable = "executable"
	// NoteSetuidDropped tells that the sandbox file has a set-user-ID or a
	// set-group-ID bit. Apply removes these bits.
	NoteSetuidDropped = "setuid-dropped"
	// NoteHostCode tells that host tools can run the file, for example
	// "Makefile", ".envrc" or a file in ".vscode".
	NoteHostCode = "host-code"
	// NoteHostEdited tells that the host changed the file while the sandbox
	// ran, before the sandbox wrote it. The sandbox can have read the file
	// before that change, and the change is then not in the sandbox file.
	NoteHostEdited = "host-edited"
	// NoteLarge tells that the sandbox file is larger than
	// DefaultMaxFileBytes. The patch shows it as a binary file.
	NoteLarge = "large"
)

// Limits and defaults.
const (
	// DefaultMaxFileBytes is the largest size of a file that the patch
	// shows as text. A larger file is binary.
	DefaultMaxFileBytes int64 = 8 << 20
	// DefaultMaxPatchBytes is the largest size of a patch.
	DefaultMaxPatchBytes int64 = 256 << 20
	// DefaultMaxBinaryBytes is the largest size of a file of which a patch
	// with binary content has the content.
	DefaultMaxBinaryBytes int64 = 64 << 20
	// DefaultMaxBinaryPatchBytes is the largest size of a patch with
	// binary content.
	DefaultMaxBinaryPatchBytes int64 = 1 << 30
	// BinaryProbeBytes is the number of bytes at the start of a file in
	// which a NUL byte makes the file binary.
	BinaryProbeBytes = 8000
	// DefaultContext is the number of context lines of a patch that the
	// API uses when the client gives none.
	DefaultContext = 3
	// MaxContext is the largest number of context lines.
	MaxContext = 100
	// DefaultSkew is the default time skew of the conflict check.
	DefaultSkew = 2 * time.Second
	// MaxHostHashBytes is the largest number of bytes of host files that
	// one Compare call hashes. A host file after this limit gets no
	// SHA-256.
	MaxHostHashBytes int64 = 16 << 30
)

// DigestAbsent is the digest of a side that does not exist.
const DigestAbsent = "absent"

// Side is one side of a change: the host entry (Change.Old) or the sandbox
// entry (Change.New). The sandbox side comes from the guest, so it is
// untrusted.
type Side struct {
	// Type is TypeFile, TypeDir, TypeSymlink or TypeOther.
	Type string
	// Mode holds the permission bits, and fs.ModeSetuid, fs.ModeSetgid and
	// fs.ModeSticky. It is zero for a symbolic link. UnixMode converts it
	// to the Unix form (07777).
	Mode fs.FileMode
	// Size is the size of a file in bytes.
	Size int64
	// Link is the target of a symbolic link.
	Link string
	// SHA256 is the hex SHA-256 of the content of a file. It is empty when
	// nobody hashed the file, for example after the hash limit.
	SHA256 string
}

// Change is one change of a sandbox in review mode. Path and New come from
// the guest, so they are untrusted.
type Change struct {
	// Path is relative to the workspace, with "/" between the names.
	Path string
	// Kind is the kind of the change.
	Kind Kind
	// Old is the host entry. It is nil when the host has no entry at the
	// path.
	Old *Side
	// New is the sandbox entry. It is nil when the sandbox removed the
	// entry.
	New *Side
	// Binary tells that the patch shows no line diff for the file, because
	// it is binary or too large. Compare sets it for a large file. Stat
	// also reads the content.
	Binary bool
	// LinesAdded and LinesDeleted are the number of added and deleted
	// lines. Only Stat sets them.
	LinesAdded, LinesDeleted int
	// Conflict tells why the change is in conflict with the host. It is
	// empty when there is no conflict.
	Conflict string
	// Refused tells why apply never copies the change. It is empty when
	// the change can be applied.
	Refused string
	// Notes holds the notes of the change (NoteMode and the others), in a
	// fixed order.
	Notes []string
	// OldDigest and NewDigest identify the host and the sandbox entry. The
	// form is "sha256:<hex>" for a file (the SHA-256 of the content) and
	// for a symbolic link (the SHA-256 of the target), "dir" for a folder,
	// "other" for another entry and DigestAbsent for no entry. A digest is
	// empty when nobody hashed the file.
	OldDigest, NewDigest string

	// entry is the upper entry at Path, or nil when the change comes from
	// an entry of a parent folder (a whiteout, an opaque folder or a type
	// change).
	entry *guestproto.ReviewEntry
	// src is the path of the upper entry that makes the change: Path, or
	// the parent folder of a removed host entry.
	src string
	// extra tells that the change is in a .git folder or ignored, so
	// State.Pending does not count it.
	extra bool
}

// IsFolder tells if the change is only a folder: the host and the sandbox
// have a folder or nothing at the path. A folder that replaced a file is
// not only a folder.
func (c *Change) IsFolder() bool {
	return (c.Old != nil || c.New != nil) && (c.Old == nil || c.Old.Type == TypeDir) && (c.New == nil || c.New.Type == TypeDir)
}

// Diff is the result of Compare.
type Diff struct {
	// Changes holds the changes, sorted by path, with each folder before
	// the entries under it.
	Changes []Change
	// Truncated tells that the list of changes is not complete: the guest
	// list stopped at guestproto.MaxReviewEntries, or Compare stopped the
	// walk of a removed host folder.
	Truncated bool
	// Hidden is the number of upper entries that are the same as the host
	// entry, and so are not changes.
	Hidden int
	// Discarded is the number of changes that State.Discarded hides.
	Discarded int
	// Git tells what the .git folders of the sandbox have. Changes counts
	// only the changes that are not in Changes of the Diff.
	Git GitChanges
	// Ignored counts the changes of the paths that .gitignore ignores and
	// that are not in Changes.
	Ignored IgnoredChanges
	// Clone is set for a sandbox in clone mode (ParseGitDiff), and nil for a
	// sandbox in review mode. Git and Ignored are then not used.
	Clone *CloneRange
	// Warnings holds messages for the user. They quote paths in an
	// escaped form.
	Warnings []string

	// entries holds all upper entries by path, also the entries that the
	// path filter skipped.
	entries map[string]*guestproto.ReviewEntry
	// converged holds the base records that Observe replaces.
	converged map[string]converged
	// filtered tells that CompareOptions.Paths was not empty.
	filtered bool
	// partial tells that Git or Ignored counts a change that is not in
	// Changes.
	partial bool
	// pending is the number of changes that are not in a .git folder and that
	// .gitignore does not ignore.
	pending int
	// listTruncated is CompareOptions.Truncated.
	listTruncated bool
}

// IgnoredChanges counts the changes of ignored paths.
type IgnoredChanges struct {
	// Changes is the number of changes.
	Changes int `json:"changes"`
	// Paths holds the top ignored paths with the most changes, for example
	// "node_modules". They come from the guest, so they are untrusted.
	// MorePaths is the number of the other ones.
	Paths     []IgnoredPath `json:"paths,omitempty"`
	MorePaths int           `json:"more_paths,omitempty"`
}

// IgnoredPath is an ignored folder or file with the number of the changes in
// it.
type IgnoredPath struct {
	Path    string `json:"path"`
	Changes int    `json:"changes"`
}

// Totals counts the changes of a Diff.
type Totals struct {
	Files, Added, Modified, Deleted, TypeChanged int
	Conflicts, Refused                           int
	LinesAdded, LinesDeleted                     int
}

// Totals counts the changes of d.
func (d *Diff) Totals() Totals {
	var t Totals
	if d == nil {
		return t
	}
	for _, c := range d.Changes {
		t.Files++
		switch c.Kind {
		case KindAdded:
			t.Added++
		case KindModified:
			t.Modified++
		case KindDeleted:
			t.Deleted++
		case KindTypeChanged:
			t.TypeChanged++
		}
		if c.Conflict != "" {
			t.Conflicts++
		}
		if c.Refused != "" {
			t.Refused++
		}
		t.LinesAdded += c.LinesAdded
		t.LinesDeleted += c.LinesDeleted
	}
	return t
}

// Fetcher gets the content of upper entries. The sandbox manager sends
// guestproto.OpReviewGet to the guest agent, or reads the upper layer of a
// stopped sandbox.
type Fetcher interface {
	// Fetch gives the tar stream of guestproto.OpReviewGet for paths: one
	// entry for each path, in the order of paths. It gets at most
	// guestproto.MaxReviewGetPaths paths. The caller closes the stream.
	Fetch(ctx context.Context, paths []string) (io.ReadCloser, error)
}

// FetchFunc is a function that is a Fetcher.
type FetchFunc func(ctx context.Context, paths []string) (io.ReadCloser, error)

// Fetch calls f.
func (f FetchFunc) Fetch(ctx context.Context, paths []string) (io.ReadCloser, error) {
	return f(ctx, paths)
}

// ErrPatchLimit is the error of WritePatch when the patch would be larger
// than PatchOptions.MaxBytes.
var ErrPatchLimit = errors.New("the patch is larger than the limit")

// ErrChanged is the error when the content from the guest is not the
// content of the list.
var ErrChanged = errors.New("the sandbox changed the file during the diff")

// ModeFromUnix converts Unix permission bits (07777) to an fs.FileMode with
// fs.ModeSetuid, fs.ModeSetgid and fs.ModeSticky.
func ModeFromUnix(perm uint32) fs.FileMode {
	m := fs.FileMode(perm & 0o777)
	if perm&0o4000 != 0 {
		m |= fs.ModeSetuid
	}
	if perm&0o2000 != 0 {
		m |= fs.ModeSetgid
	}
	if perm&0o1000 != 0 {
		m |= fs.ModeSticky
	}
	return m
}

// UnixMode converts the permission bits and the setuid, setgid and sticky
// bits of m to the Unix form (07777). It ignores the type bits.
func UnixMode(m fs.FileMode) uint32 {
	perm := uint32(m.Perm())
	if m&fs.ModeSetuid != 0 {
		perm |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		perm |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		perm |= 0o1000
	}
	return perm
}

// modeBits keeps the bits of m that a Side holds.
func modeBits(m fs.FileMode) fs.FileMode {
	return m & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky)
}

// sideDigest gives the digest of a side (see Change.OldDigest).
func sideDigest(s *Side) string {
	if s == nil {
		return DigestAbsent
	}
	switch s.Type {
	case TypeFile:
		if s.SHA256 == "" {
			return ""
		}
		return "sha256:" + s.SHA256
	case TypeSymlink:
		sum := sha256.Sum256([]byte(s.Link))
		return "sha256:" + hex.EncodeToString(sum[:])
	case TypeDir:
		return "dir"
	}
	return "other"
}

// entrySide gives the sandbox side of an upper entry. A whiteout has no
// side.
func entrySide(e *guestproto.ReviewEntry) *Side {
	if e == nil || e.Type == guestproto.ReviewWhiteout {
		return nil
	}
	s := &Side{Type: e.Type, Mode: ModeFromUnix(e.Mode)}
	switch e.Type {
	case TypeFile:
		s.Size = e.Size
		s.SHA256 = e.SHA256
	case TypeSymlink:
		s.Mode = 0
		s.Link = e.Link
	}
	return s
}

// entryDigest gives the digest of an upper entry. A whiteout gives
// DigestAbsent.
func entryDigest(e *guestproto.ReviewEntry) string {
	return sideDigest(entrySide(e))
}

// maxQuoted is the largest number of path bytes that quote shows.
const maxQuoted = 256

// quote quotes a path from the guest for an error or a warning. The result
// is printable ASCII in double quotes: it escapes all other bytes. It cuts a
// long path and then adds "...".
func quote(p string) string {
	cut := false
	if len(p) > maxQuoted {
		p = p[:maxQuoted]
		cut = true
	}
	q := `"` + cEscape(p) + `"`
	if cut {
		q += "..."
	}
	return q
}

// cleanError is an error with a text that cleanText made safe. It keeps the
// cause for errors.Is and errors.As.
type cleanError struct {
	msg string
	err error
}

func (e *cleanError) Error() string { return e.msg }
func (e *cleanError) Unwrap() error { return e.err }

// maxErrorText is the largest length of an error text from another
// package.
const maxErrorText = 512

// cleanErr gives err with a text that is safe to show, after the prefix.
func cleanErr(prefix string, err error) error {
	return &cleanError{msg: prefix + ": " + cleanText(err.Error(), maxErrorText), err: err}
}

// cleanText makes text from the guest or from another package safe to
// show: it replaces control characters, bidi controls and bad UTF-8 with
// spaces. It cuts the text to at most max bytes and then adds "..." to show
// the cut.
func cleanText(s string, max int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > max {
			b.WriteString("...")
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// pathKey gives a sort key of a relative path: each folder sorts before the
// entries under it, and the entries of one folder sort by name. A path has
// no NUL byte, so a NUL in place of each "/" gives this order.
func pathKey(p string) string {
	return strings.ReplaceAll(p, "/", "\x00")
}

// parentPath gives the parent folder of a relative path. The parent of a
// name at the top is "".
func parentPath(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

// under tells if p is the path dir or a path under dir. Every path is under
// the dir "".
func under(p, dir string) bool {
	return dir == "" || p == dir || len(p) > len(dir) && p[len(dir)] == '/' && p[:len(dir)] == dir
}
