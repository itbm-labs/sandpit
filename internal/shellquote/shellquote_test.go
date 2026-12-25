package shellquote

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestWord(t *testing.T) {
	for _, tc := range []struct{ in, posix, windows string }{
		{"", "''", `""`},
		{"main", "main", "main"},
		{"/a/b-1_c.d", "/a/b-1_c.d", "/a/b-1_c.d"},
		{`C:\src\app`, `'C:\src\app'`, `C:\src\app`},
		{"/my src/app", "'/my src/app'", `"/my src/app"`},
		{"it's", `'it'\''s'`, `"it's"`},
		{"main;touch${IFS}/tmp/x", "'main;touch${IFS}/tmp/x'", `"main;touch?{IFS}/tmp/x"`},
		{"a$(id)", "'a$(id)'", `"a?(id)"`},
		{"a`id`", "'a`id`'", `"a?id?"`},
		{"a&b|c", "'a&b|c'", `"a&b|c"`},
		{`a"b`, `'a"b'`, `"a?b"`},
		{"a\u201d;b", "'a\u201d;b'", `"a?;b"`},
		{"~me", "'~me'", `"~me"`},
		{"=ls", "'=ls'", `"=ls"`},
	} {
		if got := posixWord(tc.in); got != tc.posix {
			t.Errorf("posixWord(%q) = %s, want %s", tc.in, got, tc.posix)
		}
		if got := windowsWord(tc.in); got != tc.windows {
			t.Errorf("windowsWord(%q) = %s, want %s", tc.in, got, tc.windows)
		}
	}
	if got := Command("git", "-C", "/src", "merge", "a\x1b[2Jb\nc"); strings.ContainsAny(got, "\x1b\n") {
		t.Errorf("Command = %q", got)
	}
}

// FuzzPosixWord compares the word with the one that sh reads.
func FuzzPosixWord(f *testing.F) {
	for _, s := range []string{"", "a b", "it's", "$(id)", "`id`", "a\\", "main;touch${IFS}x", "-n", "=a", "~"} {
		f.Add(s)
	}
	sh, err := exec.LookPath("sh")
	if err != nil || runtime.GOOS == "windows" {
		f.Skip("no POSIX shell")
	}
	f.Fuzz(func(t *testing.T, s string) {
		if strings.ContainsRune(s, 0) {
			return
		}
		out, err := exec.Command(sh, "-c", "printf %s. "+posixWord(s)).Output()
		if err != nil || string(out) != s+"." {
			t.Errorf("the shell reads %q as %q, %v", posixWord(s), out, err)
		}
	})
}
