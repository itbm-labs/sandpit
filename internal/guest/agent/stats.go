//go:build linux

package agent

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// opStats handles guestproto.OpStats: it reads what the microVM uses from
// /proc.
func (a *agent) opStats() guestproto.Response {
	if !a.opts.vm {
		return notSupported(guestproto.OpStats)
	}
	var st guestproto.Stats
	mem, err := os.ReadFile("/proc/meminfo")
	if err == nil {
		st.MemoryBytes, err = usedMemory(mem)
	}
	if err != nil {
		return errResp("cannot read the memory use: %v", err)
	}
	cpu, err := os.ReadFile("/proc/stat")
	if err == nil {
		st.CPUNanos, err = usedCPU(cpu)
	}
	if err != nil {
		return errResp("cannot read the CPU use: %v", err)
	}
	return guestproto.Response{OK: true, Stats: &st}
}

// usedMemory returns MemTotal less MemAvailable of /proc/meminfo, in bytes.
func usedMemory(meminfo []byte) (int64, error) {
	var total, available int64 = -1, -1
	for line := range bytes.Lines(meminfo) {
		name, value, ok := strings.Cut(string(line), ":")
		if !ok || (name != "MemTotal" && name != "MemAvailable") {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), "kB")), 10, 53)
		if err != nil {
			return 0, fmt.Errorf("%s in /proc/meminfo: %w", name, err)
		}
		if name == "MemTotal" {
			total = n
		} else {
			available = n
		}
	}
	if total < 0 || available < 0 || available > total {
		return 0, errors.New("/proc/meminfo has no valid MemTotal and MemAvailable")
	}
	return (total - available) << 10, nil
}

// userHZ is the unit of the times in /proc/stat. It is 100 for each
// architecture that Sandpit supports.
const userHZ = 100

// usedCPU returns the time that the CPUs did work, from the first line of
// /proc/stat: user, nice, system, irq and softirq. Guest time is a part of
// user, and idle, iowait and steal are not work of this guest.
func usedCPU(stat []byte) (int64, error) {
	line, _, _ := strings.Cut(string(stat), "\n")
	f := strings.Fields(line)
	if len(f) < 8 || f[0] != "cpu" {
		return 0, errors.New("/proc/stat has no cpu line")
	}
	var ticks int64
	for _, i := range []int{1, 2, 3, 6, 7} {
		n, err := strconv.ParseInt(f[i], 10, 48)
		if err != nil {
			return 0, fmt.Errorf("the cpu line in /proc/stat: %w", err)
		}
		ticks += n
	}
	return ticks * int64(time.Second/userHZ), nil
}
