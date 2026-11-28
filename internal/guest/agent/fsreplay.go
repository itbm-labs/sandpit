package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// fsEvents handles guestproto.OpFSEvents. This guest agent does not
// support file event replay yet, so it refuses the call. The file of the
// feature replaces this function and registers guestproto.FeatureFSEvents.
func (a *agent) fsEvents(req guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpFSEvents))
}
