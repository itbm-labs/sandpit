package config

import "golang.org/x/sys/unix"

// HostMemory returns the total memory of the host in bytes, or 0 when
// Sandpit cannot read it.
func HostMemory() int64 {
	var si unix.Sysinfo_t
	if err := unix.Sysinfo(&si); err != nil {
		return 0
	}
	return int64(si.Totalram) * int64(si.Unit)
}

func hostMemory() int64 {
	if m := HostMemory(); m > 0 {
		return m
	}
	return 8 << 30
}
