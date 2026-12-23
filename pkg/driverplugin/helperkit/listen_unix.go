//go:build unix

package helperkit

import (
	"net"
	"syscall"
)

// listenUnix listens on the Unix socket p with mode 0600.
func listenUnix(p string) (*net.UnixListener, error) {
	old := syscall.Umask(0o077)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
	syscall.Umask(old)
	return ln, err
}
