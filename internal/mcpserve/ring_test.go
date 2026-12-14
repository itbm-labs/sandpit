package mcpserve

import (
	"bytes"
	"strings"
	"testing"
)

// checkRing compares a ring with the whole stream that it got.
func checkRing(t testing.TB, rg *ring, all []byte) {
	t.Helper()
	if rg.Total() != int64(len(all)) {
		t.Fatalf("total %d, want %d", rg.Total(), len(all))
	}
	head, tail, omitted := rg.Parts()
	wantHead := all[:min(len(all), rg.headCap)]
	if !bytes.Equal(head, wantHead) {
		t.Fatalf("head %q, want %q", head, wantHead)
	}
	rest := all[len(wantHead):]
	wantTail := rest[max(0, len(rest)-rg.tailCap):]
	if !bytes.Equal(tail, wantTail) {
		t.Fatalf("tail %q, want %q", tail, wantTail)
	}
	if want := int64(len(rest) - len(wantTail)); omitted != want || rg.Omitted() != want {
		t.Fatalf("omitted %d, want %d", omitted, want)
	}
}

func TestRing(t *testing.T) {
	for _, tc := range []struct {
		head, tail int
		writes     []string
	}{
		{4, 4, []string{"ab"}},
		{4, 4, []string{"abcdefgh"}},
		{4, 4, []string{"abcdefghij"}},
		{4, 4, []string{"abc", "def", "ghi", "jkl", "m"}},
		{4, 4, []string{"abcd", "efghijklmnopq", "r"}},
		{0, 4, []string{"abcdef", "g"}},
		{4, 0, []string{"abcdef", "g"}},
		{0, 0, []string{"abc"}},
		{3, 5, []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k"}},
	} {
		rg := newRing(tc.head, tc.tail)
		var all []byte
		for _, w := range tc.writes {
			n, err := rg.Write([]byte(w))
			if n != len(w) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
			all = append(all, w...)
			checkRing(t, rg, all)
		}
	}
}

func TestRingSince(t *testing.T) {
	rg := newRing(4, 4)
	_, _ = rg.Write([]byte("abcdefghijkl"))
	// head "abcd", tail "ijkl", 4 bytes lost.
	for _, tc := range []struct {
		off           int64
		limit         int
		data          string
		next, skipped int64
	}{
		{0, 100, "abcd", 4, 0},
		{0, 2, "ab", 2, 0},
		{2, 100, "cd", 4, 0},
		{4, 100, "ijkl", 12, 4},
		{6, 100, "ijkl", 12, 2},
		{9, 2, "jk", 11, 0},
		{12, 100, "", 12, 0},
		{50, 100, "", 12, 0},
		{-3, 2, "ab", 2, 0},
	} {
		data, next, skipped := rg.Since(tc.off, tc.limit)
		if string(data) != tc.data || next != tc.next || skipped != tc.skipped {
			t.Errorf("Since(%d, %d) = %q, %d, %d, want %q, %d, %d", tc.off, tc.limit, data, next, skipped, tc.data, tc.next, tc.skipped)
		}
	}
	// With no lost bytes, a read joins the head and the tail.
	rg = newRing(4, 4)
	_, _ = rg.Write([]byte("abcdefg"))
	if data, next, _ := rg.Since(2, 100); string(data) != "cdefg" || next != 7 {
		t.Errorf("Since joined = %q, %d", data, next)
	}
}

func TestOutputRing(t *testing.T) {
	rg := outputRing(defaultMaxOutput)
	if rg.headCap != headBytes || rg.tailCap != defaultMaxOutput-headBytes {
		t.Errorf("default ring: head %d, tail %d", rg.headCap, rg.tailCap)
	}
	rg = outputRing(4096)
	if rg.headCap != 2048 || rg.tailCap != 2048 {
		t.Errorf("small ring: head %d, tail %d", rg.headCap, rg.tailCap)
	}
}

func TestJoinParts(t *testing.T) {
	rg := newRing(4, 4)
	_, _ = rg.Write([]byte("abc€" + strings.Repeat("x", 10) + "€yz"))
	text, omitted := joinParts(rg)
	// The head cuts the first euro sign and the tail cuts the second one.
	// Neither shows as U+FFFD.
	if want := "abc\n[sandpit: 13 bytes of output are not shown]\nyz"; text != want || omitted != 13 {
		t.Errorf("joinParts = %q, %d, want %q, 13", text, omitted, want)
	}
	rg = newRing(4, 4)
	_, _ = rg.Write([]byte("short"))
	if text, omitted := joinParts(rg); text != "short" || omitted != 0 {
		t.Errorf("joinParts = %q, %d", text, omitted)
	}
}

func TestCleanOutput(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"plain text\n", "plain text\n"},
		{"tab\there", "tab\there"},
		{"crlf\r\nline", "crlf\nline"},
		{"progress\r50%\r100%", "progress\n50%\n100%"},
		{"\x1b[1;31mbold red\x1b[0m", "bold red"},
		{"\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\", "link"},
		{"\x1b]0;title\x07after", "after"},
		{"\x1bPdcs\x1b\\x", "x"},
		{"\x1b(B text", " text"},
		{"\x1b7saved\x1b8", "saved"},
		{"bell\x07", "bell\uFFFD"},
		{"nul\x00", "nul\uFFFD"},
		{"del\x7f", "del\uFFFD"},
		{"c1\u0085x", "c1\uFFFDx"},
		{"bidi\u202ex\u2066", "bidi\uFFFDx\uFFFD"},
		{"sep\u2028x\u2029", "sep\uFFFDx\uFFFD"},
		{"tag\U000E0049\U000E007F.", "tag\uFFFD\uFFFD."},
		{"bad\xff\xfe", "bad\uFFFD\uFFFD"},
		{"€ ok", "€ ok"},
		{"cut esc\x1b[", "cut esc"},
		{"lone \x1b", "lone "},
		{"\x1b[\x01x", "\uFFFD[\uFFFDx"},
	} {
		if got := cleanOutput([]byte(tc.in)); got != tc.want {
			t.Errorf("cleanOutput(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// An OSC with no end longer than maxEscape shows as text.
	long := "\x1b]" + strings.Repeat("a", maxEscape+10)
	if got := cleanOutput([]byte(long)); !strings.Contains(got, strings.Repeat("a", maxEscape)) {
		t.Errorf("a long OSC hid %d bytes", len(long)-len(got))
	}
}

func TestCleanFileText(t *testing.T) {
	for _, tc := range []struct {
		in       string
		cut      bool
		want     string
		replaced int
		ok       bool
	}{
		{"text\r\n\tok", false, "text\r\n\tok", 0, true},
		{"esc\x1b[0m", false, "esc\uFFFD[0m", 1, true},
		{"nul\x00", false, "", 0, false},
		{"bad\xff", false, "", 0, false},
		{"cut\xe2\x82", true, "cut", 0, true},
		{"cut\xe2\x82", false, "", 0, false},
		{"bidi\u202e", false, "bidi\uFFFD", 1, true},
		{"tag\U000E0041", false, "tag\uFFFD", 1, true},
	} {
		got, replaced, ok := cleanFileText([]byte(tc.in), tc.cut)
		if got != tc.want || replaced != tc.replaced || ok != tc.ok {
			t.Errorf("cleanFileText(%q, %v) = %q, %d, %v, want %q, %d, %v", tc.in, tc.cut, got, replaced, ok, tc.want, tc.replaced, tc.ok)
		}
	}
}

func TestTrimPartial(t *testing.T) {
	for _, tc := range []struct{ in, end, start string }{
		{"abc", "abc", "abc"},
		{"ab\xe2\x82", "ab", "ab\xe2\x82"},
		{"ab\xe2\x82\xac", "ab\xe2\x82\xac", "ab\xe2\x82\xac"},
		{"\x82\xacab", "\x82\xacab", "ab"},
		{"\xf0\x9f\x98", "", "\xf0\x9f\x98"},
		{"", "", ""},
		{"\x80\x80\x80\x80\x80", "\x80\x80\x80\x80\x80", "\x80\x80\x80\x80\x80"},
	} {
		if got := string(trimPartialRune([]byte(tc.in))); got != tc.end {
			t.Errorf("trimPartialRune(%q) = %q, want %q", tc.in, got, tc.end)
		}
		if got := string(trimLeadingPartial([]byte(tc.in))); got != tc.start {
			t.Errorf("trimLeadingPartial(%q) = %q, want %q", tc.in, got, tc.start)
		}
	}
}
