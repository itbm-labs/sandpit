package cli

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// The read that waits when a session ends does not take the data of the
// next user.
func TestStdinRelay(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()
	r := newStdinRelay(pr)
	type result struct {
		text string
		err  error
	}
	first := make(chan result, 1)
	read := make(chan struct{})
	go func() {
		buf := make([]byte, 16)
		n, err := r.Read(buf)
		if err != nil || string(buf[:n]) != "agent" {
			first <- result{string(buf[:n]), err}
			return
		}
		close(read)
		n, err = r.Read(buf)
		first <- result{string(buf[:n]), err}
	}()
	if _, err := pw.Write([]byte("agent")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-read:
	case got := <-first:
		t.Fatalf("first read %+v", got)
	case <-time.After(10 * time.Second):
		t.Fatal("the first user gets no data")
	}
	time.Sleep(20 * time.Millisecond) // the second read waits
	r.release()
	select {
	case got := <-first:
		if got.text != "" || !errors.Is(got.err, io.EOF) {
			t.Fatalf("the read of the first user gave %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("release does not end the read")
	}
	go func() { _, _ = pw.Write([]byte("yes\nno\n")) }()
	lines := bufio.NewReader(r)
	for _, want := range []string{"yes\n", "no\n"} {
		if got, err := lines.ReadString('\n'); err != nil || got != want {
			t.Fatalf("line %q, %v, want %q", got, err, want)
		}
	}
}

// All data and the error of the source come, also with small buffers.
func TestStdinRelayData(t *testing.T) {
	want := strings.Repeat("0123456789", 2000)
	r := newStdinRelay(strings.NewReader(want))
	if err := iotest.TestReader(r, []byte(want)); err != nil {
		t.Fatal(err)
	}
	bad := errors.New("the terminal is gone")
	r = newStdinRelay(io.MultiReader(strings.NewReader("x"), iotest.ErrReader(bad)))
	if got, err := io.ReadAll(r); string(got) != "x" || !errors.Is(err, bad) {
		t.Errorf("%q, %v", got, err)
	}
}
