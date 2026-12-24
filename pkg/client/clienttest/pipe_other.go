//go:build !windows

package clienttest

import "net"

// listenPipe gives no listener: only Windows has named pipes.
func listenPipe(string) (net.Listener, string, error) { return nil, "", nil }
