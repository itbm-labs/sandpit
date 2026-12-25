package services

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCLIError(t *testing.T) {
	for _, c := range []struct{ name, in, msg, hint string }{
		{"no output", "", "", ""},
		{"only a message", "Error: boom\n", "boom", ""},
		{"a message and a hint", "Starting sandpitd...\nError: sandpitd stopped at start: exit status 1\nHint: Look at the log: sandpit daemon logs --tail 20\n",
			"sandpitd stopped at start: exit status 1", "Look at the log: sandpit daemon logs --tail 20"},
		{"a message of two lines", "Error: first\n  second\nHint: do this\nmore\n", "first second", "do this"},
		{"the last report counts", "error: npm failed\n#5 DONE\nError: docker buildx failed with exit code 1\nHint: Look at the build output above.\n",
			"docker buildx failed with exit code 1", "Look at the build output above."},
		{"no report", "warning\nthe last line\n\n", "the last line", ""},
		{"control characters", "error: x\x1b[31my\n", "x [31my", ""},
		{"a label in a line", "the error: is here\n", "the error: is here", ""},
	} {
		msg, hint := cliError(strings.Split(c.in, "\n"))
		if msg != c.msg || hint != c.hint {
			t.Errorf("%s: cliError = %q, %q, want %q, %q", c.name, msg, hint, c.msg, c.hint)
		}
	}
}

func TestBuildHint(t *testing.T) {
	const own = "Read the end of the build output, and then try again."
	for _, c := range []struct{ name, in, want string }{
		{"no hint", "", own},
		{"the output of a terminal", "Look at the build output above. Use --keep to keep the builder sandbox.", own},
		{"a builder that is gone", "Check the sandbox: sandpit inspect sandpit-build-9f99f7", own},
		{"a flag of the command", "Run the command again. To keep the builder sandbox and look for the cause, run: sandpit template build --official codex --keep", own},
		{"a hint that helps in the app too", "Check the network connection.", "Check the network connection."},
	} {
		if got := buildHint(c.in); got != c.want {
			t.Errorf("%s: buildHint(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func FuzzCLIError(f *testing.F) {
	f.Add("Error: a\nHint: b\n")
	f.Add("error:\nhint:\n\n\x00\u202e")
	f.Add(strings.Repeat("Error: x\n", 50))
	f.Fuzz(func(t *testing.T, s string) {
		msg, hint := cliError(strings.Split(s, "\n"))
		for _, v := range []string{msg, hint} {
			if !utf8.ValidString(v) || hasControl(v) || len(v) > maxCLIError+3 {
				t.Errorf("cliError(%q) gives the unsafe text %q", s, v)
			}
		}
		if hint != "" && !strings.Contains(strings.ToLower(s), "hint:") {
			t.Errorf("cliError(%q) made the hint %q", s, hint)
		}
	})
}
