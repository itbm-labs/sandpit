//go:build unix && !linux

package netstack

import (
	"testing"

	"golang.org/x/sys/unix"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

// testLinks are the links that the tests of the stack run on. The fdbased
// link needs Linux.
var testLinks = []LinkKind{LinkDgram}

// setTestBuffers gives fd a send buffer of 1 MiB and a receive buffer of
// 4 MiB, as Apple advises for the file handle network attachment. The
// system limit can make them smaller.
func setTestBuffers(fd int) {
	_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_SNDBUF, 1<<20)
	_ = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_RCVBUF, 4<<20)
}

// newFDGuestLink is not available: the fdbased link needs Linux.
func newFDGuestLink(t *testing.T, _ int) tstack.LinkEndpoint {
	t.Helper()
	t.Fatal("the fdbased link needs Linux")
	return nil
}
