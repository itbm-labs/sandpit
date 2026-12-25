package gateway

import (
	"testing"
	"time"
)

func TestTokenBucket(t *testing.T) {
	var b tokenBucket
	now := time.Unix(1000, 0)
	take := func() int {
		n := 0
		for b.take(now, 2, 5) {
			n++
		}
		return n
	}
	if n := take(); n != 5 {
		t.Fatalf("%d tokens at the start, want 5", n)
	}
	now = now.Add(time.Second)
	if n := take(); n != 2 {
		t.Fatalf("%d tokens after one second, want 2", n)
	}
	// A clock that goes back gives no tokens and does not block the bucket.
	now = now.Add(-time.Hour)
	if n := take(); n != 0 {
		t.Fatalf("%d tokens after the clock went back, want 0", n)
	}
	now = now.Add(2 * time.Hour)
	if n := take(); n != 5 {
		t.Fatalf("%d tokens after a long time, want 5", n)
	}
}
