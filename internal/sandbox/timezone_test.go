package sandbox

import (
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// TestTimeZone checks TZ in the guest environment: the zone of the host at
// each start, unless the user, the template or the settings say other.
func TestTimeZone(t *testing.T) {
	te := newTestEnv(t)
	zone := "Asia/Tokyo"
	te.mi.timeZone = func() string { return zone }
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "x"), Start: true})
	restart := func() {
		t.Helper()
		te.mustOp(te.m.Stop(bg, sb.ID, 0))
		te.mustOp(te.m.Start(bg, sb.ID))
	}
	want := func(when, id, tz string) {
		t.Helper()
		if got := te.drv.spec(id).Guest.Env["TZ"]; got != tz {
			t.Errorf("%s: TZ = %q, want %q", when, got, tz)
		}
	}
	want("create", sb.ID, "Asia/Tokyo")
	zone = "Europe/London"
	restart()
	want("the user went to another zone", sb.ID, "Europe/London")
	te.setSettings(func(s *config.Settings) { off := false; s.HostTimeZone = &off })
	restart()
	if _, ok := te.drv.spec(sb.ID).Guest.Env["TZ"]; ok {
		t.Error("TZ is set with host_time_zone: false")
	}
	te.setSettings(func(s *config.Settings) { s.HostTimeZone = nil })
	zone = ""
	restart()
	if _, ok := te.drv.spec(sb.ID).Guest.Env["TZ"]; ok {
		t.Error("TZ is set when the zone of the host is not known")
	}
	zone = "Europe/London"
	mine := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "y"), Start: true, Env: map[string]string{"TZ": "America/Lima"}})
	want("the user gives TZ", mine.ID, "America/Lima")

	tpl := &templates.Template{}
	if got := te.mi.zoneFor(tpl); got != zone {
		t.Errorf("zoneFor = %q", got)
	}
	tpl.Config.Env = []string{"PATH=/bin", "TZ=Etc/UTC"}
	if got := te.mi.zoneFor(tpl); got != "" {
		t.Errorf("zoneFor = %q for a template with TZ", got)
	}
}
