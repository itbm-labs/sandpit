//go:build linux

package tray

import (
	"context"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/notify/dbustest"
)

// TestAvailableUsesSessionBus checks Available and SessionBus with the
// session bus of the environment.
func TestAvailableUsesSessionBus(t *testing.T) {
	addr := dbustest.StartBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", addr)
	if !SessionBus() {
		t.Error("SessionBus is false with a session bus")
	}
	if Available() {
		t.Error("Available is true with no watcher")
	}
	dbustest.NewWatcher(t, addr, true)
	conn := dbustest.Connect(t, addr)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := dbustest.WaitName(ctx, conn, WatcherName); err != nil {
		t.Fatal(err)
	}
	if !Available() {
		t.Error("Available is false with a watcher and a host")
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/bus")
	if SessionBus() || Available() {
		t.Error("a bad session bus address gives a bus")
	}
}
