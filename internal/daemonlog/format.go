package daemonlog

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// maxLine is the longest line that a Formatter keeps in memory. It writes a
// longer line in pieces.
const maxLine = 1 << 20

// Formatter is a writer that changes the lines of the log to text for a
// person: the local time, the level, the message and the attributes. A line
// that is not a log record stays as it is. The text has no control
// characters: a record can hold text from a guest.
type Formatter struct {
	w     io.Writer
	color bool
	loc   *time.Location
	line  []byte
}

// NewFormatter returns a Formatter that writes to w. color gives colour to
// the levels.
func NewFormatter(w io.Writer, color bool) *Formatter {
	return &Formatter{w: w, color: color, loc: time.Local}
}

// Write writes the text of each full line in p. It keeps the rest for the
// next Write.
func (f *Formatter) Write(p []byte) (int, error) {
	var out strings.Builder
	for rest := p; len(rest) > 0; {
		i := bytes.IndexByte(rest, '\n')
		if i < 0 {
			f.line = append(f.line, rest...)
			if len(f.line) > maxLine {
				f.flushLine(&out)
			}
			break
		}
		f.line = append(f.line, rest[:i]...)
		f.flushLine(&out)
		rest = rest[i+1:]
	}
	if out.Len() > 0 {
		if _, err := io.WriteString(f.w, out.String()); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Flush writes a last line that has no newline.
func (f *Formatter) Flush() error {
	if len(f.line) == 0 {
		return nil
	}
	var out strings.Builder
	f.flushLine(&out)
	_, err := io.WriteString(f.w, out.String())
	return err
}

func (f *Formatter) flushLine(out *strings.Builder) {
	out.WriteString(f.format(f.line))
	out.WriteByte('\n')
	f.line = f.line[:0]
}

// attr is one attribute of a record: its value is JSON text.
type attr struct {
	key string
	val json.RawMessage
}

// format returns the text of one line, with no newline.
func (f *Formatter) format(line []byte) string {
	attrs, ok := parseRecord(line)
	if !ok {
		return otherLine(line)
	}
	var (
		at         time.Time
		level, msg string
		hasMsg     bool
		rest       []attr
	)
	for _, a := range attrs {
		var s string
		isText := json.Unmarshal(a.val, &s) == nil
		switch {
		case a.key == slog.TimeKey && at.IsZero() && isText:
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				at = t
				continue
			}
		case a.key == slog.LevelKey && level == "" && isText:
			level = s
			continue
		case a.key == slog.MessageKey && !hasMsg && isText:
			msg, hasMsg = s, true
			continue
		}
		rest = append(rest, a)
	}
	if !hasMsg {
		return otherLine(line)
	}
	var b strings.Builder
	if !at.IsZero() {
		b.WriteString(at.In(f.loc).Format("2006-01-02 15:04:05.000 "))
	}
	b.WriteString(f.level(level))
	b.WriteString(termtext.OneLine(msg, 0))
	for _, a := range rest {
		b.WriteByte(' ')
		b.WriteString(word(a.key))
		b.WriteByte('=')
		b.WriteString(value(a.val))
	}
	return b.String()
}

// otherLine returns a line that is not a log record. The stack of a panic
// has tabs.
func otherLine(line []byte) string {
	return termtext.OneLine(strings.ReplaceAll(strings.TrimSuffix(string(line), "\r"), "\t", "    "), 0)
}

// level returns the level in a column of 5 characters, and a space.
func (f *Formatter) level(level string) string {
	if level == "" {
		return ""
	}
	s := word(level)
	if n := 5 - len(s); n > 0 {
		s += strings.Repeat(" ", n)
	}
	color := ""
	switch {
	case !f.color:
	case strings.HasPrefix(level, "ERROR"):
		color = "\x1b[31m"
	case strings.HasPrefix(level, "WARN"):
		color = "\x1b[33m"
	}
	if color != "" {
		s = color + s + "\x1b[0m"
	}
	return s + " "
}

// value returns the text of an attribute: a string with no quotes when it
// is one word, and other JSON as it is.
func value(raw json.RawMessage) string {
	var s string
	if len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &s) == nil {
		return word(s)
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return word(string(raw))
	}
	return termtext.OneLine(b.String(), 0)
}

// word returns s, in quotes when it is empty, or when it has a space, a
// quote, "=" or a character that a terminal does not print.
func word(s string) string {
	plain := s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return r == '"' || r == '=' || r == unicode.ReplacementChar || unicode.IsSpace(r) || !unicode.IsPrint(r)
	})
	if plain {
		return s
	}
	return strconv.Quote(s)
}

// parseRecord reads the attributes of a JSON object in their sequence.
func parseRecord(line []byte) ([]attr, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	if _, err := dec.Token(); err != nil {
		return nil, false
	}
	var out []attr
	for dec.More() {
		t, err := dec.Token()
		key, ok := t.(string)
		if err != nil || !ok {
			return nil, false
		}
		var val json.RawMessage
		if dec.Decode(&val) != nil {
			return nil, false
		}
		out = append(out, attr{key, val})
	}
	if _, err := dec.Token(); err != nil || dec.InputOffset() != int64(len(line)) {
		return nil, false
	}
	return out, true
}
