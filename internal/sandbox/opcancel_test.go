package sandbox

import (
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/templates"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// waitProgress waits until the operation has a progress text with want.
func waitProgress(t *testing.T, te *testEnv, id, want string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		op, err := te.m.Operation(id)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(op.Progress, want) {
			return
		}
		if !op.FinishedAt.IsZero() {
			t.Fatalf("the operation %+v ended with the error %+v before the progress %q", op, op.Err, want)
		}
	}
	t.Fatalf("no progress %q", want)
}

func wantCancelled(t *testing.T, op *Operation) {
	t.Helper()
	if op.State != OpFailed || op.Err == nil || op.Err.Code != CodeConflict || op.Err.Message != "the operation was cancelled" {
		t.Errorf("operation %+v, error %+v; want a cancelled one", op, op.Err)
	}
}

// A cancel of a create stops the download of the template and removes the
// new sandbox. SandboxOperation names the create to other clients.
func TestCancelCreate(t *testing.T) {
	oe := newOfficialEnv(t)
	release := oe.layers.hold()
	op, err := oe.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	waitProgress(t, oe.testEnv, op.ID, "downloading Kiro CLI")
	sb := oe.get("one")
	if got := oe.m.SandboxOperation(sb.ID); got != op.ID || sb.State != StateCreating {
		t.Errorf("SandboxOperation = %q, want %q; state %s", got, op.ID, sb.State)
	}
	if _, err := oe.m.CancelOperation(op.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	wantCancelled(t, waitEnd(t, oe.testEnv, op.ID))
	if total, _ := oe.m.Counts(); total != 0 {
		t.Errorf("%d sandboxes after the cancel", total)
	}
	if got := oe.m.SandboxOperation(sb.ID); got != "" {
		t.Errorf("SandboxOperation = %q after the end", got)
	}
	if oe.mi.hasTemplate(oe.cur) {
		t.Error("the store has the template of the cancelled create")
	}
	release()
	oe.create(CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: "one"})
}

// Two sandboxes share one download. The cancel of one create does not stop
// the other one.
func TestCancelCreateShared(t *testing.T) {
	oe := newOfficialEnv(t)
	release := oe.layers.hold()
	var ops []*Operation
	for _, n := range []string{"one", "two"} {
		op, err := oe.m.Create(bg, CreateRequest{Agent: "kiro", Mode: ModeMountless, Name: n})
		if err != nil {
			t.Fatal(err)
		}
		waitProgress(t, oe.testEnv, op.ID, "downloading Kiro CLI")
		ops = append(ops, op)
	}
	if _, err := oe.m.CancelOperation(ops[0].ID); err != nil {
		t.Fatal(err)
	}
	wantCancelled(t, waitEnd(t, oe.testEnv, ops[0].ID))
	release()
	if end := waitEnd(t, oe.testEnv, ops[1].ID); end.State != OpSucceeded || end.Sandbox.Name != "two" {
		t.Errorf("operation %+v, error %+v", end, end.Err)
	}
	if n := oe.layers.count(); n != 1 {
		t.Errorf("%d layers made, want 1", n)
	}
}

// A create that made its sandbox runs to its end. The error tells how to
// remove the sandbox.
func TestCancelCreateStarted(t *testing.T) {
	te := newTestEnv(t)
	gate := make(chan struct{})
	te.drv.mu.Lock()
	te.drv.startGate = gate
	te.drv.mu.Unlock()
	op, err := te.m.Create(bg, CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Name: "box", Start: true})
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); te.get("box").State != StateStarting; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the sandbox does not start")
		}
	}
	e := wantCode(t, cancelErr(te, op.ID), CodeConflict)
	if !strings.Contains(e.Message, "complete") || !strings.Contains(e.Hint, "sandpit rm -f ") {
		t.Errorf("error %q, hint %q", e.Message, e.Hint)
	}
	close(gate)
	if end := waitEnd(t, te, op.ID); end.State != OpSucceeded || end.Sandbox.State != StateRunning {
		t.Errorf("operation %+v, error %+v", end, end.Err)
	}
}

// A cancel of a template pull stops the download.
func TestCancelTemplatePull(t *testing.T) {
	oe := newOfficialEnv(t)
	defer oe.layers.hold()()
	op, err := oe.m.PullTemplate(bg, oe.cur)
	if err != nil {
		t.Fatal(err)
	}
	waitProgress(t, oe.testEnv, op.ID, "downloading Kiro CLI")
	if _, err := oe.m.CancelOperation(op.ID); err != nil {
		t.Fatal(err)
	}
	wantCancelled(t, waitEnd(t, oe.testEnv, op.ID))
	if oe.mi.hasTemplate(oe.cur) {
		t.Error("the store has the template of the cancelled pull")
	}
}

// MakeAgentTemplate makes the template that a new sandbox of the agent uses:
// the base image and the version come from the settings.
func TestMakeAgentTemplate(t *testing.T) {
	be := newBaseEnv(t, "slim", "docker")
	tp, _ := officialtemplates.ForAgent("claude")
	be.vendors.Add(tp, "99.9.9")
	be.vendors.SetLatest(tp, "99.9.9")
	made := func(agent, base string) *templates.Template {
		t.Helper()
		op := be.mustOp(be.m.MakeAgentTemplate(bg, agent, base))
		if op.Kind != OpTemplatePull || op.Template == nil || len(op.Warnings) != 0 {
			t.Fatalf("operation %+v", op)
		}
		return op.Template
	}
	if got := made("claude", ""); got.Ref != be.official("claude", "slim") {
		t.Errorf("template %s", got.Ref)
	}
	be.setSettings(func(s *config.Settings) {
		s.Agents = map[string]config.Agent{"claude": {Template: "docker", Version: config.VersionLatest}}
	})
	docker := made("claude", "")
	if v := docker.Config.Labels[templates.LabelAgentVersion]; v != "99.9.9" || docker.Config.Labels[officialtemplates.LabelBase] != "docker" {
		t.Errorf("labels %v", docker.Config.Labels)
	}
	slim := made("claude", " slim ")
	if v := slim.Config.Labels[templates.LabelAgentVersion]; v != "99.9.9" || slim.Config.Labels[officialtemplates.LabelBase] != "slim" {
		t.Errorf("labels %v", slim.Config.Labels)
	}
	// A new sandbox needs no download.
	n := be.layers.count()
	if sb := be.create(CreateRequest{Agent: "claude", Mode: ModeMountless}); sb.Template.Digest != docker.Digest || be.layers.count() != n {
		t.Errorf("template %+v, want %s; %d layers made", sb.Template, docker.Ref, be.layers.count()-n)
	}
	// It makes the template again on a newer base image.
	be.pushBase("docker", "second")
	if got := made("claude", "docker"); got.Digest == docker.Digest || got.Ref != docker.Ref {
		t.Errorf("template %s with the digest %s", got.Ref, got.Digest)
	}

	// A base image of the settings can have a short form.
	s := config.Defaults()
	s.Templates.BaseImage = "debian:13"
	for base, want := range map[string]string{"": "debian:13", "debian:13": "debian:13", "docker.io/library/debian:13": "debian:13", "full": be.ref("full")} {
		if got, xerr := agentBaseImage(s, "claude", base); xerr != nil || got != want {
			t.Errorf("agentBaseImage(%q) = %q, %v; want %q", base, got, xerr, want)
		}
	}

	for _, c := range []struct{ agent, base, msg, hint string }{
		{"nosuch", "", "nosuch", ""},
		{"shell", "", "the agent shell has no template of its own", "give the reference and no agent"},
		{"claude", "debian:13", `no agent template on the base image "debian:13"`, "slim, docker, full"},
		{"claude", "\x1b[2J", "no agent template on the base image", "slim, docker, full"},
	} {
		_, err := be.m.MakeAgentTemplate(bg, c.agent, c.base)
		if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, c.msg) || !strings.Contains(e.Hint, c.hint) || strings.Contains(e.Message, "\x1b") {
			t.Errorf("%s on %q: error %q, hint %q", c.agent, c.base, e.Message, e.Hint)
		}
	}
}

// With only the full base image in the registry, the operation tells which
// base image it used, and the list of the agents shows it.
func TestMakeAgentTemplateFallback(t *testing.T) {
	be := newBaseEnv(t, "full")
	op := be.mustOp(be.m.MakeAgentTemplate(bg, "kiro", ""))
	if op.Template.Ref != be.official("kiro", "full") || len(op.Warnings) != 1 || !strings.Contains(op.Warnings[0], "so Sandpit uses "+be.ref("full")) {
		t.Errorf("template %s, warnings %q", op.Template.Ref, op.Warnings)
	}
	if a := be.agent("kiro", false); a.Template != be.official("kiro", "slim") || a.TemplateID != "" || strings.Join(a.Bases, ",") != "full" {
		t.Errorf("agent %+v", a)
	}
	if a := be.agent("gemini", false); len(a.Bases) != 0 {
		t.Errorf("agent %+v", a)
	}
	// The shell agent uses the base templates themselves.
	be.mustOp(be.m.PullTemplate(bg, "full"))
	if a := be.agent("shell", false); strings.Join(a.Bases, ",") != "full" {
		t.Errorf("agent %+v", a)
	}
	// So does an update.
	op = be.mustOp(be.m.UpdateAgent(bg, "kiro", config.VersionPinned))
	if op.Template.Ref != be.official("kiro", "full") || len(op.Warnings) != 1 {
		t.Errorf("template %s, warnings %q", op.Template.Ref, op.Warnings)
	}
}
