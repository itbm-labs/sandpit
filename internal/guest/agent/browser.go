//go:build linux

package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// The BROWSER shim of the guest.
//
// When Config.Browser is set, the boot step startBrowser listens on
// guestproto.BrowserSocket and makes the shim guestproto.BrowserShim, a
// symbolic link to sandpit-init. When a guest program runs the shim, the
// guest agent gives the URL to the daemon on a guestproto.OpBrowserAccept
// stream.
//
// This guest agent does not register guestproto.FeatureBrowser. The boot
// step does nothing, and each accept call gets an error answer.

// startBrowser is the boot step of the BROWSER shim. It runs after the
// agent user is ready and before the agent session starts.
func (a *agent) startBrowser() {}

// browserAccept handles guestproto.OpBrowserAccept.
func (a *agent) browserAccept(_ guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpBrowserAccept))
}
