package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"
)

func (a *app) jsonOut() bool { return a.format == "json" }

// printJSON writes v as indented JSON. The JSON output uses the API models,
// so it is stable for scripts. It goes through safeJSON.
func (a *app) printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(a.out, "%s\n", safeJSON(b))
	return err
}

// printJSONLine writes v as one JSON line, for streams. It goes through
// safeJSON.
func (a *app) printJSONLine(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(a.out, "%s\n", safeJSON(b))
	return err
}

// safeJSON escapes the characters of JSON text that encoding/json writes
// as they are, but that can change what a terminal shows: DEL, the C1
// control characters and the bidi controls. It writes each one as a \uXXXX escape
// in its string, so the JSON value does not change. These characters can
// occur only in strings, because the rest of JSON text is ASCII. It keeps
// all other bytes.
func safeJSON(b []byte) []byte {
	var out []byte
	done := 0
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if jsonEscapeRune(r) {
			out = append(out, b[done:i]...)
			out = fmt.Appendf(out, `\u%04x`, r)
			done = i + size
		}
		i += size
	}
	if out == nil {
		return b
	}
	return append(out, b[done:]...)
}

// jsonEscapeRune tells if safeJSON escapes r.
func jsonEscapeRune(r rune) bool {
	return r == 0x7f || r >= 0x80 && r <= 0x9f || r == '\u2028' || r == '\u2029' || unicode.Is(unicode.Bidi_Control, r)
}

type table struct {
	tw *tabwriter.Writer
}

func newTable(w io.Writer, headers ...string) *table {
	t := &table{tw: tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)}
	if len(headers) > 0 {
		fmt.Fprintln(t.tw, strings.Join(headers, "\t"))
	}
	return t
}

// row adds a row. Each column is cleaned, because many values come from a
// guest.
func (t *table) row(cols ...string) {
	for i, c := range cols {
		cols[i] = clean(c)
		if cols[i] == "" {
			cols[i] = "-"
		}
	}
	fmt.Fprintln(t.tw, strings.Join(cols, "\t"))
}

func (t *table) flush() error { return t.tw.Flush() }

// clean makes untrusted text safe for a terminal: it escapes control
// characters, so that a guest cannot send terminal escape sequences through
// a host name or a message. It also escapes the bidi controls and the line
// and paragraph separators, so that a guest cannot change the order of the
// text on the screen.
func clean(s string) string {
	ok := true
	for _, r := range s {
		if cleanRune(r) {
			ok = false
			break
		}
	}
	if ok {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if cleanRune(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// cleanRune tells if clean escapes r.
func cleanRune(r rune) bool {
	switch {
	case r == '\n':
		return false
	case r == unicode.ReplacementChar, unicode.IsControl(r), r == '\u2028', r == '\u2029':
		return true
	}
	return unicode.Is(unicode.Bidi_Control, r)
}

// escapeTerminal makes untrusted text, for example a patch from a sandbox,
// safe for a terminal, and keeps its tabs and new lines. It writes each
// other control character, each bidi control, the line and paragraph
// separators, and each byte that is not valid UTF-8 as an escape sequence:
// \xNN for a byte below 0x80 or a bad byte, else \uNNNN. So a guest cannot
// move the cursor, change the colours, hide text or change the order of
// the text on the screen. It does not change other text.
func escapeTerminal(s string) string {
	b, _ := appendEscaped(nil, []byte(s), true)
	return string(b)
}

// appendEscaped appends src to dst with the escapes of escapeTerminal.
// When final is false, it does not use an incomplete UTF-8 sequence at the
// end of src: it returns it as rest, so that the caller can give it again
// with the next bytes.
func appendEscaped(dst, src []byte, final bool) (out, rest []byte) {
	for len(src) > 0 {
		r, size := utf8.DecodeRune(src)
		switch {
		case r == utf8.RuneError && size <= 1:
			if !final && !utf8.FullRune(src) {
				return dst, src
			}
			dst = fmt.Appendf(dst, `\x%02x`, src[0])
		case !escapeRune(r):
			dst = append(dst, src[:size]...)
		case r < utf8.RuneSelf:
			dst = fmt.Appendf(dst, `\x%02x`, r)
		default:
			dst = fmt.Appendf(dst, `\u%04x`, r)
		}
		src = src[size:]
	}
	return dst, nil
}

// escapeRune tells if escapeTerminal escapes the valid character r.
func escapeRune(r rune) bool {
	switch {
	case r == '\t', r == '\n':
		return false
	case r < 0x20, r == 0x7f, r >= 0x80 && r <= 0x9f, r == '\u2028', r == '\u2029':
		return true
	}
	return unicode.Is(unicode.Bidi_Control, r)
}

// oneLine cleans s and also escapes new lines.
func oneLine(s string) string { return strings.ReplaceAll(clean(s), "\n", `\n`) }

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 5; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < 0:
		return t.Local().Format(time.DateTime)
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute") + " ago"
	case d < 48*time.Hour:
		return plural(int(d/time.Hour), "hour") + " ago"
	case d < 60*24*time.Hour:
		return plural(int(d/(24*time.Hour)), "day") + " ago"
	}
	return t.Local().Format(time.DateOnly)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func strs(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

func join(p *[]string) string { return strings.Join(strs(p), ",") }

func ptr[T any](v T) *T { return &v }

// remarshal converts v to dst through JSON, for example the data of an
// event to an API model.
func remarshal(v, dst any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
