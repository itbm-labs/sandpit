package workspace

import (
	"bytes"
	"errors"
	"slices"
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
	var out []cfgEntry
	walkGitConfig(b, func(e cfgEntry, _, _ int) { out = append(out, e) })
	return out
}

// walkGitConfig calls f for each variable that parseGitConfig returns. The
// variable is b[start:end]: its name, its value and a comment after it. It
// has no end of the line, except in a value of more than one line.
func walkGitConfig(b []byte, f func(e cfgEntry, start, end int)) {
	p := &cfgParser{b: b}
	if bytes.HasPrefix(b, []byte("\xef\xbb\xbf")) {
		p.i = 3
	}
	// Git accepts a variable before the first section header. Such a
	// variable has no section.
	section := ""
	validSection := true
	comment := false
	for {
		c := p.next()
		if c == '\n' {
			if p.eof {
				return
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
		start := p.i - 1
		e, ok := p.variable(section, c)
		if !ok {
			p.skipLine()
		}
		if validSection {
			f(e, start, lineEnd(b, start, p.i, p.eof))
		}
	}
}

// lineEnd returns the end of a variable that starts at start. next is the
// position after the variable. When eof is not set, the character before it
// is the end of a line.
func lineEnd(b []byte, start, next int, eof bool) int {
	end := next
	if !eof && end > start && b[end-1] == '\n' {
		end--
		if end > start && b[end-1] == '\r' {
			end--
		}
	}
	return end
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
		// alias.<name>, and from Git 2.54 alias.<name>.command.
		return (sub == "" || name == "command") && isAliasCommand(val)
	case "tar":
		// git archive runs the command of a format.
		return sub != "" && name == "command"
	case "gc":
		// git gc, which also runs by itself after other commands.
		return sub == "" && name == "recentobjectshook"
	case "init":
		// git init copies the hooks of this folder, also when it runs again
		// in this repository.
		return sub == "" && name == "templatedir"
	case "imap":
		return name == "tunnel"
	case "instaweb":
		return sub == "" && (name == "httpd" || name == "modulepath")
	case "svn":
		return sub == "" && name == "authorsprog"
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
		case "tocmd", "cccmd", "headercmd", "sendmailcmd":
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

// aliasOptions are the start of an option in a Git alias that runs a
// program, or that writes a file with a given name.
var aliasOptions = []string{"--exec", "--extcmd", "--upload-pack", "--receive-pack", "--open-files-in-pager", "--output", "--template"}

// aliasShortOptions are the short forms of these options, for each Git
// command that has them.
var aliasShortOptions = map[string][]string{
	"rebase":   {"-x"},
	"difftool": {"-x"},
	"grep":     {"-O"},
	"clone":    {"-u", "-c"},
}

// isAliasCommand tells if the value of a Git alias can run a program: a
// shell command ("!"), or a Git command with an option that names a program
// or sets a config value ("-c core.pager=x log").
func isAliasCommand(val string) bool {
	if strings.HasPrefix(val, "!") {
		return true
	}
	fields := strings.Fields(val)
	for i, f := range fields {
		fields[i] = strings.TrimLeft(f, `"'\\`)
	}
	for len(fields) > 0 && slices.Contains([]string{"-p", "--paginate", "-P", "--no-pager"}, fields[0]) {
		fields = fields[1:]
	}
	if len(fields) == 0 {
		return false
	}
	if strings.HasPrefix(fields[0], "-") {
		return true // Another option of git itself, for example -c.
	}
	opts := append(slices.Clone(aliasOptions), aliasShortOptions[fields[0]]...)
	for _, f := range fields[1:] {
		if slices.ContainsFunc(opts, func(o string) bool { return strings.HasPrefix(f, o) }) {
			return true
		}
	}
	return fields[0] == "submodule" && slices.Contains(fields, "foreach") ||
		fields[0] == "bisect" && slices.Contains(fields, "run")
}

// commonPrograms are pagers and editors that people and agents often set.
// They come from the PATH of the host, so the repository cannot replace
// them.
var commonPrograms = []string{"", ":", "cat", "true", "less", "more", "vi", "vim", "nvim", "nano", "emacs"}

// isCommonProgram tells if val is one of commonPrograms with no arguments, or
// less with options that only change the display.
func isCommonProgram(val string) bool {
	if opts, ok := strings.CutPrefix(val, "less "); ok {
		for _, f := range strings.Fields(opts) {
			if len(f) < 2 || f[0] != '-' || strings.Trim(f[1:], "FRSXrfsx") != "" {
				return false
			}
		}
		return true
	}
	return slices.Contains(commonPrograms, val)
}

// isHarmless tells if a dangerous variable has a value that only selects a
// common program, so the guard leaves it as it is: a pager or an editor of
// commonPrograms, an empty credential helper (it clears the list), and the
// filter that "git lfs install" writes.
func isHarmless(e cfgEntry) bool {
	val := strings.TrimSpace(e.value)
	switch e.key {
	case "core.pager", "core.editor", "sequence.editor":
		return isCommonProgram(val)
	case "filter.lfs.clean":
		return val == "git-lfs clean -- %f"
	case "filter.lfs.smudge":
		return val == "git-lfs smudge -- %f" || val == "git-lfs smudge --skip -- %f"
	case "filter.lfs.process":
		return val == "git-lfs filter-process" || val == "git-lfs filter-process --skip"
	}
	section, _, name, _ := splitKey(e.key)
	switch {
	case section == "pager":
		return isCommonProgram(val)
	case section == "credential" && name == "helper":
		return e.hasValue && val == ""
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

// errConfigEdit is the error of editGitConfig when the new file does not have
// the variables that it must have.
var errConfigEdit = errors.New("the Git configuration has a form that Sandpit cannot edit")

// editGitConfig removes each variable of config for which drop returns true,
// and adds the variables of add at the end. All other bytes stay as they are.
// It reads the new file again, and returns an error when a dropped variable
// is still there or when another one changed. config is untrusted.
func editGitConfig(config []byte, drop func(cfgEntry) bool, add []cfgEntry) ([]byte, error) {
	var out []byte
	var want []cfgEntry
	last := 0
	walkGitConfig(config, func(e cfgEntry, start, end int) {
		if !drop(e) {
			want = append(want, e)
			return
		}
		// A line with only this variable goes completely.
		s := start
		for s > last && (config[s-1] == ' ' || config[s-1] == '\t') {
			s--
		}
		if s == 0 || config[s-1] == '\n' {
			start = s
			if end < len(config) && config[end] == '\r' {
				end++
			}
			if end < len(config) && config[end] == '\n' {
				end++
			}
		}
		out = append(out, config[last:start]...)
		last = end
	})
	out = append(out, config[last:]...)
	if len(add) > 0 && len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, '\n')
	}
	out = append(out, writeGitConfig(add)...)
	if !slices.Equal(parseGitConfig(out), append(want, add...)) {
		return nil, errConfigEdit
	}
	return out, nil
}

// writeGitConfig returns a Git config file with the variables es. It leaves
// out a variable with no section.
func writeGitConfig(es []cfgEntry) []byte {
	var out []byte
	section := ""
	for _, e := range es {
		sec, sub, name, ok := splitKey(e.key)
		if !ok {
			continue
		}
		if h := configSection(sec, sub); h != section {
			section = h
			out = append(out, h...)
		}
		out = append(out, '\t')
		out = append(out, name...)
		if e.hasValue {
			out = append(out, " = "...)
			out = append(out, configValue(e.value)...)
		}
		out = append(out, '\n')
	}
	return out
}

// configSection returns the header line of a section.
func configSection(section, sub string) string {
	if sub == "" {
		return "[" + section + "]\n"
	}
	return "[" + section + ` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(sub) + "\"]\n"
}

// configValue returns a value in the quotes and with the escapes of Git.
func configValue(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`).Replace(v) + `"`
}
