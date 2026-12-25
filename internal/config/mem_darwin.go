package config

import (
	"math"

	"golang.org/x/sys/unix"
)

// HostMemory returns the total memory of the host in bytes, or 0 when
// Sandpit cannot read it.
func HostMemory() int64 {
	n, err := unix.SysctlUint64("hw.memsize")
	if err != nil || n > math.MaxInt64 {
		return 0
	}
	return int64(n)
}

func hostMemory() int64 {
	if m := HostMemory(); m > 0 {
		return m
	}
	return 8 << 30
}
