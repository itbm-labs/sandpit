package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
	"github.com/itbm-labs/sandpit/internal/sandbox"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// fakeConnections has a fixed list of open connections.
type fakeConnections []audit.Record

func (f fakeConnections) Connections(sandbox string) []audit.Record {
	var out []audit.Record
	for _, r := range f {
		if sandbox == "" || r.Sandbox == sandbox {
			out = append(out, r)
		}
	}
	return out
}

func TestListPolicyConnections(t *testing.T) {
	h := newHarness(t)
	h.withFakeManager().add(&sandbox.Sandbox{ID: "0123456789ab", Name: "sb1"})
	h.expectError(http.StatusServiceUnavailable, "unavailable", "GET", "/v1/policy/connections", nil)

	start := time.Now().UTC().Add(-time.Minute).Truncate(time.Millisecond)
	h.srv.opts.Connections = fakeConnections{
		{Time: start, Sandbox: "sb1", Host: "a.com", IP: "203.0.113.1", Port: 443, PathType: audit.PathForward, Decision: "allow", RuleID: "r-1", BytesSent: 10, BytesReceived: 20, DurationMS: 60000},
		{Time: start.Add(time.Second), Sandbox: "sb2", IP: "203.0.113.2", Port: 22, PathType: audit.PathTCP, Decision: "allow", RuleID: "r-2"},
	}
	var list []api.NetworkConnection
	h.expect(http.StatusOK, "GET", "/v1/policy/connections", nil, &list)
	if len(list) != 2 {
		t.Fatalf("connections %+v", list)
	}
	c := list[0]
	if !c.StartedAt.Equal(start) || c.Host != "a.com" || deref(c.Ip) != "203.0.113.1" || c.Port != 443 || c.PathType != api.PathTypeForward ||
		c.RuleId != "r-1" || c.BytesSent != 10 || c.BytesReceived != 20 || c.DurationMs != 60000 || c.Method != nil {
		t.Errorf("connection %+v", c)
	}
	if list[1].Host != "203.0.113.2" {
		t.Errorf("a connection with no host name has the host %q", list[1].Host)
	}
	// The filter takes a name or an ID.
	for _, key := range []string{"sb1", "0123456789ab"} {
		h.expect(http.StatusOK, "GET", "/v1/policy/connections?sandbox="+key, nil, &list)
		if len(list) != 1 || list[0].Sandbox != "sb1" {
			t.Errorf("connections of %s: %+v", key, list)
		}
	}
	h.expect(http.StatusOK, "GET", "/v1/policy/connections?sandbox=none", nil, &list)
	if list == nil || len(list) != 0 {
		t.Errorf("connections of an unknown sandbox: %+v", list)
	}
}
