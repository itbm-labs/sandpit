//go:build unix

package openvmm

import (
	"net"
	"syscall"
)

// listenUnix listens on the Unix socket p with mode 0600.
func listenUnix(p string) (net.Listener, error) {
	old := syscall.Umask(0o077)
	ln, err := net.Listen("unix", p)
	syscall.Umask(old)
	return ln, err
}
