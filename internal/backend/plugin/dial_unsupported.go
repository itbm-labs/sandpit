//go:build !linux && !darwin && !windows

package plugin

import (
	"context"
	"errors"
	"net"
)

// dialEndpoint refuses the connection: on this system, the driver cannot
// check that the socket is not a link and that it belongs to the daemon
// user while it connects.
func dialEndpoint(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("the driver cannot connect to the sockets of a plug-in on this system")
}

// processGone tells if the process pid ended. Only Linux has the check;
// the driver uses the exit state of go-plugin here.
func processGone(int) bool { return false }
