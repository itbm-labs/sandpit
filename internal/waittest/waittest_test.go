package waittest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// holder has functions in which goroutines wait.
type holder struct {
	mu sync.Mutex
	ch chan struct{}
}

//go:noinline
func (h *holder) receive() { <-h.ch }

//go:noinline
func (h *holder) lock() {
	h.mu.Lock()
	defer h.mu.Unlock()
}

//go:noinline
func spin(stop *atomic.Bool) {
	for !stop.Load() {
	}
}

func TestBlocked(t *testing.T) {
	h := &holder{ch: make(chan struct{})}
	h.mu.Lock()
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(h.receive)
	}
	for range 2 {
		wg.Go(h.lock)
	}
	var stop atomic.Bool
	wg.Go(func() { spin(&stop) })
	Blocked(t, 3, "waittest.(*holder).receive")
	Blocked(t, 2, "waittest.(*holder).lock")
	Until(t, "spin runs", func() bool { return running(stacks(), "waittest.spin") })
	s := stacks()
	for fn, want := range map[string]int{
		"waittest.(*holder).receive": 3,
		"waittest.(*holder).lock":    2,
		"waittest.spin":              0, // it runs
		"waittest.(*holder).rec":     0, // only a part of a name
		"test.(*holder).receive":     0,
	} {
		if got := blocked(s, fn); got != want {
			t.Errorf("%d goroutines wait in %s, want %d", got, fn, want)
		}
	}
	if !running(s, "waittest.spin") || running(s, "waittest.(*holder).rec") {
		t.Error("running does not find the functions on the stacks")
	}
	stop.Store(true)
	Gone(t, "waittest.spin")
	close(h.ch)
	h.mu.Unlock()
	Gone(t, "waittest.(*holder).receive")
	Gone(t, "waittest.(*holder).lock")
	wg.Wait()
	if got := blocked(stacks(), "waittest.(*holder).receive"); got != 0 {
		t.Errorf("%d goroutines wait after the end", got)
	}
}

func TestBlockedStates(t *testing.T) {
	const call = "\nexample.com/m/pkg.F(0x1, {0x2, 0x3})\n\t/src/f.go:1 +0x1\ncreated by example.com/m/pkg.G in goroutine 1\n\t/src/g.go:2 +0x2"
	for head, want := range map[string]int{
		"goroutine 7 [select]:":                                 1,
		"goroutine 7 [chan receive, 2 minutes]:":                1,
		"goroutine 7 [IO wait, 4 minutes, locked to thread]:":   1,
		"goroutine 7 [select (durable), synctest bubble 3]:":    1,
		"goroutine 7 [sync.Mutex.Lock]:":                        1,
		"goroutine 7 [running]:":                                0,
		"goroutine 7 [runnable]:":                               0,
		"goroutine 7 [runnable (scan), locked to thread]:":      0,
		"goroutine 7 [syscall, 4 minutes]:":                     0,
		"goroutine 7 [GC assist wait]:":                         0,
		"goroutine 7":                                           0,
		"goroutine 7 gp=0xc000002380 m=nil [IO wait]:":          1,
		"goroutine 7 gp=0xc000002380 m=3 mp=0xc00006 [syscall]": 0,
	} {
		if got := blocked(head+call, "pkg.F"); got != want {
			t.Errorf("%s: %d goroutines wait, want %d", head, got, want)
		}
		if got := blocked(head+call, "pkg.G"); got != 0 {
			t.Errorf("%s: %d goroutines wait in the function that started the goroutine", head, got)
		}
	}
}

func TestUntil(t *testing.T) {
	n := 0
	Until(t, "three calls", func() bool { n++; return n == 3 })
	if n != 3 {
		t.Errorf("%d calls, want 3", n)
	}
	if until(20*time.Millisecond, func() bool { return false }) {
		t.Error("until is true for a condition that is never true")
	}
}

func TestReadFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ReadFile(t, p); got != "text" {
		t.Errorf("content %q", got)
	}
	locked := &fs.PathError{Op: "open", Path: p, Err: syscall.Errno(32)}
	for _, tc := range []struct {
		goos string
		err  error
		want bool
	}{
		{"windows", locked, true},
		{"windows", syscall.Errno(5), true},
		{"windows", errors.New("other"), false},
		{"windows", nil, false},
		{"linux", locked, false},
	} {
		if got := inUse(tc.goos, tc.err); got != tc.want {
			t.Errorf("inUse(%s, %v) = %v", tc.goos, tc.err, got)
		}
	}
}

func TestDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ch := make(chan int, 4)
		if got := Drain(ch, time.Second); len(got) != 0 {
			t.Errorf("an empty channel gave %v", got)
		}
		ch <- 1
		ch <- 2
		if got := Drain(ch, 0); !slices.Equal(got, []int{1, 2}) {
			t.Errorf("the values that wait: %v", got)
		}
		// A value in the quiet time starts a new quiet time.
		go func() {
			for i := range 3 {
				time.Sleep(900 * time.Millisecond)
				ch <- i
			}
			time.Sleep(1100 * time.Millisecond)
			ch <- 3
			close(ch)
		}()
		if got := Drain(ch, time.Second); !slices.Equal(got, []int{0, 1, 2}) {
			t.Errorf("the values that come: %v", got)
		}
		if got := Drain(ch, time.Second); !slices.Equal(got, []int{3}) {
			t.Errorf("a closed channel: %v", got)
		}
	})
}
