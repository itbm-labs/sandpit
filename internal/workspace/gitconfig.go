package workspace

import (
	"bytes"
	"sort"
	"strings"
)

// cfgEntry is one variable of a Git config file. key is canonical:
// "section.subsection.name", with the section and the name in lower case.
type cfgEntry struct {
	key      string
	value    string
	hasValue bool
}

// parseGitConfig parses a Git config file as Git does (config.c). Git
// stops at the first bad line and refuses the file. This parser skips the
// bad line and goes on, so that it never finds fewer variables than Git.
func parseGitConfig(b []byte) []cfgEntry {
	p := &cfgParser{b: b}
	if bytes.HasPrefix(b, []byte("\xef\xbb\xbf")) {
		p.i = 3
	}
	var out []cfgEntry
	// Git accepts a variable before the first section header. Such a
	// variable has no section.
	section := ""
	validSection := true
	comment := false
	for {
		c := p.next()
		if c == '\n' {
			if p.eof {
				return out
			}
			comment = false
			continue
		}
		if comment {
			continue
		}
		if isSpace(c) {
			continue
		}
		if c == '#' || c == ';' {
			comment = true
			continue
		}
		if c == '[' {
			name, ok := p.baseVar()
			if !ok || name == "" {
				validSection = false
				p.skipLine()
				continue
			}
			section, validSection = name+".", true
			continue
		}
		if !isAlpha(c) {
			p.skipLine()
			continue
		}
		e, ok := p.variable(section, c)
		if validSection {
			out = append(out, e)
		}
		if !ok {
			p.skipLine()
		}
	}
}

type cfgParser struct {
	b []byte
	i int
	// eof is set when next returned the end of the input.
	eof bool
	// nl is set when the last character was the end of a line.
	nl bool
}

// next returns the next character. CR LF and the end of the input are
// '\n'.
func (p *cfgParser) next() byte {
	if p.i >= len(p.b) {
		p.eof, p.nl = true, true
		return '\n'
	}
	c := p.b[p.i]
	p.i++
	if c == '\r' && p.i < len(p.b) && p.b[p.i] == '\n' {
		p.i++
		c = '\n'
	}
	p.nl = c == '\n'
	return c
}

// skipLine goes to the start of the next line.
func (p *cfgParser) skipLine() {
	for !p.nl {
		p.next()
	}
}

// baseVar reads a section header after "[".
func (p *cfgParser) baseVar() (string, bool) {
	var name []byte
	for {
		c := p.next()
		if p.eof {
			return "", false
		}
		if c == ']' {
			return string(name), true
		}
		if isSpace(c) {
			return p.extendedBaseVar(name, c)
		}
		if !isKeyChar(c) && c != '.' {
			return "", false
		}
		name = append(name, lower(c))
	}
}

// extendedBaseVar reads ` "subsection"]`. The subsection keeps its case.
func (p *cfgParser) extendedBaseVar(name []byte, c byte) (string, bool) {
	for {
		if c == '\n' {
			return "", false
		}
		c = p.next()
		if !isSpace(c) {
			break
		}
	}
	if c != '"' {
		return "", false
	}
	name = append(name, '.')
	for {
		c := p.next()
		if c == '\n' {
			return "", false
		}
		if c == '"' {
			break
		}
		if c == '\\' {
			c = p.next()
			if c == '\n' {
				return "", false
			}
		}
		name = append(name, c)
	}
	if p.next() != ']' {
		return "", false
	}
	return string(name), true
}

// variable reads "name [= value]". first is the first letter of the name.
func (p *cfgParser) variable(section string, first byte) (cfgEntry, bool) {
	name := []byte{lower(first)}
	var c byte
	for {
		c = p.next()
		if p.eof || !isKeyChar(c) {
			break
		}
		name = append(name, lower(c))
	}
	for c == ' ' || c == '\t' {
		c = p.next()
	}
	e := cfgEntry{key: section + string(name)}
	if c == '\n' {
		return e, true
	}
	if c != '=' {
		return e, false
	}
	e.value, e.hasValue = p.value(), true
	return e, true
}

// value reads a value up to the end of the line. Unlike Git, it accepts
// unknown escape sequences and an open quote at the end of the line.
func (p *cfgParser) value() string {
	var v []byte
	quote, comment := false, false
	trim := -1
	for {
		c := p.next()
		if c == '\n' {
			if trim >= 0 && !quote {
				v = v[:trim]
			}
			return string(v)
		}
		if comment {
			continue
		}
		if isSpace(c) && !quote {
			if len(v) > 0 {
				if trim < 0 {
					trim = len(v)
				}
				v = append(v, c)
			}
			continue
		}
		if !quote && (c == ';' || c == '#') {
			comment = true
			continue
		}
		trim = -1
		if c == '\\' {
			c = p.next()
			switch c {
			case '\n':
				if p.eof {
					return string(v)
				}
				continue
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			case 'n':
				c = '\n'
			}
			v = append(v, c)
			continue
		}
		if c == '"' {
			quote = !quote
			continue
		}
		v = append(v, c)
	}
}

func isSpace(c byte) bool   { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
func isAlpha(c byte) bool   { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isKeyChar(c byte) bool { return isAlpha(c) || (c >= '0' && c <= '9') || c == '-' }

func lower(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// splitKey splits a canonical key into section, subsection and name.
func splitKey(key string) (section, sub, name string, ok bool) {
	i := strings.IndexByte(key, '.')
	j := strings.LastIndexByte(key, '.')
	if i < 0 || j == len(key)-1 {
		return "", "", "", false
	}
	section, name = key[:i], key[j+1:]
	if j > i {
		sub = key[i+1 : j]
	}
	return section, sub, name, true
}

// isDangerous tells if a config variable can make Git run a command, or
// make Git write files outside the work tree (core.worktree).
func isDangerous(e cfgEntry) bool {
	section, sub, name, ok := splitKey(e.key)
	if !ok {
		return false
	}
	val := strings.TrimSpace(e.value)
	switch section {
	case "core":
		if sub != "" {
			return false
		}
		switch name {
		case "fsmonitor":
			// A boolean selects the built-in monitor. Any other value is
			// a command.
			return e.hasValue && !isBool(val)
		case "hookspath", "sshcommand", "pager", "editor", "askpass", "gitproxy", "alternaterefscommand":
			return true
		case "worktree":
			// Any value: a relative path is relative to the Git directory,
			// so "../.." leaves the work tree too. Git then reads and writes
			// files in that folder.
			return true
		}
	case "credential":
		return name == "helper"
	case "diff":
		return (sub == "" && name == "external") || (sub != "" && (name == "textconv" || name == "command"))
	case "filter":
		return sub != "" && (name == "clean" || name == "smudge" || name == "process")
	case "merge":
		return sub != "" && name == "driver"
	case "mergetool", "difftool", "guitool":
		return sub != "" && (name == "cmd" || name == "path")
	case "sequence":
		return sub == "" && name == "editor"
	case "gpg":
		return name == "program" || (strings.EqualFold(sub, "ssh") && name == "defaultkeycommand")
	case "uploadpack":
		return sub == "" && name == "packobjectshook"
	case "include":
		return sub == "" && name == "path"
	case "includeif":
		return sub != "" && name == "path"
	case "alias":
		return sub == "" && strings.HasPrefix(val, "!")
	case "remote":
		// remote.<name>.vcs selects the remote helper git-remote-<vcs>,
		// which Git runs for each fetch and push of the remote.
		return sub != "" && (name == "uploadpack" || name == "receivepack" || name == "vcs")
	case "protocol":
		// "always" and "user" let the ext:: transport run commands.
		v := strings.ToLower(val)
		return name == "allow" && (sub == "" || strings.EqualFold(sub, "ext")) && (v == "always" || v == "user")
	case "pager":
		// pager.<command> is a boolean or a pager command.
		return sub == "" && e.hasValue && !isBool(val)
	case "interactive":
		return sub == "" && name == "difffilter"
	case "sendemail":
		switch name {
		case "tocmd", "cccmd", "sendmailcmd":
			return true
		case "smtpserver":
			return strings.HasPrefix(val, "/") || strings.HasPrefix(val, "~")
		}
	case "submodule":
		return sub != "" && name == "update" && strings.HasPrefix(val, "!")
	case "trailer":
		return sub != "" && (name == "command" || name == "cmd")
	case "hook":
		return sub != "" && name == "command"
	case "browser", "man":
		return sub != "" && (name == "cmd" || name == "path")
	case "lfs":
		return (strings.HasPrefix(sub, "customtransfer.") && name == "path") ||
			(strings.HasPrefix(sub, "extension.") && (name == "clean" || name == "smudge"))
	}
	return false
}

// isBool tells if Git reads v as a boolean.
func isBool(v string) bool {
	switch strings.ToLower(v) {
	case "", "true", "false", "yes", "no", "on", "off":
		return true
	}
	if v == "" {
		return false
	}
	s := strings.TrimPrefix(strings.TrimPrefix(v, "-"), "+")
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			// Git also accepts a unit suffix (k, m, g).
			if i == len(s)-1 && strings.ContainsRune("kKmMgG", rune(s[i])) && i > 0 {
				return true
			}
			return false
		}
	}
	return true
}

// GitIgnoreCase tells if config, the content of a Git configuration file,
// sets core.ignoreCase: the patterns of .gitignore then ignore case. config
// is untrusted.
func GitIgnoreCase(config []byte) bool {
	v := ""
	for _, e := range parseGitConfig(config) {
		if e.key == "core.ignorecase" {
			v = gitBool(e)
		}
	}
	return v == "true"
}

// GitSHA256 tells if config, the content of a Git configuration file, sets
// SHA-256 as the hash of the object IDs of the repository. config is
// untrusted.
func GitSHA256(config []byte) bool {
	format := ""
	for _, e := range parseGitConfig(config) {
		if e.key == "extensions.objectformat" {
			// The last value wins, as in Git.
			format = oneOf(e, "sha1", "sha256")
		}
	}
	return format == "sha256"
}

// dangerousEntries returns the variables that can run commands or move
// the work tree.
func dangerousEntries(config []byte) []cfgEntry {
	var out []cfgEntry
	for _, e := range parseGitConfig(config) {
		if isDangerous(e) {
			out = append(out, e)
		}
	}
	return out
}

func dangerousKeys(config []byte) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range dangerousEntries(config) {
		if !seen[e.key] {
			seen[e.key] = true
			out = append(out, e.key)
		}
	}
	sort.Strings(out)
	return out
}
