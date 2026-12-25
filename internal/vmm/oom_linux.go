package vmm

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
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
type oomStat struct {
	// events is memory.events of cgroup v2, or memory.oom_control of
	// cgroup v1.
	events *os.File
	// failcnt is memory.failcnt of cgroup v1, or nil.
	failcnt *os.File
	v2      bool
	where   string
	buf     []byte
}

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
	if _, ok := o.read(); !ok {
		o.close()
		return nil
	}
	return o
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
// the process ends, and with cgroup v2 also when they change.
func (o *oomStat) watchOOM(pidfd int, start oomCounts) string {
	last := start
	fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	if o.v2 {
		// The kernel tells about a change of memory.events with POLLPRI,
		// at most each 10 ms.
		fds = append(fds, unix.PollFd{Fd: int32(o.events.Fd()), Events: unix.POLLPRI})
	}
	for {
		if _, err := unix.Poll(fds, -1); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return ""
		}
		c, ok := o.read()
		if ok {
			last = c
		} else {
			// The cgroup is gone: its file would always be ready.
			fds = fds[:1]
		}
		if fds[0].Revents != 0 {
			return stopReason(start, last)
		}
	}
}

// startOOMWatch opens the counters and starts to watch them. Call it before
// the jail. The result of the watch comes from h.oomReason.
func (h *helper) startOOMWatch() {
	o := openOOMStat(hostMemPaths, h.cfg.SandboxID, int(h.guestPID.Load()))
	if o == nil {
		h.log.Info("the helper cannot tell if the memory limit stops the sandbox")
		return
	}
	// The sandbox is new, but its cgroup can be older.
	start, ok := o.read()
	if !ok {
		o.close()
		return
	}
	h.oomDone = make(chan string, 1)
	go func() {
		defer o.close()
		h.oomDone <- o.watchOOM(h.sandboxFD, start)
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
