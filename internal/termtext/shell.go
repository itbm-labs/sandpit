package termtext

import (
	"regexp"
	"strings"
)

// shellSafe matches a word that a shell does not change.
var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)

// ShellWord returns s as one word for a POSIX shell, for a command in a
// message to the user. It does not make s safe to show: use Clean for that.
func ShellWord(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
