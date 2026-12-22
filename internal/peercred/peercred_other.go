//go:build !linux && !darwin && !windows

package peercred

import (
	"errors"
	"net"
	"os"
)

func myUID() int { return os.Getuid() }

// get is implemented for Linux (SO_PEERCRED), macOS (LOCAL_PEERCRED) and
// Windows (the token of the peer process).
func get(net.Conn) (Cred, error) {
	return Cred{}, errors.New("peer credentials are not supported on this OS")
}
