package agent

import (
	"errors"

	"github.com/itbm/sandpit/internal/guestproto"
)

// The guest network over vsock.
//
// When guestproto.NetConfig.Transport is guestproto.NetTransportVsock, the
// VMM has no network card for the guest. startNetBridge then makes a TAP
// device, configures it as configureNet does, and copies the Ethernet
// frames between the device and vsock port guestproto.NetVsockPort (see
// guestproto/netframe.go).

// startNetBridge configures the guest network for Ethernet frames over
// vsock. This guest agent has no such bridge, so it returns an error. The
// agent still starts, with no network.
func startNetBridge(n guestproto.NetConfig) error {
	return errors.New("this guest agent cannot carry the network over vsock")
}
