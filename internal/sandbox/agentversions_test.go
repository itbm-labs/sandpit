package sandbox

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/agentversions/versionstest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

func kiroTemplate(t *testing.T) officialtemplates.Template {
	t.Helper()
	tp, ok := officialtemplates.Lookup("kiro")
	if !ok {
		t.Fatal("no kiro template")
	}
	return tp
}

// version returns the version of the agent in the template of a sandbox.
func (oe *officialEnv) version(sb *Sandbox) string {
	oe.t.Helper()
	t, err := oe.tpl.Get(sb.Template.Ref)
	if err != nil {
		oe.t.Fatal(err)
	}
	if t.Digest != sb.Template.Digest {
		oe.t.Errorf("the template of sandbox %s moved", sb.Name)
	}
	return t.Config.Labels[templates.LabelAgentVersion]
}

func (oe *officialEnv) agent(name string, check bool) AgentInfo {
	oe.t.Helper()
	list, err := oe.m.Agents(bg, check)
	if err != nil {
		oe.t.Fatal(err)
	}
	i := slices.IndexFunc(list, func(a AgentInfo) bool { return a.Name == name })
	if i < 0 {
		oe.t.Fatalf("no agent %s in %+v", name, list)
	}
	return list[i]
}

// addKiro adds a version of Kiro CLI, and makes it the newest one.
func (oe *officialEnv) addKiro(version string) {
	oe.t.Helper()
	tp := kiroTemplate(oe.t)
	oe.vendors.Add(tp, version)
	oe.vendors.SetLatest(tp, version)
}

// A version number of the settings needs the vendor only one time, also
// after a new start of the daemon.
func TestAgentVersionNumber(t *testing.T) {
	oe := newOfficialEnv(t)
	oe.addKiro("99.1.2")
	oe.setAgent("kiro", config.Agent{Version: "99.1.2"})
	if a := oe.agent("kiro", false); a.Setting != "99.1.2" || a.Version != "99.1.2" || a.Template != "" || a.TemplateID != "" || a.LatestVersion != "" {
		t.Errorf("agent %+v", a)
	}
	first := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "one"})
	if v := oe.version(first); v != "99.1.2" || first.Template.Ref == oe.cur || len(first.Warnings) != 0 {
		t.Fatalf("version %q, template %+v, warnings %q", v, first.Template, first.Warnings)
	}
	if n := len(oe.vendors.Requests()); n != 2 {
		t.Errorf("%d requests, want the checksums for two platforms", n)
	}
	oe.openVersions()
	second := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "two"})
	if second.Template != first.Template || oe.layers.count() != 1 {
		t.Errorf("template %+v, want %+v; %d layers made", second.Template, first.Template, oe.layers.count())
	}
	// The name of a recorded version is as good as the pinned one: the
	// daemon can make it again after a removal of the template.
	oe.mustOp(oe.m.Remove(bg, "one", true))
	oe.mustOp(oe.m.Remove(bg, "two", true))
	if err := oe.m.RemoveTemplate(first.Template.Ref); err != nil {
		t.Fatal(err)
	}
	if o := oe.mustOp(oe.m.PullTemplate(bg, first.Template.Ref)); o.Template.Config.Labels[templates.LabelAgentVersion] != "99.1.2" {
		t.Errorf("labels %v", o.Template.Config.Labels)
	}
	third := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Template: first.Template.Ref})
	if third.Template.Ref != first.Template.Ref {
		t.Errorf("template %+v", third.Template)
	}
	if got := oe.vendors.Requests(); len(got) != 0 {
		t.Errorf("requests %q", got)
	}
	if a := oe.agent("kiro", false); a.Template != first.Template.Ref || a.TemplateID == "" {
		t.Errorf("agent %+v", a)
	}
}

// A version number that Sandpit cannot get stops the create, and leaves no
// sandbox.
func TestAgentVersionNumberError(t *testing.T) {
	oe := newOfficialEnv(t)
	oe.setAgent("kiro", config.Agent{Version: "99.1.2"})
	op, err := oe.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless})
	if err != nil {
		t.Fatal(err)
	}
	if op = oe.wait(op); op.State != OpFailed || op.Err.Code != CodeNotFound || !strings.Contains(op.Err.Message, "the vendor has no version 99.1.2 of kiro") ||
		!strings.Contains(op.Err.Hint, "Check the version number") {
		t.Fatalf("operation %+v, error %+v", op, op.Err)
	}
	if total, _ := oe.m.Counts(); total != 0 {
		t.Errorf("%d sandboxes", total)
	}
}

// "latest" asks the vendor one time each day. A sandbox that exists keeps
// its version, and needs no request.
func TestAgentVersionLatest(t *testing.T) {
	oe := newOfficialEnv(t)
	oe.addKiro("99.1.2")
	oe.setAgent("kiro", config.Agent{Version: config.VersionLatest})
	first := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "one"})
	if v := oe.version(first); v != "99.1.2" || len(first.Warnings) != 0 {
		t.Fatalf("version %q, warnings %q", v, first.Warnings)
	}
	oe.vendors.Requests()
	oe.addKiro("99.2.0")
	if sb := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "two"}); oe.version(sb) != "99.1.2" {
		t.Errorf("version %q before the next check", oe.version(sb))
	}
	if got := oe.vendors.Requests(); len(got) != 0 {
		t.Errorf("requests %q", got)
	}
	// One day later.
	oe.mi.versions = oldChecks{oe.mi.versions}
	if sb := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "one"}); sb.ID != first.ID || sb.Template != first.Template {
		t.Errorf("the sandbox changed: %+v", sb)
	}
	if got := oe.vendors.Requests(); len(got) != 0 {
		t.Errorf("a sandbox that exists made the requests %q", got)
	}
	if sb := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "three"}); oe.version(sb) != "99.2.0" {
		t.Errorf("version %q after the next check", oe.version(sb))
	}
}

// oldChecks has checks that are older than latestMaxAge.
type oldChecks struct{ agentVersions }

func (o oldChecks) Known(tp officialtemplates.Template) (string, time.Time) {
	v, at := o.agentVersions.Known(tp)
	if !at.IsZero() {
		at = at.Add(-2 * latestMaxAge)
	}
	return v, at
}

// With "latest", a vendor that does not answer does not stop a create: the
// sandbox gets the best version that this computer has, and a warning.
func TestAgentVersionLatestFallback(t *testing.T) {
	oe := newOfficialEnv(t)
	latest := versionstest.LatestURL(t, kiroTemplate(t))
	oe.setAgent("kiro", config.Agent{Version: config.VersionLatest})
	oe.vendors.Set(latest, http.StatusForbidden, "")
	pinned := templateVersion(kiroTemplate(t))
	sb := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "one"})
	if oe.version(sb) != pinned || sb.Template.Ref != oe.cur || len(sb.Warnings) != 1 ||
		!strings.Contains(sb.Warnings[0], "could not get the newest version of kiro, so this sandbox has the version "+pinned) ||
		!strings.Contains(sb.Warnings[0], "HTTP status 403") {
		t.Fatalf("template %+v, warnings %q", sb.Template, sb.Warnings)
	}

	// A newer version in the template store comes before the pinned one.
	oe.addKiro("99.1.2")
	oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "two"})
	oe.mi.versions = oldChecks{oe.mi.versions}
	oe.vendors.Set(latest, http.StatusForbidden, "")
	sb = oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "three"})
	if oe.version(sb) != "99.1.2" || len(sb.Warnings) != 1 {
		t.Errorf("version %s, warnings %q", oe.version(sb), sb.Warnings)
	}

	// A newest version that this Sandpit cannot use is the same.
	oe.vendors.SetLatest(kiroTemplate(t), "99.9.9")
	sb = oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "four"})
	if oe.version(sb) != "99.1.2" || len(sb.Warnings) != 1 || !strings.Contains(sb.Warnings[0], "no version 99.9.9") {
		t.Errorf("version %s, warnings %q", oe.version(sb), sb.Warnings)
	}
}

// A forced remove stops the requests to the vendor.
func TestAgentVersionRemove(t *testing.T) {
	oe := newOfficialEnv(t)
	defer oe.vendors.Hold()()
	oe.setAgent("kiro", config.Agent{Version: "99.1.2"})
	op, err := oe.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "a request", func() bool { return len(oe.vendors.Requests()) > 0 })
	rm, err := oe.m.Remove(bg, "one", true)
	if err != nil {
		t.Fatal(err)
	}
	if op = oe.wait(op); op.State != OpFailed || !strings.Contains(op.Err.Message, errPullRemoved.Error()) {
		t.Errorf("create %+v, error %+v", op, op.Err)
	}
	oe.wait(rm)
}

func TestUpdateAgent(t *testing.T) {
	oe := newOfficialEnv(t)
	pinned := templateVersion(kiroTemplate(t))
	setting := func() string { return oe.getSettings().Agents["kiro"].Version }
	update := func(version string) string {
		t.Helper()
		o := oe.mustOp(oe.m.UpdateAgent(bg, "kiro", version))
		if o.Kind != OpAgentUpdate || o.Target != "kiro" || o.Template == nil {
			t.Fatalf("operation %+v", o)
		}
		return o.Template.Config.Labels[templates.LabelAgentVersion]
	}
	old := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "old"})

	// The newest version is the pinned one: nothing changes.
	oe.vendors.Add(kiroTemplate(t), pinned)
	oe.vendors.SetLatest(kiroTemplate(t), pinned)
	if v := update(""); v != pinned || setting() != "" {
		t.Errorf("version %s, setting %q", v, setting())
	}
	// An older version is no update.
	oe.addKiro("0.0.1")
	if v := update(""); v != pinned || setting() != "" {
		t.Errorf("version %s, setting %q", v, setting())
	}
	// A new version.
	oe.addKiro("99.1.2")
	if v := update(""); v != "99.1.2" || setting() != "99.1.2" {
		t.Errorf("version %s, setting %q", v, setting())
	}
	layers := oe.layers.count()
	sb := oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "new"})
	if oe.version(sb) != "99.1.2" || oe.layers.count() != layers {
		t.Errorf("the new sandbox has %s; %d layers made after the update", oe.version(sb), oe.layers.count()-layers)
	}
	// The sandbox that exists keeps its version.
	if sb := oe.get("old"); sb.Template != old.Template {
		t.Errorf("template %+v, want %+v", sb.Template, old.Template)
	}
	// A number goes back too, and "latest" stays "latest".
	if v := update("0.0.1"); v != "0.0.1" || setting() != "0.0.1" {
		t.Errorf("version %s, setting %q", v, setting())
	}
	if v := update("latest"); v != "99.1.2" || setting() != "latest" {
		t.Errorf("version %s, setting %q", v, setting())
	}
	oe.addKiro("99.2.0")
	if v := update(""); v != "99.2.0" || setting() != "latest" {
		t.Errorf("version %s, setting %q", v, setting())
	}
	oe.vendors.Requests()
	if v := update("pinned"); v != pinned || setting() != "pinned" {
		t.Errorf("version %s, setting %q", v, setting())
	}
	if got := oe.vendors.Requests(); len(got) != 0 {
		t.Errorf("the pinned version made the requests %q", got)
	}
}

// A failed update changes no setting.
func TestUpdateAgentErrors(t *testing.T) {
	oe := newOfficialEnv(t)
	for _, tc := range []struct{ agent, version, code, msg, hint string }{
		{"nope", "", CodeInvalid, "unknown agent", "Use one of the agents"},
		{"shell", "", CodeInvalid, "the agent shell has no version", "sandpit template pull " + oe.base},
		{"kiro", "newest\x1b", CodeInvalid, "is not a version", "Give pinned, latest or a version number"},
		{"claude", "", CodeConflict, "the settings have the template oci-layout:", "remove the key agents.claude from the settings file"},
	} {
		_, err := oe.m.UpdateAgent(bg, tc.agent, tc.version)
		e := wantCode(t, err, tc.code)
		if !strings.Contains(e.Message, tc.msg) || !strings.Contains(e.Hint, tc.hint) || strings.Contains(e.Message, "\x1b") {
			t.Errorf("%s: error %q, hint %q", tc.agent, e.Message, e.Hint)
		}
	}

	fail := func(version, code, msg, hint string) {
		t.Helper()
		o, err := oe.m.UpdateAgent(bg, "kiro", version)
		if err != nil {
			t.Fatal(err)
		}
		if o = oe.wait(o); o.State != OpFailed || o.Err.Code != code || !strings.Contains(o.Err.Message, msg) || !strings.Contains(o.Err.Hint, hint) {
			t.Errorf("version %q: operation %+v, error %+v", version, o, o.Err)
		}
		if got := oe.getSettings().Agents["kiro"].Version; got != "" {
			t.Errorf("version %q: the setting is %q", version, got)
		}
	}
	fail("98.0.0", CodeNotFound, "the vendor has no version 98.0.0 of kiro", "sandpit agent update kiro")
	fail("", CodeUnavailable, "cannot get the newest version of kiro", "Check the network")
	oe.addKiro("99.1.2")
	oe.layers.setErr(errors.New("disk error"))
	fail("99.1.2", CodeUnavailable, "cannot make the official template kiro", "")
	oe.layers.setErr(nil)
	oe.mi.setAgentVersion = func(string, string) error { return errors.New("read-only file system") }
	fail("99.1.2", CodeInternal, "the template with kiro 99.1.2 is ready, but Sandpit cannot write the settings: read-only file system", "set agents.kiro.version to 99.1.2")
	oe.mi.setAgentVersion = func(string, string) error {
		oe.setAgent("kiro", config.Agent{Template: "example.com/kiro:1"})
		return config.ErrAgentTemplate
	}
	fail("99.1.2", CodeConflict, "the settings have the template example.com/kiro:1", "remove the key agents.kiro")
	oe.setAgent("kiro", config.Agent{})

	oe.mi.setAgentVersion = nil
	fail("99.1.2", CodeUnavailable, "the settings of this daemon cannot change", "")
}

func TestUpdateAgentCancel(t *testing.T) {
	oe := newOfficialEnv(t)
	defer oe.vendors.Hold()()
	o, err := oe.m.UpdateAgent(bg, "kiro", "")
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "a request", func() bool { return len(oe.vendors.Requests()) > 0 })
	if _, err := oe.m.CancelOperation(o.ID); err != nil {
		t.Fatal(err)
	}
	if o = oe.wait(o); o.State != OpFailed || o.Err.Code != CodeConflict || !strings.Contains(o.Err.Message, "cancelled") {
		t.Errorf("operation %+v, error %+v", o, o.Err)
	}
}

func TestAgentList(t *testing.T) {
	oe := newOfficialEnv(t)
	oe.addKiro("99.1.2")
	oe.setAgent("codex", config.Agent{Version: config.VersionLatest})
	list, err := oe.m.Agents(bg, false)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range list {
		names = append(names, a.Name)
		if a.CheckError != nil || !a.CheckedAt.IsZero() || a.LatestVersion != "" {
			t.Errorf("%s has the check %+v", a.Name, a)
		}
		if a.Agent.Description == "" {
			t.Errorf("%s has no description", a.Name)
		}
	}
	if !slices.Equal(names, availableAgents()) {
		t.Errorf("agents %q", names)
	}
	if got := oe.vendors.Requests(); len(got) != 0 {
		t.Errorf("requests %q", got)
	}
	pinned := templateVersion(kiroTemplate(t))
	if a := oe.agent("kiro", false); a.Setting != "pinned" || a.Version != pinned || a.PinnedVersion != pinned || a.Template != oe.cur || a.TemplateID != "" || a.CustomTemplate {
		t.Errorf("kiro %+v", a)
	}
	if a := oe.agent("codex", false); a.Setting != "latest" || a.Version != "" || a.Template != "" || a.PinnedVersion == "" {
		t.Errorf("codex %+v", a)
	}
	if a := oe.agent("claude", false); a.Setting != "" || !a.CustomTemplate || !strings.HasPrefix(a.Template, "oci-layout:") || a.Version != "" || a.PinnedVersion == "" {
		t.Errorf("claude %+v", a)
	}
	oe.setSettings(func(s *config.Settings) { s.Agents = map[string]config.Agent{} })
	if a := oe.agent("shell", false); a.Setting != "" || a.PinnedVersion != "" || a.CustomTemplate || a.Template == "" {
		t.Errorf("shell %+v", a)
	}

	// The check asks all vendors. An error of one vendor is only at its
	// agent.
	start := time.Now()
	a := oe.agent("kiro", true)
	if a.LatestVersion != "99.1.2" || a.CheckedAt.Before(start.Add(-time.Second)) || a.CheckError != nil || a.Version != pinned {
		t.Errorf("kiro %+v", a)
	}
	if a := oe.agent("codex", true); a.CheckError == nil || a.CheckError.Code != CodeUnavailable || !strings.Contains(a.CheckError.Message, "HTTP status 404") || a.LatestVersion != "" {
		t.Errorf("codex %+v, error %+v", a, a.CheckError)
	}
	// The answer stays for the next list.
	if a := oe.agent("kiro", false); a.LatestVersion != "99.1.2" {
		t.Errorf("kiro %+v", a)
	}

	// The version of a custom template comes from its label.
	oe.mustOp(oe.m.UpdateAgent(bg, "kiro", ""))
	ref := oe.agent("kiro", false).Template
	oe.setAgent("kiro", config.Agent{Template: ref})
	if a := oe.agent("kiro", false); !a.CustomTemplate || a.Version != "99.1.2" || a.TemplateID == "" {
		t.Errorf("kiro %+v", a)
	}
}

// The progress of an update tells what the daemon does.
func TestUpdateAgentProgress(t *testing.T) {
	oe := newOfficialEnv(t)
	oe.addKiro("99.1.2")
	ch, stop := oe.bus.Subscribe(events.Filter{Types: []string{events.TypeOperation}})
	defer stop()
	oe.mustOp(oe.m.UpdateAgent(bg, "kiro", ""))
	var all string
	for len(ch) > 0 {
		if op, ok := (<-ch).Data.(*Operation); ok {
			all += op.Progress + "\n"
		}
	}
	for _, want := range []string{"looking for the newest version of kiro", "getting the checksums of kiro 99.1.2", "making the template sandpit.invalid/kiro:", "downloading Kiro CLI 99.1.2"} {
		if !strings.Contains(all, want) {
			t.Errorf("no progress line %q in:\n%s", want, all)
		}
	}
}
