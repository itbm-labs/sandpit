package client

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"

	"github.com/Microsoft/go-winio"

	"github.com/itbm/sandpit/internal/paths"
)

// noPipeError keeps the dial error of a missing pipe, with a clear text.
type noPipeError struct{ err error }

func (e *noPipeError) Error() string { return errNoPipe.Error() }

func (e *noPipeError) Unwrap() []error { return []error{errNoPipe, e.err} }

// dialDaemon connects to the daemon: to a named pipe (\\.\pipe\NAME), or
// to an AF_UNIX socket for any other path. The client connects to a pipe
// at the anonymous impersonation level, so the server cannot act as the
// user of the client. The caller then checks the process at the other end
// (checkDaemonPeer): a process of the same user with less access, for
// example a jailed helper, can make an instance of the pipe while the
// daemon restarts.
func dialDaemon(ctx context.Context, socket string) (net.Conn, error) {
	if !isPipe(socket) {
		d := &net.Dialer{Timeout: dialTimeout}
		return d.DialContext(ctx, "unix", socket)
	}
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	c, err := winio.DialPipeContext(dctx, socket)
	if errors.Is(err, os.ErrNotExist) {
		return nil, &noPipeError{err: err}
	}
	return c, err
}

// isPipe tells if socket is the name of a named pipe on this computer.
func isPipe(socket string) bool {
	return len(socket) > len(paths.PipePrefix) && strings.EqualFold(socket[:len(paths.PipePrefix)], paths.PipePrefix)
}

// pipeHost accepts the named pipe name of an npipe:// host.
func pipeHost(_, name string) (string, error) { return name, nil }
