//go:build linux

package agent

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The free space of the disk of a microVM (FITRIM).
//
// The read-write disk is a sparse file on the host. Without more steps, it
// can only grow: ext4 does not tell the disk that a deleted file left free
// blocks. FITRIM tells it, and the VMM then makes a hole in the file, so the
// space goes back to the host.
//
// sandpit-init trims the disk each trimInterval, and one time at a stop. A
// trim costs little: the kernel does not trim a block group again when
// nothing became free in it. The mount option discard would do this work at
// each delete, and make a large delete slow.
//
// A sandbox on gVisor needs no trim: its files are files of the host.

const (
	// trimDelay is the time from the boot to the first trim.
	trimDelay = 2 * time.Minute
	// trimInterval is the time between two trims.
	trimInterval = 10 * time.Minute
	// trimStopLimit limits the trim at a stop.
	trimStopLimit = time.Second
	// trimStep is the number of bytes of one FITRIM call, so that a trim
	// can end between two calls. It is a multiple of the ext4 block group
	// (128 MiB): the kernel remembers only a complete group as trimmed.
	trimStep = 4 << 30
	// trimMinLen is the smallest free range to trim. Smaller holes would
	// only cut the file on the host into many pieces.
	trimMinLen = 64 << 10
)

// ioctlTrim is FITRIM of <linux/fs.h>: _IOWR('X', 121, struct fstrim_range).
// It is the same on amd64 and arm64.
const ioctlTrim = 0xc0185879

// trimRange is struct fstrim_range of <linux/fs.h>. The kernel writes the
// number of trimmed bytes into length.
type trimRange struct {
	start, length, minLen uint64
}

// trimmer trims one file system. The zero value has no disk and
// does nothing.
type trimmer struct {
	mu sync.Mutex
	// size returns the size of the file system in bytes.
	size func() (uint64, error)
	// call trims one range, and returns the number of trimmed bytes.
	call func(r trimRange) (uint64, error)
	// off tells that the disk takes no trim, or that the guest shuts down.
	off bool
	// ending ends a trim that runs at its next step.
	ending atomic.Bool
}

// open sets the file system of the open folder disk, or none for nil.
func (t *trimmer) open(disk *os.File) {
	if disk == nil {
		return
	}
	t.size = func() (uint64, error) {
		var st unix.Statfs_t
		if err := unix.Fstatfs(int(disk.Fd()), &st); err != nil {
			return 0, err
		}
		return st.Blocks * uint64(st.Bsize), nil
	}
	t.call = func(r trimRange) (uint64, error) {
		_, _, e := unix.Syscall(unix.SYS_IOCTL, disk.Fd(), ioctlTrim, uintptr(unsafe.Pointer(&r)))
		if e != 0 {
			return 0, e
		}
		return r.length, nil
	}
}

// run trims the free ranges of the file system, and returns the number of
// trimmed bytes. wait runs before each step.
func (t *trimmer) run(wait func()) (uint64, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.trim(func() bool {
		wait()
		return !t.ending.Load()
	})
}

// stop trims the file system one last time for at most limit, and refuses
// each later trim.
func (t *trimmer) stop(limit time.Duration) (uint64, error) {
	deadline := time.Now().Add(limit)
	t.ending.Store(true)
	t.mu.Lock()
	defer t.mu.Unlock()
	freed, err := t.trim(func() bool { return time.Now().Before(deadline) })
	t.off = true
	return freed, err
}

// trim trims one range after the other while next returns true. The caller
// holds t.mu.
func (t *trimmer) trim(next func() bool) (uint64, error) {
	if t.off || t.call == nil {
		return 0, nil
	}
	size, err := t.size()
	if err != nil {
		return 0, err
	}
	var freed uint64
	for start := uint64(0); start < size && next(); start += trimStep {
		n, err := t.call(trimRange{start: start, length: min(trimStep, size-start), minLen: trimMinLen})
		switch {
		case errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, unix.ENOTTY):
			t.off = true
			return freed, fmt.Errorf("the disk of this backend takes no trim: %w", err)
		case errors.Is(err, unix.EINVAL) && start > 0:
			// The kernel refuses a last range that is smaller than one block.
			return freed, nil
		case err != nil:
			return freed, err
		}
		freed += n
	}
	return freed, nil
}

// active tells if a later trim can do something.
func (t *trimmer) active() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.off && t.call != nil && !t.ending.Load()
}

// trimLoop trims the disk of a microVM until done is closed.
func (a *agent) trimLoop(done <-chan struct{}) {
	timer := time.NewTimer(trimDelay)
	defer timer.Stop()
	for a.trim.active() {
		select {
		case <-done:
			return
		case <-timer.C:
		}
		a.step("trim the disk", func() {
			freed, err := a.trim.run(a.freeze.wait)
			a.logTrim(freed, err)
		})
		timer.Reset(trimInterval)
	}
}

func (a *agent) logTrim(freed uint64, err error) {
	switch {
	case err != nil:
		a.log.printf("trim the disk: %v", err)
	case freed >= 1<<20:
		// The first trim after a boot also counts the ranges that never
		// had data.
		a.log.printf("trimmed %d MiB of free disk space", freed>>20)
	}
}
