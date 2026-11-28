package events

import "testing"

func TestBusFilterAndReplay(t *testing.T) {
	b := NewBus(10)
	b.Publish(Event{Type: TypeAlert, Sandbox: "a"})
	ch, cancel := b.Subscribe(Filter{Types: []string{TypeAlert}, Sandbox: "a", AfterSeq: 0})
	defer cancel()
	b.Publish(Event{Type: TypeOperation, Sandbox: "a"})
	b.Publish(Event{Type: TypeAlert, Sandbox: "b"})
	b.Publish(Event{Type: TypeAlert, Sandbox: "a"})
	e := <-ch
	if e.Seq != 4 {
		t.Fatalf("got seq %d, want 4", e.Seq)
	}
	ch2, cancel2 := b.Subscribe(Filter{AfterSeq: 2})
	defer cancel2()
	if e := <-ch2; e.Seq != 3 {
		t.Fatalf("replay got seq %d, want 3", e.Seq)
	}
}
