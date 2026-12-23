package cli

import (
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

	h.mustRun(0, "services")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 5 || strings.Fields(lines[0])[5] != "AVAILABLE" {
		t.Fatalf("services = %q", h.out())
	}
	want := map[string][2]string{
		"anthropic": {"1", "yes"},
		"aws":       {"2", "later"},
		"old1":      {"1", "yes"},
		"old2":      {"2", "later"},
	}
	for _, l := range lines[1:] {
		f := strings.Fields(l)
		w, ok := want[f[0]]
		if !ok || len(f) != 7 || f[4] != w[0] || f[5] != w[1] {
			t.Errorf("row %q, want phase %s and %s", l, w[0], w[1])
		}
	}

	// The JSON form is the answer of the daemon.
	h.mustRun(0, "services", "--format", "json")
	if !strings.Contains(h.out(), `"available": false`) || strings.Contains(h.out(), "later") {
		t.Errorf("services --format json = %q", h.out())
	}
}
