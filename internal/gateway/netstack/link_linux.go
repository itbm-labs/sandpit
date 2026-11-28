package netstack

import (
	"fmt"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

// defaultLink is the link that LinkAuto selects. On Linux it is the
// fdbased link, as in phase 1.
const defaultLink = LinkFDBased

// fdLinkSupported tells if newFDLink works on this system.
const fdLinkSupported = true

// newFDLink makes the gVisor fdbased link on fd. The file descriptor is a
// TAP device (IFF_TAP | IFF_NO_PI), or a Unix socket of type SOCK_DGRAM or
// SOCK_SEQPACKET. The endpoint reads and writes one Ethernet frame at a
// time, with no virtio-net header. It does not close fd.
func newFDLink(fd int, mtu uint32, mac tcpip.LinkAddress) (tstack.LinkEndpoint, error) {
	link, err := fdbased.New(&fdbased.Options{
		FDs:            []int{fd},
		MTU:            mtu,
		EthernetHeader: true,
		Address:        mac,
	})
	if err != nil {
		return nil, fmt.Errorf("netstack: TAP link: %w", err)
	}
	return link, nil
}
