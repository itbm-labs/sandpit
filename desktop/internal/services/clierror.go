package services

import "strings"

// maxCLIError is the longest message or hint in bytes that cliError
// returns.
const maxCLIError = 1000

// cliError finds the error report of the CLI at the end of its output: the
// line "Error: <message>" and then the line "Hint: <hint>". A message can
// have more than one line. The output can also hold lines of other
// programs, for example of a build in a sandbox, so the last report counts.
//
// With no report, the message is the last line that is not empty. The texts
// are cleaned.
func cliError(lines []string) (msg, hint string) {
	at := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if _, ok := cutLabel(lines[i], "error"); ok {
			at = i
			break
		}
	}
	if at < 0 {
		for i := len(lines) - 1; i >= 0; i-- {
			if l := cleanText(lines[i], maxCLIError); l != "" {
				return l, ""
			}
		}
		return "", ""
	}
	first, _ := cutLabel(lines[at], "error")
	parts := []string{first}
	for _, l := range lines[at+1:] {
		if h, ok := cutLabel(l, "hint"); ok {
			hint = h
			break
		}
		parts = append(parts, strings.TrimSpace(l))
	}
	return cleanText(strings.Join(strings.Fields(strings.Join(parts, " ")), " "), maxCLIError), cleanText(hint, maxCLIError)
}

// hintBuildOutput is the hint of a failed build when the CLI has no hint for
// the app.
const hintBuildOutput = "Read the end of the build output, and then try again."

// buildHint returns the hint of a failed template build for the app. The CLI
// writes some hints for a terminal: they name the output above, the flag
// --keep, or the builder sandbox, which the CLI has removed at that time. The
// app shows its own hint in their place.
func buildHint(hint string) string {
	for _, s := range []string{"output above", "--keep", "sandpit-build-"} {
		if strings.Contains(hint, s) {
			return hintBuildOutput
		}
	}
	if hint == "" {
		return hintBuildOutput
	}
	return hint
}

// cutLabel returns the text after "<label>: " at the start of a line. The
// case of the label does not matter.
func cutLabel(line, label string) (string, bool) {
	line = strings.TrimSpace(line)
	n := len(label) + 1
	if len(line) < n || line[n-1] != ':' || !strings.EqualFold(line[:n-1], label) {
		return "", false
	}
	return strings.TrimSpace(line[n:]), true
}
