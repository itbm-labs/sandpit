package cli

import (
	"context"
	"net"
	"strings"

	"github.com/Microsoft/go-winio"

	"github.com/itbm-labs/sandpit/internal/paths"
)

// dialDaemonSocket connects to the daemon: to a named pipe (\\.\pipe\NAME),
// or to an AF_UNIX socket for any other path. The connection to a pipe uses
// the anonymous impersonation level, so the daemon cannot act as the user
// of dial-stdio.
func dialDaemonSocket(ctx context.Context, socket string) (net.Conn, error) {
	if len(socket) <= len(paths.PipePrefix) || !strings.EqualFold(socket[:len(paths.PipePrefix)], paths.PipePrefix) {
		d := &net.Dialer{Timeout: dialStdioTimeout}
		return d.DialContext(ctx, "unix", socket)
	}
	dctx, cancel := context.WithTimeout(ctx, dialStdioTimeout)
	defer cancel()
	return winio.DialPipeContext(dctx, socket)
}
