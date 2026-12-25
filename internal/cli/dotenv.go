package cli

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"
)

// maxEnvFile is the largest .env file that the CLI reads.
const maxEnvFile = 1 << 20

// envFileVar is a variable of a .env file.
type envFileVar struct {
	name, value string
	// note tells why the value cannot be used, or is "".
	note string
}

// parseEnvFile reads the variables of a .env file. When a name is there more
// than one time, the last one counts, as in the programs that use these
// files. It returns the variables in the order of the file, and the numbers
// of the lines that it does not understand.
//
// A line is NAME=VALUE, with an optional "export " before it. A value in
// single quotes is literal. In double quotes, the escapes \n, \r, \t, \", \\
// and \$ are possible. A value with quotes can have more than one line. A
// value with no quotes ends at " #". parseEnvFile does not run commands and
// does not put the values of other variables in: a value that needs this has
// a note.
func parseEnvFile(b []byte) (vars []envFileVar, bad []int) {
	b = bytes.TrimPrefix(b, []byte("\ufeff"))
	index := map[string]int{}
	s := string(b)
	for line := 1; s != ""; {
		raw, rest, _ := strings.Cut(s, "\n")
		start := line
		line++
		text := strings.TrimSpace(raw)
		if text == "" || text[0] == '#' {
			s = rest
			continue
		}
		if t, ok := strings.CutPrefix(text, "export"); ok && t != "" && (t[0] == ' ' || t[0] == '\t') {
			text = strings.TrimSpace(t)
		}
		name, val, ok := strings.Cut(text, "=")
		name = strings.TrimSpace(name)
		if !ok || !validEnvName(name) {
			bad = append(bad, start)
			s = rest
			continue
		}
		v := envFileVar{name: name}
		val = strings.TrimSpace(val)
		if val != "" && (val[0] == '\'' || val[0] == '"') {
			// The value starts in s at the first quote after the "=".
			eq := strings.IndexByte(s, '=')
			from := eq + 1 + strings.IndexByte(s[eq+1:], val[0])
			text, expand, n := quotedValue(s[from:])
			if n < 0 {
				bad = append(bad, start)
				s = rest
				continue
			}
			used := s[:from+n]
			line = start + strings.Count(used, "\n") + 1
			tail, after, _ := strings.Cut(s[from+n:], "\n")
			if t := strings.TrimSpace(tail); t != "" && t[0] != '#' {
				bad = append(bad, start)
				s = after
				continue
			}
			v.value, s = text, after
			if expand {
				v.note = "it uses another variable or a command"
			}
		} else {
			if i := strings.Index(val, " #"); i >= 0 {
				val = strings.TrimSpace(val[:i])
			} else if strings.HasPrefix(val, "#") {
				val = ""
			}
			v.value, s = val, rest
			if hasExpansion(val) {
				v.note = "it uses another variable or a command"
			}
		}
		if v.note == "" && strings.HasPrefix(v.value, "op://") {
			v.note = "it is a reference to a password manager"
		}
		if !utf8.ValidString(v.value) || strings.ContainsRune(v.value, 0) {
			bad = append(bad, start)
			continue
		}
		if i, ok := index[name]; ok {
			vars[i] = v
			continue
		}
		index[name] = len(vars)
		vars = append(vars, v)
	}
	return vars, bad
}

// quotedValue reads the value in quotes at the start of s. It returns the
// text, tells if a value in double quotes uses a variable or a command, and
// returns the length of the value with its quotes, or -1 when the end quote
// is not there.
func quotedValue(s string) (text string, expand bool, n int) {
	quote := s[0]
	if quote == '\'' {
		i := strings.IndexByte(s[1:], '\'')
		if i < 0 {
			return "", false, -1
		}
		return s[1 : 1+i], false, i + 2
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch c := s[i]; c {
		case '"':
			return b.String(), expand, i + 1
		case '\\':
			i++
			if i == len(s) {
				return "", false, -1
			}
			switch e := s[i]; e {
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '"', '\\', '$', '`':
				b.WriteByte(e)
			default:
				b.WriteByte('\\')
				b.WriteByte(e)
			}
		default:
			if c == '`' || c == '$' && hasExpansion(s[i:min(i+2, len(s))]) {
				expand = true
			}
			b.WriteByte(c)
		}
	}
	return "", false, -1
}

// hasExpansion tells if a shell or a .env reader changes the text v: it has
// a variable ($NAME or ${NAME}) or a command.
func hasExpansion(v string) bool {
	for i := 0; i < len(v); i++ {
		if v[i] == '`' {
			return true
		}
		if v[i] != '$' || i+1 == len(v) {
			continue
		}
		if c := v[i+1]; c == '{' || c == '(' || c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			return true
		}
	}
	return false
}

// validEnvName tells if s can be the name of a variable.
func validEnvName(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' && i > 0) {
			return false
		}
	}
	return true
}

// linesText names the lines of a file in a message, 5 at most.
func linesText(lines []int) string {
	var out []string
	for i, n := range lines {
		if i == 5 {
			out = append(out, fmt.Sprintf("and %d more", len(lines)-i))
			break
		}
		out = append(out, fmt.Sprint(n))
	}
	if len(lines) == 1 {
		return "line " + out[0]
	}
	return "lines " + strings.Join(out, ", ")
}
