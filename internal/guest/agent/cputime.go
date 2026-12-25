//go:build linux

package agent

import (
	"bytes"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// maxStatLine limits the part of /proc/stat that guestCPUTime reads. The
// first line has the sums of all CPUs.
const maxStatLine = 1 << 10

// clockTick is the unit of the CPU times in /proc/stat (USER_HZ). It is 100
// each second on the architectures of the guests.
const clockTick = 10 * time.Millisecond

// guestCPUTime returns the CPU time that the programs and the kernel of the
// guest used since the boot, or 0 when the kernel does not tell it. gVisor
// gives zeros. The daemon needs it when the helper cannot measure the CPU
// time of the virtual machine on the host.
func guestCPUTime() time.Duration {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStatLine))
	if err != nil {
		return 0
	}
	return parseCPUTime(data)
}

// parseCPUTime returns the time in user mode and in the kernel from the
// first line of /proc/stat, for example
// "cpu  4705 150 1120 16250 520 0 25 0 0 0". It leaves out the idle time and
// the time that the host gave to other programs (steal). It returns 0 for
// another text.
func parseCPUTime(data []byte) time.Duration {
	line, _, _ := bytes.Cut(data, []byte("\n"))
	f := strings.Fields(string(line))
	// cpu user nice system idle iowait irq softirq
	if len(f) < 8 || f[0] != "cpu" {
		return 0
	}
	var ticks int64
	for _, i := range []int{1, 2, 3, 6, 7} {
		n, err := strconv.ParseInt(f[i], 10, 64)
		if err != nil || n < 0 || n > maxCPUTicks {
			return 0
		}
		ticks += n
	}
	if ticks > maxCPUTicks {
		return 0
	}
	return time.Duration(ticks) * clockTick
}

// maxCPUTicks is the largest number of ticks that parseCPUTime accepts. It
// is more than 100 years.
const maxCPUTicks = 1 << 39
