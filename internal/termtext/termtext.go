// Package termtext makes untrusted text safe to show on a terminal.
//
// Sandbox names, host names, paths, process names and error messages can
// come from a guest. A guest can put control characters in them, for
// example an escape sequence that moves the cursor, changes the colours or
// writes to the clipboard. It can also put bidi controls in them, which
// change the order of the text on the screen. Clean and OneLine write each
// such character as a visible escape, so the terminal shows it as text and
// does not act on it.
//
// The CLI table output and the terminal dashboard (sandpit tui) use this
// package for all text from the daemon.
package termtext

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Ellipsis ends a text that Clean or OneLine cuts.
const Ellipsis = "…"

// Clean returns s in a form that is safe for a terminal. It keeps new
// lines and all printable characters. It writes each other character in
// the Go escape form, without quotes: C0 and C1 control characters (also
// ESC and tab), DEL, the bidi controls, and the line and paragraph
// separators. For example, ESC becomes \x1b and U+202E becomes \u202e. It
// writes each byte that is not valid UTF-8 as U+FFFD.
//
// When max is more than zero, the result has at most max characters
// (runes). A longer result ends with Ellipsis. Clean does not cut an
// escape in two. When max is zero or less, Clean does not cut the text.
func Clean(s string, max int) string {
	return clean(s, max, false)
}

// OneLine is Clean that also writes each new line as \n. Its result is
// always one line.
func OneLine(s string, max int) string {
	return clean(s, max, true)
}

// clean is Clean, and also OneLine when oneLine is true.
func clean(s string, max int, oneLine bool) string {
	if max <= 0 && safe(s, oneLine) {
		return s
	}
	var b strings.Builder
	n := 0
	limit := max
	if max > 0 {
		// Keep one character for the ellipsis.
		limit = max - utf8.RuneCountInString(Ellipsis)
	}
	for i, r := range s {
		piece := ""
		switch {
		case r == '\n' && oneLine:
			piece = `\n`
		case escape(r):
			q := strconv.QuoteRune(r)
			piece = q[1 : len(q)-1]
		}
		size := 1
		if piece != "" {
			size = len(piece) // An escape is ASCII: one rune for each byte.
		}
		if max > 0 && n+size > limit {
			// Cut only when the rest does not fit with no cut.
			if fits(s[i:], max-n, oneLine) {
				b.WriteString(clean(s[i:], 0, oneLine))
				return b.String()
			}
			b.WriteString(Ellipsis)
			return b.String()
		}
		if piece != "" {
			b.WriteString(piece)
		} else {
			b.WriteRune(r)
		}
		n += size
	}
	return b.String()
}

// fits tells if the cleaned form of s has at most room characters.
func fits(s string, room int, oneLine bool) bool {
	n := 0
	for _, r := range s {
		switch {
		case r == '\n' && oneLine:
			n += 2
		case escape(r):
			q := strconv.QuoteRune(r)
			n += len(q) - 2
		default:
			n++
		}
		if n > room {
			return false
		}
	}
	return true
}

// safe tells if Clean (or OneLine, when oneLine is true) returns s as it
// is.
func safe(s string, oneLine bool) bool {
	for _, r := range s {
		if escape(r) || r == '\n' && oneLine {
			return false
		}
	}
	return true
}

// escape tells if Clean writes r as an escape. A byte that is not valid
// UTF-8 comes as utf8.RuneError, and its escape is U+FFFD itself.
func escape(r rune) bool {
	switch {
	case r == '\n':
		return false
	case r == utf8.RuneError, unicode.IsControl(r), r == '\u2028', r == '\u2029':
		return true
	}
	return unicode.Is(unicode.Bidi_Control, r)
}
