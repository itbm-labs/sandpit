package termtext

import (
	"math"
	"testing"
)

func TestSize(t *testing.T) {
	for n, want := range map[int64]string{
		0: "0 B", 1000: "1000 B", 1024: "1 KiB", 1536: "1.5 KiB",
		256 << 20: "256 MiB", 64 << 30: "64 GiB", 2 << 40: "2 TiB", 1536 << 20: "1536 MiB",
		100<<20 + 1: "100.0 MiB", 70*1<<30 + 300<<20 + 5: "70.3 GiB",
		math.MaxInt64: "8.0 EiB", -5: "-5 B",
	} {
		if got := Size(n); got != want {
			t.Errorf("Size(%d) = %q, want %q", n, got, want)
		}
	}
}
