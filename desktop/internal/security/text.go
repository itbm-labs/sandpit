package security

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// CleanText makes untrusted text safe to show or to log. Untrusted text
// comes from a guest, from the daemon or from the CLI. CleanText replaces
// control characters, bidi controls, line and paragraph separators and bad
// UTF-8 with spaces. It cuts the text to at most max bytes and then adds
// "..." to show the cut. It removes the spaces at the start and the end.
func CleanText(s string, max int) string {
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
