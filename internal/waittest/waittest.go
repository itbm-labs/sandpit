// Package waittest has the waits of tests that run goroutines.
//
// A test must never sleep for a fixed time and then take for granted that
// another goroutine is ready: on a busy host, the goroutine can need more
// time. Use the first of these ways that fits:
//
//   - A signal of the code under test: a channel, a hook or an answer.
//   - testing/synctest, for code with no network, no files and no other
//     processes. It also makes each time limit exact.
//   - Until, for a condition that the test can read.
//   - Blocked and Gone, for a condition that only the stacks of the
//     goroutines show: N callers wait in a function, or a function has
//     returned everywhere.
//
// ReadFile reads a file that the code under test can replace at that moment.
//
// Only tests import this package.
package waittest

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Limit is the longest wait of this package. It is long, because it only
// counts when a test fails: a busy host can stop a process for seconds.
const Limit = 30 * time.Second

// ClockStep is the longest step of the clock of Windows. There, a time that
// a test measures can be shorter by this than the time that passed, and two
// events with less time between them can have the same time.
const ClockStep = 16 * time.Millisecond

// Later waits until time.Now gives a later time than at the call. Use it
// between two events when the test needs that they have different times.
func Later(t testing.TB) {
	t.Helper()
	start := time.Now()
	Until(t, "a later time", func() bool { return time.Now().After(start) })
}

// Until waits until cond is true. The test fails after Limit, and the
// message names what.
func Until(t testing.TB, what string, cond func() bool) {
	t.Helper()
	if !until(Limit, cond) {
		t.Fatalf("%s: still not true after %v", what, Limit)
	}
}

// ReadFile gives the content of the file p, which another goroutine or
// program can replace at that moment. Windows refuses to open the file for the
// short time of such a rename. ReadFile then tries again. The test fails when
// it cannot read the file.
func ReadFile(t testing.TB, p string) string {
	t.Helper()
	var b []byte
	var err error
	until(Limit, func() bool {
		b, err = os.ReadFile(p)
		return !inUse(runtime.GOOS, err)
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// inUse tells if the open of a file on the system goos failed because a
// program renames, removes or locks the file. The two numbers are
// ERROR_ACCESS_DENIED and ERROR_SHARING_VIOLATION of Windows. On other
// systems, they are other errors.
func inUse(goos string, err error) bool {
	return goos == "windows" && (errors.Is(err, syscall.Errno(5)) || errors.Is(err, syscall.Errno(32)))
}

// until calls cond until it is true, and tells if it was true in limit.
func until(limit time.Duration, cond func() bool) bool {
	pause := time.Millisecond
	for deadline := time.Now().Add(limit); !cond(); {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(pause)
		pause = min(2*pause, 20*time.Millisecond)
	}
	return true
}

// Blocked waits until n goroutines or more wait in the function fn, or in a
// function that fn called. A goroutine waits when it is blocked on a
// channel, a lock, the network or a timer.
//
// fn is the name that a stack shows, with the last part of the package
// path: "oauth.wait" or "approvals.(*manager).ask".
func Blocked(t testing.TB, n int, fn string) {
	t.Helper()
	got := 0
	ok := until(Limit, func() bool {
		got = blocked(stacks(), fn)
		return got >= n
	})
	if !ok {
		t.Fatalf("%d goroutines wait in %s after %v, want %d:\n%s", got, fn, Limit, n, stacks())
	}
}

// Gone waits until no goroutine runs the function fn. See Blocked for the
// names.
func Gone(t testing.TB, fn string) {
	t.Helper()
	if !until(Limit, func() bool { return !running(stacks(), fn) }) {
		t.Fatalf("a goroutine still runs %s after %v:\n%s", fn, Limit, stacks())
	}
}

// Drain returns the values that ch has now, and those that come until ch is
// quiet for the time quiet. It never loses a value that waits in ch, also
// when the host stops the test for longer than quiet.
//
// For a value that another goroutine sends later, wait for the end of its
// work first.
func Drain[T any](ch <-chan T, quiet time.Duration) []T {
	var out []T
	for {
		select {
		case v, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, v)
			continue
		default:
		}
		if quiet <= 0 {
			return out
		}
		select {
		case v, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, v)
		case <-time.After(quiet):
			// The value and the end of the time can come together: look at ch
			// again, with no wait.
			quiet = 0
		}
	}
}

// stacks returns the stacks of all goroutines.
func stacks() string {
	for size := 1 << 20; ; size *= 2 {
		buf := make([]byte, size)
		if n := runtime.Stack(buf, true); n < size || size >= 1<<26 {
			return string(buf[:n])
		}
	}
}

// blocked counts the goroutines in the output of runtime.Stack that wait
// with fn on their stack.
func blocked(stacks, fn string) int {
	n := 0
	for g := range strings.SplitSeq(stacks, "\n\n") {
		head, calls, ok := strings.Cut(g, "\n")
		if ok && waits(head) && running(calls, fn) {
			n++
		}
	}
	return n
}

// running tells if fn is on one of the stacks.
func running(stacks, fn string) bool {
	for line := range strings.SplitSeq(stacks, "\n") {
		// "path/pkg.Func(0x1, ...)". The line after it has the file.
		if i := strings.Index(line, fn+"("); i == 0 || i > 0 && line[i-1] == '/' {
			return true
		}
	}
	return false
}

// waits tells if the first line of a stack, for example
// "goroutine 7 [chan receive, 2 minutes]:", is of a goroutine that waits.
func waits(head string) bool {
	_, state, ok := strings.Cut(head, "[")
	if !ok {
		return false
	}
	// The other states are those of a goroutine that runs, that can run, or
	// that helps the garbage collector.
	for _, w := range []string{"select", "chan ", "IO wait", "semacquire", "sync.", "sleep"} {
		if strings.HasPrefix(state, w) {
			return true
		}
	}
	return false
}
