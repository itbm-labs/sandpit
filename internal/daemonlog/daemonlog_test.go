package daemonlog

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func line(i int) string { return fmt.Sprintf("line %04d\n", i) }

func TestRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sandpitd.log")
	// A log from before, with a wide mode.
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 99)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	// Before StartRotation, the log only grows: another daemon can own it.
	if _, err := l.Write([]byte("second daemon\n")); err != nil {
		t.Fatal(err)
	}
	if got := Files(path); !slices.Equal(got, []string{path}) || len(read(t, path)) != 114 {
		t.Fatalf("files %q, %d bytes", got, len(read(t, path)))
	}
	// The stderr of the daemon is the same file.
	stderr, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	l.StartRotation()
	if read(t, path) != "" || len(read(t, path+".1")) != 114 {
		t.Fatalf("StartRotation did not rotate a log that is too large")
	}
	for i := range 35 {
		if _, err := l.Write([]byte(line(i))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := stderr.WriteString("panic\n"); err != nil {
		t.Fatal(err)
	}
	want := []string{path + ".2", path + ".1", path}
	if got := Files(path); !slices.Equal(got, want) {
		t.Fatalf("files %q, want %q", got, want)
	}
	if s := read(t, path); !strings.HasPrefix(s, line(30)) || !strings.HasSuffix(s, line(34)+"panic\n") {
		t.Errorf("the log is %q", s)
	}
	if s := read(t, path+".1"); !strings.HasPrefix(s, line(20)) || !strings.HasSuffix(s, line(29)) {
		t.Errorf("the first old log is %q", s)
	}
	if s := read(t, path+".2"); !strings.HasPrefix(s, line(10)) || !strings.HasSuffix(s, line(19)) {
		t.Errorf("the second old log is %q", s)
	}
	if runtime.GOOS != "windows" {
		for _, n := range want {
			if fi, err := os.Stat(n); err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v %v", n, fi.Mode(), err)
			}
		}
	}
	if ents, _ := os.ReadDir(filepath.Dir(path)); len(ents) != 3 {
		t.Errorf("files in the folder: %v", ents)
	}
}

// A line that is longer than the limit gets a file of its own, and an empty
// log does not rotate.
func TestRotationLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	l, err := Open(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.StartRotation()
	long := strings.Repeat("y", 50) + "\n"
	for range 2 {
		if _, err := l.Write([]byte(long)); err != nil {
			t.Fatal(err)
		}
	}
	if read(t, path) != long || read(t, path+".1") != long {
		t.Errorf("log %q, old log %q", read(t, path), read(t, path+".1"))
	}
}

// When the log cannot rotate, it grows to two times the limit and starts
// again.
func TestRotationFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	// The copy cannot replace a folder that is not empty.
	if err := os.MkdirAll(path+".1/x", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path+".2/x", 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.StartRotation()
	largest := 0
	for i := range 100 {
		if _, err := l.Write([]byte(line(i))); err != nil {
			t.Fatal(err)
		}
		largest = max(largest, len(read(t, path)))
	}
	if largest < 150 || largest > 250 {
		t.Errorf("the log had %d bytes, want about 200", largest)
	}
	if !strings.HasSuffix(read(t, path), line(99)) {
		t.Errorf("the log is %q", read(t, path))
	}
	if _, err := os.Stat(path + ".tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a temporary file is left: %v", err)
	}
}

// The user or a log tool moved the log away: the daemon writes a new one at
// the next rotation.
func TestRotationOfMovedLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	l, err := Open(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.StartRotation()
	for i := range 9 {
		_, _ = l.Write([]byte(line(i)))
	}
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Skip(err) // Windows
	}
	for i := 9; i < 15; i++ {
		_, _ = l.Write([]byte(line(i)))
	}
	if s := read(t, path); !strings.HasPrefix(s, line(10)) || !strings.HasSuffix(s, line(14)) {
		t.Errorf("the new log is %q", s)
	}
}

func TestConcurrentWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	l, err := Open(path, 4000)
	if err != nil {
		t.Fatal(err)
	}
	l.StartRotation()
	log := slog.New(slog.NewJSONHandler(l, nil))
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := range 200 {
				log.Info("message", "goroutine", g, "i", i)
			}
		})
	}
	wg.Wait()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range Files(path) {
		s := read(t, name)
		if len(s) > 4000 {
			t.Errorf("%s has %d bytes", name, len(s))
		}
		for row := range strings.Lines(s) {
			if _, ok := parseRecord([]byte(row)); !ok {
				t.Errorf("%s has a broken line %q", name, row)
			}
		}
	}
	if _, err := l.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Errorf("a write after Close: %v", err)
	}
}

func TestFormatter(t *testing.T) {
	var out bytes.Buffer
	f := NewFormatter(&out, false)
	f.loc = time.FixedZone("X", 2*3600)
	in := `{"time":"2026-12-25T01:22:19.50723Z","level":"INFO","msg":"sandpitd starts","version":"0.1.0 (abc)","pid":300,"ok":true,"none":null,"list":[1, "a b"],"empty":""}
{"time":"2026-12-25T01:22:19Z","level":"WARN","msg":"two\nlines \u001b[2J","host":"\u001b]0;x\u0007","time":"again"}
{"level":"DEBUG+2","msg":"no time"}
{"a":1}
{"msg":"cut
sandpitd: read the settings: bad size "abc"
	/src/main.go:12 +0x1

{"msg":"last"}`
	for _, piece := range []string{in[:30], in[30:200], in[200:]} {
		if n, err := f.Write([]byte(piece)); n != len(piece) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if strings.Contains(out.String(), "last") {
		t.Error("the formatter wrote a line with no end")
	}
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	want := `2026-12-25 03:22:19.507 INFO  sandpitd starts version="0.1.0 (abc)" pid=300 ok=true none=null list=[1,"a b"] empty=""
2026-12-25 03:22:19.000 WARN  two\nlines \x1b[2J host="\x1b]0;x\a" time=again
DEBUG+2 no time
{"a":1}
{"msg":"cut
sandpitd: read the settings: bad size "abc"
    /src/main.go:12 +0x1

last
`
	if out.String() != want {
		t.Errorf("text:\n%s\nwant:\n%s", out.String(), want)
	}
	out.Reset()
	_, _ = NewFormatter(&out, true).Write([]byte(`{"level":"ERROR","msg":"bad"}` + "\n" + `{"level":"INFO","msg":"good"}` + "\n"))
	if out.String() != "\x1b[31mERROR\x1b[0m bad\nINFO  good\n" {
		t.Errorf("with colour: %q", out.String())
	}
}

func FuzzFormatter(f *testing.F) {
	f.Add([]byte(`{"time":"2026-12-25T01:22:19Z","level":"INFO","msg":"x","a":{"b":"\u001b"}}`+"\n"), 7)
	f.Add([]byte("{\"msg\":\"\x1b\xff\"}\r\n\t{}\n"), 1)
	f.Fuzz(func(t *testing.T, in []byte, cut int) {
		var out bytes.Buffer
		w := NewFormatter(&out, false)
		if cut < 0 || cut > len(in) {
			cut = 0
		}
		for _, p := range [][]byte{in[:cut], in[cut:]} {
			if n, err := w.Write(p); n != len(p) || err != nil {
				t.Fatalf("Write = %d, %v", n, err)
			}
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		s := out.String()
		if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return r != '\n' && (r < 0x20 || r >= 0x7f && r < 0xa0 || r == 0x202e) }) {
			t.Fatalf("the text %q is not safe for a terminal", s)
		}
		lines := bytes.Count(in, []byte("\n"))
		if len(in) > 0 && in[len(in)-1] != '\n' {
			lines++
		}
		if n := strings.Count(s, "\n"); n != lines && len(in) < maxLine {
			t.Fatalf("%d lines from %d lines", n, lines)
		}
	})
}
