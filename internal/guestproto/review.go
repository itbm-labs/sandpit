package guestproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// Review mode.
//
// In review mode, the workspace of a sandbox is an overlay. The host
// workspace is the lower layer, and the guest cannot write to it. The
// writes of the guest go to the upper layer. The guest agent reads the
// upper layer, and the daemon compares it with the host workspace. Only
// "sandpit apply" copies changes to the host.
//
// The guest agent shows the upper layer read-only at ReviewUpperDir, for
// root only. The microVM backends mount the host workspace at
// ReviewLowerDir, and stage 0 of sandpit-init mounts the overlay at
// BootReview.Path. The gVisor backend mounts the overlay on the host, in
// the helper.
//
// The streams of the review operations:
//
//   - OpReviewList: an OK Response frame, then ReviewBatch frames until a
//     batch has Done set.
//     With Request.NoHash, the files have no SHA-256 (FeatureReviewScan).
//   - OpReviewBoot: the same stream for the entries that the upper layer
//     had when the sandbox started, after the prune and before the mount of
//     the overlay. The files have no SHA-256. The daemon then knows which
//     entries the prune removed.
//   - OpReviewGet: Request.Paths names the entries. An OK Response frame,
//     then a tar stream of the named entries of the upper layer, in the
//     sequence of the request, then EOF.
//
// All data from the guest is untrusted. A path in a ReviewEntry or in the
// tar stream can name any file, and a link target can point anywhere.
//
// The codec applies the limits:
//
//   - WriteReviewBatch and ReadReviewBatch write and read one ReviewBatch
//     frame. Both check each entry with CheckReviewEntry.
//   - CleanReviewPath checks one path from the guest or from a client.
//   - MarshalReviewPrune and ReadReviewPrune write and read the prune list.
//     Both check each item with CheckReviewPrune.

// Operations and feature of review mode.
const (
	// OpReviewList lists the entries of the upper layer. Feature:
	// FeatureReview.
	OpReviewList = "review.list"
	// OpReviewGet sends the named entries of the upper layer as a tar
	// stream. Feature: FeatureReview.
	OpReviewGet = "review.get"
	// FeatureReview is the feature of OpReviewList and OpReviewGet.
	FeatureReview = "review"
	// OpReviewBoot lists the entries that the upper layer had at the start
	// of the sandbox. Feature: FeatureReviewScan.
	OpReviewBoot = "review.boot"
	// FeatureReviewScan is the feature of OpReviewBoot and of
	// Request.NoHash. An older guest agent ignores NoHash, and hashes the
	// files.
	FeatureReviewScan = "review-scan"
)

// Guest paths of review mode.
const (
	// ReviewDir is the guest folder of review mode. Sandpit makes it, so
	// a mount or a shadow folder must not cover it. ReviewDir is a guest
	// path. It is not an entry type: the entry type of a folder is
	// ReviewDirectory.
	ReviewDir = "/run/sandpit-review"
	// ReviewUpperDir is a read-only view of the upper layer. Only root
	// can read it.
	ReviewUpperDir = ReviewDir + "/upper"
	// ReviewLowerDir is the mount point of the host workspace, the lower
	// layer, in a microVM. The gVisor backend does not use it.
	ReviewLowerDir = ReviewDir + "/lower"
	// ReviewPruneName is the name of the prune list in the guest-files
	// folder of the sandbox and in the boot share. It is a JSON array of
	// ReviewPrune items.
	ReviewPruneName = "review-prune.json"
	// ReviewBootName is the name of the list of OpReviewBoot: a file of
	// ReviewBatch frames. In a microVM, it is in ReviewDir. For gVisor, it
	// is on the host, in the review folder of the sandbox data.
	ReviewBootName = "boot.list"
)

// Limits of review mode.
const (
	// MaxReviewEntries is the largest number of entries of one list. The
	// guest agent then stops and sets ReviewBatch.Truncated.
	MaxReviewEntries = 200000
	// MaxReviewBatch is the largest number of entries in one ReviewBatch.
	// Its JSON frame also has at most MaxFrame bytes, so a batch of long
	// paths has fewer entries.
	MaxReviewBatch = 1024
	// MaxReviewPath is the largest length of a path in bytes.
	MaxReviewPath = 4096
	// MaxReviewName is the largest length of one name of a path in bytes.
	MaxReviewName = 255
	// MaxReviewGetPaths is the largest number of paths of an OpReviewGet
	// request.
	MaxReviewGetPaths = 4096
	// MaxReviewPrune is the largest number of items in the prune list.
	MaxReviewPrune = 200000
	// MaxReviewHashBytes is the largest number of file bytes that the
	// guest agent hashes for one list. Files after this limit have no
	// SHA256.
	MaxReviewHashBytes int64 = 16 << 30
	// MaxReviewPruneFile is the largest size of the prune list file in
	// bytes.
	MaxReviewPruneFile = 32 << 20
)

// Entry types of ReviewEntry.Type and ReviewPrune.Type.
const (
	// ReviewFile is a regular file.
	ReviewFile = "file"
	// ReviewDirectory is a folder. (The name ReviewDir is the guest
	// folder of review mode.)
	ReviewDirectory = "dir"
	// ReviewSymlink is a symbolic link.
	ReviewSymlink = "symlink"
	// ReviewWhiteout removes the lower entry of the same path.
	ReviewWhiteout = "whiteout"
	// ReviewOther is a FIFO, a socket or a device. Apply never copies it.
	ReviewOther = "other"
)

// ReviewEntry is one entry of the upper layer. The data comes from the
// guest and is untrusted.
type ReviewEntry struct {
	// Path is relative to the workspace, with "/" between the names, for
	// example "src/main.go".
	Path string `json:"path"`
	// Type is ReviewFile, ReviewDirectory, ReviewSymlink, ReviewWhiteout or
	// ReviewOther.
	Type string `json:"type"`
	// Mode holds the permission bits, the setuid, setgid and sticky bits
	// (07777).
	Mode uint32 `json:"mode,omitempty"`
	// Size is the size of a file in bytes.
	Size int64 `json:"size,omitempty"`
	// Link is the target of a symbolic link.
	Link string `json:"link,omitempty"`
	// Opaque tells that a folder hides all lower entries under its path.
	Opaque bool `json:"opaque,omitempty"`
	// Redirect tells that a folder or a file has a redirect attribute of
	// the overlay, or that a file has a metacopy attribute. The data of
	// such an entry is not all in the upper layer. Apply refuses it.
	Redirect bool `json:"redirect,omitempty"`
	// SHA256 is the hex SHA-256 of the content of a file. It is empty
	// for other types, and for files after MaxReviewHashBytes.
	SHA256 string `json:"sha256,omitempty"`
	// Since is the time in Unix nanoseconds when the entry came into the
	// upper layer: the birth time of the inode, else its change time.
	Since int64 `json:"since,omitempty"`
	// RawName tells that a name of the path, or the link target, is not
	// valid UTF-8 or has a backslash. Path or Link then has an escaped
	// form: a question mark replaces each such byte. Apply refuses the
	// entry.
	RawName bool `json:"raw_name,omitempty"`
}

// ReviewBatch is a frame of an OpReviewList stream. It has at most
// MaxReviewBatch entries.
type ReviewBatch struct {
	Entries []ReviewEntry `json:"entries"`
	// Done tells that this is the last batch of the list.
	Done bool `json:"done,omitempty"`
	// Truncated tells that the list stopped at MaxReviewEntries.
	Truncated bool `json:"truncated,omitempty"`
}

// ReviewConfig is Config.Review: the review overlay of the workspace.
type ReviewConfig struct {
	// Path is the guest path of the workspace, the merged view of the
	// overlay.
	Path string `json:"path"`
	// Upper is the guest folder that shows the upper layer, normally
	// ReviewUpperDir.
	Upper string `json:"upper"`
	// UserXattr tells that the overlay keeps its attributes in the
	// "user.overlay." namespace. Otherwise it uses "trusted.overlay.".
	UserXattr bool `json:"user_xattr,omitempty"`
}

// ReviewPrune is one item of the prune list. Before it mounts the overlay,
// the backend removes the upper entry of Path when its type, its SHA256 or
// its link target is still the same. Thus the entries that apply copied to
// the host, or that the user discarded, leave the upper layer.
type ReviewPrune struct {
	Path   string `json:"path"`
	Type   string `json:"type"`
	SHA256 string `json:"sha256,omitempty"`
	Link   string `json:"link,omitempty"`
}

// BootReview is BootConfig.Review: the review overlay of a microVM.
type BootReview struct {
	// Share is the tag of the share with the host workspace. The share is
	// read-only, and its path is ReviewLowerDir.
	Share string `json:"share"`
	// Path is the guest path of the merged view, the workspace path.
	Path string `json:"path"`
}

// reviewBatchHead and reviewBatchTail are the JSON around the entries of a
// ReviewBatch. The tail is the longest one, with both flags. They are the
// same as the output of json.Marshal.
const (
	reviewBatchHead = `{"entries":[`
	reviewBatchTail = `],"done":true,"truncated":true}`
)

// WriteReviewBatch writes one ReviewBatch frame with the first entries of
// entries. It puts in as many entries as it can: at most MaxReviewBatch
// entries in a JSON frame of at most MaxFrame bytes. It returns the number
// of entries in the frame. Write the remaining entries with more calls.
//
// The frame has Done and Truncated only when it holds all the entries, so
// set done and truncated in each call for the last part of the list. With
// no entries, WriteReviewBatch writes an empty batch.
//
// WriteReviewBatch refuses an entry that CheckReviewEntry refuses, and
// truncated without done. When it refuses an entry, it writes nothing.
func WriteReviewBatch(w io.Writer, entries []ReviewEntry, done, truncated bool) (int, error) {
	if truncated && !done {
		return 0, errors.New("a review batch can be truncated only when it is the last batch")
	}
	buf := make([]byte, 0, 4096)
	buf = append(buf, reviewBatchHead...)
	n := 0
	for n < len(entries) && n < MaxReviewBatch {
		if err := CheckReviewEntry(entries[n]); err != nil {
			return 0, fmt.Errorf("review entry %d: %w", n, err)
		}
		b, err := json.Marshal(entries[n])
		if err != nil {
			return 0, err
		}
		size := len(buf) + len(b) + len(reviewBatchTail)
		if n > 0 {
			size++ // the comma
		}
		if size > MaxFrame {
			break
		}
		if n > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, b...)
		n++
	}
	if n == 0 && len(entries) > 0 {
		// A path and a link of MaxReviewPath bytes need at most 6 bytes
		// for each byte in JSON, so one entry always fits.
		return 0, errors.New("review entry 0 does not fit in a frame")
	}
	buf = append(buf, ']')
	if n == len(entries) && done {
		buf = append(buf, `,"done":true`...)
		if truncated {
			buf = append(buf, `,"truncated":true`...)
		}
	}
	buf = append(buf, '}')
	return n, writeFrame(w, buf)
}

// ReadReviewBatch reads one ReviewBatch frame from the guest. It returns
// io.EOF when the stream ends before the frame.
//
// It refuses a frame of more than MaxFrame bytes, a batch of more than
// MaxReviewBatch entries, an entry that CheckReviewEntry refuses, and a
// batch that is truncated but not done. It reads the entries one at a
// time, so a large frame cannot make it keep more than MaxReviewBatch
// entries. The errors do not quote the frame.
func ReadReviewBatch(r io.Reader) (ReviewBatch, error) {
	b, err := readFrame(r)
	if err != nil {
		return ReviewBatch{}, err
	}
	return decodeReviewBatch(b)
}

// errBadReviewBatch is the error of a frame that is not a ReviewBatch. It
// does not quote the frame.
var errBadReviewBatch = errors.New("the review batch is not valid JSON")

// decodeReviewBatch decodes the JSON of a ReviewBatch with the limits of
// ReadReviewBatch. It ignores unknown keys, as json.Unmarshal does, but it
// refuses a second "entries" key.
func decodeReviewBatch(b []byte) (ReviewBatch, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := wantReviewDelim(dec, '{'); err != nil {
		return ReviewBatch{}, err
	}
	var batch ReviewBatch
	seen := false
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return ReviewBatch{}, errBadReviewBatch
		}
		key, _ := tok.(string)
		switch key {
		case "entries":
			if seen {
				return ReviewBatch{}, errors.New("the review batch has two entry lists")
			}
			seen = true
			entries, err := decodeReviewEntries(dec)
			if err != nil {
				return ReviewBatch{}, err
			}
			batch.Entries = entries
		case "done":
			if err := dec.Decode(&batch.Done); err != nil {
				return ReviewBatch{}, errBadReviewBatch
			}
		case "truncated":
			if err := dec.Decode(&batch.Truncated); err != nil {
				return ReviewBatch{}, errBadReviewBatch
			}
		default:
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return ReviewBatch{}, errBadReviewBatch
			}
		}
	}
	if err := wantReviewDelim(dec, '}'); err != nil {
		return ReviewBatch{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ReviewBatch{}, errors.New("the review batch has data after its end")
	}
	if batch.Truncated && !batch.Done {
		return ReviewBatch{}, errors.New("the review batch is truncated, but it is not the last batch")
	}
	return batch, nil
}

// decodeReviewEntries decodes the value of the "entries" key: a JSON array
// or null.
func decodeReviewEntries(dec *json.Decoder) ([]ReviewEntry, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, errBadReviewBatch
	}
	if tok == nil {
		return nil, nil
	}
	if d, ok := tok.(json.Delim); !ok || d != '[' {
		return nil, errBadReviewBatch
	}
	var entries []ReviewEntry
	for dec.More() {
		if len(entries) == MaxReviewBatch {
			return nil, fmt.Errorf("the review batch has more than %d entries", MaxReviewBatch)
		}
		var e ReviewEntry
		if err := dec.Decode(&e); err != nil {
			return nil, errBadReviewBatch
		}
		if err := CheckReviewEntry(e); err != nil {
			return nil, fmt.Errorf("review entry %d: %w", len(entries), err)
		}
		entries = append(entries, e)
	}
	if err := wantReviewDelim(dec, ']'); err != nil {
		return nil, err
	}
	return entries, nil
}

// wantReviewDelim reads the next token and checks that it is the delimiter
// d.
func wantReviewDelim(dec *json.Decoder, d json.Delim) error {
	tok, err := dec.Token()
	if err != nil {
		return errBadReviewBatch
	}
	if got, ok := tok.(json.Delim); !ok || got != d {
		return errBadReviewBatch
	}
	return nil
}

// CheckReviewEntry checks one entry from the guest:
//
//   - Path passes CleanReviewPath.
//   - Type is one of the entry types.
//   - Mode has no bits other than 07777.
//   - Size is 0 or more, and only a file has a size.
//   - Only a symbolic link has a Link, and a link must have one. The
//     target has at most MaxReviewPath bytes of valid UTF-8 and no NUL.
//   - Only a folder can be opaque. Only a folder or a file can have a
//     redirect.
//   - SHA256 is empty or 64 lower-case hex digits, and only a file has one.
//   - Since is 0 or more.
//
// The errors do not quote the entry.
func CheckReviewEntry(e ReviewEntry) error {
	if _, err := CleanReviewPath(e.Path); err != nil {
		return err
	}
	switch e.Type {
	case ReviewFile, ReviewDirectory, ReviewSymlink, ReviewWhiteout, ReviewOther:
	default:
		return errors.New("the entry type is not known")
	}
	if e.Mode&^0o7777 != 0 {
		return errors.New("the mode has bits other than 07777")
	}
	if e.Size < 0 {
		return errors.New("the size is negative")
	}
	if e.Size != 0 && e.Type != ReviewFile {
		return errors.New("only a file can have a size")
	}
	if e.Type == ReviewSymlink {
		if err := checkReviewLink(e.Link); err != nil {
			return err
		}
	} else if e.Link != "" {
		return errors.New("only a symbolic link can have a link target")
	}
	if e.Opaque && e.Type != ReviewDirectory {
		return errors.New("only a folder can be opaque")
	}
	if e.Redirect && e.Type != ReviewDirectory && e.Type != ReviewFile {
		return errors.New("only a folder or a file can have a redirect")
	}
	if e.SHA256 != "" {
		if e.Type != ReviewFile {
			return errors.New("only a file can have a SHA-256")
		}
		if !isReviewDigest(e.SHA256) {
			return errors.New("the SHA-256 is not 64 lower-case hex digits")
		}
	}
	if e.Since < 0 {
		return errors.New("the time is negative")
	}
	return nil
}

// checkReviewLink checks the target of a symbolic link.
func checkReviewLink(link string) error {
	switch {
	case link == "":
		return errors.New("the symbolic link has no target")
	case len(link) > MaxReviewPath:
		return fmt.Errorf("the link target has more than %d bytes", MaxReviewPath)
	case strings.IndexByte(link, 0) >= 0:
		return errors.New("the link target has a NUL byte")
	case !utf8.ValidString(link):
		return errors.New("the link target is not valid UTF-8")
	}
	return nil
}

// isReviewDigest tells if s is 64 lower-case hex digits.
func isReviewDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// CleanReviewPath checks a path of review mode: a path from the guest or
// from a client. It does not change the path. It returns p when p is
// valid, and an error otherwise. A valid path:
//
//   - is relative, and has "/" between the names;
//   - has no empty name, and no name "." or "..";
//   - has no NUL byte and no backslash;
//   - is valid UTF-8;
//   - has at most MaxReviewPath bytes, and each name has at most
//     MaxReviewName bytes.
//
// A Windows host treats a backslash as "/", so the guest must not use it.
// The errors do not quote the path.
func CleanReviewPath(p string) (string, error) {
	switch {
	case p == "":
		return "", errors.New("the path is empty")
	case len(p) > MaxReviewPath:
		return "", fmt.Errorf("the path has more than %d bytes", MaxReviewPath)
	case p[0] == '/':
		return "", errors.New("the path is not relative")
	case strings.IndexByte(p, 0) >= 0:
		return "", errors.New("the path has a NUL byte")
	case strings.IndexByte(p, '\\') >= 0:
		return "", errors.New("the path has a backslash")
	case !utf8.ValidString(p):
		return "", errors.New("the path is not valid UTF-8")
	}
	for rest := p; ; {
		name, after, more := strings.Cut(rest, "/")
		switch {
		case name == "":
			return "", errors.New("the path has an empty name")
		case name == "." || name == "..":
			return "", errors.New(`the path has a name "." or ".."`)
		case len(name) > MaxReviewName:
			return "", fmt.Errorf("a name of the path has more than %d bytes", MaxReviewName)
		}
		if !more {
			return p, nil
		}
		rest = after
	}
}

// CheckReviewPrune checks one item of the prune list:
//
//   - Path passes CleanReviewPath.
//   - Type is one of the entry types.
//   - SHA256 is empty or 64 lower-case hex digits, and only a file has
//     one. Prune never removes a file with no SHA256.
//   - Only a symbolic link has a Link, and a link must have one, as for
//     CheckReviewEntry.
//
// The errors do not quote the item.
func CheckReviewPrune(p ReviewPrune) error {
	if _, err := CleanReviewPath(p.Path); err != nil {
		return err
	}
	switch p.Type {
	case ReviewFile, ReviewDirectory, ReviewSymlink, ReviewWhiteout, ReviewOther:
	default:
		return errors.New("the entry type is not known")
	}
	if p.SHA256 != "" {
		if p.Type != ReviewFile {
			return errors.New("only a file can have a SHA-256")
		}
		if !isReviewDigest(p.SHA256) {
			return errors.New("the SHA-256 is not 64 lower-case hex digits")
		}
	}
	if p.Type == ReviewSymlink {
		return checkReviewLink(p.Link)
	}
	if p.Link != "" {
		return errors.New("only a symbolic link can have a link target")
	}
	return nil
}

// MarshalReviewPrune gives the content of the prune list file: a JSON
// array of the items. It refuses more than MaxReviewPrune items, an item
// that CheckReviewPrune refuses, and a result of more than
// MaxReviewPruneFile bytes. With no items, it gives an empty array.
func MarshalReviewPrune(list []ReviewPrune) ([]byte, error) {
	if len(list) > MaxReviewPrune {
		return nil, fmt.Errorf("the prune list has %d items, more than %d", len(list), MaxReviewPrune)
	}
	for i, p := range list {
		if err := CheckReviewPrune(p); err != nil {
			return nil, fmt.Errorf("prune item %d: %w", i, err)
		}
	}
	if list == nil {
		list = []ReviewPrune{}
	}
	b, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxReviewPruneFile {
		return nil, fmt.Errorf("the prune list has %d bytes, more than %d", len(b), MaxReviewPruneFile)
	}
	return b, nil
}

// ReadReviewPrune reads the prune list file at path. The file must be a
// regular file, not a symbolic link, of at most MaxReviewPruneFile bytes.
// An empty file, an empty array and null give no items. ReadReviewPrune
// refuses more than MaxReviewPrune items and an item that
// CheckReviewPrune refuses. The errors do not quote the file.
func ReadReviewPrune(path string) ([]ReviewPrune, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the prune list %s is not a regular file", path)
	}
	if fi.Size() > MaxReviewPruneFile {
		return nil, fmt.Errorf("the prune list %s has more than %d bytes", path, MaxReviewPruneFile)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if cur, err := f.Stat(); err != nil {
		return nil, err
	} else if !os.SameFile(fi, cur) {
		return nil, fmt.Errorf("the prune list %s changed while it was read", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxReviewPruneFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxReviewPruneFile {
		return nil, fmt.Errorf("the prune list %s has more than %d bytes", path, MaxReviewPruneFile)
	}
	list, err := decodeReviewPrune(b)
	if err != nil {
		return nil, fmt.Errorf("the prune list %s: %w", path, err)
	}
	return list, nil
}

// errBadReviewPrune is the error of a prune list that is not valid JSON.
var errBadReviewPrune = errors.New("the prune list is not a valid JSON array")

// decodeReviewPrune decodes and checks the content of a prune list file.
func decodeReviewPrune(b []byte) ([]ReviewPrune, error) {
	if len(bytes.TrimSpace(b)) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil {
		return nil, errBadReviewPrune
	}
	var list []ReviewPrune
	if tok != nil {
		if d, ok := tok.(json.Delim); !ok || d != '[' {
			return nil, errBadReviewPrune
		}
		for dec.More() {
			if len(list) == MaxReviewPrune {
				return nil, fmt.Errorf("the prune list has more than %d items", MaxReviewPrune)
			}
			var p ReviewPrune
			if err := dec.Decode(&p); err != nil {
				return nil, errBadReviewPrune
			}
			if err := CheckReviewPrune(p); err != nil {
				return nil, fmt.Errorf("prune item %d: %w", len(list), err)
			}
			list = append(list, p)
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim(']') {
			return nil, errBadReviewPrune
		}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the prune list has data after its end")
	}
	return list, nil
}
