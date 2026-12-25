//go:build linux

// Command sandpit-init is the guest agent and PID 1 of each sandbox. Build
// it with CGO_ENABLED=0 so that it is a static binary. The guest is always
// Linux, so the command builds only for GOOS=linux, also on a macOS host.
//
// When the program name is "sandpit-browser", sandpit-init runs as the
// BROWSER shim of the guest (guestproto.BrowserShim). The shim sends a URL
// to the guest agent, and the daemon opens it in a browser on the host.
// The program name "xdg-open" (guestproto.KitOpenURLHelper, the helper of
// open-url@1) runs the same shim.
//
// When the program name is the name of a clipboard helper of clipboard@1
// (guestproto.KitClipboardHelpers, for example "wl-copy" or "xclip"),
// sandpit-init runs as that helper. The helper reads or writes the
// clipboard of the sandbox, which the daemon keeps on the host.
//
// When the program name is "sandpit-agent-state"
// (guestproto.AgentStateCommand), sandpit-init runs as the command that the
// hooks of the agent programs use to tell the state of the agent.
//
// When the program name is "sandpit-sftp-server"
// (guestproto.SFTPServerName), sandpit-init runs as the SFTP child of the
// SSH server of the guest agent. The child changes to the SSH user, then
// serves SFTP on its stdin and stdout.
//
// When the program name is "runc" (runcwrap.Name), sandpit-init runs as the
// runc of the Docker Engine. The wrapper prepares the container, then it
// runs the runc of the template.
package main

import (
	"os"
	"path/filepath"

	"github.com/itbm-labs/sandpit/internal/guest/agent"
	"github.com/itbm-labs/sandpit/internal/guest/runcwrap"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func main() {
	if len(os.Args) > 0 {
		switch filepath.Base(os.Args[0]) {
		case filepath.Base(guestproto.BrowserShim), filepath.Base(guestproto.KitOpenURLHelper):
			os.Exit(agent.BrowserShim(os.Args[1:]))
		case runcwrap.Name:
			os.Exit(runcwrap.Main(os.Args))
		}
		if name := filepath.Base(os.Args[0]); guestproto.IsKitClipboardHelper(name) {
			os.Exit(agent.ClipboardHelper(name, os.Args[1:]))
		}
	}
	if len(os.Args) > 0 && agent.IsAgentStateCommand(filepath.Base(os.Args[0])) {
		os.Exit(agent.AgentStateCommand(os.Args[1:]))
	}
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == guestproto.SFTPServerName {
		os.Exit(agent.SFTPServer(os.Args[1:]))
	}
	os.Exit(agent.Main(os.Args[1:]))
}
