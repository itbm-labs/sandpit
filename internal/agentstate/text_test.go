package agentstate

import (
	"testing"
	"time"
)

func TestActivity(t *testing.T) {
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	for _, tc := range []struct {
		state State
		guess bool
		age   time.Duration
		want  string
	}{
		{WaitingPermission, false, 3*time.Minute + 40*time.Second, "waits for permission (3m)"},
		{WaitingInput, false, 0, "waits for input (0s)"},
		{Idle, true, 59 * time.Second, "idle? (59s)"},
		{Working, false, 47 * time.Hour, "working (47h)"},
		{Finished, false, 50 * time.Hour, "finished (2d)"},
		// The clock of a remote daemon can be fast.
		{Working, false, -time.Second, "working"},
		// A newer daemon can have more states.
		{"dreams", false, time.Minute, ""},
	} {
		if got := Activity(tc.state, tc.guess, now.Add(-tc.age), now); got != tc.want {
			t.Errorf("Activity(%s, %v, %s) = %q, want %q", tc.state, tc.guess, tc.age, got, tc.want)
		}
	}
	if got := Activity(Working, false, time.Time{}, now); got != "working" {
		t.Errorf("no start: %q", got)
	}
}
