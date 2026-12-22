package cli

import (
	"errors"
	"os"
	"sync"
	"testing"
	"time"
)

// fakeSize is a terminal size that a test changes.
type fakeSize struct {
	mu         sync.Mutex
	cols, rows int
	err        error
	reads      int
}

func (f *fakeSize) set(cols, rows int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cols, f.rows, f.err = cols, rows, err
}

func (f *fakeSize) size() (int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.cols, f.rows, f.err
}

func (f *fakeSize) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func wantResize(t *testing.T, c <-chan os.Signal, what string) {
	t.Helper()
	select {
	case s := <-c:
		if s != sigWinch {
			t.Fatalf("%s: got %v, want sigWinch", what, s)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no resize", what)
	}
}

func wantNoResize(t *testing.T, c <-chan os.Signal, what string) {
	t.Helper()
	select {
	case s := <-c:
		t.Fatalf("%s: got %v", what, s)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestResizePoll(t *testing.T) {
	f := &fakeSize{cols: 80, rows: 24}
	c := make(chan os.Signal, 1)
	startResizePoll(c, f.size, 5*time.Millisecond)
	// A second start for the same channel adds no second poll.
	startResizePoll(c, f.size, 5*time.Millisecond)
	defer stopResizePoll(c)

	wantNoResize(t, c, "same size")
	f.set(120, 40, nil)
	wantResize(t, c, "new size")
	wantNoResize(t, c, "size after the resize")
	// A read that fails changes nothing.
	f.set(0, 0, errors.New("no console"))
	wantNoResize(t, c, "failed read")
	f.set(120, 40, nil)
	wantNoResize(t, c, "same size after a failed read")
	f.set(100, 30, nil)
	wantResize(t, c, "new size after a failed read")

	stopResizePoll(c)
	stopResizePoll(c)
	n := f.readCount()
	f.set(10, 10, nil)
	wantNoResize(t, c, "after the stop")
	if f.readCount() > n+1 {
		t.Errorf("the poll reads after the stop: %d reads, then %d", n, f.readCount())
	}
}

// A poll that starts with no terminal sends the first good size.
func TestResizePollNoTerminalFirst(t *testing.T) {
	f := &fakeSize{err: errors.New("no console")}
	c := make(chan os.Signal, 1)
	startResizePoll(c, f.size, 5*time.Millisecond)
	defer stopResizePoll(c)
	wantNoResize(t, c, "no terminal")
	f.set(80, 24, nil)
	wantResize(t, c, "first size")
}

// A full channel drops the value, as signal.Notify does, and the poll
// does not block.
func TestResizePollFullChannel(t *testing.T) {
	f := &fakeSize{cols: 80, rows: 24}
	c := make(chan os.Signal)
	startResizePoll(c, f.size, 5*time.Millisecond)
	f.set(81, 24, nil)
	deadline := time.Now().Add(5 * time.Second)
	for f.readCount() < 5 {
		if time.Now().After(deadline) {
			t.Fatal("the poll blocks on a full channel")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stopResizePoll(c)
}

// hasPoll tells if c has a resize poll.
func hasPoll(c chan<- os.Signal) bool {
	resizePolls.Lock()
	defer resizePolls.Unlock()
	_, ok := resizePolls.stop[c]
	return ok
}

// With pollSize set (as on Windows), notifySignals polls for sigWinch and
// stopSignals ends the poll.
func TestNotifySignalsPoll(t *testing.T) {
	f := &fakeSize{cols: 80, rows: 24}
	old := pollSize
	pollSize = f.size
	defer func() { pollSize = old }()

	c := make(chan os.Signal, 1)
	notifySignals(c, sigWinch)
	if !hasPoll(c) {
		t.Fatal("no poll for sigWinch")
	}
	stopSignals(c)
	if hasPoll(c) {
		t.Fatal("the poll stays after stopSignals")
	}

	// Without sigWinch, no poll starts.
	d := make(chan os.Signal, 1)
	notifySignals(d, sigTerm)
	defer stopSignals(d)
	if hasPoll(d) {
		t.Fatal("a poll for other signals")
	}
}

// With no pollSize (Linux and macOS), sigWinch is an OS signal and no poll
// starts.
func TestNotifySignalsNoPoll(t *testing.T) {
	if pollSize != nil {
		t.Skip("this system polls the terminal size")
	}
	c := make(chan os.Signal, 1)
	notifySignals(c, sigWinch)
	defer stopSignals(c)
	if hasPoll(c) {
		t.Fatal("a poll on a system with SIGWINCH")
	}
}
