package sinks

import (
	"testing"

	"github.com/itbm-labs/sandpit/internal/events"
)

// seqs returns the sequence numbers of events.
func seqs(es []events.Event) []int64 {
	out := make([]int64, len(es))
	for i, e := range es {
		out[i] = e.Seq
	}
	return out
}

func equalSeqs(a []int64, b ...int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestQueueDropsOldest(t *testing.T) {
	q := newQueue(3)
	for i := int64(1); i <= 5; i++ {
		q.push(events.Event{Seq: i})
	}
	n, dropped := q.counts()
	if n != 3 || dropped != 2 {
		t.Fatalf("counts() = %d, %d; want 3, 2", n, dropped)
	}
	if got := seqs(q.take(10)); !equalSeqs(got, 3, 4, 5) {
		t.Errorf("take() = %v, want [3 4 5]", got)
	}
	if got := q.take(10); got != nil {
		t.Errorf("take() of an empty queue = %v, want nil", got)
	}
	// The ring wraps around.
	for i := int64(6); i <= 9; i++ {
		q.push(events.Event{Seq: i})
	}
	if got := seqs(q.take(2)); !equalSeqs(got, 7, 8) {
		t.Errorf("take(2) = %v, want [7 8]", got)
	}
	if got := seqs(q.take(2)); !equalSeqs(got, 9) {
		t.Errorf("take(2) = %v, want [9]", got)
	}
	if _, dropped := q.counts(); dropped != 3 {
		t.Errorf("dropped = %d, want 3", dropped)
	}
}

func TestQueueSignal(t *testing.T) {
	q := newQueue(4)
	select {
	case <-q.ready:
		t.Fatal("a new queue is ready")
	default:
	}
	q.push(events.Event{Seq: 1})
	q.push(events.Event{Seq: 2}) // The signal does not wait.
	select {
	case <-q.ready:
	default:
		t.Fatal("no signal after a push")
	}
}

func TestQueueRequeue(t *testing.T) {
	q := newQueue(4)
	q.push(events.Event{Seq: 3})
	q.push(events.Event{Seq: 4})
	q.requeue([]events.Event{{Seq: 1}, {Seq: 2}})
	if got := seqs(q.take(10)); !equalSeqs(got, 1, 2, 3, 4) {
		t.Errorf("after requeue: %v, want [1 2 3 4]", got)
	}
	// When the events do not all fit, the newest stay.
	q.push(events.Event{Seq: 5})
	q.push(events.Event{Seq: 6})
	q.push(events.Event{Seq: 7})
	q.requeue([]events.Event{{Seq: 2}, {Seq: 3}, {Seq: 4}})
	if got := seqs(q.take(10)); !equalSeqs(got, 4, 5, 6, 7) {
		t.Errorf("after requeue into a fuller queue: %v, want [4 5 6 7]", got)
	}
	if _, dropped := q.counts(); dropped != 2 {
		t.Errorf("dropped = %d, want 2", dropped)
	}
	// A full queue takes nothing.
	for i := int64(10); i < 14; i++ {
		q.push(events.Event{Seq: i})
	}
	q.requeue([]events.Event{{Seq: 9}})
	if got := seqs(q.take(10)); !equalSeqs(got, 10, 11, 12, 13) {
		t.Errorf("after requeue into a full queue: %v", got)
	}
	if _, dropped := q.counts(); dropped != 3 {
		t.Errorf("dropped = %d, want 3", dropped)
	}
	q.requeue(nil)
}

func TestQueueResize(t *testing.T) {
	q := newQueue(4)
	for i := int64(1); i <= 6; i++ {
		q.push(events.Event{Seq: i})
	}
	q.resize(2)
	if got := seqs(q.take(10)); !equalSeqs(got, 5, 6) {
		t.Errorf("after a resize to 2: %v, want [5 6]", got)
	}
	if _, dropped := q.counts(); dropped != 4 {
		t.Errorf("dropped = %d, want 4", dropped)
	}
	q.push(events.Event{Seq: 7})
	q.resize(8)
	for i := int64(8); i <= 14; i++ {
		q.push(events.Event{Seq: i})
	}
	if got := seqs(q.take(100)); !equalSeqs(got, 7, 8, 9, 10, 11, 12, 13, 14) {
		t.Errorf("after a resize to 8: %v", got)
	}
	q.resize(8) // The same size does nothing.
	q.resize(0) // A size of 0 gives 1.
	q.push(events.Event{Seq: 15})
	q.push(events.Event{Seq: 16})
	if got := seqs(q.take(10)); !equalSeqs(got, 16) {
		t.Errorf("after a resize to 0: %v, want [16]", got)
	}
}
