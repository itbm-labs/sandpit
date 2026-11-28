//go:build !linux

package config

func hostMemory() int64 { return 8 << 30 }
