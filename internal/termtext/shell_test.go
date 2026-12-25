package termtext

import "testing"

func TestShellWord(t *testing.T) {
	for in, want := range map[string]string{
		"/data/a-b_c.d": "/data/a-b_c.d",
		"":              "''",
		"/my data":      "'/my data'",
		"it's":          `'it'\''s'`,
		"$(id)":         "'$(id)'",
		"a\nb":          "'a\nb'",
	} {
		if got := ShellWord(in); got != want {
			t.Errorf("ShellWord(%q) = %s, want %s", in, got, want)
		}
	}
}
