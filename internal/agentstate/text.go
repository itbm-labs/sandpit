package agentstate

import (
	"fmt"
	"time"
)

// Activity is the text of a state for a person, with the time since its
// start: "waits for permission (3m)". A question mark tells that the state
// is a guess: "idle? (3m)". An unknown state, for example of a newer
// daemon, gives "".
//
// since comes from the clock of the daemon. With a remote daemon, it can
// be later than now. The text then has no time.
func Activity(s State, guess bool, since, now time.Time) string {
	text := s.Label()
	if text == "" {
		return ""
	}
	if guess {
		text += "?"
	}
	if d := now.Sub(since); !since.IsZero() && d >= 0 {
		text += " (" + shortTime(d) + ")"
	}
	return text
}

// shortTime writes d with one unit: 40s, 3m, 2h or 5d.
func shortTime(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", d/time.Second)
	case d < time.Hour:
		return fmt.Sprintf("%dm", d/time.Minute)
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dd", d/(24*time.Hour))
}
