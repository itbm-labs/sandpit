//go:build linux

package agent

import (
	"net"

	"github.com/itbm/sandpit/internal/guestproto"
)

// The layer export of an export VM.
//
// In an export VM, stage 0 mounts the read-write disk of a stopped sandbox
// (see vminit_export_linux.go), and guestproto.OpLayerExport writes the
// changes of the disk as one OCI layer in guestproto.FrameLayerData frames.
// An export VM serves no other call but hello, health and shutdown.
//
// This guest agent cannot boot an export VM, and it does not list
// guestproto.FeatureLayerExport. Each call gets an error answer.

// layerExport handles guestproto.OpLayerExport.
func (a *agent) layerExport(_ guestproto.Request, st net.Conn) {
	_ = guestproto.WriteJSON(st, notSupported(guestproto.OpLayerExport))
}
