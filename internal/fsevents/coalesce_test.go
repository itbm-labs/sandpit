package fsevents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// fakeClock is a clock that tests move by hand.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }
func testWatch(nroots int) (*Watch, *fakeClock) {
	c := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	w := newWatch(nroots, nil, nil)
	w.now = c.now
	return w, c
}

func ev(root uint16, p, kind string, dir bool) guestproto.FSEvent {
	return guestproto.FSEvent{Root: root, Path: p, Kind: kind, Dir: dir}
}

// take returns the next batch, which must be ready.
func take(t *testing.T, w *Watch) []guestproto.FSEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := w.Next(ctx)
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	return b
}

func TestCoalesceMerge(t *testing.T) {
	w, c := testWatch(2)
	w.add(ev(0, "a", guestproto.FSCreate, false), false)
	w.add(ev(0, "a", guestproto.FSWrite, false), false)
	w.add(ev(0, "a", guestproto.FSAttrib, false), true)
	w.add(ev(1, "a", guestproto.FSWrite, false), false)
	w.add(ev(0, "b", guestproto.FSCreate, false), false)
	w.add(ev(0, "b", guestproto.FSRemove, false), false)
	w.add(ev(0, "c", guestproto.FSRemove, true), false)
	w.add(ev(0, "c", guestproto.FSCreate, true), false)
	w.add(ev(0, "d", guestproto.FSAttrib, false), true)
	w.add(ev(0, "d", guestproto.FSRename, false), false)
	w.add(ev(0, "d", guestproto.FSWrite, false), false)
	c.add(Window)
	got := take(t, w)
	want := []guestproto.FSEvent{
		ev(0, "a", guestproto.FSCreate, false),
		ev(1, "a", guestproto.FSWrite, false),
		ev(0, "b", guestproto.FSRemove, false),
		ev(0, "c", guestproto.FSCreate, true),
		ev(0, "d", guestproto.FSRename, false),
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("batch\n got %v\nwant %v", got, want)
	}
}

func TestCoalesceWindow(t *testing.T) {
	w := newWatch(1, nil, nil)
	const window = 30 * time.Millisecond
	w.window = window
	start := time.Now()
	go func() {
		w.add(ev(0, "f", guestproto.FSWrite, false), false)
		time.Sleep(5 * time.Millisecond)
		w.add(ev(0, "f", guestproto.FSWrite, false), false)
	}()
	b := take(t, w)
	if d := time.Since(start); d < window {
		t.Errorf("Next returned after %v, before the window of %v", d, window)
	}
	if len(b) != 1 || b[0].Path != "f" {
		t.Errorf("batch %v, want one event of f", b)
	}

	// Next waits for the first event.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := w.Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Next with no events: %v", err)
	}
}

// In a burst, the window grows, so that one batch has more changes of a path.
// A small batch ends the burst.
func TestCoalesceBurst(t *testing.T) {
	w, c := testWatch(1)
	burst := func(n int) {
		for i := range n {
			w.add(ev(0, fmt.Sprintf("f%d", i), guestproto.FSCreate, false), false)
		}
	}
	ready := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		_, err := w.Next(ctx)
		return err == nil
	}
	want := Window
	for range 8 {
		burst(burstEvents)
		if c.add(want - 1); ready() {
			t.Fatalf("a batch before the window of %v", want)
		}
		c.add(1)
		if b := take(t, w); len(b) != burstEvents {
			t.Fatalf("%d events", len(b))
		}
		want = min(2*want, MaxWindow)
	}
	// Many events do not wait, also when Next already waits.
	got := make(chan int, 1)
	go func() {
		b, _ := w.Next(context.Background())
		got <- len(b)
	}()
	w.add(ev(0, "first", guestproto.FSCreate, false), false)
	time.Sleep(20 * time.Millisecond)
	burst(burstFull)
	select {
	case n := <-got:
		if n != MaxBatch {
			t.Errorf("%d events", n)
		}
	case <-time.After(MaxWindow / 2):
		t.Error("the events of a burst wait for the window")
	}
	n := MaxBatch
	for n < burstFull+1 {
		n += len(take(t, w))
	}
	if n != burstFull+1 || len(w.events) != 0 {
		t.Errorf("%d events in the batches, %d wait", n, len(w.events))
	}
	// The first small batch ends the burst.
	burst(1)
	if c.add(Window); ready() {
		t.Error("the rest of a batch ends the burst")
	}
	c.add(MaxWindow)
	take(t, w)
	burst(1)
	if c.add(Window); !ready() {
		t.Error("the window stays long after the burst")
	}
}

func TestCoalesceOverflow(t *testing.T) {
	w, c := testWatch(3)
	for i := 0; i < MaxPending; i++ {
		w.add(ev(0, fmt.Sprintf("f%d", i), guestproto.FSCreate, false), false)
	}
	// A path that waits already does not overflow.
	w.add(ev(0, "f0", guestproto.FSWrite, false), false)
	if w.overflow {
		t.Fatal("overflow at MaxPending paths")
	}
	w.add(ev(0, "one-more", guestproto.FSCreate, false), false)
	// Events after the overflow are dropped.
	w.add(ev(1, "later", guestproto.FSCreate, false), false)
	c.add(Window)
	got := take(t, w)
	if len(got) != 1 || got[0] != (guestproto.FSEvent{Kind: guestproto.FSOverflow}) {
		t.Fatalf("batch %v, want one overflow event", got)
	}
	// After the overflow, events wait again. The overflow is a burst.
	w.add(ev(1, "x", guestproto.FSCreate, false), false)
	c.add(2 * Window)
	if got := take(t, w); len(got) != 1 || got[0].Path != "x" {
		t.Errorf("batch after the overflow %v", got)
	}

	// The overflow of the host replaces the waiting events.
	w.add(ev(0, "y", guestproto.FSCreate, false), false)
	w.addOverflow()
	c.add(Window)
	if got := take(t, w); len(got) != 1 || got[0].Kind != guestproto.FSOverflow {
		t.Errorf("batch %v, want one overflow event", got)
	}
}

func TestCoalesceBatchLimits(t *testing.T) {
	w, c := testWatch(1)
	n := MaxBatch + 10
	for i := 0; i < n; i++ {
		w.add(ev(0, fmt.Sprintf("f%d", i), guestproto.FSCreate, false), false)
	}
	c.add(Window)
	b1 := take(t, w)
	if len(b1) != MaxBatch {
		t.Fatalf("first batch has %d events, want %d", len(b1), MaxBatch)
	}
	// The rest is ready at once.
	b2 := take(t, w)
	if len(b2) != 10 || b2[0].Path != fmt.Sprintf("f%d", MaxBatch) {
		t.Fatalf("second batch %d events, first %v", len(b2), b2[0])
	}

	// Long paths with characters that JSON escapes: each frame fits.
	long := strings.Repeat("<", guestproto.MaxFSPath-8)
	for i := 0; i < 200; i++ {
		w.add(ev(0, fmt.Sprintf("%s%04d", long, i), guestproto.FSWrite, false), false)
	}
	c.add(MaxWindow)
	total := 0
	for total < 200 {
		b := take(t, w)
		data, err := json.Marshal(guestproto.FSBatch{Events: b})
		if err != nil {
			t.Fatal(err)
		}
		if len(data) > guestproto.MaxFrame {
			t.Fatalf("a batch of %d events has %d bytes, more than MaxFrame", len(b), len(data))
		}
		total += len(b)
	}
	if total != 200 {
		t.Errorf("%d events, want 200", total)
	}
}

func TestCoalesceEcho(t *testing.T) {
	w, c := testWatch(2)
	w.Replayed([]guestproto.FSEvent{
		ev(0, "src/main.go", guestproto.FSWrite, false),
		ev(1, "top", guestproto.FSCreate, true),
	})
	// Host attrib events on the replayed paths and their folders are
	// echoes.
	w.add(ev(0, "src/main.go", guestproto.FSAttrib, false), true)
	w.add(ev(0, "src", guestproto.FSAttrib, true), true)
	w.add(ev(1, "top", guestproto.FSAttrib, true), true)
	w.add(ev(1, ".", guestproto.FSAttrib, true), true)
	// Other events stay.
	w.add(ev(0, "src/other.go", guestproto.FSAttrib, false), true)
	w.add(ev(0, "src/main.go", guestproto.FSWrite, false), false)
	w.add(ev(1, ".", guestproto.FSWrite, true), false)
	c.add(Window)
	got := take(t, w)
	want := []guestproto.FSEvent{
		ev(0, "src/other.go", guestproto.FSAttrib, false),
		ev(0, "src/main.go", guestproto.FSWrite, false),
		ev(1, ".", guestproto.FSWrite, true),
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("batch\n got %v\nwant %v", got, want)
	}

	// After EchoWindow, an attrib event is not an echo.
	c.add(EchoWindow)
	w.add(ev(0, "src/main.go", guestproto.FSAttrib, false), true)
	c.add(Window)
	if got := take(t, w); len(got) != 1 || got[0].Path != "src/main.go" {
		t.Errorf("batch after the echo window %v", got)
	}

	// An overflow marks each root.
	w.Replayed([]guestproto.FSEvent{{Kind: guestproto.FSOverflow}})
	w.add(ev(0, ".", guestproto.FSAttrib, true), true)
	w.add(ev(1, ".", guestproto.FSAttrib, true), true)
	w.add(ev(0, "x", guestproto.FSAttrib, false), true)
	c.add(Window)
	if got := take(t, w); len(got) != 1 || got[0].Path != "x" {
		t.Errorf("batch after an overflow replay %v", got)
	}
}

// A busy guest needs a long time for a batch. The time for the echo starts
// again when the guest is ready.
func TestCoalesceEchoAcked(t *testing.T) {
	w, c := testWatch(1)
	batch := []guestproto.FSEvent{ev(0, "a/f", guestproto.FSWrite, false)}
	start := c.now()
	w.Replayed(batch)
	c.add(EchoWindow + time.Second)
	w.Acked(batch)
	c.add(EchoWindow)
	w.add(ev(0, "a/f", guestproto.FSAttrib, false), true)
	w.add(ev(0, "a", guestproto.FSAttrib, true), true)
	if len(w.events) != 0 {
		t.Errorf("an echo after the ack is an event: %v", w.events)
	}
	// A host write during the replay is not an echo on macOS and Windows.
	if at, ok := w.replayTime(key{0, "a/f"}); !ok || !at.Equal(start) {
		t.Errorf("the time of the replay is %v, %v, want %v", at, ok, start)
	}
	c.add(time.Millisecond)
	w.add(ev(0, "a/f", guestproto.FSAttrib, false), true)
	if len(w.events) != 1 {
		t.Error("an event after the window is an echo")
	}
	// An ack of a path with no replay marks nothing.
	w.Acked([]guestproto.FSEvent{ev(0, "other", guestproto.FSWrite, false)})
	if _, ok := w.echo[key{0, "other"}]; ok {
		t.Error("an ack marks a path with no replay")
	}
}

func TestEchoBounded(t *testing.T) {
	w, c := testWatch(1)
	for i := 0; i < 3*maxEcho; i++ {
		w.Replayed([]guestproto.FSEvent{ev(0, fmt.Sprintf("d%d/f", i), guestproto.FSWrite, false)})
	}
	if len(w.echoQ) > maxEcho || len(w.echo) > maxEcho {
		t.Errorf("echo state has %d marks and %d paths, more than %d", len(w.echoQ), len(w.echo), maxEcho)
	}
	c.add(EchoWindow + time.Second)
	w.Replayed(nil)
	if len(w.echoQ) != 0 || len(w.echo) != 0 {
		t.Errorf("old echo marks stay: %d, %d", len(w.echoQ), len(w.echo))
	}
}

func TestWatchCloseAndLimit(t *testing.T) { synctest.Test(t, testWatchCloseAndLimit) }

func testWatchCloseAndLimit(t *testing.T) {
	called := make(chan struct{}, 4)
	released := 0
	w := newWatch(1, func() { called <- struct{}{} }, func() { released++ })
	w.setLimited()
	w.setLimited()
	if !w.Limited() {
		t.Error("Limited is false")
	}
	select {
	case <-called:
	case <-time.After(5 * time.Second):
		t.Fatal("OnLimit was not called")
	}
	select {
	case <-called:
		t.Error("OnLimit was called two times")
	case <-time.After(20 * time.Millisecond):
	}

	w.add(ev(0, "a", guestproto.FSCreate, false), false)
	errc := make(chan error, 1)
	go func() {
		_, err := w.Next(context.Background())
		errc <- err
	}()
	synctest.Wait() // Next waits for the end of the window.
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	if err := <-errc; !errors.Is(err, ErrClosed) {
		t.Errorf("Next after Close: %v", err)
	}
	if released != 1 {
		t.Errorf("release was called %d times", released)
	}
	w.add(ev(0, "b", guestproto.FSCreate, false), false)
	if _, err := w.Next(context.Background()); !errors.Is(err, ErrClosed) {
		t.Errorf("Next after Close: %v", err)
	}

	w2 := newWatch(1, nil, nil)
	boom := errors.New("boom")
	w2.fail(boom)
	if _, err := w2.Next(context.Background()); !errors.Is(err, boom) {
		t.Errorf("Next after fail: %v", err)
	}
}

func TestJSONStringLen(t *testing.T) {
	cases := []string{"", "a/b", `"\`, "\n\r\t\b\f", "\x01\x1f", "<>&", "  ", "é漢字🙂", "‧\u202a"}
	r := rand.New(rand.NewPCG(1, 2))
	alphabet := []rune{'a', '/', '"', '\\', '\n', 0x01, '<', '&', 'é', 0x2028, 0x2029, '🙂', 0x7f}
	for i := 0; i < 500; i++ {
		var b strings.Builder
		for j := r.IntN(40); j > 0; j-- {
			b.WriteRune(alphabet[r.IntN(len(alphabet))])
		}
		cases = append(cases, b.String())
	}
	for _, s := range cases {
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := jsonStringLen(s), len(data)-2; got < want {
			t.Errorf("jsonStringLen(%q) = %d, JSON has %d", s, got, want)
		}
	}
}
