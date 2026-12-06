//go:build linux

package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// The agent files of the guest.
//
// The boot step writeAgentFiles writes the files of Config.Files into the
// home folder of the agent user before the agent starts.
// guestproto.OpAgentFiles writes the files of Request.Files in a running
// sandbox.
//
// This guest agent does not register guestproto.FeatureAgentFiles. The
// boot step does nothing, and each call gets an error answer.

// writeAgentFiles is the boot step of the agent files. It runs after the
// agent user is ready and before the agent session starts.
func (a *agent) writeAgentFiles() {}

// agentFiles handles guestproto.OpAgentFiles.
func (a *agent) agentFiles(_ guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpAgentFiles))
}
