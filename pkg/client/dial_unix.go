//go:build !windows

package client

import (
	"context"
	"fmt"
	"net"
)

// dialDaemon connects to the Unix socket of the daemon.
func dialDaemon(ctx context.Context, socket string) (net.Conn, error) {
	d := &net.Dialer{Timeout: dialTimeout}
	return d.DialContext(ctx, "unix", socket)
}

// pipeHost refuses a named pipe host: named pipes exist only on Windows.
func pipeHost(host, _ string) (string, error) {
	return "", fmt.Errorf("bad host %q: a named pipe (npipe://) works only on Windows; use unix:///path", host)
}
