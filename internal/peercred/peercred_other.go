//go:build !linux

package peercred

import (
	"errors"
	"net"
	"os"
)

func myUID() int { return os.Getuid() }

// get is implemented for Linux in phase 1. macOS (LOCAL_PEERCRED) and the
// Windows named pipe check come with those hosts.
func get(net.Conn) (Cred, error) {
	return Cred{}, errors.New("peer credentials are not supported on this OS yet")
}
