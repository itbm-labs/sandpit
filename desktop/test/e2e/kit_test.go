//go:build desktope2e && linux

package e2e

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify/dbustest"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// kitTypes are the capability types of the test kit approval.
const (
	kitVolumeType = "com.docker.sandbox/volume@1"
	kitDockerType = "com.docker.sandbox/dockerd@1"
	kitPortType   = "com.docker.sandbox/port@1"
)

// addDemoKits adds two kits, a volume and a host-mount folder to the fake
// daemon.
func addDemoKits(f *clienttest.Server) {
	f.AddKit(api.Kit{
		Ref: "ghcr.io/acme/kits/node-tools:1.4", Kind: api.KitKindWorkload,
		DisplayName: ptr("Node tools"), Version: ptr("1.4.0"), Description: ptr("Node.js, npm and a cache for npm."),
		Capabilities: []string{kitVolumeType, "com.docker.sandbox/network-policy@2"},
		InUse:        ptr(true), SizeBytes: 220 << 20,
	})
	f.AddKit(api.Kit{
		Ref: "ghcr.io/acme/kits/docker:2", Kind: api.KitKindMixin,
		DisplayName: ptr("Docker engine"), Version: ptr("2.0.1"),
		Capabilities: []string{kitDockerType, kitPortType},
		SizeBytes:    310 << 20,
	})
	f.AddVolume(api.Volume{
		Name: "0123456789abcdef", Sandbox: nameClaude, Path: "/home/agent/.npm",
		UsedBytes: ptr(int64(380) << 20), SizeBytes: ptr(int64(4) << 30), InUse: true,
	})
	f.AddHostMount(api.HostMount{Identity: "ghcr.io/acme/kits/gh-cli", Path: "/home/agent/.config/gh"})
}

// demoKitApproval returns a kit approval with three new permissions, an
// optional capability and a kept volume. The display name has markup, so
// the test sees that the window shows it as text.
func demoKitApproval(id string) api.Approval {
	now := time.Now().UTC().Truncate(time.Second)
	return api.Approval{
		Id: id, Kind: ptr(api.ApprovalKindKit), Sandbox: nameClaude, State: api.ApprovalStatePending,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Kit: &api.KitApproval{
			Identity:    "sha256:9c1e5a0d7b3f2e8a",
			DisplayName: ptr("Node tools + <b>Docker</b> engine"),
			Refs:        &[]string{"ghcr.io/acme/kits/node-tools:1.4", "ghcr.io/acme/kits/docker:2"},
			Widenings: []api.KitWidening{
				{Kind: "storage", Type: kitVolumeType, Detail: ptr("/home/agent/.npm")},
				{Kind: "network.runtime.allow", Type: "com.docker.sandbox/network-policy@2", Detail: ptr("registry.npmjs.org:443")},
				{Kind: "privileged", Type: kitDockerType, Detail: ptr("Docker engine"), Warning: ptr("The Docker engine runs as root in the sandbox.")},
			},
			Optional: &[]api.KitCapability{{Type: kitPortType, Name: ptr("registry port"), Optional: ptr(true), Claimed: true}},
			RetainedVolumes: &[]api.KitRetainedVolume{
				{Name: "0123456789abcdef", Path: "/home/agent/.npm", UsedBytes: ptr(int64(3) << 29)},
			},
		},
	}
}

// TestDesktopKits checks the Kits tab of the Templates screen and a kit
// approval in the approval window against the fake daemon: the lists of
// the tab, the kit texts as text, Deny with the focus, the deny-only
// notification, and an allow with an optional capability turned off.
func TestDesktopKits(t *testing.T) {
	bus := dbustest.StartBus(t)
	dbustest.NewWatcher(t, bus, true)
	n := dbustest.NewNotifications(t, bus, "actions", "body", "body-markup")
	f := newFake(t)
	addDemoKits(f)
	a := StartApp(t, AppOptions{Host: f.Host(), Bus: bus})
	a.WaitWindow(t, "approval", false, 5*time.Second)

	// 1. The Kits tab lists the kits, the volume and the host folder.
	a.Go(t, "/templates/kits", "screen-kits")
	var tab struct {
		Kits    []string `json:"kits"`
		Volumes int      `json:"volumes"`
		Mounts  int      `json:"mounts"`
		Error   string   `json:"error"`
	}
	a.EvalInto(t, "main", `await waitFor(() => $$('[data-testid="kit-row"]').length === 2, 15000, "the kits");
return {
  kits: $$('[data-testid="kit-row"]').map((r) => r.dataset.ref),
  volumes: $$('[data-testid="volume-row"]').length,
  mounts: $$('[data-testid="mount-row"]').length,
  error: norm(($('[data-testid="error-note"]') || {}).textContent || ""),
};`, &tab)
	if want := []string{"ghcr.io/acme/kits/docker:2", "ghcr.io/acme/kits/node-tools:1.4"}; !slices.Equal(tab.Kits, want) {
		t.Errorf("the Kits tab lists %q, want %q", tab.Kits, want)
	}
	if tab.Volumes != 1 || tab.Mounts != 1 || tab.Error != "" {
		t.Errorf("the Kits tab shows %d volumes, %d host folders and the error %q", tab.Volumes, tab.Mounts, tab.Error)
	}
	screenshot(t, a, "main", "kits")

	// 2. A kit approval shows in the window, with a notification that
	// offers only Deny.
	addApproval(f, demoKitApproval("kit1"))
	var note dbustest.Notify
	poll(t, 15*time.Second, "the notification of kit1", func() error {
		for _, c := range n.Calls() {
			if c.Summary == "Sandpit: kits ask for new permissions" {
				note = c
				return nil
			}
		}
		return fmt.Errorf("%d notifications, none for kit1", len(n.Calls()))
	})
	if slices.Contains(note.Actions, "allow-once") {
		t.Errorf("the notification of a kit approval offers an allow: %q", note.Actions)
	}
	if strings.Contains(note.Body, "<b>") {
		t.Errorf("the notification has the markup of the display name: %q", note.Body)
	}
	a.WaitWindow(t, "approval", true, 10*time.Second)
	a.WaitPage(t, "approval")
	armed(t, a, "approval", "kit1")
	var card struct {
		Title     string   `json:"title"`
		Buttons   []string `json:"buttons"`
		Focused   string   `json:"focused"`
		Widenings []string `json:"widenings"`
		Kept      []string `json:"kept"`
		Bold      int      `json:"bold"`
		Kits      string   `json:"kits"`
		Optional  int      `json:"optional"`
	}
	a.EvalInto(t, "approval", `const card = $('[data-testid="approval-item"][data-id="kit1"]');
await waitFor(() => document.activeElement && document.activeElement.dataset.testid === "approval-deny", 5000, "the focus on Deny");
return {
  title: norm($("h1", card).textContent),
  buttons: $$("button", card).map((b) => norm(b.textContent)),
  focused: document.activeElement.dataset.testid,
  widenings: $$('[data-testid="kit-widening"]', card).map((w) => norm(w.textContent)),
  kept: $$('[data-testid="kit-kept-volume"]', card).map((v) => norm(v.textContent)),
  bold: $$("b", card).length,
  kits: norm(card.textContent),
  optional: $$('[data-testid="kit-optional-box"]', card).length,
};`, &card)
	if want := "The kits of " + nameClaude + " ask for new permissions"; card.Title != want {
		t.Errorf("the window shows the headline %q, want %q", card.Title, want)
	}
	if want := []string{"Deny", "Allow once", "Always for these kits"}; !slices.Equal(card.Buttons, want) {
		t.Errorf("the buttons are %q, want %q", card.Buttons, want)
	}
	if card.Focused != "approval-deny" {
		t.Errorf("the focus is on %q, want approval-deny", card.Focused)
	}
	wantWide := []string{
		"storage (volume@1): /home/agent/.npm",
		"network.runtime.allow (network-policy@2): registry.npmjs.org:443",
		"privileged (dockerd@1): Docker engine Warning The Docker engine runs as root in the sandbox.",
	}
	if !slices.Equal(card.Widenings, wantWide) {
		t.Errorf("the widenings are\n%q\nwant\n%q", card.Widenings, wantWide)
	}
	if want := []string{"Kept volume: /home/agent/.npm (volume 0123456789abcdef, 1.50 GiB)"}; !slices.Equal(card.Kept, want) {
		t.Errorf("the kept volumes are %q, want %q", card.Kept, want)
	}
	if card.Bold != 0 || !strings.Contains(card.Kits, "Node tools + <b>Docker</b> engine") {
		t.Errorf("the window does not show the display name as text: %d bold elements in %q", card.Bold, card.Kits)
	}
	if card.Optional != 1 {
		t.Errorf("the window shows %d optional boxes, want 1", card.Optional)
	}
	buttonsInView(t, a, false)
	screenshot(t, a, "approval", "approval-window-kit")

	// 3. Allow once with the optional port@1 turned off.
	a.Eval(t, "approval", `const card = $('[data-testid="approval-item"][data-id="kit1"]');
click($('[data-testid="kit-optional-box"]', card));
await waitFor(() => !$('[data-testid="kit-optional-box"]', card).checked, 5000, "the cleared box");
return click($('[data-testid="approval-allow-once"]', card));`)
	waitAnswer(t, f, "kit1", api.ApprovalAnswerDecisionAllow, api.ApprovalAnswerScopeOnce)
	got, _ := answer(f, "kit1")
	if got.Reject == nil || !slices.Equal(*got.Reject, []string{kitPortType}) {
		t.Errorf("the answer turns off %v, want [%s]", got.Reject, kitPortType)
	}
	a.WaitWindow(t, "approval", false, 10*time.Second)

	// 4. Deny in the notification answers a kit approval.
	addApproval(f, demoKitApproval("kit2"))
	var note2 dbustest.Notify
	poll(t, 15*time.Second, "the notification of kit2", func() error {
		for _, c := range n.Calls() {
			if c.Summary == "Sandpit: kits ask for new permissions" && c.ID != note.ID {
				note2 = c
				return nil
			}
		}
		return fmt.Errorf("%d notifications, none for kit2", len(n.Calls()))
	})
	if err := n.Invoke(note2.ID, "deny"); err != nil {
		t.Fatal(err)
	}
	waitAnswer(t, f, "kit2", api.ApprovalAnswerDecisionDeny, api.ApprovalAnswerScopeOnce)
	if !a.Running() {
		t.Fatalf("the app stopped:\n%s", a.Log())
	}
}
