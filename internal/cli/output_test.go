package cli

import (
	"strings"
	"testing"
	"time"
	"unicode"
)

func TestClean(t *testing.T) {
	tests := map[string]string{
		"plain":                 "plain",
		"two\nlines":            "two\nlines",
		"esc\x1b[2Jx":           `esc\x1b[2Jx`,
		"bell\a":                `bell\a`,
		"osc\x1b]52;c;AAAA\x07": `osc\x1b]52;c;AAAA\a`,
		"c1\u009bcsi":           `c1\u009bcsi`,
		"bad\xffutf8":           `bad�utf8`,
		"tab\tcr\r":             `tab\tcr\r`,
		"unicode é ü 日本":        "unicode é ü 日本",
	}
	for in, want := range tests {
		if got := clean(in); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
	if got := oneLine("a\nb\x1b"); got != `a\nb\x1b` {
		t.Errorf("oneLine = %q", got)
	}
}

// FuzzClean checks that no control character of the input reaches the
// terminal. Host names, messages and file names come from a guest.
func FuzzClean(f *testing.F) {
	for _, s := range []string{"", "a\x1b[31mred", "\x9b31m", "\xff\xfe", "ok\n", "‮txt.exe"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, out := range []string{clean(s), oneLine(s)} {
			for _, r := range out {
				if r != '\n' && unicode.IsControl(r) {
					t.Fatalf("clean(%q) = %q has the control character %U", s, out, r)
				}
			}
		}
		if strings.Contains(oneLine(s), "\n") {
			t.Fatalf("oneLine(%q) has a new line", s)
		}
	})
}

func TestHumanSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536: "1.5 KiB", 3 << 30: "3.0 GiB", 1 << 62: "4.0 EiB"} {
		if got := humanSize(n); got != want {
			t.Errorf("humanSize(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"10m":                  now.Add(-10 * time.Minute),
		"-1h":                  now.Add(-time.Hour),
		"2026-11-28T10:00:00Z": time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
	} {
		got, err := parseSince(in, now)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if _, err := parseSince("yesterday", now); err == nil {
		t.Error("parseSince(yesterday) has no error")
	}
}

func TestParseCpArg(t *testing.T) {
	for in, want := range map[string]cpArg{
		"box:/tmp":  {sandbox: "box", path: "/tmp"},
		"box:":      {sandbox: "box", path: ""},
		"box:rel/a": {sandbox: "box", path: "rel/a"},
		"/abs/a:b":  {path: "/abs/a:b"},
		"./a:b":     {path: "./a:b"},
		"~/x:y":     {path: "~/x:y"},
		"dir/a:b":   {path: "dir/a:b"},
		"plain":     {path: "plain"},
		"-":         {path: "-"},
		":nothing":  {path: ":nothing"},
	} {
		if got := parseCpArg(in); got != want {
			t.Errorf("parseCpArg(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestKeepSlash(t *testing.T) {
	for in, want := range map[string]string{
		"/a/b":    "/a/b",
		"/a/b/":   "/a/b/",
		"/a/b/.":  "/a/b/.",
		"/a//b/":  "/a/b/",
		"/":       "/",
		"/a/../b": "/b",
	} {
		if got := keepSlash(in); got != want {
			t.Errorf("keepSlash(%q) = %q, want %q", in, got, want)
		}
	}
}
