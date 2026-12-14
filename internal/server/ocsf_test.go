package server

import (
	"net/http"
	"testing"
)

func TestOCSFStub(t *testing.T) {
	expectStubs(t, "The OCSF export", []stubRoute{
		{"GET", "/v1/policy/log/ocsf", nil},
		{"GET", "/v1/events?format=ocsf", nil},
	})
}

func TestOCSFHooks(t *testing.T) {
	rec := recordHooks(t)
	h := newHarness(t)
	rec.expect(t, "streamEventsOCSF", func() {
		h.expectError(http.StatusNotImplemented, "not_implemented", "GET", "/v1/events?format=ocsf", nil)
	})
	rec.expectNot(t, "streamEventsOCSF", func() {
		_, ch, _ := openEvents(t, h, "?format=sandpit")
		if m := <-ch; !m.comment {
			t.Errorf("first message %+v, want a comment", m)
		}
	})
	h.expectError(http.StatusBadRequest, "invalid_argument", "GET", "/v1/events?format=cef", nil)
}
