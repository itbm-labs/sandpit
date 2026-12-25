package termlog

import (
	"strings"
	"testing"
)

func BenchmarkRecorder(b *testing.B) {
	for _, bc := range []struct {
		name, text string
		cols, rows int
	}{
		{"lines", "the quick brown fox jumps over the lazy dog\r\n", 120, 40},
		{"short lines", "y\r\n", 120, 40},
		{"redraw", "\x1b[2K\x1b[1A\x1b[2K\x1b[1A\x1b[G\x1b[32m*\x1b[0m Writing the text of the answer\r\n> \r\n", 120, 40},
		{"redraw all", "\x1b[2J\x1b[3J\x1b[H" + strings.Repeat("a line of the answer\r\n", 200), 120, 40},
		{"large screen", "\n\x1b[L\x1b[M\x1b[9999S", MaxCols, MaxRows},
	} {
		b.Run(bc.name, func(b *testing.B) {
			r := New(bc.cols, bc.rows, func(string) {})
			text := []byte(strings.Repeat(bc.text, 1+(32<<10)/len(bc.text)))
			b.SetBytes(int64(len(text)))
			for b.Loop() {
				_, _ = r.Write(text)
			}
		})
	}
}
