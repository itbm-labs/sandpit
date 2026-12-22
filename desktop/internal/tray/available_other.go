//go:build !linux

package tray

import "context"

// Available tells if the desktop shows the tray icon of the app. macOS
// and Windows always have a tray.
func Available() bool { return true }

// SessionBus tells if the app can reach the session bus. Only Linux uses
// it, so on other systems it is always true.
func SessionBus() bool { return true }

// WaitItem waits until the tray icon of this process is ready. Only Linux
// can check this, so on other systems it returns true at once.
func WaitItem(context.Context) bool { return true }
