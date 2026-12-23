package approvalui

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify"
	"github.com/itbm-labs/sandpit/desktop/internal/services"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// kitRequested returns an approval.requested event of a kit approval, as
// the daemon sends it: the data is the JSON of approvals.Pending, with
// used_bytes -1 for a size that is not known and the field more.
func kitRequested(id string, created time.Time, widenings int, detail string) api.Event {
	ws := make([]any, 0, widenings)
	for i := range widenings {
		ws = append(ws, map[string]any{
			"kind": "new capability", "type": "com.docker.sandbox/network-policy@2",
			"detail": detail + strconv.Itoa(i), "warning": "wildcard host",
		})
	}
	data := map[string]any{
		"id": id, "kind": "kit", "sandbox": "dev", "state": "pending",
		"created_at": created, "expires_at": created.Add(time.Minute),
		"warning": "The kits ask for more than their grant.",
		"kit": map[string]any{
			"identity":     "docker.io/acme/tools@sha256:0123",
			"display_name": "Acme <tools>",
			"refs":         []any{"docker.io/acme/tools:1"},
			"widenings":    ws,
			"optional": []any{map[string]any{
				"type": "com.docker.sandbox/volume@1", "name": "cache", "optional": true, "claimed": true,
				"decision": map[string]any{"accepted": true, "message": "x"},
			}},
			"retained_volumes": []any{
				map[string]any{"name": "cache", "path": "/home/agent/.cache", "used_bytes": -1},
				map[string]any{"name": "data", "path": "/data", "used_bytes": 2048},
			},
			"more": 3,
		},
	}
	return api.Event{Type: "approval.requested", Sandbox: sbox("dev"), Data: data}
}

func TestKitApproval(t *testing.T) {
	r := newRig(t)
	r.client.answerC = make(chan answer, 4)
	now := r.clock.Now()
	// More than 64 KiB of data: the queue reads approvals up to 1 MiB.
	r.c.HandleEvent(kitRequested("kit-1", now, 200, strings.Repeat("d", 400)))
	r.sync()
	q := r.c.Snapshot()
	if len(q.Items) != 1 {
		t.Fatalf("items = %+v", ids(q))
	}
	it := q.Items[0]
	if it.Kind != services.ItemKit || !it.Window || it.Approval == nil || it.Approval.Kit == nil {
		t.Fatalf("item = %+v", it)
	}
	k := it.Approval.Kit
	if len(k.Widenings) != 200 || k.Identity != "docker.io/acme/tools@sha256:0123" || *k.DisplayName != "Acme <tools>" {
		t.Errorf("kit = %+v", k)
	}
	vols := *k.RetainedVolumes
	if len(vols) != 2 || vols[0].UsedBytes != nil || vols[1].UsedBytes == nil || *vols[1].UsedBytes != 2048 {
		t.Errorf("kept volumes = %+v", vols)
	}
	if opt := *k.Optional; len(opt) != 1 || opt[0].Decision != nil || !opt[0].Claimed {
		t.Errorf("optional = %+v", opt)
	}
	if kind, ok := r.c.ApprovalKind("kit-1"); !ok || kind != services.ItemKit {
		t.Errorf("ApprovalKind = %q, %v", kind, ok)
	}

	// The notification can only deny, and has no detail of the widenings.
	n := Notification(it, true)
	if n.Title != "Sandpit: kits ask for new permissions" || len(n.Actions) != 1 || n.Actions[0].ID != notify.ActionDeny {
		t.Errorf("notification = %+v", n)
	}
	want := "Sandbox dev wants to use the kits Acme &lt;tools&gt; with 200 new permissions. " +
		"It gets 2 kept volumes with data of an earlier sandbox. Open Sandpit to see them."
	if n.Body != want {
		t.Errorf("body = %q, want %q", n.Body, want)
	}
	if strings.Contains(n.Body, "ddd") {
		t.Error("the body has the detail of a widening")
	}

	// An allow from a notification shows the window and does not answer.
	r.clock.Add(DefaultArmDelay)
	shows, _ := r.win.counts()
	r.c.handleAction("approval-kit-1", notify.ActionAllowOnce)
	if s, _ := r.win.counts(); s != shows+1 || len(r.client.answers) != 0 {
		t.Fatalf("kit allow: shows %d (was %d), answers %+v", s, shows, r.client.answers)
	}
	r.c.handleAction("approval-kit-1", notify.ActionDeny)
	if got := <-r.client.answerC; got.id != "kit-1" || got.a.Decision != api.ApprovalAnswerDecisionDeny || got.a.Reject != nil {
		t.Fatalf("kit deny = %+v", got)
	}
	waitFor(t, func() bool { return len(r.c.Snapshot().Items) == 0 })
}

func TestKitApprovalLimits(t *testing.T) {
	r := newRig(t)
	now := r.clock.Now()
	// An approval event over 1 MiB is dropped.
	r.c.HandleEvent(kitRequested("big", now, 256, strings.Repeat("\u00e9", 2100)))
	// Other events keep the limit of 64 KiB.
	r.c.HandleEvent(api.Event{Type: "alert", Seq: 1, Data: map[string]any{"kind": "x", "message": strings.Repeat("m", 70<<10)}})
	// A kit approval with no kit data is dropped.
	bare := kitRequested("bare", now, 1, "d")
	delete(bare.Data, "kit")
	r.c.HandleEvent(bare)
	if q := r.c.Snapshot(); len(q.Items) != 0 {
		t.Fatalf("items = %q", ids(q))
	}
	// At most MaxKitApprovals kit approvals wait; other approvals still
	// get in.
	for i := range MaxKitApprovals + 3 {
		r.c.HandleEvent(kitRequested("kit-"+strconv.Itoa(i), now, 1, "d"))
	}
	r.c.HandleEvent(requested(networkApproval("net-1", now)))
	q := r.c.Snapshot()
	kits := 0
	for _, it := range q.Items {
		if it.Kind == services.ItemKit {
			kits++
		}
	}
	if kits != MaxKitApprovals || len(q.Items) != MaxKitApprovals+1 {
		t.Fatalf("%d kit approvals of %d items, want %d", kits, len(q.Items), MaxKitApprovals)
	}
	// An update of a kit approval in the queue still works at the limit.
	r.c.HandleEvent(kitRequested("kit-0", now, 2, "e"))
	for _, it := range r.c.Snapshot().Items {
		if it.ID == "kit-0" && len(it.Approval.Kit.Widenings) != 2 {
			t.Errorf("kit-0 widenings = %d", len(it.Approval.Kit.Widenings))
		}
	}
}
