package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// diskBuild handles guestproto.OpDiskBuild. This guest agent does not
// support the disk build yet, so it refuses the call. The file of the
// feature replaces this function and registers guestproto.FeatureDiskBuild.
func (a *agent) diskBuild(req guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpDiskBuild))
}
