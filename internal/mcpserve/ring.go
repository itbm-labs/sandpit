package mcpserve

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ring keeps the first bytes and the last bytes of an output stream, with
// fixed limits. The head keeps the first headCap bytes. The tail is a ring
// buffer that keeps the last tailCap bytes after the head. The bytes
// between the head and the tail are lost when the stream is longer than
// headCap+tailCap.
//
// Each byte has an offset: its position in the whole stream. The head
// holds the offsets [0, len(head)), and the tail holds the offsets
// [total-len(tail), total).
//
// A ring is not safe for concurrent use.
type ring struct {
	head    []byte
	headCap int
	// tail grows up to tailCap. When it is full, start is the index of the
	// oldest byte, and the logical order is tail[start:] + tail[:start].
	tail    []byte
	tailCap int
	start   int
	total   int64
}

// newRing makes a ring. A negative limit counts as 0.
func newRing(headCap, tailCap int) *ring {
	return &ring{headCap: max(headCap, 0), tailCap: max(tailCap, 0)}
}

// outputRing makes the ring of one output stream of a command with the
// limit maxOutput: a head of 32 KiB, or half of maxOutput when it is
// smaller than 64 KiB, and a tail with the rest.
func outputRing(maxOutput int) *ring {
	head := min(headBytes, maxOutput/2)
	return newRing(head, maxOutput-head)
}

// headBytes is the size of the head of the output of a command.
const headBytes = 32 << 10

// Write adds p to the stream. It never fails.
func (r *ring) Write(p []byte) (int, error) {
	n := len(p)
	r.total += int64(n)
	if room := r.headCap - len(r.head); room > 0 {
		k := min(room, len(p))
		r.head = append(r.head, p[:k]...)
		p = p[k:]
	}
	if len(p) == 0 || r.tailCap == 0 {
		return n, nil
	}
	if len(p) >= r.tailCap {
		// p alone fills the tail: keep its last tailCap bytes.
		if cap(r.tail) < r.tailCap {
			r.tail = make([]byte, r.tailCap)
		}
		r.tail = r.tail[:r.tailCap]
		copy(r.tail, p[len(p)-r.tailCap:])
		r.start = 0
		return n, nil
	}
	if room := r.tailCap - len(r.tail); room > 0 {
		k := min(room, len(p))
		r.tail = append(r.tail, p[:k]...)
		p = p[k:]
	}
	for len(p) > 0 {
		k := copy(r.tail[r.start:], p)
		p = p[k:]
		r.start = (r.start + k) % r.tailCap
	}
	return n, nil
}

// Total returns the number of bytes of the whole stream.
func (r *ring) Total() int64 { return r.total }

// tailStart returns the offset of the first byte of the tail.
func (r *ring) tailStart() int64 { return r.total - int64(len(r.tail)) }

// Omitted returns the number of bytes between the head and the tail that
// the ring did not keep.
func (r *ring) Omitted() int64 { return r.tailStart() - int64(len(r.head)) }

// Parts returns copies of the head and of the tail in stream order, and
// the number of bytes between them that the ring did not keep.
func (r *ring) Parts() (head, tail []byte, omitted int64) {
	head = append([]byte(nil), r.head...)
	tail = make([]byte, 0, len(r.tail))
	tail = append(tail, r.tail[r.start:]...)
	tail = append(tail, r.tail[:r.start]...)
	return head, tail, r.Omitted()
}

// Since returns at most limit bytes of the stream from the offset off,
// the offset after the last returned byte, and the number of bytes that
// it skipped because the ring did not keep them. An offset after the end
// counts as the end. When the bytes from off are lost, Since starts at
// the first byte of the tail. It does not join the end of the head and
// the tail across lost bytes in one call: the next call reports the skip.
func (r *ring) Since(off int64, limit int) (data []byte, next, skipped int64) {
	off = min(max(off, 0), r.total)
	h := int64(len(r.head))
	ts := r.tailStart()
	for len(data) < limit && off < r.total {
		left := int64(limit - len(data))
		switch {
		case off < h:
			end := min(h, off+left)
			data = append(data, r.head[off:end]...)
			off = end
		case off < ts:
			if len(data) > 0 {
				return data, off, 0
			}
			skipped = ts - off
			off = ts
		default:
			i := int(off - ts)
			k := int(min(int64(len(r.tail)-i), left))
			data = appendTail(data, r.tail, r.start, i, k)
			off += int64(k)
		}
	}
	return data, off, skipped
}

// appendTail appends k bytes of a ring buffer from the logical index i.
func appendTail(dst, buf []byte, start, i, k int) []byte {
	p := (start + i) % len(buf)
	first := min(k, len(buf)-p)
	dst = append(dst, buf[p:p+first]...)
	return append(dst, buf[:k-first]...)
}

// maxEscape is the longest terminal string (OSC, DCS, APC, PM or SOS)
// that cleanOutput removes. A longer string with no end shows as text, so
// that one stray escape byte cannot hide more than maxEscape bytes of
// output.
const maxEscape = 512

// cleanOutput converts the output bytes of a guest command to text for a
// tool result. It removes terminal escape sequences, changes "\r\n" and a
// lone "\r" to "\n", and replaces other control characters, line and
// paragraph separators, bidirectional controls, tag characters and bad
// UTF-8 with U+FFFD. It keeps "\n" and "\t".
func cleanOutput(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for i := 0; i < len(b); {
		c := b[i]
		switch {
		case c == 0x1b:
			if n := escapeLen(b[i:]); n > 0 {
				i += n
				continue
			}
			sb.WriteRune(utf8.RuneError)
			i++
			continue
		case c == '\r':
			sb.WriteByte('\n')
			i++
			if i < len(b) && b[i] == '\n' {
				i++
			}
			continue
		case c == '\n' || c == '\t':
			sb.WriteByte(c)
			i++
			continue
		case c < utf8.RuneSelf:
			if c < 0x20 || c == 0x7f {
				sb.WriteRune(utf8.RuneError)
			} else {
				sb.WriteByte(c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		i += size
		if badRune(r, size) {
			r = utf8.RuneError
		}
		sb.WriteRune(r)
	}
	return sb.String()
}

// badRune tells if a decoded rune is bad UTF-8 or a character that text
// for a client must not hold: a control character, a line or paragraph
// separator, a bidirectional control or a tag character. Tag characters
// (U+E0000 to U+E007F) do not show, but a language model reads them, so
// guest text could use them to hide instructions.
func badRune(r rune, size int) bool {
	return r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' ||
		unicode.Is(unicode.Bidi_Control, r) || r >= 0xE0000 && r <= 0xE007F
}

// escapeLen returns the length of the terminal escape sequence at the
// start of b, which starts with ESC. It returns 0 when b has no complete
// sequence that cleanOutput removes. A sequence that the end of b cuts
// counts as complete, so that the end of a cut stream shows no escape
// bytes.
func escapeLen(b []byte) int {
	if len(b) < 2 {
		return len(b)
	}
	switch b[1] {
	case '[':
		// CSI: parameter bytes 0x30-0x3f, intermediate bytes 0x20-0x2f
		// and one final byte 0x40-0x7e.
		for i := 2; i < len(b); i++ {
			switch c := b[i]; {
			case c >= 0x40 && c <= 0x7e:
				return i + 1
			case c >= 0x20 && c <= 0x3f:
			default:
				return 0
			}
		}
		return len(b)
	case ']', 'P', '_', '^', 'X':
		// A terminal string ends with BEL or with ST (ESC \).
		for i := 2; i < len(b) && i < maxEscape; i++ {
			switch {
			case b[i] == 0x07:
				return i + 1
			case b[i] == 0x1b && i+1 < len(b) && b[i+1] == '\\':
				return i + 2
			}
		}
		if len(b) < maxEscape {
			return len(b)
		}
		return 0
	}
	// Other sequences: intermediate bytes 0x20-0x2f and one final byte
	// 0x30-0x7e.
	for i := 1; i < len(b); i++ {
		switch c := b[i]; {
		case c >= 0x30 && c <= 0x7e:
			return i + 1
		case c >= 0x20 && c <= 0x2f:
		default:
			return 0
		}
	}
	return len(b)
}

// cleanFileText converts the content of a file to text for file_read. It
// returns ok false when the content is not UTF-8 text: it has a NUL byte
// or bad UTF-8. cut tells that the content is the start of a longer file,
// so an incomplete character at the end is dropped. It replaces control
// characters other than "\n", "\t" and "\r", line and paragraph
// separators, bidirectional controls and tag characters with U+FFFD, and
// returns the number of replaced characters.
func cleanFileText(b []byte, cut bool) (text string, replaced int, ok bool) {
	if cut {
		b = trimPartialRune(b)
	}
	var sb strings.Builder
	sb.Grow(len(b))
	for i := 0; i < len(b); {
		c := b[i]
		if c == 0 {
			return "", 0, false
		}
		if c < utf8.RuneSelf {
			if (c < 0x20 || c == 0x7f) && c != '\n' && c != '\t' && c != '\r' {
				sb.WriteRune(utf8.RuneError)
				replaced++
			} else {
				sb.WriteByte(c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size <= 1 {
			return "", 0, false
		}
		i += size
		if badRune(r, size) {
			r = utf8.RuneError
			replaced++
		}
		sb.WriteRune(r)
	}
	return sb.String(), replaced, true
}

// trimPartialRune removes an incomplete UTF-8 sequence at the end of b.
func trimPartialRune(b []byte) []byte {
	for i := 1; i <= utf8.UTFMax-1 && i <= len(b); i++ {
		c := b[len(b)-i]
		if c < utf8.RuneSelf {
			return b
		}
		if utf8.RuneStart(c) {
			if !utf8.FullRune(b[len(b)-i:]) {
				return b[:len(b)-i]
			}
			return b
		}
	}
	return b
}
