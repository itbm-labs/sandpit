// Package netstack is the user-space network stack that runs in the jailed
// helper of a sandbox. It is the only peer of the guest network card.
//
// It uses the gVisor tcpip stack on the guest link. The link is the TAP
// device of the sandbox network namespace (gVisor backend), a Unix datagram
// socket that carries one Ethernet frame in each datagram (libkrun and
// Virtualization.framework), or a stream connection that carries one frame
// after another with a 2-byte length before each frame (the vsock
// connection of OpenVMM, see guestproto.WriteNetFrame). LinkKind selects
// the link endpoint. The NIC has the gateway
// address and is in promiscuous and spoofing mode, so that it ends TCP
// connections to all destinations. For each guest TCP connection it opens a
// "tcp" stream to the daemon with the source and destination. UDP to port 53
// (any destination) and TCP to port 53 go to the daemon as "dns" streams. It
// drops all other UDP and all ICMP, and counts them. The guest gets an ICMP
// port unreachable message for a UDP packet, and the daemon gets a "drop"
// stream for each destination of UDP and of ICMP echo requests, with a rate
// limit. The stack does not parse any application data.
//
// When the daemon is not connected, new TCP connections get a reset and DNS
// queries get no answer.
package netstack

import (
	"context"
	"log/slog"
	"net"

	"github.com/itbm-labs/sandpit/internal/helperproto"
)

// LinkKind selects the link endpoint that reads and writes the Ethernet
// frames of the guest on Options.TapFD, or on Options.Conn for LinkStream.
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
	// LinkStream uses the portable stream link. The guest link is a stream
	// connection, for example the vsock connection of OpenVMM, that
	// carries one Ethernet frame after another as guestproto.WriteNetFrame
	// writes them. Options.Conn and Stack.AttachConn give the connection,
	// and the stack does not use TapFD. A frame from the guest with a
	// length that is not 14 to guestproto.MaxNetFrame bytes ends the
	// connection. This link works on all systems. LinkAuto never selects
	// it.
	LinkStream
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
	case LinkStream:
		return "stream"
	}
	return "unknown"
}

// Options configure a Stack.
type Options struct {
	// TapFD is the open file descriptor of the guest link: a TAP device
	// (IFF_TAP | IFF_NO_PI), or a Unix datagram socket (see LinkKind). The
	// stack reads and writes Ethernet frames on it, and sets it to
	// non-blocking mode. The stack does not close it. LinkStream does not
	// use it.
	TapFD int
	// Link selects the link endpoint on TapFD. The zero value is LinkAuto.
	Link LinkKind
	// Conn is the first connection of the stream link (LinkStream). It can
	// be nil: the link then drops the frames to the guest until
	// Stack.AttachConn gives it a connection. With LinkStream, the stack
	// owns Conn: New closes it when New returns an error. The other links
	// do not use Conn.
	Conn net.Conn
	// MTU is the link MTU. 0 means netconf.MTU. The stream link takes at
	// most netconf.MTU, because a frame on its connection has at most
	// guestproto.MaxNetFrame bytes.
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
	// LinkDropped counts the frames that the datagram link or the stream
	// link dropped. These are frames from the guest that are shorter than
	// an Ethernet header or longer than the MTU, and frames to the guest
	// that the link cannot queue or write. The stream link also counts a
	// frame with a bad length, which ends the connection, and the frames
	// to the guest while it has no connection. The fdbased link does not
	// count them.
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

// AttachConn gives the stream link (LinkStream) a new connection to the
// guest, for example after the guest restarted its side. The stack owns c:
// it closes the connection that it used before, and it closes c when the
// guest closes it, when the guest sends a frame with a bad length, when a
// write to c fails, or when Run returns. Wrap c to know when it closes.
// AttachConn can come before Run. With another link, or after Run
// returned, AttachConn closes c and returns an error.
func (s *Stack) AttachConn(c net.Conn) error { return s.impl.attachConn(c) }
