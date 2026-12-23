//go:build !windows

package cli

import (
	"context"
	"net"
)

// dialDaemonSocket connects to the Unix socket of the daemon.
func dialDaemonSocket(ctx context.Context, socket string) (net.Conn, error) {
	d := &net.Dialer{Timeout: dialStdioTimeout}
	return d.DialContext(ctx, "unix", socket)
}
