//go:build !linux && !darwin

package peercred

import (
	"errors"
	"net"
	"os"
)

func myUID() int { return os.Getuid() }

// get is implemented for Linux (SO_PEERCRED) and macOS (LOCAL_PEERCRED).
// The Windows named pipe check comes with that host.
func get(net.Conn) (Cred, error) {
	return Cred{}, errors.New("peer credentials are not supported on this OS yet")
}
