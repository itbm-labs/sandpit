// Package netstack is the user-space network stack that runs in the jailed
// helper of a sandbox. It is the only peer of the guest network card.
//
// It uses the gVisor tcpip stack on the guest link. The link is the TAP
// device of the sandbox network namespace (gVisor backend), or a Unix
// datagram socket that carries one Ethernet frame in each datagram (microVM
// backends). LinkKind selects the link endpoint. The NIC has the gateway
// address and is in promiscuous and spoofing mode, so that it ends TCP
// connections to all destinations. For each guest TCP connection it opens a
// "tcp" stream to the daemon with the source and destination. UDP to port 53
// (any destination) and TCP to port 53 go to the daemon as "dns" streams. It
// drops all other UDP and all ICMP, and counts them. The stack does not parse
// any application data.
//
// When the daemon is not connected, new TCP connections get a reset and DNS
// queries get no answer.
package netstack

import (
	"context"
	"log/slog"

	"github.com/itbm/sandpit/internal/helperproto"
)

// LinkKind selects the link endpoint that reads and writes the Ethernet
// frames of the guest on Options.TapFD.
type LinkKind int

const (
	// LinkAuto selects LinkFDBased on Linux and LinkDgram on other systems.
	LinkAuto LinkKind = iota
	// LinkFDBased uses the gVisor fdbased endpoint. The file descriptor is
	// a TAP device, or a Unix socket of type SOCK_DGRAM or SOCK_SEQPACKET.
	// This link needs Linux. On a socket, a datagram of zero bytes stops
	// all reads of this link. On a SOCK_DGRAM socket, LinkDgram drops such
	// a datagram and continues to read.
	LinkFDBased
	// LinkDgram uses the portable datagram link. The file descriptor is a
	// connected Unix socket of type SOCK_DGRAM or SOCK_SEQPACKET. Each
	// datagram holds one Ethernet frame. This link works on all Unix
	// systems, for example with the file handle network attachment of
	// Virtualization.framework on macOS.
	LinkDgram
)

// String returns the name of the link kind.
func (k LinkKind) String() string {
	switch k {
	case LinkAuto:
		return "auto"
	case LinkFDBased:
		return "fdbased"
	case LinkDgram:
		return "dgram"
	}
	return "unknown"
}

// Options configure a Stack.
type Options struct {
	// TapFD is the open file descriptor of the guest link: a TAP device
	// (IFF_TAP | IFF_NO_PI), or a Unix datagram socket (see LinkKind). The
	// stack reads and writes Ethernet frames on it, and sets it to
	// non-blocking mode. The stack does not close it.
	TapFD int
	// Link selects the link endpoint on TapFD. The zero value is LinkAuto.
	Link LinkKind
	// MTU is the link MTU. 0 means netconf.MTU.
	MTU int
	// Session returns the current daemon session, or nil.
	Session func() *helperproto.Session
	Logger  *slog.Logger
}

// Stats are packet counters.
type Stats struct {
	TCPFlows     uint64
	DNSQueries   uint64
	UDPDropped   uint64
	ICMPDropped  uint64
	OtherDropped uint64
	// LinkDropped counts the frames that the datagram link dropped. These
	// are frames from the guest that are shorter than an Ethernet header
	// or longer than the MTU, and frames to the guest that the link cannot
	// queue or write. The fdbased link does not count them.
	LinkDropped uint64
}

// Stack is the network stack.
type Stack struct{ impl *stack }

// New makes the stack on the guest link. It does not start it.
func New(opts Options) (*Stack, error) { return newStack(opts) }

// Run serves until ctx ends.
func (s *Stack) Run(ctx context.Context) error { return s.impl.run(ctx) }

// Stats returns the counters.
func (s *Stack) Stats() Stats { return s.impl.stats() }
