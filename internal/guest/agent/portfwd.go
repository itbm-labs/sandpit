package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// portForward handles guestproto.OpPortForward. This guest agent does not
// support port forwarding yet, so it refuses the call. The file of the
// feature replaces this function and registers
// guestproto.FeaturePortForward.
func (a *agent) portForward(req guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpPortForward))
}
