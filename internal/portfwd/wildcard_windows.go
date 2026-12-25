package portfwd

import (
	"errors"

	"golang.org/x/sys/windows"
)

// wildcardInUse tells if a program listens on the port on all addresses: on
// 0.0.0.0 or ::. It binds the port on the wildcard address and does not
// listen, so the Windows firewall asks the user nothing. Another error than
// "address already in use" gives false: the bind of the caller then tells
// more.
func wildcardInUse(ip4 bool, port uint16) bool {
	var data windows.WSAData
	if windows.WSAStartup(0x202, &data) != nil {
		return false
	}
	defer windows.WSACleanup()
	domain, sa := windows.AF_INET6, windows.Sockaddr(&windows.SockaddrInet6{Port: int(port)})
	if ip4 {
		domain, sa = windows.AF_INET, &windows.SockaddrInet4{Port: int(port)}
	}
	fd, err := windows.Socket(domain, windows.SOCK_STREAM, windows.IPPROTO_TCP)
	if err != nil {
		return false
	}
	defer windows.Closesocket(fd)
	return errors.Is(windows.Bind(fd, sa), windows.WSAEADDRINUSE)
}
