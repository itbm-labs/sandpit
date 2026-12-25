package tui

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// addTemplates adds two templates to the fake daemon. A sandbox uses the
// first one.
func (h *harness) addTemplates() {
	at := time.Date(2026, 12, 2, 10, 15, 0, 0, time.UTC)
	h.srv.Lock()
	defer h.srv.Unlock()
	h.srv.Templates = []api.Template{
		{Id: "a1b2c3d4e5f6", Ref: "ghcr.io/itbm-labs/sandpit-claude:2026.12", Digest: "sha256:" + strings.Repeat("a1", 32),
			Agent: ptr("claude"), SizeBytes: 812 << 20, BaseDiskBytes: ptr(int64(1 << 30)), Workdir: ptr("/workspace"),
			PulledAt: at, InUse: true, Labels: &map[string]string{"org.opencontainers.image.version": "2026.12"}},
		{Id: "0f9e8d7c6b5a", Ref: "registry.example.com/team/tools:1", Digest: "sha256:" + strings.Repeat("0f", 32),
			SizeBytes: 96 << 20, PulledAt: at.Add(-48 * time.Hour)},
	}
}

// templatesTabOf returns the Templates tab.
func templatesTabOf(m *model) *templatesTab {
	for _, t := range m.tabs {
		if tt, ok := t.(*templatesTab); ok {
			return tt
		}
	}
	return nil
}

// setOpPolls sets the number of polls before a fake operation ends.
func (h *harness) setOpPolls(n int) {
	h.srv.Lock()
	h.srv.OpPolls = n
	h.srv.Unlock()
}

// TestTemplates checks the Templates tab: the list, the remove of a
// template that a sandbox uses and of one that no sandbox uses, and a pull
// with the progress of its operation.
func TestTemplates(t *testing.T) {
	h := newHarness(t)
	h.addTemplates()
	h.start()
	h.waitReady()
	h.press("5")
	h.waitText("registry.example.com/team/tools:1")
	h.goldenSub("list")

	// A template in use cannot be removed.
	h.press("x")
	h.waitText("A sandbox uses ghcr.io/itbm-labs/sandpit-claude:2026.12. Remove the sandboxes that use it first.")
	if n := len(h.srv.RequestsTo("DELETE", "/v1/templates/a1b2c3d4e5f6")); n != 0 {
		t.Fatal("x removed a template in use")
	}

	// x asks first, then removes the template by its ID.
	h.press("down", "x")
	h.waitText("Remove the template registry.example.com/team/tools:1?")
	h.goldenSub("remove")
	h.press("y")
	h.waitText("Removed the template registry.example.com/team/tools:1.")
	if n := len(h.srv.RequestsTo("DELETE", "/v1/templates/0f9e8d7c6b5a")); n != 1 {
		t.Errorf("DELETE calls = %d, want 1", n)
	}
	h.waitFor("the list without the template", func(m *model) bool { return templatesTabOf(m).total == 1 })

	// p asks for the reference; the tab shows the progress of the pull.
	h.setOpPolls(1 << 20)
	h.press("p")
	h.waitText("Pull a template")
	h.goldenSub("form")
	h.typeText("alpine:3.21")
	h.press("enter")
	h.waitText("Pulling alpine:3.21: downloading layer ")
	h.waitText("1 pull runs.")
	h.setOpPolls(0)
	h.waitText("Pulled alpine:3.21 (sha256:abababababab, 1.0 MiB).")
	h.srv.Lock()
	pulls := slices.Clone(h.srv.Pulls)
	h.srv.Unlock()
	if !slices.Equal(pulls, []string{"alpine:3.21"}) {
		t.Errorf("pulls = %q", pulls)
	}
	h.waitFor("the new template in the list", func(m *model) bool { return templatesTabOf(m).total == 2 })
	if strings.Contains(h.frame(), "Pulling") {
		t.Errorf("the pull still shows:\n%s", h.frame())
	}
}

// TestTemplateSharedSize checks the texts for a template that shares disk
// space with other templates: a removal frees only its own part.
func TestTemplateSharedSize(t *testing.T) {
	const mib = int64(1) << 20
	tp := api.Template{Id: "0123456789ab", Ref: "example.com/a:1", DiskBytes: ptr(800 * mib), SharedBytes: ptr(700 * mib)}
	tab := &templatesTab{e: &env{}}
	if got, want := strings.Join(tab.removePrompt(tp).lines, " "), "frees 100.0 MiB. It keeps 700.0 MiB that other templates also use."; !strings.Contains(got, want) {
		t.Errorf("the question %q, want %q", got, want)
	}
	if got, want := strings.Join(tab.detailLines(tp, 100), "\n"), "800.0 MiB, of which other templates share 700.0 MiB"; !strings.Contains(got, want) {
		t.Errorf("the details %q, want %q", got, want)
	}
}

// TestTemplateOps checks the operations of other clients: the progress
// of a pull from an operation event, and a new list at its end.
func TestTemplateOps(t *testing.T) {
	h := newHarness(t)
	h.addTemplates()
	h.start()
	h.waitReady()
	h.press("5")
	h.waitText("registry.example.com/team/tools:1")
	lists := len(h.srv.RequestsTo("GET", "/v1/templates"))
	op := map[string]any{"id": "op-other", "kind": "template.pull", "target": "docker.io/library/node:22\x1b[2J", "state": "running", "progress": "copying layer 2 of 5"}
	h.srv.Publish("operation", "", op)
	h.waitText("Pulling docker.io/library/node:22\\x1b[2J: copying layer 2 of 5")
	h.goldenSub("progress")

	// An operation of another kind does not show.
	h.srv.Publish("operation", "claude-app", map[string]any{"id": "op-stop", "kind": "sandbox.stop", "target": "claude-app", "state": "running"})
	op["state"] = "succeeded"
	delete(op, "progress")
	h.srv.Publish("operation", "", op)
	h.waitFor("the end of the pull", func(m *model) bool { return len(templatesTabOf(m).ops) == 0 })
	h.waitFor("a new list", func(m *model) bool { return len(h.srv.RequestsTo("GET", "/v1/templates")) > lists })

	// The event of the end can be lost. r reads the operations again: an
	// operation that the daemon does not know goes away, and one that
	// runs gets its progress.
	h.setOpPolls(1 << 20)
	h.srv.Lock()
	h.srv.Operations["op-slow"] = &api.Operation{Id: "op-slow", Kind: api.OperationKindTemplatePull, Target: ptr("alpine:3"), State: api.OperationStateRunning}
	h.srv.Unlock()
	h.srv.Publish("operation", "", map[string]any{"id": "op-lost", "kind": "template.pull", "target": "alpine:edge", "state": "running"})
	h.srv.Publish("operation", "", map[string]any{"id": "op-slow", "kind": "template.pull", "target": "alpine:3", "state": "running"})
	h.waitText("Pulling alpine:3: started")
	h.waitText("Pulling alpine:edge: started")
	h.press("r")
	h.waitText("Pulling alpine:3: downloading layer 2/2 (32 B)")
	h.waitFor("the lost operation goes away", func(m *model) bool {
		ops := templatesTabOf(m).ops
		return len(ops) == 1 && ops[0].id == "op-slow"
	})
	h.setOpPolls(0)
	h.press("r")
	h.waitFor("the operation that ended goes away", func(m *model) bool { return len(templatesTabOf(m).ops) == 0 })
}

// TestTemplatePullError checks the banner of a pull that fails.
func TestTemplatePullError(t *testing.T) {
	h := newHarness(t)
	h.start()
	h.waitReady()
	h.press("5")
	h.waitText("No templates. Press p to pull one")
	h.press("p")
	h.press("enter")
	h.waitText("Type an image reference.")
	h.typeText("docker-archive:/no/such/file.tar")
	h.press("enter")
	h.waitText("Cannot pull docker-archive:/no/such/file.tar: cannot read /no/such/file.tar")
	h.waitFor("the end of the pull", func(m *model) bool { return len(templatesTabOf(m).ops) == 0 })
}
