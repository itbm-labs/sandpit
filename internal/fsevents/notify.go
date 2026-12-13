//go:build linux || darwin || windows

package fsevents

import (
	"encoding/binary"
	"errors"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// The change records of Windows
//
// The Windows Source (fsevents_windows.go) reads the changes of each root
// with ReadDirectoryChangesW. The call fills a buffer with
// FILE_NOTIFY_INFORMATION records:
//
//	offset 0   NextEntryOffset  uint32, 0 for the last record
//	offset 4   Action           uint32, FILE_ACTION_*
//	offset 8   FileNameLength   uint32, the length of the name in bytes
//	offset 12  FileName         UTF-16LE, not terminated
//
// The name is the path of the item relative to the root, with "\" between
// the names. This file reads the records and maps them to the events of a
// Watch. It has no Windows call, so that its tests run on Linux and macOS.
// The buffer comes from the kernel, but parseNotify checks the size of
// each record all the same.

// The actions of a change record (FILE_ACTION_*).
const (
	notifyAdded      = 1
	notifyRemoved    = 2
	notifyModified   = 3
	notifyRenamedOld = 4
	notifyRenamedNew = 5
)

// Sizes of the change records.
const (
	// notifyHeader is the size of a record with an empty name.
	notifyHeader = 12
	// notifyBufSize is the size of the buffer of ReadDirectoryChangesW.
	// A larger buffer fails on a network share.
	notifyBufSize = 64 << 10
)

// errNotifyRecord tells that a change record does not fit in the buffer
// or has a bad size. The Watch then gives an FSOverflow event.
var errNotifyRecord = errors.New("file events: bad change record")

// parseNotify reads the change records in buf and calls fn for each one,
// in order. name is the path of the record, with "\" between the names. A
// name that is not valid UTF-16 gives a name that is not valid UTF-8: an
// unpaired surrogate becomes its three-byte form. Thus the Watch gives an
// event for the parent folder (see childPath), and not for a wrong name.
//
// A record that goes past the end of buf, a name length that is odd, and
// a next offset that is not a multiple of 4 or that points into the record
// give errNotifyRecord. fn is not called for that record and the records
// after it.
func parseNotify(buf []byte, fn func(action uint32, name string)) error {
	off := 0
	for {
		if len(buf)-off < notifyHeader {
			return errNotifyRecord
		}
		next := binary.LittleEndian.Uint32(buf[off:])
		action := binary.LittleEndian.Uint32(buf[off+4:])
		nameLen := binary.LittleEndian.Uint32(buf[off+8:])
		if nameLen%2 != 0 || uint64(nameLen) > uint64(len(buf)-off-notifyHeader) {
			return errNotifyRecord
		}
		end := notifyHeader + int(nameLen)
		if next != 0 && (next%4 != 0 || uint64(next) < uint64(end) || uint64(next) >= uint64(len(buf)-off)) {
			return errNotifyRecord
		}
		fn(action, decodeUTF16LE(buf[off+notifyHeader:off+end]))
		if next == 0 {
			return nil
		}
		off += int(next)
	}
}

// decodeUTF16LE decodes a UTF-16LE text with an even length. A valid
// surrogate pair gives its character. An unpaired surrogate gives its
// three-byte form, which is not valid UTF-8 (the WTF-8 form), so that two
// different names never give the same text.
func decodeUTF16LE(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b) / 2)
	n := len(b) / 2
	for i := 0; i < n; i++ {
		c := rune(binary.LittleEndian.Uint16(b[2*i:]))
		switch {
		case !utf16.IsSurrogate(c):
			sb.WriteRune(c)
		case c < 0xDC00 && i+1 < n:
			c2 := rune(binary.LittleEndian.Uint16(b[2*i+2:]))
			if r := utf16.DecodeRune(c, c2); r != utf8.RuneError {
				sb.WriteRune(r)
				i++
				continue
			}
			writeSurrogate(&sb, c)
		default:
			writeSurrogate(&sb, c)
		}
	}
	return sb.String()
}

// writeSurrogate writes the three-byte form of a surrogate code unit.
func writeSurrogate(sb *strings.Builder, c rune) {
	sb.WriteByte(byte(0xE0 | c>>12))
	sb.WriteByte(byte(0x80 | (c>>6)&0x3F))
	sb.WriteByte(byte(0x80 | c&0x3F))
}

// notifyFlags maps the action of a change record to the flags of a stream
// event. A record has no flag that tells a change of the data from a
// change of the metadata, so a modified item gets both: the echo check of
// handleRoot then drops a change of the metadata that the replay in the
// guest made. A renamed old name is gone, so handleRoot gives FSRemove for
// it; when the path is there again, the item is new.
var notifyFlags = map[uint32]uint32{
	notifyAdded:      fseItemCreated,
	notifyRemoved:    fseItemRemoved,
	notifyModified:   fseItemModified | fseItemInodeMetaMod,
	notifyRenamedOld: fseItemRemoved,
	notifyRenamedNew: fseItemRenamed,
}

// handleNotify maps one change record of the root to the events of the
// Watch. name is the path relative to the root, with "\" between the
// names. A record with an unknown action gives no event. A name with a
// stream (":" in the last name, for example "file.txt:Zone.Identifier")
// gives a change of the file: the guest sees no streams.
func (sw *streamWatch) handleNotify(root uint16, action uint32, name string) {
	flags, ok := notifyFlags[action]
	if !ok || int(root) >= len(sw.roots) {
		return
	}
	if sw.w.overflowing() {
		// The guest replays each root, so a path event adds nothing.
		return
	}
	rel := strings.ReplaceAll(name, `\`, "/")
	last := strings.LastIndexByte(rel, '/') + 1
	if i := strings.IndexByte(rel[last:], ':'); i >= 0 {
		rel = rel[:last+i]
		flags = fseItemModified | fseItemInodeMetaMod
	}
	sw.handleRoot(root, rel, flags)
}
