package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestPruneFilter(t *testing.T) {
	h := newHarness(t)
	no := api.RestartNo
	old, recent := time.Now().Add(-10*24*time.Hour), time.Now().Add(-time.Hour)
	add := func(name string, state api.SandboxState, created time.Time, used *time.Time, labels map[string]string) {
		h.srv.AddSandbox(api.Sandbox{Name: name, Agent: "claude", State: state, CreatedAt: created, LastUsedAt: used, Labels: &labels,
			RestartPolicy: &no, DiskUsageBytes: ptr(int64(1 << 30))})
	}
	stopped := api.SandboxStateStopped
	add("old", stopped, old, &old, map[string]string{"team": "a", "ci": "1"})
	add("used", stopped, old, &recent, map[string]string{"team": "a"})
	add("never", stopped, old, nil, map[string]string{"team": "b"})
	add("live", api.SandboxStateRunning, old, &old, map[string]string{"team": "a"})

	for _, tt := range []struct{ args, want string }{
		{"", "never old used"},
		{"--filter until=24h", "never old"},
		{"--filter until=7d --filter until=1h30m", "never old"},
		{"--filter until=30d", ""},
		{"--filter until=0s", "never old used"},
		{"--filter until=" + time.Now().Add(-9*24*time.Hour).Format(time.DateOnly), "never old"},
		{"--filter until=" + time.Now().Add(-11*24*time.Hour).UTC().Format(time.RFC3339), ""},
		{"--filter label=team=a", "old used"},
		{"--filter label=ci", "old"},
		{"--filter label=team= --filter until=1d", ""},
	} {
		h.mustRun(0, append([]string{"prune", "--dry-run", "-q"}, strings.Fields(tt.args)...)...)
		if got := strings.Join(strings.Fields(h.out()), " "); got != tt.want {
			t.Errorf("prune %s = %q, want %q", tt.args, got, tt.want)
		}
	}
	if n := len(h.names()); n != 4 {
		t.Fatalf("%d sandboxes after dry runs, want 4", n)
	}

	h.mustRun(0, "prune", "--dry-run")
	if lines := strings.Split(strings.TrimSpace(h.out()), "\n"); len(lines) != 4 || !strings.Contains(lines[1], "never") || !strings.Contains(lines[1], "1.0 GiB") {
		t.Errorf("dry run = %q", h.out())
	}
	if !strings.Contains(h.errs(), "Prune removes 3 sandboxes and frees 3.0 GiB. This was a dry run") {
		t.Errorf("dry run: %q", h.errs())
	}
	h.mustRun(0, "prune", "--dry-run", "--json", "--filter", "until=100d")
	if strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("dry run = %q", h.out())
	}

	// The command of the hint has the filters.
	h.mustRun(exitSandpit, "prune", "--filter", "until=7d", "--no-input")
	if !strings.Contains(h.errs(), "Run: sandpit prune -f --filter until=7d") {
		t.Errorf("hint: %q", h.errs())
	}
	h.mustRun(0, "prune", "-f", "--filter", "until=7d")
	if h.out() != "never\nold\n" {
		t.Errorf("prune = %q", h.out())
	}
	h.mustRun(0, "prune", "-f", "--filter", "until=7d")
	if !strings.Contains(h.errs(), "No stopped sandboxes that agree with the filter.") {
		t.Errorf("nothing left: %q", h.errs())
	}
	for _, bad := range []string{"until", "until=", "until=soon", "until=-1h", "until=-3d", "name=x", "label="} {
		h.mustRun(exitSandpit, "prune", "--filter", bad)
	}
}

// TestPruneOldDaemon checks that prune does not guess the last use.
func TestPruneOldDaemon(t *testing.T) {
	h := newHarness(t)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped, CreatedAt: time.Now().Add(-1000 * time.Hour)})
	h.mustRun(exitSandpit, "prune", "-f", "--filter", "until=24h")
	if !strings.Contains(h.errs(), "cannot tell when a sandbox was used") || len(h.names()) != 1 {
		t.Errorf("old daemon: %q", h.errs())
	}
	h.srv.NoUpdate = true
	h.mustRun(exitSandpit, "template", "prune")
	if !strings.Contains(h.errs(), "cannot prune templates") {
		t.Errorf("old daemon: %q", h.errs())
	}
}

func TestTemplatePrune(t *testing.T) {
	h := newHarness(t)
	h.srv.Templates = []api.Template{
		{Id: "aaa", Ref: "docker.io/library/alpine:3.22", SizeBytes: 1 << 20, InUse: true},
		{Id: "bbb", Ref: "docker.io/library/python:3.12", SizeBytes: 2 << 30},
	}
	h.srv.LeftoverBytes = 5 << 20

	h.mustRun(0, "template", "prune", "--dry-run", "--all")
	if h.out() != "docker.io/library/python:3.12\n" || !strings.Contains(h.errs(), "Prune removes 1 template and 5.0 MiB of files that no template uses.") {
		t.Errorf("dry run = %q, %q", h.out(), h.errs())
	}
	// The files of a pull that stopped need no question.
	h.mustRun(0, "template", "prune")
	if h.out() != "" || !strings.Contains(h.errs(), "Removed 0 templates. This freed 5.0 MiB.") {
		t.Errorf("prune = %q, %q", h.out(), h.errs())
	}
	h.mustRun(0, "template", "prune")
	if !strings.Contains(h.errs(), "There is nothing to remove.") {
		t.Errorf("nothing left: %q", h.errs())
	}
	h.mustRun(exitSandpit, "template", "prune", "-a")
	if !strings.Contains(h.errs(), "Run: sandpit template prune -f --all") {
		t.Errorf("hint: %q", h.errs())
	}
	h.term.isTerm = true
	h.stdin = strings.NewReader("y\n")
	h.mustRun(0, "template", "prune", "-a")
	if h.out() != "docker.io/library/python:3.12\n" || !strings.Contains(h.errs(), "Remove 1 template that no sandbox uses (docker.io/library/python:3.12)? This frees 2.0 GiB.") {
		t.Errorf("prune -a = %q, %q", h.out(), h.errs())
	}
	if len(h.srv.Templates) != 1 {
		t.Errorf("templates %+v", h.srv.Templates)
	}
	h.mustRun(0, "template", "prune", "--json", "--dry-run")
	var res api.TemplatePruneResult
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || res.Templates == nil {
		t.Errorf("json = %q, %v", h.out(), err)
	}
}

func TestDfVerbose(t *testing.T) {
	h := newHarness(t)
	h.srv.Templates = []api.Template{
		{Id: "bbb", Ref: "docker.io/library/python:3.12", SizeBytes: 1 << 30, BaseDiskBytes: ptr(int64(1 << 30))},
		{Id: "aaa", Ref: "docker.io/library/alpine:3.22", SizeBytes: 1 << 20, InUse: true, DiskBytes: ptr(int64(5 << 20)), SharedBytes: ptr(int64(4 << 20))},
	}
	h.srv.LeftoverBytes = 5 << 20
	used := time.Now().Add(-3 * time.Hour)
	h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", State: api.SandboxStateStopped, LastUsedAt: &used, Resources: api.Resources{DiskBytes: ptr(int64(64 << 30))}})
	h.srv.AddVolume(api.Volume{Name: "0123456789abcdef", Sandbox: "gone", Path: "/data", UsedBytes: ptr(int64(7 << 20))})

	h.mustRun(0, "df", "--verbose")
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(h.out()), "\n") {
		got = append(got, strings.Join(strings.Fields(l), " "))
	}
	want := []string{
		"TYPE NAME SIZE DETAILS",
		"template docker.io/library/alpine:3.22 1.0 MiB in use",
		"template docker.io/library/python:3.12 2.0 GiB no sandbox uses it",
		"layers - 1023.0 MiB the shared layers of the templates, and the kits",
		"leftovers - 5.0 MiB the files of pulls that stopped",
		"sandbox box 1.0 MiB stopped, last used 3 hours ago, limit 64.0 GiB",
		"volume 0123456789abcdef 7.0 MiB of the sandbox gone",
		"mirror - 0 B the cache of the registry mirror",
		"total - 3.0 GiB -",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("df --verbose =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	h.mustRun(0, "df")
	if strings.Contains(h.out(), "alpine") || !strings.Contains(h.out(), "volumes") {
		t.Errorf("df = %q", h.out())
	}
	for _, s := range []string{"5.0 MiB are files of pulls that stopped.", "2.0 GiB are templates that no sandbox uses."} {
		if !strings.Contains(h.errs(), s) {
			t.Errorf("df has no hint %q: %q", s, h.errs())
		}
	}

	// An older daemon gives no details.
	h.srv.NoUpdate = true
	h.mustRun(0, "df", "-v")
	if !strings.Contains(h.out(), "templates") || strings.Contains(h.errs(), "To remove them") {
		t.Errorf("old daemon: %q, %q", h.out(), h.errs())
	}
}
