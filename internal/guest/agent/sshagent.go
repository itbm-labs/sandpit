package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// bootSSHAgent is the boot step of the SSH agent socket. It runs after the
// agent user is ready and before the agent session starts. This guest agent
// does not support the SSH agent yet, so the step does nothing.
func (a *agent) bootSSHAgent() {}

// sshAgentAccept handles guestproto.OpSSHAgentAccept. This guest agent does
// not support the SSH agent yet, so it refuses the call. The file of the
// feature replaces this function and registers guestproto.FeatureSSHAgent.
func (a *agent) sshAgentAccept(req guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpSSHAgentAccept))
}
