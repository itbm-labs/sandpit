package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestServicesAvailable(t *testing.T) {
	h := newHarness(t)
	yes, no := true, false
	h.srv.Lock()
	h.srv.Services = []api.Service{
		{Name: "anthropic", Env: []string{"ANTHROPIC_API_KEY"}, Hosts: []string{"api.anthropic.com"}, Phase: 1, Available: &yes},
		{Name: "aws", Env: []string{"AWS_ACCESS_KEY_ID"}, Hosts: []string{"bedrock.*.amazonaws.com"}, Phase: 2, Available: &no},
		// A daemon that does not send the field.
		{Name: "old1", Env: []string{"OLD1"}, Hosts: []string{"old1.example"}, Phase: 1},
		{Name: "old2", Env: []string{"OLD2"}, Hosts: []string{"old2.example"}, Phase: 2},
	}
	h.srv.Unlock()
	for _, scope := range [][]string{nil, {"--sandbox", "box"}, {"--account", "work"}} {
		h.stdin = strings.NewReader("sk-ant-test-0123456789")
		h.mustRun(0, append([]string{"secret", "set", "anthropic"}, scope...)...)
	}

	h.mustRun(0, "services")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 5 || !slices.Equal(strings.Fields(lines[0]), []string{"NAME", "SET", "VARIABLES", "HOSTS", "INJECTION", "LOGIN"}) {
		t.Fatalf("services = %q", h.out())
	}
	want := map[string]string{
		"anthropic": "account work, box, global",
		"aws":       "not available",
		"old1":      "-",
		"old2":      "not available",
	}
	at := strings.Index(lines[0], "SET")
	for _, l := range lines[1:] {
		name := strings.Fields(l)[0]
		if got := strings.TrimSpace(strings.SplitN(l[at:], "   ", 2)[0]); got != want[name] {
			t.Errorf("row %q: SET is %q, want %q", l, got, want[name])
		}
	}

	// The JSON form is the answer of the daemon.
	h.mustRun(0, "services", "--format", "json")
	if !strings.Contains(h.out(), `"available": false`) || strings.Contains(h.out(), "not available") {
		t.Errorf("services --format json = %q", h.out())
	}
}
