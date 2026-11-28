package events

import (
	"testing"
	"time"
)

func TestBusFilterAndReplay(t *testing.T) {
	b := NewBus(10)
	first := b.Publish(Event{Type: TypeAlert, Sandbox: "a"})
	ch, cancel := b.Subscribe(Filter{Types: []string{TypeAlert}, Sandbox: "a", AfterSeq: 0})
	defer cancel()
	b.Publish(Event{Type: TypeOperation, Sandbox: "a"})
	b.Publish(Event{Type: TypeAlert, Sandbox: "b"})
	b.Publish(Event{Type: TypeAlert, Sandbox: "a"})
	e := <-ch
	if e.Seq != first.Seq+3 {
		t.Fatalf("got seq %d, want %d", e.Seq, first.Seq+3)
	}
	ch2, cancel2 := b.Subscribe(Filter{AfterSeq: first.Seq + 1})
	defer cancel2()
	if e := <-ch2; e.Seq != first.Seq+2 {
		t.Fatalf("replay got seq %d, want %d", e.Seq, first.Seq+2)
	}
}

// drain returns the events that wait in ch.
func drain(ch <-chan Event) []Event {
	var out []Event
	for {
		select {
		case e := <-ch:
			out = append(out, e)
		default:
			return out
		}
	}
}

// After a daemon restart, a client continues with the last ID of the old
// daemon. The new daemon replays its whole history, and its IDs are larger
// than the IDs of the old daemon.
func TestBusReplayAfterRestart(t *testing.T) {
	old := NewBus(10)
	var last Event
	for i := 0; i < 5; i++ {
		last = old.Publish(Event{Type: TypeAlert})
	}
	// A restart takes much longer than this.
	time.Sleep(2 * time.Millisecond)
	b := NewBus(10)
	var want []int64
	for i := 0; i < 3; i++ {
		e := b.Publish(Event{Type: TypeSandboxState})
		if e.Seq <= last.Seq {
			t.Fatalf("new seq %d is not after the old seq %d", e.Seq, last.Seq)
		}
		want = append(want, e.Seq)
	}
	ch, cancel := b.Subscribe(Filter{AfterSeq: last.Seq})
	defer cancel()
	got := drain(ch)
	if len(got) != len(want) {
		t.Fatalf("replay of %d events after the old ID %d, want %d", len(got), last.Seq, len(want))
	}
	for i, e := range got {
		if e.Seq != want[i] {
			t.Errorf("replay %d: seq %d, want %d", i, e.Seq, want[i])
		}
	}
	// An ID from the future (a host clock that went back) also replays all.
	ch2, cancel2 := b.Subscribe(Filter{AfterSeq: want[2] + 1000})
	defer cancel2()
	if got := drain(ch2); len(got) != 3 {
		t.Errorf("replay after an unknown ID: %d events", len(got))
	}
	// An ID of this bus replays only the events after it.
	ch3, cancel3 := b.Subscribe(Filter{AfterSeq: want[1]})
	defer cancel3()
	if got := drain(ch3); len(got) != 1 || got[0].Seq != want[2] {
		t.Errorf("replay after %d: %+v", want[1], got)
	}
}

func TestBusSeqFitsJavaScript(t *testing.T) {
	e := NewBus(1).Publish(Event{Type: TypeAlert})
	if e.Seq <= 0 || e.Seq >= 1<<53 {
		t.Fatalf("seq %d", e.Seq)
	}
}
