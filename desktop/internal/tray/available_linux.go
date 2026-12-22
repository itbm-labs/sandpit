//go:build linux

package tray

import "context"

// Available tells if the desktop shows the tray icon of the app. On Linux,
// it checks the session bus for a tray watcher with a registered host (see
// HostRegistered).
func Available() bool { return availableOnBus() }

// SessionBus tells if the app can reach the session bus. On Linux, the
// single instance lock of the app and the notifications need it.
func SessionBus() bool { return sessionBusOnBus() }

// WaitItem waits until the tray icon of this process is on the session
// bus, or until ctx ends. It tells if the icon is there. The Wails tray
// starts on a goroutine of its own when the app starts, and a change of the
// icon before it is ready stops the app. So package app starts the
// Controller only after WaitItem.
func WaitItem(ctx context.Context) bool { return waitItemSession(ctx) }
