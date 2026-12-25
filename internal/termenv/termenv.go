// Package termenv has the environment variables that describe the terminal
// of a user, and the header that carries them from a client to the daemon.
//
// A program that draws in a terminal reads these variables to find the
// colours and the features of the terminal. The terminal is on the computer
// of the client, so the client sends them, and the guest agent gives them to
// the sessions that have a terminal.
//
// TERM is not one of them. The template can be without the terminfo entry
// of the terminal, and then a program such as vim or less fails. So the
// guest agent sets TERM itself (xterm-256color), and each terminal of today
// accepts that entry.
package termenv

import "strings"

// Header is the name of the request header.
const Header = "Sandpit-Terminal"

// None is the header of a client whose terminal has none of the variables.
// Such a client replaces the values of an earlier client. A client that does
// not send the header, for example a script, keeps them.
const None = "none"

// Names are the variables, in the order of the header.
var Names = []string{"COLORTERM", "TERM_PROGRAM", "TERM_PROGRAM_VERSION"}

// Limits of the header.
const (
	// MaxValue is the longest value of a variable.
	MaxValue = 64
	// MaxHeader is the longest header that Parse reads.
	MaxHeader = 512
)

// FromEnv returns the variables that getenv has. A value that cannot be in
// the header is left out.
func FromEnv(getenv func(string) string) map[string]string {
	out := map[string]string{}
	for _, name := range Names {
		if v := getenv(name); validValue(v) {
			out[name] = v
		}
	}
	return out
}

// Format returns the header for the variables, for example
// "COLORTERM=truecolor; TERM_PROGRAM=iTerm.app". Other names, and values that
// cannot be in the header, are left out. The result is None when no variable
// remains, and empty when env is nil.
func Format(env map[string]string) string {
	if env == nil {
		return ""
	}
	var parts []string
	for _, name := range Names {
		if v := env[name]; validValue(v) {
			parts = append(parts, name+"="+v)
		}
	}
	if len(parts) == 0 {
		return None
	}
	return strings.Join(parts, "; ")
}

// Parse reads the header. It ignores each part that it does not know or that
// is not valid, because the variables only help a program to draw better:
// they are never a reason to refuse a request. The result is nil when no
// variable remains, and an empty map that is not nil for None.
func Parse(header string) map[string]string {
	if header == "" || len(header) > MaxHeader {
		return nil
	}
	if strings.TrimSpace(header) == None {
		return map[string]string{}
	}
	var out map[string]string
	for part := range strings.SplitSeq(header, ";") {
		name, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || !known(name) || !validValue(v) {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = v
	}
	return out
}

func known(name string) bool {
	for _, n := range Names {
		if n == name {
			return true
		}
	}
	return false
}

// validValue tells if v can be a value: 1 to MaxValue letters, digits, inner
// spaces and characters of "._+:/()-". The names and the versions of
// terminals need no other character.
func validValue(v string) bool {
	if v == "" || len(v) > MaxValue || v[0] == ' ' || v[len(v)-1] == ' ' {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte(" ._+:/()-", c) >= 0:
		default:
			return false
		}
	}
	return true
}
