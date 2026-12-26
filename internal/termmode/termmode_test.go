package termmode

import (
	"bytes"
	"math/rand/v2"
	"strings"
	"testing"
)

func track(out string) *Tracker {
	t := &Tracker{}
	_, _ = t.Write([]byte(out))
	return t
}

func TestUndoAndRestore(t *testing.T) {
	tests := []struct {
		name, out, undo, restore string
	}{
		{"text", "hello\r\n\x1b[2J\x1b[3;4H\x1b]0;title\x07é日本\u0085", "", ""},
		{"alternate screen", "\x1b[?1049h", "\x1b[?1049l", "\x1b[?1049h"},
		{"old alternate screens", "\x1b[?47h\x1b[?1047h", "\x1b[?47l", "\x1b[?47h"},
		{"left alternate screen", "\x1b[?1049h\x1b[?1049l", "", ""},
		{"mouse", "\x1b[?1000h\x1b[?1002;1003;1006h\x1b[?1002l", "\x1b[?1000l\x1b[?1003l\x1b[?1006l", "\x1b[?1000h\x1b[?1003h\x1b[?1006h"},
		{"focus, paste and colour scheme", "\x1b[?2004h\x1b[?1004h\x1b[?2031h", "\x1b[?1004l\x1b[?2004l\x1b[?2031l", "\x1b[?1004h\x1b[?2004h\x1b[?2031h"},
		{"cursor and autowrap", "\x1b[?25l\x1b[?7l", "\x1b[?7h\x1b[?25h", "\x1b[?7l\x1b[?25l"},
		{"shown cursor", "\x1b[?25l\x1b[?25h", "", ""},
		{"synchronised output", "\x1b[?2026h", "\x1b[?2026l", "\x1b[?2026h"},
		{"unknown modes", "\x1b[?12h\x1b[?9999h\x1b[7h", "", ""},
		{"kitty push", "\x1b[>1u\x1b[>5u", "\x1b[<2u", "\x1b[>1u\x1b[>5u"},
		{"kitty pop", "\x1b[>1u\x1b[>5u\x1b[<u", "\x1b[<1u", "\x1b[>1u"},
		{"kitty pop all", "\x1b[>1u\x1b[<9u", "", ""},
		{"kitty set", "\x1b[=5u\x1b[=1;3u\x1b[=8;2u", "\x1b[=0;1u", "\x1b[=12;1u"},
		{"kitty set and push", "\x1b[=5;1u\x1b[>1u", "\x1b[<1u\x1b[=0;1u", "\x1b[=5;1u\x1b[>1u"},
		{"kitty query", "\x1b[?u", "", ""},
		{"kitty on both screens", "\x1b[>1u\x1b[?1049h\x1b[>3u", "\x1b[<1u\x1b[?1049l\x1b[<1u", "\x1b[>1u\x1b[?1049h\x1b[>3u"},
		{"modifyOtherKeys", "\x1b[>4;2m", "\x1b[>4m", "\x1b[>4;2m"},
		{"modifyOtherKeys off", "\x1b[>4;2m\x1b[>4m\x1b[>4;1m\x1b[>4n\x1b[>4;1m\x1b[>4;0m", "", ""},
		{"scroll region", "\x1b[2;20r", "\x1b7\x1b[r\x1b8", "\x1b[2;20r"},
		{"scroll region from the top", "\x1b[;20r", "\x1b7\x1b[r\x1b8", "\x1b[1;20r"},
		{"scroll region on the alternate screen", "\x1b[?1049h\x1b[5r", "\x1b[r\x1b[?1049l", "\x1b[?1049h\x1b[5;r"},
		{"scroll region off", "\x1b[2;20r\x1b[r\x1b[2;3r\x1b[1r", "", ""},
		{"restore of private modes", "\x1b[?1049r", "", ""},
		{"attributes", "\x1b[1mbold", "\x1b[0m", ""},
		{"attributes off", "\x1b[1mbold\x1b[m \x1b[31mred\x1b[1;0m", "", ""},
		{"colour 0", "\x1b[38;5;0m", "\x1b[0m", ""},
		{"RGB colour", "\x1b[0;48;2;0;0;0m", "\x1b[0m", ""},
		{"colour with sub-parameters", "\x1b[38:2::0:0:0m", "\x1b[0m", ""},
		{"colour, then off", "\x1b[38;5;1;0m", "", ""},
		{"cursor style", "\x1b[5 q", "\x1b[0 q", "\x1b[5 q"},
		{"cursor style off", "\x1b[5 q\x1b[ q", "", ""},
		{"title stack", "\x1b[22;0;0t\x1b[22;2t", "\x1b[23;2t\x1b[23;0t", "\x1b[22;0t\x1b[22;2t"},
		{"title pop", "\x1b[22t\x1b[23;0;0t\x1b[23t", "", ""},
		{"size query", "\x1b[14t\x1b[18t", "", ""},
		{"keypad and cursor keys", "\x1b[?1h\x1b=", "\x1b[?1l\x1b>", "\x1b[?1h\x1b="},
		{"insert and new line", "\x1b[4;20h", "\x1b[4l\x1b[20l", "\x1b[4h\x1b[20h"},
		{"line drawing", "\x1b(0\x1b)0\x0e", "\x1b(B\x1b)B\x0f", "\x1b(0\x1b)0\x0e"},
		{"line drawing off", "\x1b(0qqq\x1b(B\x0e\x0f", "", ""},
		{"origin", "\x1b[?6h", "\x1b[?6l", "\x1b[?6h"},
		{"link", "\x1b]8;id=1;https://example.com\x1b\\text", "\x1b]8;;\x1b\\", ""},
		{"link off", "\x1b]8;;https://example.com\x07text\x1b]8;;\x07", "", ""},
		{"progress", "\x1b]9;4;3;0\x07", "\x1b]9;4;0\x1b\\", ""},
		{"progress off", "\x1b]9;4;1;50\x07\x1b]9;4;0\x07\x1b]9;a message\x07", "", ""},
		{"colours", "\x1b]12;#ff0000\x07\x1b]11;?\x07\x1b]10;red\x1b\\\x1b]110\x07", "\x1b]112\x1b\\", ""},
		{"full reset", "\x1b[?1049h\x1b[?1000h\x1b[>1u\x1bc", "", ""},
		{"soft reset", "\x1b[?25l\x1b[1m\x1b[?1h\x1b[2;3r\x1b[!p", "", ""},
		{"C1 controls", "\u009b?1004h", "\x1b[?1004l", "\x1b[?1004h"},
		{"modes in a string", "\x1b]0;\u009b?1004h\x07\x1bP\x07[?1004h\x1b\\\x1b_[?25l\x1b\\", "", ""},
		{"sequence that ends a string", "\x1b]0;title\x1b[?1004h", "\x1b[?1004l", "\x1b[?1004h"},
		{"controls in a sequence", "\x1b[?10\r\n04h", "\x1b[?1004l", "\x1b[?1004h"},
		{"cancelled sequence", "\x1b[?1004\x18h\x1b[?1004\x1b[?2004h", "\x1b[?2004l", "\x1b[?2004h"},
		{"part of a sequence", "\x1b[?25l\x1b[?10", "\x18\x1b[?25h", "\x1b[?25l\x1b[?10"},
		{"part of an escape", "\x1b(", "\x18", "\x1b("},
		{"part of a string", "\x1b]52;c;QUJD", "\x18\x1b\\", "\x1b]7777;"},
		{"part of the end of a string", "\x1bPabc\x1b", "\x18\x1b\\", "\x1b^\x1b"},
		{"part of a character", "\xc2", "", "\xc2"},
		{"huge numbers", "\x1b[>99999999999999999999u\x1b[99999999999999999999;1r", "\x1b7\x1b[r\x1b8\x1b[<1u", "\x1b[>65535u\x1b[65535;1r"},
		{"long sequence", "\x1b[" + strings.Repeat("0", 2*maxSeq) + "?1004h", "", ""},
		{"many parameters", "\x1b[?" + strings.Repeat("1;", 40) + "1004h", "", ""},
	}
	for _, tt := range tests {
		tr := track(tt.out)
		if got := string(tr.Undo()); got != tt.undo {
			t.Errorf("%s: Undo = %q, want %q", tt.name, got, tt.undo)
		}
		if got := string(tr.Restore()); got != tt.restore {
			t.Errorf("%s: Restore = %q, want %q", tt.name, got, tt.restore)
		}
		// The result does not depend on the parts that the output comes in.
		one := &Tracker{}
		for i := range len(tt.out) {
			_, _ = one.Write([]byte{tt.out[i]})
		}
		if got := string(one.Undo()); got != tt.undo {
			t.Errorf("%s: Undo after single bytes = %q, want %q", tt.name, got, tt.undo)
		}
	}
}

func TestAlternate(t *testing.T) {
	if track("x").Alternate() || !track("\x1b[?1049h").Alternate() {
		t.Error("Alternate is not correct")
	}
}

// TestLimits checks that the state stays small.
func TestLimits(t *testing.T) {
	tr := &Tracker{}
	for range 1000 {
		_, _ = tr.Write([]byte("\x1b[>1u\x1b[22;0t\x1b]0;" + strings.Repeat("x", 1000)))
	}
	if len(tr.seq) > maxSeq || cap(tr.seq) > 2*maxSeq || len(tr.titles) > maxDepth || len(tr.keys[0].saved) > maxDepth {
		t.Errorf("the state is too large: %d, %d, %d", cap(tr.seq), len(tr.titles), len(tr.keys[0].saved))
	}
	if n := len(tr.Undo()); n > 1000 {
		t.Errorf("Undo has %d bytes", n)
	}
}

// FuzzTracker checks that Undo clears each mode that the output sets, that
// Restore gives the same modes, and that the split of the output does not
// change the result.
func FuzzTracker(f *testing.F) {
	f.Add([]byte("\x1b[?1049h\x1b[?1000;1006h\x1b[>1u\x1b[2;3r\x1b[31mx\x1b(0"), uint64(1))
	f.Add([]byte("\x1b]8;;http://x\x07\x1b[=5;2u\x1b[<3u\x1b[?1049l\x1b[4h\x1b=\x0e"), uint64(2))
	f.Add([]byte("\x1bP1$r\x1b\\\x1b]9;4;1\x1b\\\u009b?25l\x1b[22;0;0t\x1b[!p\x1bc"), uint64(3))
	f.Add([]byte("\x1b[?2004h\x1b[?1\x1b]0;a\x18\x1b[>4;2m\x1b[5 q\xc2"), uint64(4))
	f.Add([]byte("\u009b\xc2\x02\x9c"), uint64(5))
	f.Fuzz(func(t *testing.T, out []byte, seed uint64) {
		whole := &Tracker{}
		if n, err := whole.Write(out); n != len(out) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
		undo := whole.Undo()

		split := &Tracker{}
		rng := rand.New(rand.NewPCG(seed, 0))
		for rest := out; len(rest) > 0; {
			n := 1 + rng.IntN(len(rest))
			_, _ = split.Write(rest[:n])
			rest = rest[n:]
		}
		if got := split.Undo(); !bytes.Equal(got, undo) {
			t.Fatalf("Undo depends on the split of %q: %q and %q", out, undo, got)
		}

		restore := whole.Restore()
		again := &Tracker{}
		_, _ = again.Write(restore)
		if got := again.Restore(); !bytes.Equal(got, restore) {
			t.Fatalf("Restore of %q = %q, and it sets %q", out, restore, got)
		}

		_, _ = whole.Write(undo)
		if got := whole.Undo(); len(got) != 0 {
			t.Fatalf("after Undo %q of %q, Undo = %q", undo, out, got)
		}
		if whole.Alternate() {
			t.Fatalf("Undo %q of %q did not leave the alternate screen", undo, out)
		}
	})
}

func BenchmarkTracker(b *testing.B) {
	line := []byte(strings.Repeat("the quick brown fox \x1b[31mjumps\x1b[0m over the lazy dog\r\n", 500))
	b.SetBytes(int64(len(line)))
	t := &Tracker{}
	for b.Loop() {
		_, _ = t.Write(line)
	}
}
