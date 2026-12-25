package parallel

import (
	"slices"
	"sync/atomic"
	"testing"
)

func TestResults(t *testing.T) {
	var running, most atomic.Int32
	// The first two items end only when the third one runs, so the test
	// needs three items at the same time.
	third := make(chan struct{})
	items := []int{0, 1, 2, 3, 4, 5, 6, 7}
	var order []int
	Results(items, 3, func(i int) int {
		n := running.Add(1)
		defer running.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		switch i {
		case 0, 1:
			<-third
		case 2:
			close(third)
		}
		return i * i
	}, func(i, sq int) {
		if sq != i*i {
			t.Errorf("item %d has the result %d", i, sq)
		}
		order = append(order, i)
	})
	if !slices.Equal(order, items) {
		t.Errorf("results in the order %v", order)
	}
	if m := most.Load(); m > 3 {
		t.Errorf("%d items ran at the same time, want at most 3", m)
	}
	Results(nil, 0, func(int) int { return 0 }, func(int, int) { t.Error("a result for no item") })
}
