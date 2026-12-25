//go:build linux

package agent

import (
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// fakeTrim is a trimmer of a file system of size bytes. Each call goes to
// ranges, and frees 1 MiB.
func fakeTrim(t *trimmer, size uint64, call func(r trimRange) error) *[]trimRange {
	ranges := &[]trimRange{}
	t.size = func() (uint64, error) { return size, nil }
	t.call = func(r trimRange) (uint64, error) {
		*ranges = append(*ranges, r)
		if call != nil {
			if err := call(r); err != nil {
				return 0, err
			}
		}
		return 1 << 20, nil
	}
	return ranges
}

func TestTrimRanges(t *testing.T) {
	var tr trimmer
	ranges := fakeTrim(&tr, 2*trimStep+4096, nil)
	waits := 0
	freed, err := tr.run(func() { waits++ })
	if err != nil || freed != 3<<20 || waits != 3 {
		t.Errorf("run = %d, %v with %d waits, want 3 MiB, no error, 3 waits", freed, err, waits)
	}
	want := []trimRange{{0, trimStep, trimMinLen}, {trimStep, trimStep, trimMinLen}, {2 * trimStep, 4096, trimMinLen}}
	if !slices.Equal(*ranges, want) {
		t.Errorf("ranges = %v, want %v", *ranges, want)
	}
	if !tr.active() {
		t.Error("the trimmer is off after a trim")
	}
}

func TestTrimLastRangeTooSmall(t *testing.T) {
	var tr trimmer
	fakeTrim(&tr, trimStep+512, func(r trimRange) error {
		if r.length < 4096 {
			return unix.EINVAL
		}
		return nil
	})
	if freed, err := tr.run(func() {}); err != nil || freed != 1<<20 {
		t.Errorf("run = %d, %v, want 1 MiB and no error", freed, err)
	}
}

func TestTrimNotSupported(t *testing.T) {
	var tr trimmer
	ranges := fakeTrim(&tr, 4*trimStep, func(trimRange) error { return unix.EOPNOTSUPP })
	if _, err := tr.run(func() {}); err == nil || !strings.Contains(err.Error(), "takes no trim") {
		t.Errorf("run gave the error %v, want one about the backend", err)
	}
	if _, err := tr.stop(time.Hour); err != nil {
		t.Errorf("stop after an unsupported trim: %v", err)
	}
	if len(*ranges) != 1 || tr.active() {
		t.Errorf("the trimmer tried %d ranges and active = %v, want 1 and false", len(*ranges), tr.active())
	}
}

// TestTrimStop checks that a stop ends a trim that runs, trims one last
// time, and refuses each later trim.
func TestTrimStop(t *testing.T) {
	var tr trimmer
	started, resume := make(chan struct{}), make(chan struct{})
	first := true
	ranges := fakeTrim(&tr, 3*trimStep, func(trimRange) error {
		if first {
			first = false
			close(started)
			<-resume
		}
		return nil
	})
	loop := make(chan struct{})
	go func() {
		defer close(loop)
		_, _ = tr.run(func() {})
	}()
	<-started
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if freed, err := tr.stop(time.Hour); err != nil || freed != 3<<20 {
			t.Errorf("stop = %d, %v, want 3 MiB and no error", freed, err)
		}
	}()
	for !tr.ending.Load() {
		time.Sleep(time.Millisecond)
	}
	close(resume)
	<-loop
	<-stopped
	if len(*ranges) != 1+3 {
		t.Errorf("%d ranges, want 1 of the loop and 3 of the stop", len(*ranges))
	}
	if _, err := tr.run(func() {}); err != nil || len(*ranges) != 4 {
		t.Errorf("a trim after the stop: error %v, %d ranges", err, len(*ranges))
	}
}

func TestTrimStopNoTime(t *testing.T) {
	var tr trimmer
	ranges := fakeTrim(&tr, trimStep, nil)
	if _, err := tr.stop(-time.Second); err != nil || len(*ranges) != 0 {
		t.Errorf("stop with no time: error %v, %d ranges, want none", err, len(*ranges))
	}
}

// TestTrimLoopEnds checks that a guest with no disk of its own, for example
// on gVisor, has no trim loop, and that the end of the guest ends the loop.
func TestTrimLoopEnds(t *testing.T) {
	a := &agent{log: newLogger(io.Discard)}
	a.trimLoop(nil)
	fakeTrim(&a.trim, trimStep, nil)
	done := make(chan struct{})
	close(done)
	a.trimLoop(done)
}

// TestTrimKernel gives the real call to the kernel. The file systems of the
// test hosts are different, so each answer of the kernel is correct but
// EFAULT and a changed ioctl number.
func TestTrimKernel(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	var tr trimmer
	tr.open(dir)
	size, err := tr.size()
	if err != nil || size == 0 {
		t.Fatalf("size = %d, %v", size, err)
	}
	// A range after the end of the file system trims nothing.
	n, err := tr.call(trimRange{start: size + trimStep, length: 4096, minLen: trimMinLen})
	switch err {
	case nil, unix.EINVAL, unix.EPERM, unix.EOPNOTSUPP, unix.ENOTTY:
		t.Logf("the kernel answers %d, %v", n, err)
	default:
		t.Errorf("the kernel answers %d, %v", n, err)
	}
}
