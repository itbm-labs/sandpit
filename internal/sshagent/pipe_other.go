//go:build !windows

package sshagent

import (
	"context"
	"net"
)

// osCandidates is empty: only Windows has entries of its own in the
// discovery list.
var osCandidates []Candidate

// dialPipe refuses a named pipe path: only Windows has named pipes.
func dialPipe(_ context.Context, path string) (net.Conn, error) {
	return nil, &SocketError{Path: path, Reason: "is a named pipe, and only Windows has named pipes"}
}
