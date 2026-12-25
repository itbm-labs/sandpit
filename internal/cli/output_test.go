package cli

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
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
		"rlo\u202etxt.exe":      `rlo\u202etxt.exe`,
		"line\u2028sep":         `line\u2028sep`,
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
	for _, s := range []string{"", "a\x1b[31mred", "\x9b31m", "\xff\xfe", "ok\n", "\u202etxt.exe"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, out := range []string{clean(s), oneLine(s)} {
			for _, r := range out {
				if r != '\n' && unicode.IsControl(r) {
					t.Fatalf("clean(%q) = %q has the control character %U", s, out, r)
				}
				if unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
					t.Fatalf("clean(%q) = %q has the character %U", s, out, r)
				}
			}
		}
		if strings.Contains(oneLine(s), "\n") {
			t.Fatalf("oneLine(%q) has a new line", s)
		}
	})
}

func TestEscapeTerminal(t *testing.T) {
	tests := map[string]string{
		"plain":                 "plain",
		"tab\tand\nnew line":    "tab\tand\nnew line",
		"esc\x1b[2Jx":           `esc\x1b[2Jx`,
		"cr\rbs\bdel\x7f":       `cr\x0dbs\x08del\x7f`,
		"nul\x00":               `nul\x00`,
		"c1\u009bcsi":           `c1\u009bcsi`,
		"bad\xffutf8\xe2\x82":   `bad\xffutf8\xe2\x82`,
		"rlo\u202etxt.exe":      `rlo\u202etxt.exe`,
		"lri\u2066x\u2069":      `lri\u2066x\u2069`,
		"sep\u2028x":            `sep\u2028x`,
		"unicode é ü 日本 \ufffd": "unicode é ü 日本 \ufffd",
		`back\slash`:            `back\slash`,
	}
	for in, want := range tests {
		if got := escapeTerminal(in); got != want {
			t.Errorf("escapeTerminal(%q) = %q, want %q", in, got, want)
		}
	}
	// An incomplete character at the end waits for the next bytes.
	out, rest := appendEscaped(nil, []byte("ab\xe2\x82"), false)
	if string(out) != "ab" || string(rest) != "\xe2\x82" {
		t.Errorf("appendEscaped = %q, %q", out, rest)
	}
	out, rest = appendEscaped(nil, []byte("ab\xff"), false)
	if string(out) != `ab\xff` || rest != nil {
		t.Errorf("appendEscaped of a bad byte = %q, %q", out, rest)
	}
}

func TestSafeJSON(t *testing.T) {
	in := map[string]string{"path": "a\u009b\u202e\u2066b é\x1b\x7f"}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	got := safeJSON(b)
	if want := `{"path":"a\u009b\u202e\u2066b é\u001b\u007f"}`; string(got) != want {
		t.Errorf("safeJSON = %s, want %s", got, want)
	}
	var back map[string]string
	if err := json.Unmarshal(got, &back); err != nil || back["path"] != in["path"] {
		t.Errorf("decode = %q, %v", back, err)
	}
	if plain := []byte(`{"a":"é"}`); &safeJSON(plain)[0] != &plain[0] {
		t.Error("safeJSON copied JSON that needs no escape")
	}
}

// FuzzEscapeTerminal checks that guest text on a terminal never has a raw
// control character (other than tab and new line) or a bidi control:
// escapeTerminal, the patch writer with any split of the input, with and
// without colour, and the JSON output.
func FuzzEscapeTerminal(f *testing.F) {
	for _, s := range []string{"", "a\x1b[31mred", "\x9b31m", "\u009b2J", "\xff\xfe", "ok\n", "\u202etxt.exe",
		"diff --git a/x b/x\n@@ -1 +1 @@\n-a\r\n+b\x07\n", "é\n日本\t", "\xe2\x80", "\x7f"} {
		f.Add(s, uint16(1), uint16(3))
	}
	f.Fuzz(func(t *testing.T, s string, cut1, cut2 uint16) {
		check := func(what, out string) {
			t.Helper()
			if !utf8.ValidString(out) {
				t.Fatalf("%s of %q = %q is not valid UTF-8", what, s, out)
			}
			for _, r := range out {
				if escapeRune(r) {
					t.Fatalf("%s of %q = %q has the character %U", what, s, out, r)
				}
			}
		}
		esc := escapeTerminal(s)
		check("escapeTerminal", esc)
		safe := true
		for _, r := range s {
			if r == utf8.RuneError || escapeRune(r) {
				safe = false
			}
		}
		if safe && esc != s {
			t.Fatalf("escapeTerminal changed the safe text %q to %q", s, esc)
		}

		// The patch writer gives the same text with any split of the
		// input. With colour, it adds only its colour codes.
		i, j := int(cut1)%(len(s)+1), int(cut2)%(len(s)+1)
		if i > j {
			i, j = j, i
		}
		for _, color := range []bool{false, true} {
			var b strings.Builder
			p := &patchWriter{w: &b, color: color}
			for _, part := range []string{s[:i], s[i:j], s[j:]} {
				if _, err := io.WriteString(p, part); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
			out := b.String()
			if color {
				for _, c := range []string{colorMeta, colorFrag, colorOld, colorNew, colorReset} {
					out = strings.ReplaceAll(out, c, "")
				}
			}
			check("patchWriter", out)
			if out != esc {
				t.Fatalf("patchWriter (colour %v) of %q in parts %d:%d = %q, want %q", color, s, i, j, out, esc)
			}
		}

		// JSON keeps the value, and has no raw C1 or bidi control.
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		js := safeJSON(b)
		check("safeJSON", string(js))
		var back string
		if err := json.Unmarshal(js, &back); err != nil {
			t.Fatalf("safeJSON of %q gives bad JSON %s: %v", s, js, err)
		}
		var want string
		_ = json.Unmarshal(b, &want)
		if back != want {
			t.Fatalf("safeJSON changed the value: %q, want %q", back, want)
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
