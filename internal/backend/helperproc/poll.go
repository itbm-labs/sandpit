package helperproc

import "time"

const (
	minReadyDelay = 5 * time.Millisecond
	maxReadyDelay = 100 * time.Millisecond
)

// ReadyDelay returns the time to wait before the next check of a helper that
// starts, or of its guest agent. elapsed is the time since the start. The
// delay is about 2 percent of elapsed, so that the checks make no start much
// longer: a check costs a connection to the helper, and a slow start gets no
// more than some hundreds of them.
func ReadyDelay(elapsed time.Duration) time.Duration {
	return min(max(elapsed/50, minReadyDelay), maxReadyDelay)
}
