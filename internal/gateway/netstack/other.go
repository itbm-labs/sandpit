//go:build !linux

package netstack

import (
	"errors"

	"gvisor.dev/gvisor/pkg/tcpip"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

// defaultLink is the link that LinkAuto selects. The gVisor fdbased
// endpoint needs Linux, so other systems use the datagram link.
const defaultLink = LinkDgram

// fdLinkSupported tells if newFDLink works on this system.
const fdLinkSupported = false

// newFDLink on other systems only tells that the fdbased link needs Linux.
func newFDLink(int, uint32, tcpip.LinkAddress) (tstack.LinkEndpoint, error) {
	return nil, errors.New("netstack: the fdbased link needs Linux; use LinkDgram")
}
