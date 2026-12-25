package gateway

import (
	"sync"
	"time"
)

// tokenBucket limits how often a sandbox can do something that costs the
// guest almost nothing. The zero value is a full bucket.
type tokenBucket struct {
	mu      sync.Mutex
	tokens  float64
	last    time.Time
	started bool
}

// take takes one token. It returns false when the bucket is empty. The
// bucket holds burst tokens at most, and gets rate tokens each second.
func (b *tokenBucket) take(now time.Time, rate, burst float64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.started {
		b.started, b.tokens, b.last = true, burst, now
	}
	if dt := now.Sub(b.last).Seconds(); dt > 0 {
		b.tokens = min(burst, b.tokens+dt*rate)
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
