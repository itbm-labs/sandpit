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
//
// Many programs, for example with Go or Node.js, listen on :: for IPv6 and
// IPv4. Windows permits the bind of 0.0.0.0 then. So for IPv4, wildcardInUse
// also looks at ::. It cannot tell if a listener there takes only IPv6.
//
// The bind of :: for IPv6 only succeeds next to a listener for IPv6 and IPv4,
// and the bind of :: for both also fails next to a listener on 0.0.0.0. So
// for IPv6, a listener on 0.0.0.0 alone does not count.
func wildcardInUse(ip4 bool, port uint16) bool {
	var data windows.WSAData
	if windows.WSAStartup(0x202, &data) != nil {
		return false
	}
	defer windows.WSACleanup()
	only4 := bindInUse(windows.AF_INET, &windows.SockaddrInet4{Port: int(port)}, false)
	if ip4 && only4 || bindInUse(windows.AF_INET6, &windows.SockaddrInet6{Port: int(port)}, false) {
		return true
	}
	return !only4 && bindInUse(windows.AF_INET6, &windows.SockaddrInet6{Port: int(port)}, true)
}

// bindInUse tells if the bind of sa fails because a program has the address.
// With both, an IPv6 socket is for IPv4 too.
func bindInUse(domain int, sa windows.Sockaddr, both bool) bool {
	fd, err := windows.Socket(domain, windows.SOCK_STREAM, windows.IPPROTO_TCP)
	if err != nil {
		return false
	}
	defer windows.Closesocket(fd)
	if both && windows.SetsockoptInt(fd, windows.IPPROTO_IPV6, windows.IPV6_V6ONLY, 0) != nil {
		return false
	}
	return errors.Is(windows.Bind(fd, sa), windows.WSAEADDRINUSE)
}
