//go:build !windows

package clienttest

import "net"

// Listen listens on the socket of a daemon (paths.Socket). On Windows, that
// is a named pipe.
func Listen(socket string) (net.Listener, error) { return net.Listen("unix", socket) }

// pipeHost gives no host value: only Windows has named pipes.
func pipeHost(string) string { return "" }

// listenPipe gives no listener: only Windows has named pipes.
func listenPipe(string) (net.Listener, string, error) { return nil, "", nil }
