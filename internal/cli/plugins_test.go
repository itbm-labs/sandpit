package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestSystemPlugins checks "system plugins": the table, -q, the JSON list
// and the empty list. A plug-in text with a terminal escape is cleaned.
func TestSystemPlugins(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "system", "plugins")
	if !strings.Contains(h.out(), "No driver plug-ins") {
		t.Errorf("empty list:\n%s", h.out())
	}
	h.mustRun(0, "--format", "json", "system", "plugins")
	var list api.DriverPluginList
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || list.Items == nil || len(list.Items) != 0 {
		t.Errorf("empty JSON list: %v\n%s", err, h.out())
	}

	sum := strings.Repeat("ab", 32)
	kind, why := "container", "the SHA-256 digest of the plug-in program is not the sha256 of the settings \x1b[2J"
	caps := []string{"export", "review"}
	h.srv.SetDriverPlugins([]api.DriverPlugin{
		{Name: "gvplug", Path: "/opt/plug/gvplug", Sha256: sum, State: api.DriverPluginStateRunning, Kind: &kind, Capabilities: &caps},
		{Name: "broken", Path: "/opt/plug/broken", Sha256: sum, State: api.DriverPluginStateFailed, Error: &why},
	})
	h.mustRun(0, "system", "plugins")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "NAME") {
		t.Fatalf("table:\n%s", h.out())
	}
	for _, want := range []string{"gvplug", "running", "container", "sha256:" + sum[:12], "/opt/plug/gvplug", "export,review"} {
		if !strings.Contains(lines[1], want) {
			t.Errorf("row 1 has not %q: %s", want, lines[1])
		}
	}
	if !strings.Contains(lines[2], "failed") || !strings.Contains(lines[2], "is not the sha256") || strings.Contains(h.out(), "\x1b") || !strings.Contains(lines[2], `\x1b[2J`) {
		t.Errorf("row 2: %q", lines[2])
	}
	if strings.Contains(h.out(), sum) {
		t.Error("the table has the full digest")
	}

	h.mustRun(0, "-q", "system", "plugins")
	if h.out() != "gvplug\nbroken\n" {
		t.Errorf("-q: %q", h.out())
	}
	h.mustRun(0, "--format", "json", "system", "plugins")
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil || len(list.Items) != 2 || list.Items[0].Sha256 != sum || list.Items[1].State != api.DriverPluginStateFailed {
		t.Errorf("JSON: %v\n%s", err, h.out())
	}
	if code := h.run("system", "plugins", "extra"); code != 125 {
		t.Errorf("an argument: exit %d", code)
	}
}
