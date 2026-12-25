package vz

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestLineLog(t *testing.T) {
	var out bytes.Buffer
	w := &lineLog{out: &out, prefix: "console: "}
	long := strings.Repeat("é", maxLogLine) // 2 bytes for each rune
	for _, p := range []string{"boot\r\n", "par", "tial\n\n  \n", "\x1b[31mred\x1b[0m\ttab\u202eevil x\xff\n", long + "\n", "end"} {
		if n, err := w.Write([]byte(p)); n != len(p) || err != nil {
			t.Fatalf("Write %d %v", n, err)
		}
	}
	w.Flush()
	half := strings.Repeat("é", maxLogLine/2)
	want := "console: boot\nconsole: partial\nconsole:  [31mred [0m tab evil x\n" +
		"console: " + half + "\nconsole: " + half + "\nconsole: end\n"
	if out.String() != want {
		t.Errorf("log\n%q\nwant\n%q", out.String(), want)
	}
}

func TestCappedLog(t *testing.T) {
	p := filepath.Join(t.TempDir(), "vmm.log")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c := newCappedLog(f, 100)
	for range 5 {
		if n, err := c.Write([]byte(strings.Repeat("x", 30))); n != 30 || err != nil {
			t.Fatalf("Write %d %v", n, err)
		}
	}
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > 100 || !strings.Contains(string(data), "size limit") {
		t.Errorf("log of %d bytes: %q", len(data), data)
	}
	// A write that is larger than half the limit keeps its end.
	if _, err := c.Write([]byte(strings.Repeat("a", 200) + "END")); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(p)
	if len(data) > 120 || !strings.HasSuffix(string(data), "END") {
		t.Errorf("log of %d bytes: %q", len(data), data)
	}
}

// FuzzLineLog checks that each line of guest output in the log is safe:
// valid UTF-8 with no control characters, and not longer than the limit.
func FuzzLineLog(f *testing.F) {
	f.Add([]byte("boot\r\n\x1b[0mok\n"), uint8(3))
	f.Add([]byte("\u202e\xff\xfe"+strings.Repeat("a", 3000)), uint8(0))
	f.Add([]byte(strings.Repeat("é", 700)+"\n"), uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, step uint8) {
		// A few lines are enough; longer inputs make the minimisation slow.
		if len(data) > 4<<10 {
			return
		}
		var out bytes.Buffer
		w := &lineLog{out: &out, prefix: "p: "}
		chunk := int(step) + 1
		for p := data; len(p) > 0; {
			n := min(chunk, len(p))
			w.Write(p[:n])
			p = p[n:]
		}
		w.Flush()
		if len(w.buf) != 0 {
			t.Fatal("Flush kept data")
		}
		text := out.String()
		if !utf8.ValidString(text) {
			t.Fatalf("not UTF-8: %q", text)
		}
		for _, line := range strings.SplitAfter(text, "\n") {
			if line == "" {
				continue
			}
			body, ok := strings.CutPrefix(line, "p: ")
			body, nl := strings.CutSuffix(body, "\n")
			if !ok || !nl || body == "" || strings.HasSuffix(body, " ") || len(body) > maxLogLine {
				t.Fatalf("bad line %q", line)
			}
			for _, r := range body {
				if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == ' ' || r == ' ' {
					t.Fatalf("line %q has %U", line, r)
				}
			}
		}
	})
}
