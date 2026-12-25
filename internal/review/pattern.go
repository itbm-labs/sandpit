package review

import "strings"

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
