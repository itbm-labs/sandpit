package review

import (
	"errors"
	"strings"
)

// Pattern is a pattern for the files of a folder, with the syntax of a line
// of .gitignore: a pattern with no "/" matches in each folder, and "**"
// matches any number of folders. It does not regard the case of ASCII
// letters.
type Pattern struct{ rule ignoreRule }

// IsPattern tells if s has a character that a pattern needs. A path can also
// have it: "app/[id]" is a usual name of a folder.
func IsPattern(s string) bool { return strings.ContainsAny(s, "*?[") }

// ParsePattern reads a pattern.
func ParsePattern(s string) (Pattern, error) {
	r, ok := parseIgnoreLine(s)
	switch {
	case !ok:
		return Pattern{}, errors.New("the pattern names no file")
	case r.not:
		return Pattern{}, errors.New("a pattern cannot start with \"!\"")
	}
	return Pattern{rule: r}, nil
}

// Match tells if the pattern matches the path rel, which is relative to the
// folder of the pattern. A path in a folder that matches does not match.
func (p Pattern) Match(rel string, isDir bool) bool {
	return p.rule.match(strings.Split(rel, "/"), isDir, true)
}

// Depth returns the number of names of the longest path that the pattern can
// match, or 0 when there is no limit.
func (p Pattern) Depth() int {
	if p.rule.base {
		return 0
	}
	for _, n := range p.rule.names {
		if n == "**" {
			return 0
		}
	}
	return len(p.rule.names)
}

// Ignores tells if the patterns of the .gitignore file data ignore the path
// rel, which is relative to the folder of the file. ok is false when no
// pattern matches: a .gitignore file of a parent folder then decides.
func Ignores(data []byte, rel string, isDir bool) (ignored, ok bool) {
	names := strings.Split(rel, "/")
	rules := parseIgnore(data)
	for i := len(rules) - 1; i >= 0; i-- {
		if rules[i].match(names, isDir, false) {
			return !rules[i].not, true
		}
	}
	return false, false
}
