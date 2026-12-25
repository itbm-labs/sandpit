// Package cloneinfo writes the state of the clone of a sandbox in clone
// mode as text. The daemon, the CLI and the TUI use the same words.
package cloneinfo

import (
	"strconv"
	"strings"
)

// Count returns "1 <one>" or "<n> <many>".
func Count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.Itoa(n) + " " + many
}

// Lost tells what is only on the disk of the sandbox, so that the removal of
// the sandbox deletes it: commits that the host repository does not have,
// files that are not committed, and Git stash entries. It returns "" when
// each number is 0.
func Lost(commits, files, stashes int) string {
	var parts []string
	if commits > 0 {
		parts = append(parts, Count(commits, "commit that is not on the host", "commits that are not on the host"))
	}
	if files > 0 {
		parts = append(parts, Count(files, "file that is not committed", "files that are not committed"))
	}
	if stashes > 0 {
		parts = append(parts, Count(stashes, "Git stash entry", "Git stash entries"))
	}
	return List(parts)
}

// List joins parts as a sentence does: "a", "a and b" or "a, b and c".
func List(parts []string) string {
	if n := len(parts); n > 1 {
		return strings.Join(parts[:n-1], ", ") + " and " + parts[n-1]
	}
	return strings.Join(parts, "")
}

// Short is the text of a table cell for the work of a clone that the user
// did not take yet, for example "2 commits, 1 file". commits are the commits
// that no branch of the user has. It returns "" when there is none.
func Short(commits, files, stashes int) string {
	var parts []string
	if commits > 0 {
		parts = append(parts, Count(commits, "commit", "commits"))
	}
	if files > 0 {
		parts = append(parts, Count(files, "file", "files"))
	}
	if stashes > 0 {
		parts = append(parts, Count(stashes, "stash", "stashes"))
	}
	return strings.Join(parts, ", ")
}
