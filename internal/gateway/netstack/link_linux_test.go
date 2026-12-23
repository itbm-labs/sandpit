package netstack

import (
	"testing"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
)

// testLinks are the links that the tests of the stack run on.
var testLinks = []LinkKind{LinkFDBased, LinkDgram}

// setTestBuffers gives fd buffers of 8 MiB. Root can go above the system
// limit. Other users get up to the system limit.
func setTestBuffers(fd int) {
	for _, opt := range [][2]int{{unix.SO_SNDBUFFORCE, unix.SO_SNDBUF}, {unix.SO_RCVBUFFORCE, unix.SO_RCVBUF}} {
		if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, opt[0], 8<<20); err != nil {
			_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, opt[1], 8<<20)
		}
	}
}

// newFDGuestLink makes the fdbased link of the guest stack on fd.
func newFDGuestLink(t *testing.T, fd int) tstack.LinkEndpoint {
	t.Helper()
	link, err := fdbased.New(&fdbased.Options{FDs: []int{fd}, MTU: netconf.MTU, EthernetHeader: true, Address: guestMAC})
	if err != nil {
		t.Fatal(err)
	}
	return link
}
