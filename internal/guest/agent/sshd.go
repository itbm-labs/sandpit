//go:build linux

package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// The SSH server of the guest (see guestproto/ssh.go).
//
// This guest agent has no SSH server yet: it registers no feature, and it
// answers guestproto.OpSSHServe with OK false. The daemon uses the
// operation only when guestproto.FeatureSSHServer is in the hello answer.
// Request.SSH holds a private key, so this file never logs the request.

// serveSSH handles guestproto.OpSSHServe.
func (a *agent) serveSSH(_ guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpSSHServe))
}
