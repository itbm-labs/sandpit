package vmm

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// The CPU measurement of the helpers, for OpStats.
//
// The gVisor helper measures the CPU time of the sandbox as it measures
// its memory (see memStat). The best measurement is the CPU counter of the
// cgroup of the sandbox: usage_usec in cpu.stat on cgroup v2, cpuacct.usage
// on cgroup v1. The kernel adds to it the time of all the processes in the
// cgroup: the gVisor Sentry, the stub processes that run the guest code
// and the gofer. In a systemd scope, runsc and the helper count too. The
// helper uses the counter only of a cgroup that belongs to this sandbox
// alone (ownCgroup).
//
// With no such cgroup, the helper adds the user and system times of the
// sandbox and gofer processes of runsc, and of their child processes that
// ended, from /proc/<pid>/stat. This is less: it does not count the stub
// processes of the guest that still run, so guest code that makes no
// system calls adds almost nothing.
//
// Landlock refuses to open new files after the jail, so the helper opens
// the files before the jail and keeps them open. A read at offset 0 of
// such a kernel file gives the current value.
//
// The libkrun helper runs the virtual CPUs of the microVM in its own
// threads, so the CPU time of the helper process is the CPU time of the
// sandbox (rusageNanos).

// userHZ is the unit of the times in /proc/<pid>/stat: clock ticks of
// 1/100 second. The kernel uses this value on all the architectures that
// Sandpit supports.
const userHZ = 100

// maxCPUNanos is the largest CPU time in nanoseconds that a measurement
// gives, about 146 years. A larger value is not real.
const maxCPUNanos = 1 << 62

// cpuStat reads the CPU time that the sandbox used on the host. A nil
// cpuStat and a cpuStat with no source measure nothing.
type cpuStat struct {
	// source is helperproto.CPUSourceCgroup or CPUSourceProc, or "" when
	// the helper cannot measure the CPU time.
	source string
	// where tells what the helper measures, for the log: the cgroup path,
	// or the PIDs of the processes.
	where string
	// parse reads the value of one file in nanoseconds.
	parse func([]byte) (int64, bool)

	mu    sync.Mutex
	files []*os.File
	buf   []byte
}

// openCPUStat opens the files of the CPU measurement of the sandbox id: the
// CPU counter of its own cgroup, else the stat files of the sandbox and
// gofer processes. A PID of 0 or less is not used. It returns a cpuStat
// with no source when it cannot measure.
func openCPUStat(p memPaths, id string, sandboxPID, goferPID int) *cpuStat {
	if sandboxPID <= 0 {
		return &cpuStat{}
	}
	if c := openCgroupCPU(p, id, sandboxPID); c != nil {
		return c
	}
	if c := openProcCPU(p, sandboxPID, goferPID); c != nil {
		return c
	}
	return &cpuStat{}
}

// openCgroupCPU opens the CPU counter of the cgroup of pid, when that
// cgroup belongs to the sandbox id (ownCgroup). It returns nil when it
// cannot.
func openCgroupCPU(p memPaths, id string, pid int) *cpuStat {
	f, cg, v2 := openOwnCgroupFile(p, id, pid, "cpuacct", "cpu.stat", "cpuacct.usage")
	if f == nil {
		return nil
	}
	// cpuacct.usage has the form of a memory counter: a number of
	// nanoseconds and a new line.
	parse := parseCgroupBytes
	if v2 {
		parse = parseCPUStat
	}
	c := &cpuStat{source: helperproto.CPUSourceCgroup, where: cg, parse: parse, files: []*os.File{f}, buf: make([]byte, maxMemFile)}
	if _, ok := c.read(); !ok {
		c.close()
		return nil
	}
	return c
}

// openProcCPU opens the stat files of the processes. It returns nil when
// it cannot open the file of the first PID.
func openProcCPU(p memPaths, pids ...int) *cpuStat {
	c := &cpuStat{source: helperproto.CPUSourceProc, parse: parseProcStatTimes, buf: make([]byte, maxMemFile)}
	var used []string
	for i, pid := range pids {
		if pid <= 0 {
			continue
		}
		f, err := os.Open(filepath.Join(p.proc, strconv.Itoa(pid), "stat"))
		if err != nil {
			if i == 0 {
				return nil
			}
			continue
		}
		c.files = append(c.files, f)
		used = append(used, strconv.Itoa(pid))
	}
	c.where = "processes " + strings.Join(used, " ")
	if _, ok := c.read(); !ok {
		c.close()
		return nil
	}
	return c
}

// read returns the CPU time in nanoseconds, and false when it cannot
// measure it. It is safe for concurrent use.
func (c *cpuStat) read() (int64, bool) {
	if c == nil || c.source == "" {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var total int64
	for _, f := range c.files {
		n, err := f.ReadAt(c.buf, 0)
		if n == len(c.buf) || n == 0 && err != nil {
			return 0, false
		}
		v, ok := c.parse(c.buf[:n])
		if !ok || v > maxCPUNanos-total {
			return 0, false
		}
		total += v
	}
	return total, true
}

// close closes the files.
func (c *cpuStat) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, f := range c.files {
		f.Close()
	}
	c.files, c.source = nil, ""
}

// parseCPUStat reads the usage_usec line of a cgroup v2 cpu.stat text, and
// returns the value in nanoseconds.
func parseCPUStat(data []byte) (int64, bool) {
	for line := range bytes.Lines(data) {
		f := bytes.Fields(line)
		if len(f) == 0 || string(f[0]) != "usage_usec" {
			continue
		}
		if len(f) != 2 {
			return 0, false
		}
		v, ok := parseCounter(f[1])
		if !ok || v > maxCPUNanos/1000 {
			return 0, false
		}
		return v * 1000, true
	}
	return 0, false
}

// parseProcStatTimes reads a /proc/<pid>/stat text and returns the user
// and system times of the process and of its child processes that ended
// (utime, stime, cutime and cstime), in nanoseconds.
func parseProcStatTimes(data []byte) (int64, bool) {
	// The second field is the command name in brackets. The name can hold
	// spaces and brackets, so the fields start after the last ')'.
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return 0, false
	}
	f := bytes.Fields(data[i+1:])
	// f[0] is field 3 of proc(5) (state), so utime (field 14) is f[11],
	// and cstime (field 17) is f[14].
	const first, last = 11, 14
	if len(f) <= last {
		return 0, false
	}
	var ticks int64
	for _, s := range f[first : last+1] {
		v, ok := parseCounter(s)
		if !ok || v > math.MaxInt64-ticks {
			return 0, false
		}
		ticks += v
	}
	const tick = 1_000_000_000 / userHZ
	if ticks > maxCPUNanos/tick {
		return 0, false
	}
	return ticks * tick, true
}

// parseCounter reads a decimal number with no sign.
func parseCounter(s []byte) (int64, bool) {
	if len(s) == 0 || s[0] < '0' || s[0] > '9' {
		return 0, false
	}
	v, err := strconv.ParseInt(string(s), 10, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// rusageNanos returns the CPU time of the helper process (all its
// threads) in nanoseconds: the user and system times of getrusage
// RUSAGE_SELF. It returns false when it cannot measure it.
func rusageNanos() (int64, bool) {
	var ru unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &ru); err != nil {
		return 0, false
	}
	u, s := ru.Utime.Nano(), ru.Stime.Nano()
	if u < 0 || s < 0 || u > maxCPUNanos-s {
		return 0, false
	}
	return u + s, true
}
