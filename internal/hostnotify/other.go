//go:build !(darwin || dragonfly || freebsd || linux || netbsd || openbsd)

package hostnotify

import (
	"context"
	"errors"
)

func newNotifier() Notifier { return none{} }

// none is the Notifier of a system where only the desktop app shows
// notifications.
type none struct{}

var errNone = errors.New("the daemon cannot show notifications on this system. Start the desktop app of Sandpit")

func (none) Show(context.Context, Notification) error { return errNone }
func (none) Remove(context.Context, string) error     { return nil }
func (none) Check(context.Context) error              { return errNone }
func (none) Close() error                             { return nil }
