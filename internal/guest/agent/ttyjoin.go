//go:build linux

package agent

import (
	"errors"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// joinWindow is the longest time that output of a terminal waits for more
// output. A person does not see it.
const joinWindow = 2 * time.Millisecond

// joinEnough is the output that does not wait for more.
const joinEnough = maxChunk / 2

// joinReader reads the output of a terminal, and joins the small pieces of
// continuous output. A program writes a terminal line by line, and each
// piece of output costs a frame on the way from the guest agent to the
// client. The first output after a pause, such as the echo of a key, goes
// out at once.
type joinReader struct {
	f *os.File
	// rc reads what is there with no wait. It is nil when f cannot do it.
	rc syscall.RawConn
	// last is the end of the last read.
	last time.Time
	// sleep is time.Sleep. Tests change it.
	sleep func(time.Duration)
}

func newJoinReader(f *os.File) *joinReader {
	r := &joinReader{f: f, sleep: time.Sleep}
	if rc, err := f.SyscallConn(); err == nil {
		r.rc = rc
	}
	return r
}

// Read waits for output as f does. When the last read ended less than
// joinWindow ago, it also waits for the rest of the window, and adds the
// output of that time. An error after output comes with the next Read: f
// gives it again.
func (r *joinReader) Read(p []byte) (int, error) {
	n, err := r.f.Read(p)
	if err != nil || r.rc == nil {
		return n, err
	}
	n += r.more(p[n:])
	if wait := joinWindow - time.Since(r.last); wait > 0 && n < min(joinEnough, len(p)) {
		r.sleep(wait)
		n += r.more(p[n:])
	}
	r.last = time.Now()
	return n, nil
}

// more reads the output that is there now, up to len(p) bytes. A terminal
// gives at most 4 KiB in one read.
func (r *joinReader) more(p []byte) int {
	total := 0
	for total < len(p) {
		n, rerr := 0, error(nil)
		err := r.rc.Read(func(fd uintptr) bool {
			n, rerr = unix.Read(int(fd), p[total:])
			return true // Do not wait for more output.
		})
		if errors.Is(rerr, unix.EINTR) {
			continue
		}
		if err != nil || rerr != nil || n <= 0 {
			break
		}
		total += n
	}
	return total
}
