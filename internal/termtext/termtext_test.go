package termtext

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestClean(t *testing.T) {
	tests := map[string]string{
		"":                      "",
		"plain":                 "plain",
		"two\nlines":            "two\nlines",
		"esc\x1b[2Jx":           `esc\x1b[2Jx`,
		"bell\a":                `bell\a`,
		"osc\x1b]52;c;AAAA\x07": `osc\x1b]52;c;AAAA\a`,
		"c1\u009bcsi":           `c1\u009bcsi`,
		"bad\xffutf8":           "bad\ufffdutf8",
		"tab\tcr\r":             `tab\tcr\r`,
		"del\x7f":               `del\x7f`,
		"nul\x00":               `nul\x00`,
		"unicode é ü 日本":        "unicode é ü 日本",
		"rlo\u202etxt.exe":      `rlo\u202etxt.exe`,
		"lri\u2066x\u2069":      `lri\u2066x\u2069`,
		"line\u2028sep":         `line\u2028sep`,
		"para\u2029sep":         `para\u2029sep`,
		"replacement \ufffd":    "replacement \ufffd",
	}
	for in, want := range tests {
		if got := Clean(in, 0); got != want {
			t.Errorf("Clean(%q, 0) = %q, want %q", in, got, want)
		}
		wantOne := strings.ReplaceAll(want, "\n", `\n`)
		if got := OneLine(in, 0); got != wantOne {
			t.Errorf("OneLine(%q, 0) = %q, want %q", in, got, wantOne)
		}
	}
}

func TestCleanMax(t *testing.T) {
	tests := []struct {
		in   string
		max  int
		want string
		one  string
	}{
		{"short", 10, "short", "short"},
		{"exactly10!", 10, "exactly10!", "exactly10!"},
		{"eleven char", 10, "eleven ch…", "eleven ch…"},
		{"日本語のテキストです", 5, "日本語の…", "日本語の…"},
		// An escape is not cut in two.
		{"abcdefg\x1b", 10, "abcdefg…", "abcdefg…"},
		{"abcdef\x1b", 10, `abcdef\x1b`, `abcdef\x1b`},
		{"a\nb", 3, "a\nb", "a…"},
		{"x", 1, "x", "x"},
		{"xy", 1, "…", "…"},
		{"\x1b", 1, "…", "…"},
		{"abc", -1, "abc", "abc"},
	}
	for _, tt := range tests {
		if got := Clean(tt.in, tt.max); got != tt.want {
			t.Errorf("Clean(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
		}
		if got := OneLine(tt.in, tt.max); got != tt.one {
			t.Errorf("OneLine(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.one)
		}
	}
}

// TestCleanSameString checks that safe text comes back with no copy.
func TestCleanSameString(t *testing.T) {
	s := strings.Repeat("safe text ", 10)
	if got := Clean(s, 0); got != s {
		t.Fatalf("Clean changed safe text")
	}
	if got := OneLine("one line", 0); got != "one line" {
		t.Fatalf("OneLine = %q", got)
	}
}

// FuzzClean checks that no control character, no DEL, no ESC, no C1
// character and no bidi control of the input reaches the terminal, and
// that the result respects the limit. Daemon and guest text goes through
// Clean and OneLine before the CLI and the dashboard show it.
func FuzzClean(f *testing.F) {
	for _, s := range []string{"", "a\x1b[31mred", "\x9b31m", "\u009b2J", "\xff\xfe", "ok\n", "\u202etxt.exe",
		"\x1b]52;c;AAAA\x07", "é\n日本\t", "\xe2\x80", "\x7f", "\u2066x\u2069"} {
		f.Add(s, 0)
		f.Add(s, 4)
	}
	f.Fuzz(func(t *testing.T, s string, max int) {
		if max > 1<<16 {
			max = 1 << 16
		}
		for _, oneLine := range []bool{false, true} {
			out := Clean(s, max)
			if oneLine {
				out = OneLine(s, max)
			}
			if !utf8.ValidString(out) {
				t.Fatalf("result of %q (max %d) is not valid UTF-8: %q", s, max, out)
			}
			for _, r := range out {
				if r == '\n' && !oneLine {
					continue
				}
				if unicode.IsControl(r) || r == 0x1b || r == 0x7f || r >= 0x80 && r <= 0x9f {
					t.Fatalf("result of %q (max %d, one line %v) = %q has the control character %U", s, max, oneLine, out, r)
				}
				if unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
					t.Fatalf("result of %q (max %d, one line %v) = %q has the character %U", s, max, oneLine, out, r)
				}
			}
			if max > 0 && utf8.RuneCountInString(out) > max {
				t.Fatalf("result of %q has %d characters, more than %d: %q", s, utf8.RuneCountInString(out), max, out)
			}
			if oneLine && strings.Contains(out, "\n") {
				t.Fatalf("OneLine(%q, %d) has a new line", s, max)
			}
			// With no limit, safe text does not change.
			if max <= 0 && safe(s, oneLine) && out != s {
				t.Fatalf("safe text %q changed to %q", s, out)
			}
			// A cut result is a prefix of the full result and the ellipsis.
			full := clean(s, 0, oneLine)
			if out != full {
				prefix, ok := strings.CutSuffix(out, Ellipsis)
				if !ok || !strings.HasPrefix(full, prefix) {
					t.Fatalf("cut result %q of %q is not a prefix of %q and the ellipsis", out, s, full)
				}
			}
		}
	})
}
