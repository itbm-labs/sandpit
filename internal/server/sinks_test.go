package server

import "testing"

func TestSinksStub(t *testing.T) {
	expectStubs(t, "Event sinks", []stubRoute{
		{"GET", "/v1/system/sinks", nil},
		{"PUT", "/v1/system/sinks/splunk/credential", map[string]any{"value": "not-a-real-token"}},
	})
}
