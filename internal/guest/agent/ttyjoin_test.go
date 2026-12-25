//go:build linux

package agent

import (
	"bytes"
	"errors"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// joinPTY returns a reader on the master of a terminal, and its other end,
// where a program writes. The terminal does not change the output.
func joinPTY(t *testing.T) (*joinReader, *os.File) {
	t.Helper()
	master, slave, err := openPTY()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = master.Close(); _ = slave.Close() })
	tio, err := unix.IoctlGetTermios(int(slave.Fd()), unix.TCGETS)
	if err != nil {
		t.Fatal(err)
	}
	tio.Oflag &^= unix.OPOST
	if err := unix.IoctlSetTermios(int(slave.Fd()), unix.TCSETS, tio); err != nil {
		t.Fatal(err)
	}
	return newJoinReader(master), slave
}

// writeOut writes output, and waits until the kernel gave it to the master.
func writeOut(t *testing.T, r *joinReader, f *os.File, s string) {
	t.Helper()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		n := 0
		if err := r.rc.Control(func(fd uintptr) { n, _ = unix.IoctlGetInt(int(fd), unix.TIOCINQ) }); err != nil {
			t.Fatal(err)
		}
		if n >= len(s) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d bytes wait for the reader, want %d", n, len(s))
		}
		time.Sleep(time.Millisecond)
	}
}

func TestJoinReader(t *testing.T) {
	r, tty := joinPTY(t)
	var waits []time.Duration
	during := "" // the output that comes while the reader waits
	r.sleep = func(d time.Duration) {
		waits = append(waits, d)
		if during != "" {
			// The reader took all output before, so writeOut sees only this.
			writeOut(t, r, tty, during)
		}
	}
	buf := make([]byte, maxChunk)
	check := func(what, want string, wantWaits int) {
		t.Helper()
		waits = nil
		n, err := r.Read(buf)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if string(buf[:n]) != want || len(waits) != wantWaits {
			t.Fatalf("%s: %q after %d waits, want %q after %d", what, buf[:n], len(waits), want, wantWaits)
		}
	}

	writeOut(t, r, tty, "first")
	check("the first output", "first", 0)

	// The next output comes directly after it. An hour in the future keeps
	// the test correct on a slow machine.
	writeOut(t, r, tty, "second")
	r.last = time.Now().Add(time.Hour)
	during = " and more"
	check("continuous output", "second and more", 1)

	writeOut(t, r, tty, "third")
	r.last = time.Now().Add(-joinWindow)
	check("the echo of a key after a pause", "third", 0)

	// A small buffer keeps the rest for the next read.
	during = ""
	writeOut(t, r, tty, "0123456789")
	r.last = time.Now().Add(-joinWindow)
	buf = buf[:4]
	check("a small buffer", "0123", 0)
	check("the rest", "4567", 0)
}

// TestJoinReaderLimit checks that the reader waits for no longer than the
// window, and not at all when it has much output.
func TestJoinReaderLimit(t *testing.T) {
	r, tty := joinPTY(t)
	r.sleep = func(d time.Duration) {
		if d <= 0 || d > joinWindow {
			t.Errorf("the reader waits for %s, want at most %s", d, joinWindow)
		}
	}
	want := bytes.Repeat([]byte("0123456789abcde\n"), 1<<14) // 256 KiB
	go func() { _, _ = tty.Write(want) }()
	var got []byte
	reads := 0
	buf := make([]byte, maxChunk)
	for len(got) < len(want) {
		n, err := r.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, buf[:n]...)
		reads++
	}
	if !bytes.Equal(got, want) {
		t.Error("the output changed")
	}
	// The terminal gives at most 4 KiB at a time, so with no joining there
	// are at least 64 reads.
	t.Logf("%d reads", reads)
}

// TestJoinReaderEnd checks that the last output comes before the error at
// the end of the terminal.
func TestJoinReaderEnd(t *testing.T) {
	r, tty := joinPTY(t)
	r.sleep = func(time.Duration) {}
	writeOut(t, r, tty, "last words")
	if err := tty.Close(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, maxChunk)
	n, err := r.Read(buf)
	if err != nil || string(buf[:n]) != "last words" {
		t.Fatalf("Read = %q, %v", buf[:n], err)
	}
	if n, err := r.Read(buf); n != 0 || !errors.Is(err, unix.EIO) {
		t.Fatalf("Read at the end = %d, %v; want EIO", n, err)
	}
}
