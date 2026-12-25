package portfwd

import (
	"errors"

	"golang.org/x/sys/unix"
)

// wildcardInUse tells if a program listens on the port on all addresses: on
// 0.0.0.0 or ::. It binds the port on the wildcard address and does not
// listen, so the macOS firewall asks the user nothing. Another error than
// "address already in use" gives false: the bind of the caller then tells
// more.
//
// The socket has SO_REUSEADDR, as the listeners of Go have. So a listener on
// one address, or a connection that closed some seconds before, does not
// count.
func wildcardInUse(ip4 bool, port uint16) bool {
	domain, sa := unix.AF_INET6, unix.Sockaddr(&unix.SockaddrInet6{Port: int(port)})
	if ip4 {
		domain, sa = unix.AF_INET, &unix.SockaddrInet4{Port: int(port)}
	}
	fd, err := unix.Socket(domain, unix.SOCK_STREAM, 0)
	if err != nil {
		return false
	}
	defer unix.Close(fd)
	unix.CloseOnExec(fd)
	if unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_REUSEADDR, 1) != nil {
		return false
	}
	if !ip4 && unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_V6ONLY, 1) != nil {
		return false
	}
	return errors.Is(unix.Bind(fd, sa), unix.EADDRINUSE)
}
