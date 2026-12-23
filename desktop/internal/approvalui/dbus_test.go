package approvalui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/itbm-labs/sandpit/desktop/internal/notify"
	"github.com/itbm-labs/sandpit/desktop/internal/notify/dbustest"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestDBusNotifications runs the controller with the D-Bus notifier on a
// private bus, against a fake notification server.
func TestDBusNotifications(t *testing.T) {
	addr := dbustest.StartBus(t)
	server := dbustest.NewNotifications(t, addr, "actions", "body", "body-markup")
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	notifier, err := notify.NewDBus(conn, "Sandpit")
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { notifier.Close() })

	client := &fakeClient{answerC: make(chan answer, 1)}
	win := &fakeWindow{}
	// A short delay after the window shows, so that the allow from the
	// notification below comes after it.
	c := New(Options{Client: client, Window: win, Notifier: notifier, ArmDelay: time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	a := networkApproval("ap-1", time.Now())
	a.Host = "<i>evil</i>.example"
	c.HandleEvent(requested(a))
	call := server.WaitCalls(t, 1)[0]
	if strings.Contains(call.Body, "<i>") || !strings.Contains(call.Body, "&lt;i&gt;evil&lt;/i&gt;.example:443") {
		t.Fatalf("body = %q", call.Body)
	}
	want := []string{notify.ActionDefault, "Open", notify.ActionAllowOnce, "Allow once", notify.ActionDeny, "Deny"}
	if !slices.Equal(call.Actions, want) {
		t.Fatalf("actions = %q, want %q", call.Actions, want)
	}
	waitFor(t, func() bool { s, _ := win.counts(); return s == 1 })
	waitFor(t, c.AllowReady)

	if err := server.Invoke(call.ID, notify.ActionAllowOnce); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-client.answerC:
		if got.id != "ap-1" || got.a.Decision != api.ApprovalAnswerDecisionAllow || *got.a.Scope != api.ApprovalAnswerScopeOnce {
			t.Fatalf("answer = %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no answer after ActionInvoked allow-once")
	}
	// The answer removes the item, the notification and the window.
	waitFor(t, func() bool { return slices.Contains(server.ClosedIDs(), call.ID) })
	waitFor(t, func() bool { _, h := win.counts(); return h == 1 })
	if n := len(c.Snapshot().Items); n != 0 {
		t.Fatalf("%d items after the answer", n)
	}
}
