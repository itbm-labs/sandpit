package netstack

import (
	"net/netip"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/nested"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// verdict is the decision of the inbound packet filter.
type verdict int

const (
	pass verdict = iota
	dropICMP
	dropOther
)

// filter is a link endpoint wrapper that drops inbound packets before the
// gVisor stack sees them. The stack itself would answer ICMP echo requests
// to all addresses in promiscuous mode, so ICMP must stop here.
type filter struct {
	nested.Endpoint
	s *stack
}

func newFilter(child tstack.LinkEndpoint, s *stack) *filter {
	f := &filter{s: s}
	f.Endpoint.Init(child, f)
	return f
}

// DeliverNetworkPacket implements stack.NetworkDispatcher. The caller keeps
// its reference to pkt.
func (f *filter) DeliverNetworkPacket(protocol tcpip.NetworkProtocolNumber, pkt *tstack.PacketBuffer) {
	var hdr []byte
	if protocol == header.IPv4ProtocolNumber {
		n := min(pkt.Data().Size(), header.IPv4MinimumSize)
		if b, ok := pkt.Data().PullUp(n); ok {
			hdr = b
		}
	}
	switch classify(protocol, hdr) {
	case pass:
		f.Endpoint.DeliverNetworkPacket(protocol, pkt)
	case dropICMP:
		f.s.icmpDropped.Add(1)
		if src, dst, ok := echoRequest(pkt); ok {
			f.s.dropped(transportICMP, src, dst)
		}
	default:
		f.s.otherDropped.Add(1)
	}
}

// echoRequest returns the addresses of an ICMP echo request (ping), for a
// report. ok is false for other ICMP messages, for example the errors that
// the kernel of the guest sends. The guest makes the packet, so echoRequest
// checks each length.
func echoRequest(pkt *tstack.PacketBuffer) (src, dst netip.AddrPort, ok bool) {
	b, ok := pkt.Data().PullUp(header.IPv4MinimumSize)
	if !ok {
		return src, dst, false
	}
	n := int(header.IPv4(b).HeaderLength())
	if n < header.IPv4MinimumSize {
		return src, dst, false
	}
	if b, ok = pkt.Data().PullUp(n + 1); !ok {
		return src, dst, false
	}
	ip := header.IPv4(b)
	if ip.FragmentOffset() != 0 || header.ICMPv4Type(b[n]) != header.ICMPv4Echo {
		return src, dst, false
	}
	return toAddrPort(ip.SourceAddress(), 0), toAddrPort(ip.DestinationAddress(), 0), true
}

// guestIP4 is the only source address that the filter accepts.
var guestIP4 = netconf.GuestIP.As4()

// classify decides on one inbound packet. hdr is the start of the network
// header (at most 20 bytes are read); it is only used for IPv4. The data
// comes from the guest, so classify checks every length.
func classify(protocol tcpip.NetworkProtocolNumber, hdr []byte) verdict {
	switch protocol {
	case header.ARPProtocolNumber:
		return pass
	case header.IPv4ProtocolNumber:
	default:
		// IPv6 and all other protocols: the guest has IPv4 only.
		return dropOther
	}
	if len(hdr) < header.IPv4MinimumSize {
		return dropOther
	}
	// The IPv4 layer checks the lengths and the checksum later.
	if hdr[0]>>4 != 4 || int(hdr[0]&0xf)*4 < header.IPv4MinimumSize {
		return dropOther
	}
	ip := header.IPv4(hdr)
	if ip.SourceAddress().As4() != guestIP4 {
		return dropOther
	}
	switch tcpip.TransportProtocolNumber(ip.Protocol()) {
	case header.TCPProtocolNumber, header.UDPProtocolNumber:
		return pass
	case header.ICMPv4ProtocolNumber:
		return dropICMP
	default:
		return dropOther
	}
}
