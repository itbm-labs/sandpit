package guestproto

// The guest network over vsock.
//
// A VMM with no network device that sends all traffic to the gateway
// carries the Ethernet frames of the guest over vsock. The BootConfig then
// has NetConfig.Transport NetTransportVsock. sandpit-init then makes a TAP
// device, configures it, and listens on vsock port NetVsockPort. The
// helper connects to the port and gives the frames to its network stack.
//
// On the connection, each frame is a 2-byte big-endian length and an
// Ethernet frame of 14 to MaxNetFrame bytes. A frame of another length
// ends the connection. The frames come from the guest and are untrusted.

// NetTransportVsock is the NetConfig.Transport value for Ethernet frames
// over vsock. The empty transport is a virtio-net card.
const NetTransportVsock = "vsock"

// NetVsockPort is the vsock port of the guest network.
const NetVsockPort = VsockPort + 1

// MaxNetFrame is the largest Ethernet frame on the vsock connection: the
// MTU of the guest link (netconf.MTU) and the 14-byte Ethernet header.
// This package does not import netconf, so a test checks the value.
const MaxNetFrame = 1514
