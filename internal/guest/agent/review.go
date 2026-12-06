//go:build linux

package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// Review mode in the guest.
//
// In review mode, Config.Review names the workspace and the read-only view
// of the upper layer of the overlay (guestproto.ReviewUpperDir). The guest
// agent reads the upper layer for the daemon:
//
//   - guestproto.OpReviewList writes the entries of the upper layer as
//     guestproto.ReviewBatch frames.
//   - guestproto.OpReviewGet writes a tar stream of the named entries.
//
// This guest agent does not register guestproto.FeatureReview, so the
// daemon does not call these operations. Each call gets an error answer.

// reviewList handles guestproto.OpReviewList.
func (a *agent) reviewList(_ guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpReviewList))
}

// reviewGet handles guestproto.OpReviewGet.
func (a *agent) reviewGet(_ guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpReviewGet))
}
