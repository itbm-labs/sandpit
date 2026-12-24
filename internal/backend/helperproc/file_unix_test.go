//go:build unix

package helperproc

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

func TestParsePID(t *testing.T) {
	tests := []struct {
		in   string
		want int
		ok   bool
	}{
		{"1234\n", 1234, true},
		{"1234", 1234, true},
		{"2", 2, true},
		{"1", 0, false},
		{"0", 0, false},
		{"", 0, false},
		{"\n", 0, false},
		{"-5", 0, false},
		{"12 34", 0, false},
		{"1234\n\n", 0, false},
		{"99999999999", 0, false},
		{"0x10", 0, false},
		{"+12", 0, false},
	}
	for _, tt := range tests {
		got, err := parsePID([]byte(tt.in))
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("parsePID(%q) = %d, %v; want %d, ok %v", tt.in, got, err, tt.want, tt.ok)
		}
	}
}

func FuzzParsePID(f *testing.F) {
	for _, s := range []string{"1234\n", "1", "", "99999999999", "0012\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		pid, err := parsePID(data)
		if err != nil {
			return
		}
		if pid <= 1 {
			t.Fatalf("parsePID(%q) = %d", data, pid)
		}
		if strconv.Itoa(pid) != strings.TrimLeft(strings.TrimSuffix(string(data), "\n"), "0") {
			t.Fatalf("parsePID(%q) = %d does not match", data, pid)
		}
	})
}

func TestReadPIDFile(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("4321\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pid, mt, err := ReadPIDFile(good); err != nil || pid != 4321 || mt.IsZero() {
		t.Fatalf("ReadPIDFile = %d, %v, %v", pid, mt, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadPIDFile(link); err == nil {
		t.Error("ReadPIDFile followed a symbolic link")
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, []byte(strings.Repeat("1", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadPIDFile(big); err == nil {
		t.Error("ReadPIDFile read a large file")
	}
	if _, _, err := ReadPIDFile(filepath.Join(dir, "none")); err == nil {
		t.Error("ReadPIDFile read a missing file")
	}
	if _, _, err := ReadPIDFile(dir); err == nil {
		t.Error("ReadPIDFile read a folder")
	}
}

// TestReadPIDFileFIFO checks that a FIFO in place of the PID file does not
// block ReadPIDFile.
func TestReadPIDFileFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pid")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := ReadPIDFile(fifo)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("ReadPIDFile read a FIFO")
		}
	case <-time.After(5 * time.Second):
		if f, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			f.Close()
		}
		t.Fatal("ReadPIDFile blocked on a FIFO")
	}
}

// TestLogTailNoFollow checks that LogTail reads only a regular file.
func TestLogTailNoFollow(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "secret")
	if err := os.WriteFile(target, []byte("secret text"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.log")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if got := LogTail(link, 4<<10); got != "" {
		t.Errorf("LogTail followed a link: %q", got)
	}
	fifo := filepath.Join(dir, "fifo.log")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() { done <- LogTail(fifo, 4<<10) }()
	select {
	case got := <-done:
		if got != "" {
			t.Errorf("LogTail of a FIFO = %q", got)
		}
	case <-time.After(5 * time.Second):
		if f, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			f.Close()
		}
		t.Fatal("LogTail blocked on a FIFO")
	}
	log := filepath.Join(dir, "vmm.log")
	if err := os.WriteFile(log, []byte("line 1\nline 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LogTail(log, 4<<10); !strings.Contains(got, "line 2") {
		t.Errorf("LogTail = %q", got)
	}
}

// TestLogTailCut checks the size limit of LogTail, and that it starts at a
// full line when it cuts the log.
func TestLogTailCut(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "vmm.log")
	if err := os.WriteFile(log, []byte("first line\nsecond line\nthird line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "\nthe end of " + log + ":\nfirst line\nsecond line\nthird line"
	if got := LogTail(log, 4<<10); got != want {
		t.Errorf("LogTail = %q, want %q", got, want)
	}
	// The last 16 bytes are "line\nthird line\n". LogTail drops the part
	// of the second line.
	want = "\nthe end of " + log + ":\nthird line"
	if got := LogTail(log, 16); got != want {
		t.Errorf("LogTail with a limit = %q, want %q", got, want)
	}
	for _, n := range []int{0, -1} {
		if got := LogTail(log, n); got != "" {
			t.Errorf("LogTail(%d) = %q", n, got)
		}
	}
	empty := filepath.Join(dir, "empty.log")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := LogTail(empty, 4<<10); got != "" {
		t.Errorf("LogTail of an empty log = %q", got)
	}
	if got := LogTail(filepath.Join(dir, "none"), 4<<10); got != "" {
		t.Errorf("LogTail of a missing log = %q", got)
	}
}

// TestCleanLogTail checks that CleanLogTail removes control characters,
// bidi controls and bad UTF-8, cuts long lines, and drops empty lines.
func TestCleanLogTail(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "vmm.log")
	data := "guest\x1b[31m red\r\n\n\t \nbidi ‮ txt more\nbad \xff byte\n" +
		strings.Repeat("x", 1500) + "\nthread 'main' panicked at src/lib.rs:1:1\n"
	if err := os.WriteFile(log, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "\nthe end of " + log + ":\nguest [31m red\nbidi   txt more\nbad   byte\n" +
		strings.Repeat("x", 1024) + "...\nthread 'main' panicked at src/lib.rs:1:1"
	if got := CleanLogTail(log, 4<<10, 1024); got != want {
		t.Errorf("CleanLogTail = %q, want %q", got, want)
	}
	for _, r := range CleanLogTail(log, 4<<10, 1024) {
		if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == utf8.RuneError) {
			t.Fatalf("CleanLogTail kept %U", r)
		}
	}
	if got := CleanLogTail(filepath.Join(dir, "missing.log"), 4<<10, 1024); got != "" {
		t.Errorf("CleanLogTail of a missing log = %q", got)
	}
}

// FuzzCleanLogTail checks that each line of CleanLogTail is valid UTF-8,
// has no control characters, bidi controls or line separators, has no
// spaces at its ends, and is at most maxLine bytes plus the "..." of a cut.
func FuzzCleanLogTail(f *testing.F) {
	for _, s := range []string{"", "line\n\nline", "\x1b[2J\x07‮\xff\xfe ", strings.Repeat("é", 700) + "\n"} {
		f.Add(s, 1024)
	}
	f.Add("abc", 0)
	dir := f.TempDir()
	f.Fuzz(func(t *testing.T, data string, maxLine int) {
		if maxLine < 0 || maxLine > 4096 {
			return
		}
		log := filepath.Join(dir, "vmm.log")
		if err := os.WriteFile(log, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		got := CleanLogTail(log, 4<<10, maxLine)
		if !utf8.ValidString(got) {
			t.Fatalf("CleanLogTail of %q is not valid UTF-8: %q", data, got)
		}
		for i, line := range strings.Split(got, "\n") {
			if i == 0 {
				if line != "" {
					t.Fatalf("CleanLogTail of %q does not start with a new line: %q", data, got)
				}
				continue
			}
			if line == "" || line != strings.TrimSpace(line) {
				t.Fatalf("CleanLogTail of %q has the line %q", data, line)
			}
			// The first line names the log, which the cut does not cover.
			if i > 1 && len(line) > maxLine+len("...") {
				t.Fatalf("CleanLogTail of %q has a line of %d bytes, more than %d", data, len(line), maxLine)
			}
			for _, r := range line {
				if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == ' ' || r == ' ' {
					t.Fatalf("CleanLogTail of %q has the character %U", data, r)
				}
			}
		}
	})
}

func TestFindHelper(t *testing.T) {
	dir := t.TempDir()
	run, lock := filepath.Join(dir, "helper.pid"), filepath.Join(dir, "helper.lock")
	alive := func(pids ...int) func(int) bool {
		return func(pid int) bool { return slices.Contains(pids, pid) }
	}
	if pid, _, err := FindHelper(alive(10), run, lock); pid != 0 || err == nil {
		t.Errorf("no files: %d, %v", pid, err)
	}
	if err := os.WriteFile(lock, []byte("10\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The system removed the runtime folder.
	if pid, at, err := FindHelper(alive(10), run, lock); pid != 10 || at.IsZero() || err != nil {
		t.Errorf("only the lock: %d, %v, %v", pid, at, err)
	}
	if pid, _, err := FindHelper(alive(), run, lock); pid != 0 || err != nil {
		t.Errorf("a helper that stopped: %d, %v", pid, err)
	}
	if err := os.WriteFile(run, []byte("20\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pid, _, err := FindHelper(alive(10, 20), run, lock); pid != 20 || err != nil {
		t.Errorf("the PID file: %d, %v", pid, err)
	}
	if pid, _, err := FindHelper(alive(10), run, lock); pid != 10 || err != nil {
		t.Errorf("an old PID file: %d, %v", pid, err)
	}
}
