// Package shellquote writes commands that a message shows, so that the user
// can copy them into a shell. A part of a command can be untrusted: the agent
// chooses the names of its branches, and Git accepts "main;touch${IFS}x" as a
// name.
package shellquote

import (
	"runtime"
	"strings"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// Command returns args as a command line for the shell of this system. A
// control character in an argument becomes a visible character.
func Command(args ...string) string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = Word(a)
	}
	return strings.Join(out, " ")
}

// Word returns s as one word for the shell of this system: a POSIX shell, or
// PowerShell and cmd.exe on Windows. It adds quotes only when s needs them.
func Word(s string) string {
	s = termtext.OneLine(s, 0)
	if runtime.GOOS == "windows" {
		return windowsWord(s)
	}
	return posixWord(s)
}

// plain tells if no shell changes s. extra has more characters that are safe.
func plain(s, extra string) bool {
	return s != "" && s[0] != '=' && s[0] != '@' && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("/._-+:@%="+extra, r)
	})
}

func posixWord(s string) string {
	if plain(s, ",") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// windowsWord uses double quotes, which PowerShell and cmd.exe know. In them,
// PowerShell still runs $( ) and reads the backtick, and it reads the
// typographic quotes as quotes. No quotes are safe for these characters in both
// shells, so they become "?". The command then finds no such name.
func windowsWord(s string) string {
	if plain(s, `\`) {
		return s
	}
	return `"` + strings.Map(func(r rune) rune {
		if strings.ContainsRune("$`\"\u2018\u2019\u201a\u201b\u201c\u201d\u201e", r) {
			return '?'
		}
		return r
	}, s) + `"`
}
