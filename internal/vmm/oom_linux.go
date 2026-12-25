package vmm

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

// oomStat reads the counters that tell if the kernel killed a process of
// the sandbox because of the memory. The kernel sends SIGKILL, so the
// sandbox cannot tell the reason itself. runsc removes the cgroup a moment
// after the end of the sandbox, and an open file of a removed cgroup gives
// ENODEV, so the helper opens the files at the start and reads them at the
// end of the sandbox process (watchOOM).
//
// The kernel does not always kill the sandbox process: it can kill one
// process of a program in the sandbox, and the sandbox continues to run. The
// daemon gets the number of these processes with OpStats (kills).
type oomStat struct {
	// events is memory.events of cgroup v2, or memory.oom_control of
	// cgroup v1.
	events *os.File
	// failcnt is memory.failcnt of cgroup v1, or nil.
	failcnt *os.File
	v2      bool
	where   string

	// mu protects the fields below, and buf in read.
	mu  sync.Mutex
	buf []byte
	// start and last are the counters at the start of the watch and at the
	// last read.
	start, last oomCounts
	// killedAt is the time of the last read that saw a new killed process,
	// or the zero time.
	killedAt time.Time
}

const (
	// oomPoll is the time between two reads of the counters of cgroup v1,
	// which cannot tell about a change. It is the largest error of killedAt.
	oomPoll = time.Second
	// oomStopWindow is the longest time between the last killed process and
	// the end of the sandbox when the kill is the reason of the end. The
	// kernel can kill a process of the sandbox long before.
	oomStopWindow = 5 * time.Second
)

// oomCounts are the counters of an oomStat.
type oomCounts struct {
	// limit counts how often the cgroup reached its own limit: with
	// cgroup v2, only when the kernel could free no memory.
	limit int64
	// kills counts the processes of the cgroup that the kernel killed.
	kills int64
}

// openOOMStat opens the counters of the cgroup of pid, when that cgroup
// belongs to the sandbox id (ownCgroup). It returns nil when it cannot, for
// example for a sandbox with no memory limit.
func openOOMStat(p memPaths, id string, pid int) *oomStat {
	if pid <= 0 {
		return nil
	}
	f, cg, v2 := openOwnCgroupFile(p, id, pid, "memory", "memory.events", "memory.oom_control")
	if f == nil {
		return nil
	}
	o := &oomStat{events: f, v2: v2, where: cg, buf: make([]byte, maxMemFile)}
	if !v2 {
		o.failcnt, _, _ = openOwnCgroupFile(p, id, pid, "memory", "", "memory.failcnt")
	}
	// The sandbox is new, but its cgroup can be older.
	start, ok := o.read()
	if !ok {
		o.close()
		return nil
	}
	o.start, o.last = start, start
	return o
}

// update reads the counters again. It returns false when it cannot read
// them, for example because the cgroup is gone.
func (o *oomStat) update() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	c, ok := o.read()
	if !ok {
		return false
	}
	if c.kills > o.last.kills {
		o.killedAt = time.Now()
	}
	o.last = c
	return true
}

// kills returns the number of the processes that the kernel killed since the
// start of the sandbox, the time of the last one and the reason. The number
// is 0 when the helper cannot tell.
func (o *oomStat) kills() (n int64, reason string, at time.Time) {
	if o == nil {
		return 0, "", time.Time{}
	}
	o.update()
	o.mu.Lock()
	defer o.mu.Unlock()
	if reason = stopReason(o.start, o.last); reason == "" {
		return 0, "", time.Time{}
	}
	return o.last.kills - o.start.kills, reason, o.killedAt
}

// read returns the counters, and false when it cannot read them.
func (o *oomStat) read() (oomCounts, bool) {
	data, ok := readOpenFile(o.events, o.buf)
	if !ok {
		return oomCounts{}, false
	}
	var c oomCounts
	if c.kills, ok = parseKeyed(data, "oom_kill"); !ok {
		return oomCounts{}, false
	}
	if o.v2 {
		c.limit, ok = parseKeyed(data, "oom")
		return c, ok
	}
	if o.failcnt == nil {
		return oomCounts{}, false
	}
	if data, ok = readOpenFile(o.failcnt, o.buf); !ok {
		return oomCounts{}, false
	}
	c.limit, ok = parseCgroupBytes(data)
	return c, ok
}

func (o *oomStat) close() {
	if o == nil {
		return
	}
	o.events.Close()
	if o.failcnt != nil {
		o.failcnt.Close()
	}
}

// readOpenFile reads a small kernel file from its start. It returns false
// when the file is larger than buf.
func readOpenFile(f *os.File, buf []byte) ([]byte, bool) {
	n, err := f.ReadAt(buf, 0)
	if n == 0 || n == len(buf) || (err != nil && !errors.Is(err, io.EOF)) {
		return nil, false
	}
	return buf[:n], true
}

// parseKeyed returns the value of key in a cgroup file with one "key value"
// pair on each line.
func parseKeyed(data []byte, key string) (int64, bool) {
	for line := range bytes.Lines(data) {
		k, v, ok := strings.Cut(strings.TrimSuffix(string(line), "\n"), " ")
		if ok && k == key {
			return parseCgroupBytes([]byte(v))
		}
	}
	return 0, false
}

// stopReason tells why the kernel killed the sandbox, from the counters at
// its start and at its end. It returns "" when the kernel killed nothing.
func stopReason(start, end oomCounts) string {
	switch {
	case end.kills <= start.kills:
		return ""
	case end.limit > start.limit:
		return vmmconf.StopMemoryLimit
	}
	return vmmconf.StopHostMemory
}

// watchOOM waits for the end of the process of pidfd and returns the reason
// of an end because of the memory, or "". It reads the counters as soon as
// the process ends, and while the process runs when they change (cgroup v2)
// or each oomPoll (cgroup v1).
func (o *oomStat) watchOOM(pidfd int) string {
	fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	timeout := int(oomPoll / time.Millisecond)
	if o.v2 {
		// The kernel tells about a change of memory.events with POLLPRI,
		// at most each 10 ms.
		fds = append(fds, unix.PollFd{Fd: int32(o.events.Fd()), Events: unix.POLLPRI})
		timeout = -1
	}
	for {
		if _, err := unix.Poll(fds, timeout); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return ""
		}
		if !o.update() {
			// The cgroup is gone: its file would always be ready.
			fds, timeout = fds[:1], -1
		}
		if fds[0].Revents != 0 {
			o.mu.Lock()
			defer o.mu.Unlock()
			if time.Since(o.killedAt) > oomStopWindow {
				return ""
			}
			return stopReason(o.start, o.last)
		}
	}
}

// startOOMWatch opens the counters and starts to watch them. Call it before
// the jail. The result of the watch comes from h.oomDone.
func (h *helper) startOOMWatch() {
	o := openOOMStat(hostMemPaths, h.cfg.SandboxID, int(h.guestPID.Load()))
	if o == nil {
		h.log.Info("the helper cannot tell if the memory limit stops the sandbox")
		return
	}
	h.oom, h.oomDone = o, make(chan string, 1)
	go func() {
		defer o.close()
		h.oomDone <- o.watchOOM(h.sandboxFD)
	}()
}

// writeStopInfo writes the reason of the end of the sandbox for the daemon.
// Call it after the end of runsc.
func (h *helper) writeStopInfo() {
	// An end that somebody asked for is not an end because of the memory,
	// also when the kernel killed another process of the sandbox before.
	if h.oomDone == nil || h.runscErr == nil || h.killed.Load() {
		return
	}
	select {
	case reason := <-h.oomDone:
		if reason == "" {
			return
		}
		h.log.Warn("the kernel killed the sandbox because of the memory", "reason", reason)
		if err := (vmmconf.StopInfo{Reason: reason}).Write(h.cfg.RuntimeDir); err != nil {
			h.log.Warn("cannot write the reason of the stop", "err", err)
		}
	case <-time.After(time.Second):
		h.log.Warn("the helper does not know if the memory limit stopped the sandbox")
	}
}
