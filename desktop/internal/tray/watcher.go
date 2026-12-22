// Package tray runs the tray icon of the desktop app.
//
// The icon shows the number of running sandboxes, and an orange dot when
// approvals wait (Render). Its menu lists the sandboxes, the running ones
// first, with quick actions: open a terminal, open the folder, and start or
// stop. Controller keeps the icon, the tooltip and the menu up to date: it
// changes them at most every 500 ms, and only when they change.
//
// On Linux, a tray icon shows only when a program of the desktop owns the
// D-Bus name org.kde.StatusNotifierWatcher and a tray host is registered
// with it. KDE and most other desktops have one. GNOME needs an extension.
// Available checks this. With no tray, package app keeps the app running
// when the user closes the main window, and a second start of the app
// shows the window again.
//
// The package does not import Wails: package app gives it a UI, so that
// its tests need no GTK.
package tray

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
)

// Names of the tray watcher on the session bus.
const (
	// WatcherName is the bus name and the interface of the watcher.
	WatcherName = "org.kde.StatusNotifierWatcher"
	// WatcherPath is the object path of the watcher.
	WatcherPath dbus.ObjectPath = "/StatusNotifierWatcher"
)

// checkTimeout is the longest time that the checks of the session bus
// wait.
const checkTimeout = 2 * time.Second

// HostRegistered tells if a tray shows status notifier items on the bus
// of conn: a program owns WatcherName, and its property
// IsStatusNotifierHostRegistered is true.
func HostRegistered(ctx context.Context, conn *dbus.Conn) (bool, error) {
	var has bool
	if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, WatcherName).Store(&has); err != nil {
		return false, fmt.Errorf("cannot ask the session bus for the tray watcher: %w", err)
	}
	if !has {
		return false, nil
	}
	var v dbus.Variant
	err := conn.Object(WatcherName, WatcherPath).CallWithContext(ctx, "org.freedesktop.DBus.Properties.Get", 0,
		WatcherName, "IsStatusNotifierHostRegistered").Store(&v)
	if err != nil {
		return false, fmt.Errorf("cannot read the state of the tray watcher: %w", err)
	}
	registered, ok := v.Value().(bool)
	return ok && registered, nil
}

// availableOnBus tells if the session bus has a tray. It connects with a
// new private connection and closes it.
func availableOnBus() bool {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	ok, err := HostRegistered(ctx, conn)
	return err == nil && ok
}

// ItemName returns the bus name of the status notifier item of the
// process pid. The Wails tray of Linux owns this name while it runs.
func ItemName(pid int) string {
	return fmt.Sprintf("org.kde.StatusNotifierItem-%d-1", pid)
}

// itemPoll is the time between two checks of WaitItem.
const itemPoll = 50 * time.Millisecond

// waitItemOnBus waits until a program owns the item name of pid on the bus
// of conn, or until ctx ends. It tells if the name has an owner.
func waitItemOnBus(ctx context.Context, conn *dbus.Conn, pid int) bool {
	name := ItemName(pid)
	t := time.NewTicker(itemPoll)
	defer t.Stop()
	for {
		var has bool
		err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.NameHasOwner", 0, name).Store(&has)
		if err == nil && has {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
}

// waitItemSession waits for the item name of this process on the session
// bus (see waitItemOnBus).
func waitItemSession(ctx context.Context) bool {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	defer conn.Close()
	return waitItemOnBus(ctx, conn, os.Getpid())
}

// sessionBusOnBus tells if the app can connect to the session bus.
func sessionBusOnBus() bool {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return false
	}
	conn.Close()
	return true
}
