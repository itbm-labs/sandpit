package notifier

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// sentence makes a sentence of an error text: a capital letter at the
// start and a full stop at the end.
func sentence(s string) string {
	r, size := utf8.DecodeRuneInString(s)
	if size == 0 {
		return ""
	}
	return strings.TrimRight(string(unicode.ToUpper(r))+s[size:], ".") + "."
}
