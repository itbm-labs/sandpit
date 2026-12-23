package notify

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/itbm-labs/sandpit/desktop/internal/notify/dbustest"
)

type actionRecord struct{ id, action string }

func newTestDBus(t *testing.T, caps ...string) (*DBus, *dbustest.Notifications, string, chan actionRecord) {
	t.Helper()
	addr := dbustest.StartBus(t)
	server := dbustest.NewNotifications(t, addr, caps...)
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	d, err := NewDBus(conn, "Sandpit")
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	got := make(chan actionRecord, 8)
	d.OnAction(func(id, action string) { got <- actionRecord{id, action} })
	return d, server, addr, got
}

func TestDBusSendAndActions(t *testing.T) {
	d, server, _, got := newTestDBus(t, "actions", "body-markup", "body")
	if !d.Actions() || !d.Markup() {
		t.Fatalf("capabilities: actions %v, markup %v", d.Actions(), d.Markup())
	}
	n := Notification{
		ID:    "approval-ap-1",
		Title: "Sandpit: approval needed",
		Body:  "Sandbox " + Text("<b>x</b>", MaxName, d.Markup()) + " wants a host.",
		Actions: []Action{
			{ID: ActionAllowOnce, Label: "Allow once"},
			{ID: ActionDeny, Label: "Deny"},
		},
		Urgent: true,
	}
	if err := d.Send(n); err != nil {
		t.Fatal(err)
	}
	calls := server.WaitCalls(t, 1)
	c := calls[0]
	if c.AppName != "Sandpit" || c.Summary != n.Title || strings.Contains(c.Body, "<b>") || c.Timeout != 0 {
		t.Errorf("Notify call = %+v", c)
	}
	wantActions := []string{ActionDefault, "Open", ActionAllowOnce, "Allow once", ActionDeny, "Deny"}
	if !slices.Equal(c.Actions, wantActions) {
		t.Errorf("actions = %q, want %q", c.Actions, wantActions)
	}
	if u, ok := c.Hints["urgency"].Value().(byte); !ok || u != 2 {
		t.Errorf("urgency hint = %v", c.Hints["urgency"])
	}

	// A notification with the same ID replaces the first one.
	n.Body = "updated"
	if err := d.Send(n); err != nil {
		t.Fatal(err)
	}
	calls = server.WaitCalls(t, 2)
	if calls[1].Replaces != c.ID {
		t.Errorf("the second Send replaces %d, want %d", calls[1].Replaces, c.ID)
	}

	if err := server.Invoke(c.ID, ActionAllowOnce); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-got:
		if a.id != "approval-ap-1" || a.action != ActionAllowOnce {
			t.Errorf("action = %+v", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no action arrived")
	}

	if err := d.Remove("approval-ap-1"); err != nil {
		t.Fatal(err)
	}
	if ids := server.ClosedIDs(); len(ids) != 1 || ids[0] != c.ID {
		t.Errorf("closed IDs = %v", ids)
	}
	// A second Remove does nothing.
	if err := d.Remove("approval-ap-1"); err != nil || len(server.ClosedIDs()) != 1 {
		t.Errorf("second Remove: %v, %v", err, server.ClosedIDs())
	}
}

// TestDBusRefusesForgedSignals checks that an ActionInvoked signal from a
// program that does not own the server name has no effect.
func TestDBusRefusesForgedSignals(t *testing.T) {
	d, server, addr, got := newTestDBus(t, "actions")
	if err := d.Send(Notification{ID: "approval-ap-2", Title: "t", Actions: []Action{{ID: ActionAllowOnce, Label: "Allow once"}}}); err != nil {
		t.Fatal(err)
	}
	c := server.WaitCalls(t, 1)[0]
	other := dbustest.Connect(t, addr)
	if err := other.Emit("/org/freedesktop/Notifications", "org.freedesktop.Notifications.ActionInvoked", c.ID, ActionAllowOnce); err != nil {
		t.Fatal(err)
	}
	// The real server sends a deny afterwards: only that one arrives.
	if err := server.Invoke(c.ID, ActionDeny); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-got:
		if a.action != ActionDeny {
			t.Fatalf("a forged action arrived: %+v", a)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no action arrived")
	}
	select {
	case a := <-got:
		t.Fatalf("another action arrived: %+v", a)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestDBusNoActionsAndClose(t *testing.T) {
	d, server, _, got := newTestDBus(t)
	if d.Actions() || d.Markup() {
		t.Fatal("capabilities that the server does not have")
	}
	if err := d.Send(Notification{ID: "alert-1", Title: "Alert", Body: "<x>", Actions: []Action{{ID: ActionDeny, Label: "Deny"}}}); err != nil {
		t.Fatal(err)
	}
	c := server.WaitCalls(t, 1)[0]
	if len(c.Actions) != 0 || c.Timeout != -1 {
		t.Errorf("Notify call = %+v", c)
	}
	// The server closes the notification: an action after that is not
	// known.
	if err := server.Close(c.ID, 2); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		d.mu.Lock()
		_, known := d.ids["alert-1"]
		d.mu.Unlock()
		if !known {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the closed notification is still known")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := server.Invoke(c.ID, ActionDeny); err != nil {
		t.Fatal(err)
	}
	select {
	case a := <-got:
		t.Fatalf("an action of a closed notification arrived: %+v", a)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestDBusRefusesBadInput(t *testing.T) {
	d, _, _, _ := newTestDBus(t, "actions")
	if err := d.Send(Notification{ID: "bad id", Title: "t"}); err == nil {
		t.Error("a bad ID was accepted")
	}
	if err := d.Send(Notification{ID: "ok", Title: "‮"}); err == nil {
		t.Error("an empty title was accepted")
	}
}

func TestNewDBusWithNoServer(t *testing.T) {
	addr := dbustest.StartBus(t)
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := NewDBus(conn, "Sandpit"); err == nil {
		t.Fatal("NewDBus with no server succeeded")
	}
}
