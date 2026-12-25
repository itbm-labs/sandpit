package review

import (
	"bytes"
	"fmt"
)

// textDiffContext is the number of context lines of TextDiff.
const textDiffContext = 3

// TextDiff returns the change of one text from old to new as a unified diff
// with the names oldName and newName. A nil text has the name /dev/null. For
// binary data, it tells only that the data differs. It cuts the diff at the
// end of a line after about limit bytes, and tells so. The names and the texts
// are untrusted.
func TextDiff(oldName, newName string, old, new []byte, limit int) []byte {
	if old == nil {
		oldName = "/dev/null"
	} else {
		oldName = QuotePath(oldName)
	}
	if new == nil {
		newName = "/dev/null"
	} else {
		newName = QuotePath(newName)
	}
	if bytes.Equal(old, new) {
		return nil
	}
	if hasNUL(old) || hasNUL(new) {
		return fmt.Appendf(nil, "Binary files %s and %s differ\n", oldName, newName)
	}
	hunks, _, _ := unified(old, new, textDiffContext)
	out := fmt.Appendf(nil, "--- %s%s\n+++ %s%s\n", oldName, labelTab(oldName), newName, labelTab(newName))
	if len(hunks) <= limit {
		return append(out, hunks...)
	}
	cut := bytes.LastIndexByte(hunks[:limit], '\n') + 1
	out = append(out, hunks[:cut]...)
	return fmt.Appendf(out, "\\ The diff has %d more bytes.\n", len(hunks)-cut)
}
