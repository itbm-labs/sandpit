package guestproto

import (
	"testing"
	"time"
)

func TestValidClock(t *testing.T) {
	for _, tt := range []struct {
		name string
		t    time.Time
		want bool
	}{
		{"now", time.Now(), true},
		{"the first valid time", minClock, true},
		{"before the first valid time", minClock.Add(-1), false},
		{"the last valid time", maxClock.Add(-1), true},
		{"after the last valid time", maxClock, false},
		{"zero", time.Unix(0, 0), false},
	} {
		if got := ValidClock(tt.t); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}
