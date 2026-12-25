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
		{Name: "anthropic", Env: []string{"ANTHROPIC_API_KEY"}, Hosts: []string{"api.anthropic.com"}, Available: &yes},
		{Name: "aws", Env: []string{"AWS_ACCESS_KEY_ID"}, Hosts: []string{"bedrock.*.amazonaws.com"}, Available: &no},
		// A daemon that does not send the field.
		{Name: "old", Env: []string{"OLD"}, Hosts: []string{"old.example"}},
	}
	h.srv.Unlock()

	h.mustRun(0, "services")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if got := strings.Join(strings.Fields(lines[0]), " "); len(lines) != 4 || got != "NAME VARIABLES HOSTS INJECTION AVAILABLE LOGIN" {
		t.Fatalf("services = %q", h.out())
	}
	want := map[string]string{"anthropic": "yes", "aws": "later", "old": "yes"}
	for _, l := range lines[1:] {
		f := strings.Fields(l)
		if w, ok := want[f[0]]; !ok || len(f) != 6 || f[4] != w {
			t.Errorf("row %q, want %q in the column AVAILABLE", l, w)
		}
	}

	// The JSON form is the answer of the daemon.
	h.mustRun(0, "services", "--format", "json")
	if !strings.Contains(h.out(), `"available": false`) || strings.Contains(h.out(), "later") || strings.Contains(h.out(), "phase") {
		t.Errorf("services --format json = %q", h.out())
	}
}
