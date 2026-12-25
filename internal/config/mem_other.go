//go:build !linux && !darwin

package config

// HostMemory returns 0: Sandpit does not read the memory of the host on
// this system.
func HostMemory() int64 { return 0 }

func hostMemory() int64 { return 8 << 30 }
