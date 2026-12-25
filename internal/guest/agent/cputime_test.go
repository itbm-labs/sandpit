//go:build linux

package agent

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestParseCPUTime(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     time.Duration
	}{
		{"linux", "cpu  100 20 30 9999 888 4 5 777 100 20\ncpu0 1 1 1 1 1 1 1 1 1 1\n", 1590 * time.Millisecond},
		{"no end of the line", "cpu  1 0 0 0 0 0 0", 10 * time.Millisecond},
		{"gvisor", "cpu  0 0 0 0 0 0 0 0 0 0\n", 0},
		{"empty", "", 0},
		{"another line", "intr 1 2 3 4 5 6 7 8\n", 0},
		{"one cpu", "cpu0 1 2 3 4 5 6 7\n", 0},
		{"short", "cpu 1 2 3 4 5 6\n", 0},
		{"no number", "cpu 1 2 x 4 5 6 7\n", 0},
		{"negative", "cpu -1 2 3 4 5 6 7\n", 0},
		{"too large", "cpu 9223372036854775807 2 3 4 5 6 7\n", 0},
		{"too large sum", "cpu 549755813888 549755813888 3 4 5 6 7\n", 0},
	} {
		if got := parseCPUTime([]byte(tc.in)); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func FuzzParseCPUTime(f *testing.F) {
	f.Add([]byte("cpu  4705 150 1120 16250 520 0 25 0 0 0\ncpu0 1 2 3\n"))
	f.Add([]byte("cpu 549755813888 1 1 1 1 1 1"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if d := parseCPUTime(data); d < 0 || d > maxCPUTicks*clockTick {
			t.Fatalf("CPU time %d", d)
		}
	})
}

// The health answer has the CPU time of the guest.
func TestHealthCPUTime(t *testing.T) {
	data, err := os.ReadFile("/proc/stat")
	if err != nil || parseCPUTime(data) == 0 || !strings.HasPrefix(string(data), "cpu ") {
		t.Skipf("this kernel does not tell the CPU time: %v", err)
	}
	g := startGuest(t, guestproto.Config{}, nil)
	resp := g.call(guestproto.Request{Op: guestproto.OpHealth})
	if want := parseCPUTime(data); resp.CPUNanos < int64(want) {
		t.Errorf("CPU time %v, want %v or more", time.Duration(resp.CPUNanos), want)
	}
}
