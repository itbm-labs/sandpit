package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm/sandpit/pkg/api"
)

// TestApprovalsFollowJSON checks that approvals --follow --format json
// writes one approval object on each line, for the list and the stream.
func TestApprovalsFollowJSON(t *testing.T) {
	h := newHarness(t)
	exp := time.Now().Add(time.Minute)
	old := api.Approval{Id: "ap-old", Sandbox: "sb1", Host: "old.example.com", Port: 443, ExpiresAt: exp, CreatedAt: time.Now(), State: api.ApprovalStatePending}
	h.srv.Lock()
	h.srv.Approvals = []api.Approval{old}
	h.srv.Unlock()
	done := make(chan int, 1)
	go func() { done <- h.run("--format", "json", "approvals", "--follow") }()
	waitUntil(t, "the pending list", func() bool { return strings.Contains(h.out(), "ap-old") })
	nw := old
	nw.Id, nw.Host = "ap-new", "new.example.com"
	resolved := old
	resolved.State = api.ApprovalStateAllowed
	h.srv.Publish("approval.requested", "sb1", eventData(t, nw))
	h.srv.Publish("approval.resolved", "sb1", eventData(t, resolved))
	waitUntil(t, "two events", func() bool { return strings.Count(h.out(), "\n") >= 3 })
	if !h.signal(os.Interrupt) {
		t.Fatal("approvals -f does not handle SIGINT")
	}
	if code := <-done; code != 0 {
		t.Fatalf("exit %d, stderr %q", code, h.errs())
	}
	var ids, states []string
	for _, l := range strings.Split(strings.TrimSpace(h.out()), "\n") {
		var ap api.Approval
		if err := json.Unmarshal([]byte(l), &ap); err != nil || ap.Id == "" {
			t.Fatalf("line %q is not an approval: %v", l, err)
		}
		ids, states = append(ids, ap.Id), append(states, string(ap.State))
	}
	if strings.Join(ids, " ") != "ap-old ap-new ap-old" || strings.Join(states, " ") != "pending pending allowed" {
		t.Errorf("ids %q, states %q", ids, states)
	}
}
