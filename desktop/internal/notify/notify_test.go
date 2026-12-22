package notify

import (
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

func TestText(t *testing.T) {
	for _, tc := range []struct {
		in     string
		max    int
		markup bool
		want   string
	}{
		{"api.example.com", MaxHost, false, "api.example.com"},
		{"  padded  ", 20, false, "padded"},
		{"line\nfeed\ttab", 50, false, "line feed tab"},
		{"bidi \u202egnp.exe", 50, false, "bidi  gnp.exe"},
		{"sep\u2028line\u2029para", 50, false, "sep line para"},
		{"bad \xff utf8", 50, false, "bad   utf8"},
		{"<b>bold</b> & co", 50, false, "<b>bold</b> & co"},
		{"<b>bold</b> & co", 50, true, "&lt;b&gt;bold&lt;/b&gt; &amp; co"},
		{"abcdefghij", 5, false, "abcde..."},
		// An escape is never cut: "a&" would need 6 bytes.
		{"a&b", 5, true, "a..."},
		{"héllo", 2, false, "h..."},
		{"", 10, false, ""},
		{"abc", 0, false, "..."},
		{"abc", -1, false, "..."},
	} {
		if got := Text(tc.in, tc.max, tc.markup); got != tc.want {
			t.Errorf("Text(%q, %d, %v) = %q, want %q", tc.in, tc.max, tc.markup, got, tc.want)
		}
	}
}

func TestCapBody(t *testing.T) {
	if got := capBody("short", 10); got != "short" {
		t.Errorf("capBody = %q", got)
	}
	if got := capBody("abc &amp; def", 7); got != "abc ..." {
		t.Errorf("capBody cut an escape: %q", got)
	}
	if got := capBody("aé", 2); got != "a..." {
		t.Errorf("capBody cut a rune: %q", got)
	}
}

func TestCleanActions(t *testing.T) {
	in := []Action{
		{ID: ActionAllowOnce, Label: "Allow once"},
		{ID: "bad id", Label: "x"},
		{ID: ActionDeny, Label: "\u202e"},
		{ID: ActionDeny, Label: "Deny"},
		{ID: "a", Label: "A"},
		{ID: "b", Label: "B"},
		{ID: "c", Label: "C"},
	}
	got := cleanActions(in)
	if len(got) != maxActions || got[0].ID != ActionAllowOnce || got[1].ID != ActionDeny || got[1].Label != "Deny" {
		t.Errorf("cleanActions = %+v", got)
	}
}

func TestLimiter(t *testing.T) {
	l := NewLimiter(2, time.Second)
	now := time.Unix(1000, 0)
	if !l.Allow(now) || !l.Allow(now.Add(100*time.Millisecond)) {
		t.Fatal("the first two events are not allowed")
	}
	if l.Allow(now.Add(200 * time.Millisecond)) {
		t.Error("a third event in the window is allowed")
	}
	if !l.Allow(now.Add(1001 * time.Millisecond)) {
		t.Error("an event after the window is not allowed")
	}
	if NewLimiter(0, time.Second).max != 1 {
		t.Error("a limit of 0 is not 1")
	}
}

// FuzzNotifyText checks that Text never lets a control character, a bidi
// control or bad UTF-8 through, keeps the length limit, and with markup
// leaves no "<" or ">" and only the three escapes.
func FuzzNotifyText(f *testing.F) {
	for _, s := range []string{
		"api.example.com", "<img src=x onerror=alert(1)>", "a & b", "\u202eexe.txt", "line\nfeed",
		"\xff\xfe", "&amp;", "日本語のテキスト", strings.Repeat("x", 300),
	} {
		f.Add(s, 64, true)
		f.Add(s, 5, false)
	}
	f.Fuzz(func(t *testing.T, s string, max int, markup bool) {
		if max > 4096 {
			max %= 4096
		}
		got := Text(s, max, markup)
		if !utf8.ValidString(got) {
			t.Fatalf("Text(%q) = %q is not valid UTF-8", s, got)
		}
		limit := max
		if limit < 0 {
			limit = 0
		}
		if len(got) > limit+len(cut) {
			t.Fatalf("Text(%q, %d) = %q has %d bytes", s, max, got, len(got))
		}
		for _, r := range got {
			if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
				t.Fatalf("Text(%q) = %q has the character %U", s, got, r)
			}
		}
		if got != strings.TrimSpace(got) {
			t.Fatalf("Text(%q) = %q has spaces at an end", s, got)
		}
		if !markup {
			return
		}
		if strings.ContainsAny(got, "<>") {
			t.Fatalf("Text(%q) with markup = %q has a < or >", s, got)
		}
		for i := 0; i < len(got); i++ {
			if got[i] != '&' {
				continue
			}
			rest := got[i:]
			if !strings.HasPrefix(rest, "&amp;") && !strings.HasPrefix(rest, "&lt;") && !strings.HasPrefix(rest, "&gt;") {
				t.Fatalf("Text(%q) with markup = %q has a bare &", s, got)
			}
		}
	})
}
