//go:build linux

package agent

import (
	"cmp"
	"io"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// drainPoll is the time between two checks of an output that waits for a
// slow client after the exit of the process (drainOutput).
const drainPoll = 20 * time.Millisecond

// defaultPipeSize is the size of a pipe that cannot tell its size, for
// example a PTY.
const defaultPipeSize = 64 << 10

// outPipe is the end of an output pipe or of a PTY that sandpit-init
// reads, and the progress of its reader (copyTo).
type outPipe struct {
	f *os.File
	// r reads the output of f. It is f, or a joinReader for a terminal,
	// which holds output for less time than drainPoll.
	r io.Reader
	// moved counts the bytes that the reader gave to the client.
	moved atomic.Int64
	// busy is true while the reader gives a chunk to the client.
	busy atomic.Bool
	// ended closes when the reader stops.
	ended chan struct{}
}

func newOutPipe(f *os.File) *outPipe {
	return &outPipe{f: f, r: f, ended: make(chan struct{})}
}

// copyTo reads the output until its end and gives each chunk to write,
// which can wait for the client. It returns the error of write, or nil
// after the end of the output or a read error. Call it one time.
func (p *outPipe) copyTo(write func([]byte) error) error {
	defer close(p.ended)
	buf := make([]byte, maxChunk)
	for {
		n, err := p.r.Read(buf)
		if n > 0 {
			p.busy.Store(true)
			werr := write(buf[:n])
			p.moved.Add(int64(n))
			p.busy.Store(false)
			if werr != nil {
				return werr
			}
		}
		if err != nil {
			return nil
		}
	}
}

// size returns the number of bytes that the pipe can hold.
func (p *outPipe) size() int64 {
	n := -1
	if rc, err := p.f.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) {
			if v, err := unix.FcntlInt(fd, unix.F_GETPIPE_SZ, 0); err == nil {
				n = v
			}
		})
	}
	if n <= 0 {
		return defaultPipeSize
	}
	return int64(n)
}

// empty tells if no output waits in the pipe or in the reader.
func (p *outPipe) empty() bool {
	n := 0
	if rc, err := p.f.SyscallConn(); err == nil {
		_ = rc.Control(func(fd uintptr) {
			// TIOCINQ is FIONREAD.
			if v, err := unix.IoctlGetInt(int(fd), unix.TIOCINQ); err == nil {
				n = v
			}
		})
	}
	return n == 0 && !p.busy.Load()
}

// drainTimeout returns the constant drainTimeout, or the value of a test.
func (a *agent) drainTimeout() time.Duration {
	return cmp.Or(a.opts.drainTimeout, drainTimeout)
}

// drainOutput waits for the rest of the output of a process that exited.
// Call it at once after the exit. It returns when all the pipes ended. A
// background process can keep a pipe open, so after wait it does not wait
// for the end, but only until the client has the output that the process
// wrote before its exit: that output can wait in the pipe for a slow
// client. The output that the background process adds does not hold
// drainOutput: it returns after as many bytes as the pipe and the reader
// can hold.
func drainOutput(pipes []*outPipe, wait time.Duration) {
	limits := make([]int64, len(pipes))
	for i, p := range pipes {
		limits[i] = p.moved.Load() + p.size() + 2*maxChunk
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	timeout := false
	for i, p := range pipes {
		if !timeout {
			select {
			case <-p.ended:
				continue
			case <-timer.C:
				timeout = true
			}
		}
		p.waitMoved(limits[i])
	}
}

// waitMoved waits until the pipe ended, until it is empty, or until the
// client got limit bytes.
func (p *outPipe) waitMoved(limit int64) {
	// The reader is not busy for a moment between its read and its write,
	// so one empty check is not sufficient.
	for n := 0; n < 2 && p.moved.Load() < limit; {
		select {
		case <-p.ended:
			return
		case <-time.After(drainPoll):
		}
		if p.empty() {
			n++
		} else {
			n = 0
		}
	}
}
