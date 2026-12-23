package server

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The stop timeout 0 reaches the manager as 0 (kill at once), and a large
// timeout is cut to the limit, also when the multiplication would
// overflow.
func TestStopTimeoutParam(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box", State: sandbox.StateRunning})
	for _, tc := range []struct {
		query string
		want  time.Duration
	}{
		{"?timeout=0", 0},
		{"?timeout=7", 7 * time.Second},
		{"", 10 * time.Second},
		{"?timeout=86400", maxStopTimeout},
		{"?timeout=86401", maxStopTimeout},
		{"?timeout=18446744074", maxStopTimeout},
		{"?timeout=9223372036854775807", maxStopTimeout},
	} {
		var op api.Operation
		h.expect(http.StatusAccepted, "POST", "/v1/sandboxes/box/stop"+tc.query, nil, &op)
		mgr.mu.Lock()
		got := mgr.stopT
		mgr.mu.Unlock()
		if got != tc.want {
			t.Errorf("%q: timeout %v, want %v", tc.query, got, tc.want)
		}
	}
}

// A replay with more events than the buffer of a subscription sends all
// of them, in order.
func TestEventsReplayLongHistory(t *testing.T) {
	h := newHarness(t)
	const n = 1000
	first := h.bus.Publish(events.Event{Type: events.TypeOperation})
	for i := 1; i < n; i++ {
		h.bus.Publish(events.Event{Type: events.TypeOperation, Data: map[string]int{"i": i}})
	}
	_, ch, _ := openEvents(t, h, "", "Last-Event-ID", strconv.FormatInt(first.Seq, 10))
	for want := first.Seq + 1; want < first.Seq+n; want++ {
		m := nextEvent(t, ch)
		if m.id != strconv.FormatInt(want, 10) {
			t.Fatalf("event id %s, want %d", m.id, want)
		}
	}
	// Live events follow.
	e := h.bus.Publish(events.Event{Type: events.TypeOperation})
	if m := nextEvent(t, ch); m.id != strconv.FormatInt(e.Seq, 10) {
		t.Fatalf("live event %+v, want %d", m, e.Seq)
	}
}

// The name lookups of the policy, secret and event endpoints use Lookup,
// which does not measure the disk or call the guest.
func TestNameLookupsUseLookup(t *testing.T) {
	h := newHarness(t)
	mgr := h.withFakeManager()
	mgr.add(&sandbox.Sandbox{ID: "0123456789ab", Name: "box"})
	h.expect(http.StatusOK, "POST", "/v1/policy/check", map[string]any{"host": "example.com:443", "sandbox": "0123456789ab"}, nil)
	h.expect(http.StatusOK, "GET", "/v1/policy/rules?sandbox=0123456789ab", nil, nil)
	h.expect(http.StatusOK, "GET", "/v1/policy/log?sandbox=box", nil, nil)
	h.expect(http.StatusOK, "PUT", "/v1/secrets/box/github", map[string]any{"value": "ghp-test-value"}, nil)
	h.expectError(http.StatusNotFound, "not_found", "PUT", "/v1/secrets/nobox/github", map[string]any{"value": "ghp-test-value"})
	mgr.mu.Lock()
	gets, lookups := mgr.gets, mgr.lookups
	mgr.mu.Unlock()
	if gets != 0 || lookups < 5 {
		t.Fatalf("Get %d times, Lookup %d times", gets, lookups)
	}
}
