package server

import (
	"sync"
	"testing"
)

// The test helpers of the hook files: a route type for tables of routes,
// and a recorder for the hooks that the shared files call.

// stubRoute is one route of a table of routes. body is JSON (any value),
// raw bytes ([]byte) or nil.
type stubRoute struct {
	method, path string
	body         any
}

// hookRecorder records the hooks that run (traceHook).
type hookRecorder struct {
	mu    sync.Mutex
	names map[string]int
}

// recordHooks records the hooks that run until the test ends. A test that
// records hooks must not be parallel.
func recordHooks(t *testing.T) *hookRecorder {
	t.Helper()
	rec := &hookRecorder{names: map[string]int{}}
	f := func(name string) {
		rec.mu.Lock()
		rec.names[name]++
		rec.mu.Unlock()
	}
	if !hookTrace.CompareAndSwap(nil, &f) {
		t.Fatal("another test records hooks")
	}
	t.Cleanup(func() { hookTrace.Store(nil) })
	return rec
}

// expect checks that the hook name runs while fn runs.
func (rec *hookRecorder) expect(t *testing.T, name string, fn func()) {
	t.Helper()
	rec.mu.Lock()
	clear(rec.names)
	rec.mu.Unlock()
	fn()
	rec.mu.Lock()
	n := rec.names[name]
	rec.mu.Unlock()
	if n == 0 {
		t.Errorf("the hook %s did not run", name)
	}
}

// expectNot checks that the hook name does not run while fn runs.
func (rec *hookRecorder) expectNot(t *testing.T, name string, fn func()) {
	t.Helper()
	rec.mu.Lock()
	clear(rec.names)
	rec.mu.Unlock()
	fn()
	rec.mu.Lock()
	n := rec.names[name]
	rec.mu.Unlock()
	if n != 0 {
		t.Errorf("the hook %s ran %d times", name, n)
	}
}

func TestHookTraceOff(t *testing.T) {
	// With no recorder, a hook does nothing.
	traceHook("nothing")
	rec := recordHooks(t)
	rec.expect(t, "x", func() { traceHook("x") })
	rec.expectNot(t, "y", func() { traceHook("x") })
}
