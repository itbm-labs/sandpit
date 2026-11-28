//go:build !unix

package netstack

import (
	"errors"
	"log/slog"
	"sync/atomic"

	"gvisor.dev/gvisor/pkg/tcpip"
	tstack "gvisor.dev/gvisor/pkg/tcpip/stack"
)

// errNoDgramLink tells that the datagram link needs Unix sockets.
var errNoDgramLink = errors.New("netstack: the datagram link needs a Unix system")

// dgramLink on systems without Unix sockets is only a placeholder.
type dgramLink struct{}

func checkDgramFD(int, uint32) error { return errNoDgramLink }

func newDgramLink(int, uint32, tcpip.LinkAddress, *atomic.Uint64, *slog.Logger) (*dgramLink, error) {
	return nil, errNoDgramLink
}

func (*dgramLink) endpoint() tstack.LinkEndpoint { return nil }
