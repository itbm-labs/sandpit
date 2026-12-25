//go:build linux

package agent

import (
	"slices"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestUsedMemory(t *testing.T) {
	const good = "MemTotal:        4000000 kB\nMemFree:          100000 kB\nMemAvailable:    3000000 kB\nBuffers:  1 kB\n"
	if n, err := usedMemory([]byte(good)); err != nil || n != 1000000<<10 {
		t.Errorf("used = %d, %v", n, err)
	}
	for _, bad := range []string{"", "MemTotal: 5 kB\n", "MemTotal: x kB\nMemAvailable: 1 kB\n", "MemTotal: 1 kB\nMemAvailable: 2 kB\n", "MemTotal: -1 kB\nMemAvailable: -2 kB\n"} {
		if n, err := usedMemory([]byte(bad)); err == nil {
			t.Errorf("%q gives %d", bad, n)
		}
	}
}

func TestUsedCPU(t *testing.T) {
	// user, nice, system, idle, iowait, irq, softirq, steal, guest.
	if n, err := usedCPU([]byte("cpu  100 20 30 9999 888 4 6 777 50 0\ncpu0 1 1 1 1 1 1 1 1 1 1\n")); err != nil || n != 1_600_000_000 {
		t.Errorf("used = %d, %v", n, err)
	}
	for _, bad := range []string{"", "cpu 1 2 3\n", "intr 1 2 3 4 5 6 7 8\n", "cpu 1 2 x 4 5 6 7 8\n"} {
		if n, err := usedCPU([]byte(bad)); err == nil {
			t.Errorf("%q gives %d", bad, n)
		}
	}
}

// TestOpStats reads the real /proc of the computer. Only the guest agent of
// a microVM serves the operation.
func TestOpStats(t *testing.T) {
	a := &agent{log: newLogger(&testWriter{})}
	if resp := a.opStats(); resp.OK {
		t.Error("a gVisor sandbox serves the statistics")
	}
	if slices.Contains(a.featureList(), guestproto.FeatureStats) {
		t.Error("a gVisor sandbox lists the feature")
	}
	a.opts.vm = true
	if !slices.Contains(a.featureList(), guestproto.FeatureStats) {
		t.Error("a microVM does not list the feature")
	}
	resp := a.opStats()
	if !resp.OK || resp.Stats == nil || resp.Stats.MemoryBytes <= 0 || resp.Stats.CPUNanos <= 0 {
		t.Errorf("the statistics: %+v, %+v", resp, resp.Stats)
	}
}
