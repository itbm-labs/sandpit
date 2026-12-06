package review

import "strings"

// QuotePath quotes a path for a header line of a patch, as Git does with
// core.quotePath on (its C-style quoting). When p has no control byte, no
// byte of 0x7f or more, no double quote and no backslash, QuotePath gives p
// with no change. Otherwise it gives p in double quotes, with these escapes:
// \a, \b, \t, \n, \v, \f, \r, \" and \\, and a backslash and three octal
// digits for each other such byte.
//
// The quoted form is printable ASCII, so a name from the guest cannot add a
// line to the patch, or send a control sequence to a terminal. "git apply"
// reads the quoted form back.
func QuotePath(p string) string {
	if !needsQuote(p) {
		return p
	}
	return `"` + cEscape(p) + `"`
}

// needsQuote tells if QuotePath must quote p.
func needsQuote(p string) bool {
	for i := 0; i < len(p); i++ {
		if c := p[i]; c < 0x20 || c >= 0x7f || c == '"' || c == '\\' {
			return true
		}
	}
	return false
}

// cEscape gives p with the escapes of QuotePath, but with no double quotes
// around it.
func cEscape(p string) string {
	if !needsQuote(p) {
		return p
	}
	var b strings.Builder
	b.Grow(len(p) + 8)
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch c {
		case '\a':
			b.WriteString(`\a`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\v':
			b.WriteString(`\v`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		default:
			if c < 0x20 || c >= 0x7f {
				b.WriteByte('\\')
				b.WriteByte('0' + c>>6)
				b.WriteByte('0' + c>>3&7)
				b.WriteByte('0' + c&7)
			} else {
				b.WriteByte(c)
			}
		}
	}
	return b.String()
}
