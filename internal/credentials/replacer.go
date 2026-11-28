package credentials

import (
	"bytes"
	"io"
	"slices"
	"strings"
)

// matcher finds a set of byte patterns. At each position it picks the
// longest pattern that matches (leftmost-longest), and after a match it
// goes on after the match.
type matcher struct {
	pats [][]byte
	// byFirst lists the patterns for each first byte, the longest first.
	byFirst [256][]int
	maxLen  int
}

// newMatcher returns nil when there are no patterns. Empty patterns are
// ignored.
func newMatcher(pats []string) *matcher {
	pats = slices.Clone(pats)
	slices.SortFunc(pats, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	pats = slices.Compact(pats)
	m := &matcher{}
	for _, p := range pats {
		if p == "" {
			continue
		}
		i := len(m.pats)
		m.pats = append(m.pats, []byte(p))
		m.byFirst[p[0]] = append(m.byFirst[p[0]], i)
		m.maxLen = max(m.maxLen, len(p))
	}
	if len(m.pats) == 0 {
		return nil
	}
	return m
}

// at looks at position i of buf. It returns the index of the longest
// pattern that matches at i, or -1. It returns wait=true when a pattern can
// still match at i with more data; this never happens at EOF.
func (m *matcher) at(buf []byte, i int, eof bool) (idx int, wait bool) {
	rest := buf[i:]
	for _, pi := range m.byFirst[rest[0]] {
		p := m.pats[pi]
		if len(p) > len(rest) {
			// The candidates are sorted longest first, so a longer
			// candidate that can still match must wait for more data.
			if !eof && bytes.HasPrefix(p, rest) {
				return -1, true
			}
			continue
		}
		if bytes.Equal(rest[:len(p)], p) {
			return pi, false
		}
	}
	return -1, false
}

// readSize is the size of each read from the source.
const readSize = 32 << 10

// maxEmptyReads stops a source that returns no data and no error forever.
const maxEmptyReads = 100

// stream is a reader that finds patterns in the bytes of src. For each
// match, onMatch gives the bytes to write instead, or an error that stops
// the stream. Bytes before the match are returned first. The stream keeps
// back only bytes that can be the start of a pattern, so it keeps at most
// maxLen-1 bytes, and text that cannot start a pattern (for example the end
// of a server-sent event) goes out at once.
type stream struct {
	src     io.Reader
	m       *matcher
	onMatch func(idx int) ([]byte, error)
	// atEOF runs once when src ends with io.EOF, before EOF is returned.
	atEOF func() error

	pending []byte // input not yet processed
	out     []byte // output not yet returned
	outOff  int
	srcErr  error
	err     error // sticky error to return when out is empty
	empty   int
}

func newStream(src io.Reader, m *matcher, onMatch func(int) ([]byte, error)) *stream {
	return &stream{src: src, m: m, onMatch: onMatch}
}

func (s *stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if s.outOff < len(s.out) {
			n := copy(p, s.out[s.outOff:])
			s.outOff += n
			return n, nil
		}
		if s.err != nil {
			return 0, s.err
		}
		if s.srcErr != nil {
			s.err = s.srcErr
			if s.err == io.EOF && s.atEOF != nil {
				if err := s.atEOF(); err != nil {
					s.err = err
				}
				s.atEOF = nil
			}
			continue
		}
		s.fill()
	}
}

// fill reads once from src and processes the new data.
func (s *stream) fill() {
	if cap(s.pending)-len(s.pending) < readSize {
		buf := make([]byte, len(s.pending), len(s.pending)+readSize+s.m.maxLen)
		copy(buf, s.pending)
		s.pending = buf
	}
	n, err := s.src.Read(s.pending[len(s.pending):cap(s.pending)])
	s.pending = s.pending[:len(s.pending)+n]
	switch {
	case err != nil:
		s.srcErr = err
	case n == 0:
		s.empty++
		if s.empty >= maxEmptyReads {
			s.srcErr = io.ErrNoProgress
		}
	default:
		s.empty = 0
	}
	eof := s.srcErr == io.EOF
	s.process(eof)
	if s.srcErr != nil && !eof {
		// The source failed. Drop the bytes that were kept back: they can
		// be the start of a secret.
		s.pending = s.pending[:0]
	}
}

// process moves the bytes of pending that are decided to out.
func (s *stream) process(eof bool) {
	s.out = s.out[:0]
	s.outOff = 0
	buf := s.pending
	m := s.m
	i, start := 0, 0
	for i < len(buf) {
		if len(m.byFirst[buf[i]]) == 0 {
			i++
			continue
		}
		idx, wait := m.at(buf, i, eof)
		if wait {
			break
		}
		if idx < 0 {
			i++
			continue
		}
		s.out = append(s.out, buf[start:i]...)
		repl, err := s.onMatch(idx)
		if err != nil {
			s.err = err
			s.pending = s.pending[:0]
			return
		}
		s.out = append(s.out, repl...)
		i += len(m.pats[idx])
		start = i
	}
	s.out = append(s.out, buf[start:i]...)
	n := copy(s.pending, buf[i:])
	s.pending = s.pending[:n]
}

// newReplacer implements NewReplacer.
func newReplacer(r io.Reader, pairs map[string]string) io.Reader {
	olds := make([]string, 0, len(pairs))
	for o := range pairs {
		olds = append(olds, o)
	}
	m := newMatcher(olds)
	if m == nil {
		return r
	}
	repl := make([][]byte, len(m.pats))
	for i, p := range m.pats {
		repl[i] = []byte(pairs[string(p)])
	}
	return newStream(r, m, func(i int) ([]byte, error) { return repl[i], nil })
}

// replaceAll applies the same leftmost-longest replacement to a string.
func replaceAll(s string, m *matcher, repl [][]byte) string {
	if m == nil {
		return s
	}
	var b []byte
	bs := []byte(s)
	start := 0
	changed := false
	for i := 0; i < len(bs); {
		if len(m.byFirst[bs[i]]) == 0 {
			i++
			continue
		}
		idx, _ := m.at(bs, i, true)
		if idx < 0 {
			i++
			continue
		}
		b = append(b, s[start:i]...)
		b = append(b, repl[idx]...)
		i += len(m.pats[idx])
		start = i
		changed = true
	}
	if !changed {
		return s
	}
	return string(append(b, s[start:]...))
}

// replaceAllBytes is replaceAll for bytes. It returns b itself when nothing
// matches.
func replaceAllBytes(b []byte, m *matcher, repl [][]byte) []byte {
	if m == nil {
		return b
	}
	var out []byte
	start := 0
	for i := 0; i < len(b); {
		if len(m.byFirst[b[i]]) == 0 {
			i++
			continue
		}
		idx, _ := m.at(b, i, true)
		if idx < 0 {
			i++
			continue
		}
		if out == nil {
			out = make([]byte, 0, len(b)+len(repl[idx])-len(m.pats[idx]))
		}
		out = append(out, b[start:i]...)
		out = append(out, repl[idx]...)
		i += len(m.pats[idx])
		start = i
	}
	if out == nil {
		return b
	}
	return append(out, b[start:]...)
}

// readCloser joins a reader and the Close of the original body.
type readCloser struct {
	io.Reader
	io.Closer
}
