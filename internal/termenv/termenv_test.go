package termenv

import (
	"maps"
	"strings"
	"testing"
)

func TestFromEnv(t *testing.T) {
	env := map[string]string{
		"TERM":                 "xterm-kitty",
		"COLORTERM":            "truecolor",
		"TERM_PROGRAM":         "iTerm.app",
		"TERM_PROGRAM_VERSION": "3.5.0beta2",
		"HOME":                 "/home/me",
	}
	got := FromEnv(func(k string) string { return env[k] })
	want := map[string]string{"COLORTERM": "truecolor", "TERM_PROGRAM": "iTerm.app", "TERM_PROGRAM_VERSION": "3.5.0beta2"}
	if !maps.Equal(got, want) {
		t.Fatalf("got %v", got)
	}
	if h := Format(got); h != "COLORTERM=truecolor; TERM_PROGRAM=iTerm.app; TERM_PROGRAM_VERSION=3.5.0beta2" {
		t.Fatalf("header %q", h)
	}
	if got := FromEnv(func(string) string { return "" }); len(got) != 0 || Format(got) != None || Format(nil) != "" {
		t.Fatalf("got %v for an empty environment", got)
	}
}

func TestParse(t *testing.T) {
	long := strings.Repeat("a", MaxValue)
	for _, tc := range []struct {
		in   string
		want map[string]string
	}{
		{"", nil},
		{"none", map[string]string{}},
		{" none ", map[string]string{}},
		{"none; none", nil},
		{"COLORTERM=truecolor", map[string]string{"COLORTERM": "truecolor"}},
		{" COLORTERM=24bit ;TERM_PROGRAM=Apple_Terminal;; ", map[string]string{"COLORTERM": "24bit", "TERM_PROGRAM": "Apple_Terminal"}},
		{"TERM_PROGRAM=Some Terminal (x86)", map[string]string{"TERM_PROGRAM": "Some Terminal (x86)"}},
		// Another name never gets into the environment of the guest.
		{"LD_PRELOAD=/tmp/x.so; PATH=/tmp; TERM=vt100", nil},
		{"LD_PRELOAD=/tmp/x.so; COLORTERM=truecolor", map[string]string{"COLORTERM": "truecolor"}},
		// A value that is not valid.
		{"COLORTERM=", nil},
		{"COLORTERM", nil},
		{"COLORTERM=a\x1b[2Jb", nil},
		{"COLORTERM=a\nb", nil},
		{"COLORTERM=$(id)", nil},
		{"COLORTERM=caf\u00e9", nil},
		{"COLORTERM=" + long, map[string]string{"COLORTERM": long}},
		{"COLORTERM=" + long + "a", nil},
		{"COLORTERM=truecolor;" + strings.Repeat(" ", MaxHeader), nil},
	} {
		if got := Parse(tc.in); !maps.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
			t.Errorf("Parse(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// FuzzParse checks that the result of Parse has only known names and valid
// values, and that it keeps its meaning in a second pass.
func FuzzParse(f *testing.F) {
	f.Add("COLORTERM=truecolor; TERM_PROGRAM=iTerm.app; TERM_PROGRAM_VERSION=3.5.0")
	f.Add("TERM_PROGRAM=a;TERM_PROGRAM=b")
	f.Add("=;==;COLORTERM= x")
	f.Add("none")
	f.Fuzz(func(t *testing.T, in string) {
		got := Parse(in)
		for k, v := range got {
			if !known(k) || !validValue(v) {
				t.Fatalf("Parse(%q) gave %q=%q", in, k, v)
			}
		}
		if again := Parse(Format(got)); !maps.Equal(again, got) || (again == nil) != (got == nil) {
			t.Fatalf("Parse(%q) = %v, then %v", in, got, again)
		}
	})
}
