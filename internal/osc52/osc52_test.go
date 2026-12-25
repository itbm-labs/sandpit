package osc52

import (
	"bytes"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
)

// feed gives s to a new Filter in chunks of n bytes.
func feed(s string, n int) (string, []string) {
	var f Filter
	var out strings.Builder
	var texts []string
	for c := range slices.Chunk([]byte(s), n) {
		o, t := f.Write(c)
		out.Write(o)
		texts = append(texts, t...)
	}
	return out.String(), texts
}

func TestFilter(t *testing.T) {
	const hi = "aGk=" // "hi"
	for name, tt := range map[string]struct {
		in, out string
		texts   []string
	}{
		"text":          {"a “b” \u00a0c\r\n", "a “b” \u00a0c\r\n", nil},
		"other":         {"\x1b[31mx\x1b[0m\x1b]0;title\x07\x1b]8;;http://x\x1b\\y", "\x1b[31mx\x1b[0m\x1b]0;title\x07\x1b]8;;http://x\x1b\\y", nil},
		"near":          {"\x1b]5;x\x07\x1b]521;x\x07\x1b]52\x07\x1bPq\x1b\\", "\x1b]5;x\x07\x1b]521;x\x07\x1b]52\x07\x1bPq\x1b\\", nil},
		"bel":           {"a\x1b]52;c;" + hi + "\x07b", "ab", []string{"hi"}},
		"st":            {"a\x1b]52;c;" + hi + "\x1b\\b", "a\x1b\\b", []string{"hi"}},
		"c1":            {"a\u009d52;c;" + hi + "\u009cb", "ab", []string{"hi"}},
		"no selection":  {"\x1b]52;;" + hi + "\x07", "", []string{"hi"}},
		"no padding":    {"\x1b]52;pc;aGk\x07", "", []string{"hi"}},
		"zeros":         {"\x1b]0052;c;" + hi + "\x07", "", []string{"hi"}},
		"controls":      {"\x1b\x00]5\x002\x01;c;aG\nk=\x07", "\x00", []string{"hi"}},
		"delete":        {"\x1b\x7f]52;c;" + hi + "\x07", "\x7f", []string{"hi"}},
		"escape and c1": {"\x1b\u009d52;c;" + hi + "\x07\x1b\u00a0", "\x1b\x1b\\\x1b\u00a0", []string{"hi"}},
		"escape twice":  {"\x1b\x1b]52;c;" + hi + "\x07", "\x1b\x1b\\", []string{"hi"}},
		"tmux":          {"\x1bPtmux;\x1b\x1b]52;c;" + hi + "\x07\x1b\\", "\x1bPtmux;\x1b\x1b\\\x1b\\", []string{"hi"}},
		// The parts around a dropped sequence must not be a new sequence.
		"join escape":    {"\x1b\x1b]52;c;" + hi + "\x07]52;c;?\x07", "\x1b\x1b\\]52;c;?\x07", []string{"hi"}},
		"join number":    {"\x1b]5\x1b]52;c;" + hi + "\x072;c;?\x07", "\x1b]5\x1b\\2;c;?\x07", []string{"hi"}},
		"join c1":        {"\xc2\x1b]52;c;" + hi + "\x07\x9d52;c;?\x07", "\xc2\x1b\\\x9d52;c;?\x07", []string{"hi"}},
		"join iterm":     {"\x1b]1337;Co\u009d5522;\x07py=:" + hi + "\x07", "\x1b]1337;Co\x1b\\py=:" + hi + "\x07", nil},
		"join twice":     {"\x1b\x1b]52;;\x07\x1b]52;;\x07]52;;?\x07", "\x1b\x1b\\]52;;?\x07", nil},
		"in a title":     {"\x1b]0;x\x1b]52;c;" + hi + "\x07", "\x1b]0;x", []string{"hi"}},
		"read":           {"\x1b]52;c;?\x07\x1b]52;c;?\x1b\\x", "\x1b\\x", nil},
		"clear":          {"\x1b]52;c;\x07\x1b]52;c;!\x07x", "x", nil},
		"cancelled":      {"\x1b]52;c;" + hi + "\x18x", "\x18x", nil},
		"kitty":          {"\x1b]5522;type=read;Lg==\x1b\\x", "\x1b\\x", nil},
		"iterm":          {"\x1b]1337;Copy=:" + hi + "\x07\x1b]1337;CopyToClipboard=\x07x", "x", nil},
		"iterm image":    {"\x1b]1337;File=inline=1:abc\x07\x1b]1337;Cop\x07", "\x1b]1337;File=inline=1:abc\x07\x1b]1337;Cop\x07", nil},
		"large number":   {"\x1b]4294967348;c;" + hi + "\x07x", "x", nil},
		"control text":   {"\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("a\x1b[201~\x00b\tc\n\xff\u0085")) + "\x07", "", []string{"a[201~b\tc\n"}},
		"two":            {"\x1b]52;c;YQ==\x07-\x1b]52;c;Yg==\x07", "-", []string{"a", "b"}},
		"new sequence":   {"\x1b]52;c;" + hi + "\x1b[1mx", "\x1b[1mx", []string{"hi"}},
		"bad characters": {"\x1b]52;c;aG\u00e9k=\x07x", "x", nil},
	} {
		t.Run(name, func(t *testing.T) {
			for _, n := range []int{1, 2, 3, 7, 1 << 10} {
				out, texts := feed(tt.in, n)
				if out != tt.out || !slices.Equal(texts, tt.texts) {
					t.Errorf("chunks of %d: %q, %q, want %q, %q", n, out, texts, tt.out, tt.texts)
				}
			}
		})
	}
}

func TestFilterLimit(t *testing.T) {
	for _, tt := range []struct {
		size int
		want int
	}{{MaxText, 1}, {MaxText + 1, 0}, {3 * MaxText, 0}} {
		text := strings.Repeat("a", tt.size)
		out, texts := feed("x"+string(Encode(text))+"y", 4096)
		if out != "xy" || len(texts) != tt.want || tt.want == 1 && texts[0] != text {
			t.Errorf("%d bytes: %d bytes of output, %d texts", tt.size, len(out), len(texts))
		}
	}
	// The Filter keeps no large part of a sequence with no end.
	var f Filter
	for range 100 {
		f.Write(bytes.Repeat([]byte("\x1b]0000"), 10<<10))
		f.Write(append([]byte("\x1b]52;c;"), bytes.Repeat([]byte("a"), 100<<10)...))
	}
	if n := cap(f.text) + cap(f.held); n > 4*MaxText {
		t.Errorf("the Filter keeps %d bytes", n)
	}
}

// FuzzFilter checks that no output has a clipboard sequence, and that the
// size of the chunks makes no difference.
func FuzzFilter(f *testing.F) {
	f.Add("a\x1b]52;c;aGk=\x07b", 3)
	f.Add("\x1bPtmux;\x1b\x1b]52;c;?\x07\x1b\\", 1)
	f.Add("\x1b\x7f]52;c;?\x07\x1b\u009d52;c;?\x07", 1)
	f.Add("\u009d052;c;aGk=\u009c\x1b]1337;Copy=:YQ==\x07", 2)
	f.Add("\x1b\x1b]52;c;aGk=\x07]52;c;?\x07", 1)
	f.Add("\x1b]5\x1b]52;c;aGk=\x072;c;?\x07", 2)
	f.Add("\xc2\x1b]52;c;aGk=\x07\x9d52;c;?\x07", 3)
	f.Fuzz(func(t *testing.T, s string, n int) {
		if n < 1 || n > 64 || len(s) > 4<<10 {
			return
		}
		out, texts := feed(s, n)
		whole, all := feed(s, len(s)+1)
		if out != whole || !slices.Equal(texts, all) {
			t.Errorf("chunks of %d: %q, %q; one chunk: %q, %q", n, out, texts, whole, all)
		}
		// A terminal ignores these characters in an OSC.
		plain := strings.Map(func(r rune) rune {
			if r < 0x20 && r != esc && r != bel && r != can && r != sub || r == 0x7f {
				return -1
			}
			return r
		}, out)
		for _, seq := range []string{"\x1b]52;", "\u009d52;", "\x1b]052;", "\x1b]5522;", "\x1b]1337;Copy"} {
			if strings.Contains(plain, seq) {
				t.Errorf("the output %q has %q", out, seq)
			}
		}
	})
}
