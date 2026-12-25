package tui

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// TestReadPatch checks the kinds of the lines and the limits.
func TestReadPatch(t *testing.T) {
	lines, cut, err := readPatch(strings.NewReader("diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1 +1 @@\n-a\n+++ b\n c\n\\ No newline at end of file\n"))
	if err != nil || cut {
		t.Fatalf("cut %v, error %v", cut, err)
	}
	want := []patchKind{patchMeta, patchMeta, patchMeta, patchHunk, patchOld, patchNew, patchText, patchText}
	if len(lines) != len(want) {
		t.Fatalf("%d lines, want %d", len(lines), len(want))
	}
	for i, k := range want {
		if lines[i].kind != k {
			t.Errorf("line %d %q has the kind %d, want %d", i, lines[i].text, lines[i].kind, k)
		}
	}
	lines, cut, err = readPatch(strings.NewReader(strings.Repeat("+a\n", maxPatchLines+1)))
	if err != nil || !cut || len(lines) != maxPatchLines {
		t.Errorf("%d lines, cut %v, error %v", len(lines), cut, err)
	}
	_, cut, err = readPatch(strings.NewReader(strings.Repeat("a", maxPatchBytes+1)))
	if err != nil || !cut {
		t.Errorf("a long line: cut %v, error %v", cut, err)
	}
}

// FuzzReadPatch checks that a patch from a guest gives safe lines in the
// limits.
func FuzzReadPatch(f *testing.F) {
	f.Add([]byte(testPatch))
	f.Add([]byte("diff --git a b\nBinary files differ\n\x1b]0;x\x07\r\xff\n@@"))
	f.Fuzz(func(t *testing.T, data []byte) {
		lines, _, err := readPatch(strings.NewReader(string(data)))
		if err != nil {
			t.Fatal(err)
		}
		if len(lines) > maxPatchLines {
			t.Fatalf("%d lines", len(lines))
		}
		for _, l := range lines {
			if utf8.RuneCountInString(l.text) > maxPatchLine+1 || !utf8.ValidString(l.text) {
				t.Fatalf("the line %q is not in the limits", l.text)
			}
			if i := strings.IndexFunc(l.text, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) }); i >= 0 {
				t.Fatalf("the line %q has a control character", l.text)
			}
			_ = cutLeft(l.text, patchSide)
		}
	})
}
