// Package logs reads the log file of the daemon (sandpitd.log) for the
// desktop app.
//
// The daemon writes one JSON object on each line (log/slog). ParseLine
// reads a line into a Line with the time, the level, the message and the
// other fields, in the order of the line. A line that is not a JSON object
// becomes a Line with the whole text as its message.
//
// The log can hold text from sandboxes, so the package treats each line as
// untrusted: it replaces control characters, bidi controls and bad UTF-8
// with spaces, and it cuts long values. Tail and After read at most MaxRead
// bytes and return at most MaxLines lines, so a large log does not block
// the app.
package logs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of the package.
const (
	// MaxRead is the most bytes that Tail and After read in one call.
	MaxRead = 1 << 20
	// MaxLines is the most lines that Tail and After return.
	MaxLines = 1000
	// DefaultLines is the number of lines for a count of 0 or less.
	DefaultLines = 200
	// MaxLine is the longest line in bytes that ParseLine reads. It cuts a
	// longer line.
	MaxLine = 64 << 10
	// MaxFields is the most fields of a Line. ParseLine drops the others.
	MaxFields = 64
	// maxValue is the longest field value in bytes.
	maxValue = 2048
	// maxMessage is the longest message in bytes.
	maxMessage = 8192
	// maxKey is the longest field key in bytes.
	maxKey = 128
)

// Field is one field of a log line, other than the time, the level and the
// message. A value that is not a JSON string is its compact JSON text.
type Field struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// Line is one line of the daemon log.
type Line struct {
	// Time is the time of the record, as the daemon wrote it (RFC 3339).
	Time string `json:"time,omitempty"`
	// Level is DEBUG, INFO, WARN or ERROR. It is empty for a line that is
	// not a JSON object.
	Level string `json:"level,omitempty"`
	// Message is the message of the record, or the text of a line that is
	// not a JSON object.
	Message string `json:"message"`
	// Fields are the other fields, in the order of the line.
	Fields []Field `json:"fields,omitempty"`
}

// Page is the result of Tail and After.
type Page struct {
	// Path is the log file.
	Path string `json:"path"`
	// Lines are the complete lines that the call read, oldest first.
	Lines []Line `json:"lines"`
	// Offset is the byte offset after the last line of Lines. Give it to
	// After to read the next lines.
	Offset int64 `json:"offset"`
	// Reset tells that the file is shorter than the offset of the call,
	// for example after a rotation, so the lines start at the top of the
	// file.
	Reset bool `json:"reset,omitempty"`
}

// ParseLine reads one line of the daemon log. It never fails.
func ParseLine(b []byte) Line {
	b = bytes.TrimRight(b, "\r\n")
	if len(b) > MaxLine {
		b = b[:MaxLine]
	}
	if l, ok := parseJSON(b); ok {
		return l
	}
	return Line{Message: cleanText(string(b), maxMessage)}
}

// parseJSON reads a line that is a JSON object. ok is false for any other
// line.
func parseJSON(b []byte) (Line, bool) {
	t := bytes.TrimSpace(b)
	if len(t) == 0 || t[0] != '{' {
		return Line{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(t))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return Line{}, false
	}
	var l Line
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return Line{}, false
		}
		key, ok := tok.(string)
		if !ok {
			return Line{}, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return Line{}, false
		}
		switch key {
		case "time":
			if l.Time == "" {
				l.Time = cleanText(rawText(raw), 64)
				continue
			}
		case "level":
			if l.Level == "" {
				l.Level = strings.ToUpper(cleanText(rawText(raw), 16))
				continue
			}
		case "msg":
			if l.Message == "" {
				l.Message = cleanText(rawText(raw), maxMessage)
				continue
			}
		}
		if len(l.Fields) < MaxFields {
			l.Fields = append(l.Fields, Field{Key: cleanText(key, maxKey), Value: cleanText(rawText(raw), maxValue)})
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return Line{}, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return Line{}, false
	}
	return l, true
}

// rawText returns the text of a JSON value: the value of a string, else
// the compact JSON.
func rawText(raw json.RawMessage) string {
	var s string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return s
	}
	var buf bytes.Buffer
	if json.Compact(&buf, raw) == nil {
		return buf.String()
	}
	return string(raw)
}

// Tail reads the last n complete lines of the log file at path. It reads
// at most the last MaxRead bytes. A count of 0 or less gives DefaultLines,
// and a count over MaxLines gives MaxLines.
func Tail(path string, n int) (Page, error) {
	n = lineCount(n)
	f, size, err := open(path)
	if err != nil {
		return Page{Path: path}, err
	}
	defer f.Close()
	start := max(size-MaxRead, 0)
	buf, err := readAt(f, start, size-start)
	if err != nil {
		return Page{Path: path}, err
	}
	if start > 0 {
		// The first line can be a part of a line. Skip it.
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			buf = buf[i+1:]
			start += int64(i + 1)
		} else {
			buf = nil
			start = size
		}
	}
	end := bytes.LastIndexByte(buf, '\n') + 1
	raw := splitLines(buf[:end])
	if len(raw) > n {
		raw = raw[len(raw)-n:]
	}
	return Page{Path: path, Lines: parseAll(raw), Offset: start + int64(end)}, nil
}

// After reads the complete lines of the log file at path that start at
// offset, at most n lines and at most MaxRead bytes. A count of 0 or less
// gives DefaultLines. When the file is shorter than offset, After reads
// from the top of the file and sets Page.Reset. A line longer than MaxRead
// counts as a complete line, so After does not stop at it.
func After(path string, offset int64, n int) (Page, error) {
	n = lineCount(n)
	f, size, err := open(path)
	if err != nil {
		return Page{Path: path, Offset: offset}, err
	}
	defer f.Close()
	p := Page{Path: path, Offset: offset}
	if offset < 0 || offset > size {
		p.Offset, p.Reset = 0, true
	}
	buf, err := readAt(f, p.Offset, min(size-p.Offset, MaxRead))
	if err != nil {
		return Page{Path: path, Offset: offset}, err
	}
	end := bytes.LastIndexByte(buf, '\n') + 1
	if end == 0 && len(buf) == MaxRead {
		end = len(buf)
	}
	raw := splitLines(buf[:end])
	if len(raw) > n {
		raw = raw[:n]
		end = 0
		for _, l := range raw {
			end += len(l) + 1
		}
		end = min(end, len(buf))
	}
	p.Lines = parseAll(raw)
	p.Offset += int64(end)
	return p, nil
}

func lineCount(n int) int {
	if n <= 0 {
		return DefaultLines
	}
	return min(n, MaxLines)
}

// open opens the log file. It must be a regular file. open checks the type
// first, because an open of a named pipe can wait for ever.
func open(path string) (*os.File, int64, error) {
	if fi, err := os.Stat(path); err == nil && !fi.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("the daemon log %s is not a regular file", quote(path))
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, fmt.Errorf("the daemon log %s does not exist", quote(path))
		}
		return nil, 0, fmt.Errorf("open the daemon log: %w", errors.Unwrap(err))
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, fmt.Errorf("read the daemon log: %w", err)
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, 0, fmt.Errorf("the daemon log %s is not a regular file", quote(path))
	}
	return f, fi.Size(), nil
}

// readAt reads n bytes at offset. A file that became shorter gives fewer
// bytes.
func readAt(f *os.File, offset, n int64) ([]byte, error) {
	if n <= 0 {
		return nil, nil
	}
	buf := make([]byte, n)
	got, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read the daemon log: %w", err)
	}
	return buf[:got], nil
}

// splitLines splits text that ends with a newline (or is empty) into its
// lines, with no newlines.
func splitLines(b []byte) [][]byte {
	if len(b) == 0 {
		return nil
	}
	lines := bytes.Split(bytes.TrimSuffix(b, []byte{'\n'}), []byte{'\n'})
	return lines
}

func parseAll(raw [][]byte) []Line {
	out := make([]Line, 0, len(raw))
	for _, r := range raw {
		out = append(out, ParseLine(r))
	}
	return out
}

// cleanText makes text from the log safe to show: it replaces control
// characters, bidi controls and bad UTF-8 with spaces. It cuts the text to
// at most max bytes and then adds "..." to show the cut.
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

func quote(p string) string { return fmt.Sprintf("%q", cleanText(p, 512)) }
