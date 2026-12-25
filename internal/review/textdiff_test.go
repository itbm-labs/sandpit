package review

import (
	"strings"
	"testing"
)

func TestTextDiff(t *testing.T) {
	for _, tc := range []struct {
		name     string
		old, new []byte
		want     string
	}{
		{"a change", []byte("a\nb\n"), []byte("a\nc\n"), "--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@\n a\n-b\n+c\n"},
		{"a new text", nil, []byte("a\n"), "--- /dev/null\n+++ b/x\n@@ -0,0 +1,1 @@\n+a\n"},
		{"the same", []byte("a"), []byte("a"), ""},
		{"binary", []byte("a"), []byte("a\x00"), "Binary files a/x and b/x differ\n"},
	} {
		if got := string(TextDiff("a/x", "b/x", tc.old, tc.new, 1000)); got != tc.want {
			t.Errorf("%s:\n%s\nwant\n%s", tc.name, got, tc.want)
		}
	}
	got := string(TextDiff("a/x", "b/x", nil, []byte(strings.Repeat("line\n", 100)), 60))
	if len(got) > 150 || !strings.Contains(got, "+line\n\\ The diff has ") {
		t.Errorf("a long diff:\n%s", got)
	}
}
