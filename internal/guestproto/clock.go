package guestproto

import "time"

// OpClock gives the time of the host to the guest agent of a microVM.
// Request.Clock is the wall clock of the host. The guest sets its clock
// when the difference is more than MaxClockOffset. It answers with one
// Response frame. The virtual clock of a microVM can stop while the host
// sleeps, and the guest has no other source of the time. Feature:
// FeatureClock. A gVisor sandbox uses the clock of the host, so its guest
// agent does not have the feature.
const OpClock = "clock.set"

// FeatureClock tells that the guest agent serves OpClock.
const FeatureClock = "clock"

// MaxClockOffset is the largest difference between the clocks of the guest
// and the host that the guest does not correct. A smaller difference comes
// from the time that the request needs.
const MaxClockOffset = time.Second

// The times that OpClock accepts. A host with a time out of this range has
// a wrong clock, and the guest then keeps its own time.
var (
	minClock = time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	maxClock = time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC)
)

// ValidClock tells if the guest can use t as its time.
func ValidClock(t time.Time) bool { return !t.Before(minClock) && t.Before(maxClock) }
