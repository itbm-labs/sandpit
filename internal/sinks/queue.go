package sinks

import (
	"sync"

	"github.com/itbm-labs/sandpit/internal/events"
)

// queue is the bounded queue of the events that wait for one sink. Push
// never waits: when the queue is full, it drops the oldest event and
// counts it. It is safe for concurrent use.
type queue struct {
	mu   sync.Mutex
	buf  []events.Event
	head int // the index of the oldest event in buf
	n    int // the number of events in buf
	// dropped counts the events that the queue dropped.
	dropped uint64
	// ready gets a value when an event arrives. It has a buffer of one,
	// so a push never waits for the worker.
	ready chan struct{}
}

// newQueue returns a queue for at most size events (at least 1).
func newQueue(size int) *queue {
	size = max(size, 1)
	return &queue{buf: make([]events.Event, size), ready: make(chan struct{}, 1)}
}

// push adds an event. When the queue is full, it drops the oldest event.
func (q *queue) push(e events.Event) {
	q.mu.Lock()
	if q.n == len(q.buf) {
		q.dropOldest()
	}
	q.buf[(q.head+q.n)%len(q.buf)] = e
	q.n++
	q.mu.Unlock()
	q.signal()
}

// signal wakes the worker of the sink, if it waits.
func (q *queue) signal() {
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// dropOldest removes the oldest event and counts it. The caller holds
// q.mu, and the queue is not empty.
func (q *queue) dropOldest() {
	q.buf[q.head] = events.Event{}
	q.head = (q.head + 1) % len(q.buf)
	q.n--
	q.dropped++
}

// take removes at most max of the oldest events and returns them, oldest
// first.
func (q *queue) take(max int) []events.Event {
	q.mu.Lock()
	defer q.mu.Unlock()
	k := min(max, q.n)
	if k <= 0 {
		return nil
	}
	out := make([]events.Event, k)
	for i := range out {
		j := (q.head + i) % len(q.buf)
		out[i] = q.buf[j]
		q.buf[j] = events.Event{}
	}
	q.head = (q.head + k) % len(q.buf)
	q.n -= k
	return out
}

// requeue puts events that the worker took back in front of the queue,
// in their order. When they do not all fit, it keeps the newest events
// and counts the others as dropped, as push does.
func (q *queue) requeue(es []events.Event) {
	if len(es) == 0 {
		return
	}
	q.mu.Lock()
	free := len(q.buf) - q.n
	if len(es) > free {
		q.dropped += uint64(len(es) - free)
		es = es[len(es)-free:]
	}
	for i := len(es) - 1; i >= 0; i-- {
		q.head = (q.head - 1 + len(q.buf)) % len(q.buf)
		q.buf[q.head] = es[i]
		q.n++
	}
	q.mu.Unlock()
	if len(es) > 0 {
		q.signal()
	}
}

// resize changes the size of the queue. When the queue has more events
// than the new size, it drops the oldest ones and counts them.
func (q *queue) resize(size int) {
	size = max(size, 1)
	q.mu.Lock()
	defer q.mu.Unlock()
	if size == len(q.buf) {
		return
	}
	for q.n > size {
		q.dropOldest()
	}
	buf := make([]events.Event, size)
	for i := 0; i < q.n; i++ {
		buf[i] = q.buf[(q.head+i)%len(q.buf)]
	}
	q.buf, q.head = buf, 0
}

// counts returns the number of events in the queue and the number of
// events that it dropped.
func (q *queue) counts() (queued int, dropped uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.n, q.dropped
}
