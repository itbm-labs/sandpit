package openvmm

import (
	"bytes"
	"io"
	"os"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// The log of the helper is vmm.log. The driver gives it as the standard
// output and the standard error of the helper. The rules are the rules of
// the libkrun and vz helpers: one size limit for the whole file, and one
// safe line for each line of guest output. This copy also keeps the limit
// when the file cannot be emptied: a file in append mode on Windows has no
// right to change its size. The helper then drops the lines after the
// limit.

// maxLogBytes is the size limit of vmm.log. The guest console and the
// output of openvmm.exe go to the log, so a guest could otherwise fill the
// runtime folder.
const maxLogBytes = 8 << 20

// maxLogLine is the largest line of guest output in vmm.log, in bytes. A
// longer line is cut into more lines.
const maxLogLine = 1024

// Notes of the capped log.
const (
	logEmptied = "sandpit-vmm: the log reached its size limit and was emptied\n"
	logFull    = "sandpit-vmm: the log reached its size limit; the next lines are dropped\n"
)

// cappedLog writes to a log file and empties the file when it reaches the
// limit. When the file cannot be emptied, it drops all writes after the
// limit. It never returns an error, so that a log problem cannot stop the
// helper or the guest.
type cappedLog struct {
	mu      sync.Mutex
	f       logFile
	size    int64
	max     int64
	regular bool
	full    bool
}

// logFile is the file of a cappedLog. *os.File has these methods.
type logFile interface {
	io.Writer
	io.StringWriter
	Truncate(size int64) error
}

func newCappedLog(f *os.File, max int64) *cappedLog {
	c := &cappedLog{f: f, max: max}
	if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
		c.regular = true
		c.size = fi.Size()
	}
	return c
}

func (c *cappedLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := len(p)
	if c.full {
		return total, nil
	}
	if c.regular && c.size+int64(len(p)) > c.max {
		// The driver opens the file in append mode, so writes go to the
		// new end after the truncation.
		if err := c.f.Truncate(0); err != nil {
			// The note can pass the limit by its own length only.
			n, _ := c.f.WriteString(logFull)
			c.size += int64(n)
			c.full = true
			return total, nil
		}
		c.size = 0
		n, _ := c.f.WriteString(logEmptied)
		c.size += int64(n)
		if int64(len(p)) > c.max/2 {
			p = p[len(p)-int(c.max/2):]
		}
	}
	n, _ := c.f.Write(p)
	c.size += int64(n)
	return total, nil
}

// lineLog writes the guest output of one stream to the log. The output is
// guest data, so lineLog makes each line safe: it replaces control
// characters, bidi controls, line and paragraph separators and bad UTF-8
// with spaces. It removes the spaces at the end of a line, and it drops a
// line that is then empty. Each line gets the prefix, and it goes to out
// in one write.
type lineLog struct {
	out    io.Writer
	prefix string
	buf    []byte
}

// Write takes guest output. It never fails. It keeps at most maxLogLine
// bytes of a line that has no newline yet.
func (w *lineLog) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		p = rest
		w.buf = append(w.buf, line...)
		for len(w.buf) > maxLogLine {
			k := cutAt(w.buf, maxLogLine)
			w.emit(w.buf[:k])
			w.buf = append(w.buf[:0], w.buf[k:]...)
		}
		if complete {
			w.emit(w.buf)
			w.buf = w.buf[:0]
		}
	}
	return n, nil
}

// Flush writes the last line, which has no newline.
func (w *lineLog) Flush() {
	w.emit(w.buf)
	w.buf = w.buf[:0]
}

func (w *lineLog) emit(line []byte) {
	s := cleanLine(line)
	if s == "" {
		return
	}
	_, _ = io.WriteString(w.out, w.prefix+s+"\n")
}

// cutAt returns the length of the first part of b when b is cut at about
// max bytes. The cut does not split a UTF-8 sequence. b has more than max
// bytes.
func cutAt(b []byte, max int) int {
	for k := max; k > max-utf8.UTFMax && k > 0; k-- {
		if utf8.RuneStart(b[k]) {
			return k
		}
	}
	return max
}

// cleanLine makes one line of guest output safe for the log.
func cleanLine(b []byte) string {
	var s strings.Builder
	s.Grow(len(b))
	for len(b) > 0 {
		r, size := utf8.DecodeRune(b)
		b = b[size:]
		if r == utf8.RuneError && size <= 1 || unicode.IsControl(r) || r == ' ' || r == ' ' ||
			unicode.Is(unicode.Bidi_Control, r) {
			r = ' '
		}
		s.WriteRune(r)
	}
	return strings.TrimRight(s.String(), " ")
}

// cleanText makes untrusted text safe for an error or a probe result: one
// line, at most max bytes.
func cleanText(s string, max int) string {
	out := cleanLine([]byte(s))
	if len(out) > max {
		out = out[:cutAt([]byte(out), max)]
	}
	return out
}

// copyLines copies r into w until r ends.
func copyLines(r io.ReadCloser, w *lineLog) {
	defer r.Close()
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
		}
		if err != nil {
			w.Flush()
			return
		}
	}
}
