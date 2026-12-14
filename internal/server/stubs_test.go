package server

import (
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/itbm/sandpit/internal/sandbox"
)

// The test helpers of the stub files: a route table that must answer 501,
// and a recorder for the hooks that the shared files call.

// stubRoute is one route of a stub file. body is JSON (any value), raw
// bytes ([]byte) or nil.
type stubRoute struct {
	method, path string
	body         any
}

// expectStubs checks that each route answers 501 not_implemented with
// the phase error text of feature. A POST or a PUT also sends an
// Idempotency-Key header, two times with the same key, and both answers
// must be the same 501. The sandbox "box" exists.
func expectStubs(t *testing.T, feature string, routes []stubRoute) {
	t.Helper()
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})
	want := phaseError(feature, 4).Message
	for i, rt := range routes {
		var hdr []string
		n := 1
		if rt.method == http.MethodPost || rt.method == http.MethodPut {
			hdr = []string{"Idempotency-Key", fmt.Sprintf("stub-%d", i)}
			n = 2
		}
		for range n {
			e := h.expectError(http.StatusNotImplemented, "not_implemented", rt.method, rt.path, rt.body, hdr...)
			if e.Message != want || e.Reason != nil {
				t.Errorf("%s %s: error %+v, want the message %q", rt.method, rt.path, e, want)
			}
		}
	}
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
