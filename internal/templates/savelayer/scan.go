package savelayer

import (
	"bytes"
	"encoding/binary"
)

// Limits of the patterns of a Scanner.
const (
	// MaxPatternLen is the largest number of bytes of Pattern.Value that
	// the scanner uses. It uses only the first MaxPatternLen bytes of a
	// longer value. A match of that part is a match of the pattern.
	MaxPatternLen = 4096
	// MaxAlnum is the largest value of Pattern.Alnum.
	MaxAlnum = 255
)

// Pattern is a byte string that must not go into a template, for example a
// placeholder or a secret value.
type Pattern struct {
	// Name tells what the pattern is, for example "placeholder of
	// anthropic". A Finding holds it. It must never hold the value.
	Name string
	// Value holds the bytes to find.
	Value []byte
	// Alnum, when more than zero, makes Value a prefix. The pattern then
	// matches Value, then exactly Alnum characters from [A-Za-z0-9], then
	// a byte that is not one of these characters or the end of the data.
	// For example, Value "sk-ant-sandpit-" with Alnum 32 matches each
	// placeholder of the anthropic service.
	Alnum int
}

// pattern is a compiled Pattern.
type pattern struct {
	value []byte
	alnum int
}

// cand is one place of a word in the anchor of a pattern.
type cand struct {
	pat int32
	off int32
}

// wordTable maps the words of the anchors to the patterns. bits is a
// filter: a word whose hash bit is clear is in no anchor, so most words
// cost one load and one multiplication.
type wordTable struct {
	bits  []uint64
	shift uint
	cands map[uint64][]cand
}

// hashMul is the multiplier of the word hash (Fibonacci hashing).
const hashMul = 0x9E3779B97F4A7C15

// Anchor sizes. The anchor of a pattern is the first anchorLen bytes of its
// value, or the whole value when it is shorter.
const (
	anchorLen = 16
	// longAnchor is the shortest anchor that holds an aligned 8-byte word
	// at each start position: 8 + 8 - 1 bytes.
	longAnchor = 15
	// shortAnchor is the shortest anchor that holds an aligned 4-byte word
	// at each start position: 4 + 4 - 1 bytes.
	shortAnchor = 7
)

// Scanner finds patterns in data. It is safe for concurrent use. A Stream
// scans one file.
//
// The scanner is a Rabin–Karp search on a 16-byte anchor: the first 16
// bytes of each pattern. It does not hash each position of the data. It
// hashes the 8-byte word at each eighth position, because each match of an
// anchor of 15 bytes or more holds one such word at one of 8 offsets. A word
// whose hash is in the table gives the patterns and the offsets to check
// with bytes.Equal. An anchor of 7 to 14 bytes uses the 4-byte word at each
// fourth position in the same way. A pattern of less than 7 bytes uses
// bytes.Index.
type Scanner struct {
	pats  []pattern
	names []string
	long  *wordTable // 8-byte words, anchors of 15 or more bytes
	mid   *wordTable // 4-byte words, anchors of 7 to 14 bytes
	short []int32    // patterns of less than 7 bytes
	// span is the longest number of bytes that one decision reads: the
	// value, the Alnum characters, and the byte after them.
	span int
}

// NewScanner returns a scanner for the patterns. It ignores a pattern with
// an empty Value, and a pattern with Alnum less than 0 or more than
// MaxAlnum. A nil or empty list gives a scanner that finds nothing.
func NewScanner(patterns []Pattern) *Scanner {
	s := &Scanner{span: 1}
	type word struct {
		w uint64
		c cand
	}
	var long, mid []word
	for _, p := range patterns {
		if len(p.Value) == 0 || p.Alnum < 0 || p.Alnum > MaxAlnum {
			continue
		}
		v := p.Value
		if len(v) > MaxPatternLen {
			v = v[:MaxPatternLen]
		}
		j := int32(len(s.pats))
		s.pats = append(s.pats, pattern{value: bytes.Clone(v), alnum: p.Alnum})
		s.names = append(s.names, p.Name)
		span := len(v) + p.Alnum
		if p.Alnum > 0 {
			span++
		}
		s.span = max(s.span, span)
		a := v[:min(len(v), anchorLen)]
		switch {
		case len(a) >= longAnchor:
			for k := range 8 {
				long = append(long, word{binary.LittleEndian.Uint64(a[k:]), cand{j, int32(k)}})
			}
		case len(a) >= shortAnchor:
			for k := range 4 {
				mid = append(mid, word{uint64(binary.LittleEndian.Uint32(a[k:])), cand{j, int32(k)}})
			}
		default:
			s.short = append(s.short, j)
		}
	}
	build := func(words []word) *wordTable {
		if len(words) == 0 {
			return nil
		}
		// About 32 filter bits for each word keeps the filter sparse.
		n := 1 << 12
		for n < 32*len(words) && n < 1<<24 {
			n <<= 1
		}
		t := &wordTable{bits: make([]uint64, n/64), cands: make(map[uint64][]cand, len(words))}
		for b := n; b > 1; b >>= 1 {
			t.shift++
		}
		t.shift = 64 - t.shift
		for _, w := range words {
			h := (w.w * hashMul) >> t.shift
			t.bits[h>>6] |= 1 << (h & 63)
			t.cands[w.w] = append(t.cands[w.w], w.c)
		}
		return t
	}
	s.long, s.mid = build(long), build(mid)
	return s
}

// Len returns the number of patterns that the scanner uses.
func (s *Scanner) Len() int { return len(s.pats) }

// Find returns the names of the patterns in data, in the order of the
// patterns.
func (s *Scanner) Find(data []byte) []string {
	st := s.NewStream()
	st.scan(data, true)
	return st.result()
}

// scan checks buf for all patterns that are not found yet. A match that
// needs bytes after the end of buf counts only when final is true: else the
// next call sees it again in the kept tail.
func (s *Scanner) scan(buf []byte, final bool, found []bool, left *int) {
	if *left == 0 {
		return
	}
	n := len(buf)
	if t := s.long; t != nil {
		for i := 0; i+8 <= n; i += 8 {
			w := binary.LittleEndian.Uint64(buf[i : i+8 : i+8])
			h := (w * hashMul) >> t.shift
			if t.bits[h>>6]&(1<<(h&63)) != 0 {
				s.check(t, w, buf, i, final, found, left)
			}
		}
	}
	if t := s.mid; t != nil {
		for i := 0; i+4 <= n; i += 4 {
			w := uint64(binary.LittleEndian.Uint32(buf[i : i+4 : i+4]))
			h := (w * hashMul) >> t.shift
			if t.bits[h>>6]&(1<<(h&63)) != 0 {
				s.check(t, w, buf, i, final, found, left)
			}
		}
	}
	for _, j := range s.short {
		if found[j] {
			continue
		}
		v := s.pats[j].value
		for off := 0; off < n; {
			k := bytes.Index(buf[off:], v)
			if k < 0 {
				break
			}
			if s.match(j, buf, off+k, final) {
				found[j] = true
				*left--
				break
			}
			off += k + 1
		}
	}
}

// check checks the patterns whose anchor has the word w, for the word at
// position i of buf.
func (s *Scanner) check(t *wordTable, w uint64, buf []byte, i int, final bool, found []bool, left *int) {
	for _, c := range t.cands[w] {
		if found[c.pat] {
			continue
		}
		if s.match(c.pat, buf, i-int(c.off), final) {
			found[c.pat] = true
			*left--
		}
	}
}

// match tells if pattern j matches at position p of buf.
func (s *Scanner) match(j int32, buf []byte, p int, final bool) bool {
	pt := &s.pats[j]
	v := pt.value
	// A match that starts before buf was in the earlier buffer, with
	// all the bytes of its decision. A match that ends after buf is in
	// the kept tail next time.
	if p < 0 || p+len(v) > len(buf) || !bytes.Equal(buf[p:p+len(v)], v) {
		return false
	}
	if pt.alnum == 0 {
		return true
	}
	q := p + len(v)
	run := 0
	for q+run < len(buf) && run <= pt.alnum && isAlnum(buf[q+run]) {
		run++
	}
	if run != pt.alnum {
		return false
	}
	if q+run == len(buf) {
		return final
	}
	return true
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

// streamChunk is the number of new bytes that a Stream scans at a time.
const streamChunk = 64 << 10

// Stream scans one stream of data, for example the content of one file, in
// parts. Write gives it the data, and Finish returns the patterns that it
// found. A match can span two writes. A Stream is not safe for concurrent
// use.
type Stream struct {
	s     *Scanner
	buf   []byte
	keep  int
	found []bool
	left  int
}

// NewStream returns a new Stream of the scanner.
func (s *Scanner) NewStream() *Stream {
	keep := s.span - 1
	return &Stream{
		s:     s,
		buf:   make([]byte, 0, keep+max(streamChunk, 4*keep)),
		keep:  keep,
		found: make([]bool, len(s.pats)),
		left:  len(s.pats),
	}
}

// Reset makes the Stream ready for a new stream of data.
func (st *Stream) Reset() {
	st.buf = st.buf[:0]
	clear(st.found)
	st.left = len(st.s.pats)
}

// Write scans p. It never fails.
func (st *Stream) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		if st.left == 0 {
			return n, nil
		}
		k := copy(st.buf[len(st.buf):cap(st.buf)], p)
		st.buf = st.buf[:len(st.buf)+k]
		p = p[k:]
		if len(st.buf) == cap(st.buf) {
			st.s.scan(st.buf, false, st.found, &st.left)
			// Keep the bytes that a match or a decision can still
			// need.
			m := copy(st.buf, st.buf[len(st.buf)-st.keep:])
			st.buf = st.buf[:m]
		}
	}
	return n, nil
}

// Finish scans the rest of the data, and returns the names of the patterns
// that the stream has, in the order of the patterns. Call Reset before the
// Stream scans other data.
func (st *Stream) Finish() []string {
	st.scan(st.buf, true)
	st.buf = st.buf[:0]
	return st.result()
}

// Any tells if the stream found a pattern before the last write. Finish
// can find more.
func (st *Stream) Any() bool { return st.left < len(st.s.pats) }

func (st *Stream) scan(buf []byte, final bool) {
	st.s.scan(buf, final, st.found, &st.left)
}

func (st *Stream) result() []string {
	if st.left == len(st.s.pats) {
		return nil
	}
	var out []string
	for j, ok := range st.found {
		if ok {
			out = append(out, st.s.names[j])
		}
	}
	return out
}
