package helperproc

import (
	"testing"
	"time"
)

func TestReadyDelay(t *testing.T) {
	for _, tc := range []struct{ elapsed, want time.Duration }{
		{-time.Second, 5 * time.Millisecond},
		{0, 5 * time.Millisecond},
		{200 * time.Millisecond, 5 * time.Millisecond},
		{time.Second, 20 * time.Millisecond},
		{4 * time.Second, 80 * time.Millisecond},
		{time.Minute, 100 * time.Millisecond},
	} {
		if got := ReadyDelay(tc.elapsed); got != tc.want {
			t.Errorf("ReadyDelay(%s) = %s, want %s", tc.elapsed, got, tc.want)
		}
	}
	// The start timeout of the drivers is 60 s.
	checks := 0
	for e := time.Duration(0); e < time.Minute; e += ReadyDelay(e) {
		checks++
	}
	if checks > 1000 {
		t.Errorf("%d checks in one minute, want at most 1000", checks)
	}
}
