package openvmm

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLineLog(t *testing.T) {
	var out bytes.Buffer
	w := &lineLog{out: &out, prefix: "console: "}
	long := strings.Repeat("é", maxLogLine) // 2 bytes for each rune
	for _, p := range []string{"boot\r\n", "par", "tial\n\n  \n", "\x1b[31mred\x1b[0m\ttab\u202eevil x\xff \n", long + "\n", "end"} {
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
	if runtime.GOOS == "windows" {
		// A file in append mode on Windows cannot change its size, so the
		// log keeps the lines up to the limit and one note, and it drops
		// the rest.
		if want := strings.Repeat("x", 90) + logFull; string(data) != want {
			t.Errorf("log %q, want %q", data, want)
		}
		return
	}
	if len(data) > 100 || !strings.Contains(string(data), "emptied") {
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

// noTruncate is a log file that cannot change its size, as a file in
// append mode on Windows.
type noTruncate struct{ bytes.Buffer }

func (*noTruncate) Truncate(int64) error { return errors.New("access denied") }

func TestCappedLogNoTruncate(t *testing.T) {
	f := &noTruncate{}
	c := &cappedLog{f: f, max: 100, regular: true}
	for range 10 {
		if n, err := c.Write([]byte(strings.Repeat("x", 30))); n != 30 || err != nil {
			t.Fatalf("Write %d %v", n, err)
		}
	}
	// The log keeps the lines up to the limit and one note; it drops the
	// rest.
	got := f.String()
	if want := strings.Repeat("x", 90) + logFull; got != want {
		t.Errorf("log %q, want %q", got, want)
	}
}

func TestCleanText(t *testing.T) {
	if got := cleanText("a\x1b[1mb\u202ec\nd\xff", 100); got != "a [1mb c d" {
		t.Errorf("cleanText = %q", got)
	}
	if got := cleanText(strings.Repeat("é", 100), 11); got != strings.Repeat("é", 5) {
		t.Errorf("cut cleanText = %q", got)
	}
}

func TestBuffers(t *testing.T) {
	h := &headBuffer{max: 5}
	h.Write([]byte("abc"))
	h.Write([]byte("defgh"))
	if h.String() != "abcde" {
		t.Errorf("head %q", h.String())
	}
	tb := &tailBuffer{max: 5}
	tb.Write([]byte("abc"))
	tb.Write([]byte("defgh"))
	if tb.String() != "defgh" {
		t.Errorf("tail %q", tb.String())
	}
	tb.Write([]byte("0123456789"))
	if tb.String() != "56789" {
		t.Errorf("tail %q", tb.String())
	}
	if got := lastLine("one\ntwo \x1b\n\n  \n"); got != ": two" {
		t.Errorf("lastLine = %q", got)
	}
	if got := lastLine(" \n"); got != "" {
		t.Errorf("lastLine of nothing = %q", got)
	}
}
