//go:build linux

package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// Reverse ports of the guest (see guestproto/kit.go).
//
// This guest agent has no reverse ports yet: it registers no feature, and
// it answers guestproto.OpPortReverse with OK false. The daemon uses the
// operation only when guestproto.FeaturePortReverse is in the hello
// answer.

// portReverse handles guestproto.OpPortReverse.
func (a *agent) portReverse(_ guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpPortReverse))
}
