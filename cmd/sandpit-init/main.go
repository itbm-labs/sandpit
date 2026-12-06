//go:build linux

// Command sandpit-init is the guest agent and PID 1 of each sandbox. Build
// it with CGO_ENABLED=0 so that it is a static binary. The guest is always
// Linux, so the command builds only for GOOS=linux, also on a macOS host.
//
// When the program name is "sandpit-browser", sandpit-init runs as the
// BROWSER shim of the guest (guestproto.BrowserShim). The shim sends a URL
// to the guest agent, and the daemon opens it in a browser on the host.
package main

import (
	"os"
	"path/filepath"

	"github.com/itbm/sandpit/internal/guest/agent"
	"github.com/itbm/sandpit/internal/guestproto"
)

func main() {
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == filepath.Base(guestproto.BrowserShim) {
		os.Exit(agent.BrowserShim(os.Args[1:]))
	}
	os.Exit(agent.Main(os.Args[1:]))
}
